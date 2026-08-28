package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const zernioAnalyticsTTL = 30 * time.Minute

type zernioAnalyticsCache struct {
	mu      sync.Mutex
	entries map[string]zernioAnalyticsEntries
}

type zernioAnalyticsEntries struct {
	posts       []zernioAnalyticsPost
	refreshedAt time.Time
}

type zernioAnalyticsMetrics struct {
	Impressions int64 `json:"impressions"`
	Reach       int64 `json:"reach"`
	Likes       int64 `json:"likes"`
	Comments    int64 `json:"comments"`
	Shares      int64 `json:"shares"`
	Saves       int64 `json:"saves"`
	Clicks      int64 `json:"clicks"`
	Views       int64 `json:"views"`
}

type zernioPlatformAnalytics struct {
	Platform       string                  `json:"platform"`
	PlatformPostID string                  `json:"platformPostId"`
	AccountID      string                  `json:"accountId"`
	Analytics      *zernioAnalyticsMetrics `json:"analytics"`
	SyncStatus     string                  `json:"syncStatus"`
}

type zernioAnalyticsPost struct {
	ID         string                    `json:"_id"`
	Analytics  zernioAnalyticsMetrics    `json:"analytics"`
	Platforms  []zernioPlatformAnalytics `json:"platforms"`
	Platform   string                    `json:"platform"`
	MediaType  string                    `json:"mediaType"`
	SyncStatus string                    `json:"syncStatus"`
}

type zernioAnalyticsListResponse struct {
	Posts      []zernioAnalyticsPost `json:"posts"`
	Pagination struct {
		Page  int `json:"page"`
		Pages int `json:"pages"`
	} `json:"pagination"`
}

type zernioAnalyticsSingleResponse struct {
	Analytics         zernioAnalyticsMetrics    `json:"analytics"`
	PlatformAnalytics []zernioPlatformAnalytics `json:"platformAnalytics"`
	SyncStatus        string                    `json:"syncStatus"`
	MediaType         string                    `json:"mediaType"`
}

func (z *ZernioAdapter) FetchContentAnalytics(ctx context.Context, token string, input ContentAnalyticsRequest) (AnalyticsValues, error) {
	account, err := z.resolveAccount(ctx, token, input.AccountID)
	if err != nil {
		return nil, err
	}
	result := AnalyticsValues{}
	for _, externalID := range input.ExternalIDs {
		if !z.isPostID(externalID) {
			continue
		}
		values, err := z.fetchOneContentAnalytics(ctx, account, input, externalID)
		if err != nil {
			return nil, err
		}
		AddAnalyticsValues(result, values)
	}
	return result, nil
}

func (z *ZernioAdapter) FetchAccountAnalytics(ctx context.Context, token string, input AccountAnalyticsRequest) (AnalyticsValues, error) {
	account, err := z.resolveAccount(ctx, token, input.AccountID)
	if err != nil {
		return nil, err
	}
	path := "/v1/accounts/follower-stats?accountIds=" + url.QueryEscape(account.ID)
	body, err := DoRequest(ctx, http.MethodGet, z.endpoint(path), nil, z.headers())
	if err != nil {
		return nil, err
	}
	var response struct {
		Accounts []struct {
			ID               string `json:"_id"`
			CurrentFollowers int64  `json:"currentFollowers"`
			AccountStats     struct {
				FollowingCount *int64 `json:"followingCount"`
				TweetCount     *int64 `json:"tweetCount"`
			} `json:"accountStats"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("decoding Zernio follower stats: %w", err)
	}
	for _, item := range response.Accounts {
		if item.ID != account.ID {
			continue
		}
		values := AnalyticsValues{MetricFollowers: item.CurrentFollowers}
		if item.AccountStats.FollowingCount != nil {
			values[MetricFollowing] = *item.AccountStats.FollowingCount
		}
		if item.AccountStats.TweetCount != nil {
			values[MetricPosts] = *item.AccountStats.TweetCount
		}
		return values, nil
	}
	return nil, NewAnalyticsError(AnalyticsStatusNotFound, "zernio_account_stats_not_found")
}

func (z *ZernioAdapter) fetchOneContentAnalytics(ctx context.Context, account ZernioAccount, input ContentAnalyticsRequest, externalID string) (AnalyticsValues, error) {
	posts, err := z.analyticsPosts(ctx, account.ID, input.PublishedAt, false)
	if err != nil {
		return nil, err
	}
	if values, found, err := z.analyticsFromList(posts, externalID, input); found || err != nil {
		return values, err
	}
	if err := z.syncExternalPost(ctx, account.ID, externalID); err != nil {
		return nil, err
	}
	posts, err = z.analyticsPosts(ctx, account.ID, input.PublishedAt, true)
	if err != nil {
		return nil, err
	}
	if values, found, err := z.analyticsFromList(posts, externalID, input); found || err != nil {
		return values, err
	}
	if z.platform == providerLinkedIn {
		return z.fetchLinkedInPostAnalytics(ctx, account.ID, externalID, input)
	}
	return z.fetchSinglePostAnalytics(ctx, externalID, input)
}

func (z *ZernioAdapter) analyticsPosts(ctx context.Context, accountID string, publishedAt time.Time, refresh bool) ([]zernioAnalyticsPost, error) {
	z.analytics.mu.Lock()
	defer z.analytics.mu.Unlock()
	if z.analytics.entries == nil {
		z.analytics.entries = map[string]zernioAnalyticsEntries{}
	}
	entry := z.analytics.entries[accountID]
	if !refresh && !entry.refreshedAt.IsZero() && time.Since(entry.refreshedAt) < zernioAnalyticsTTL {
		return append([]zernioAnalyticsPost(nil), entry.posts...), nil
	}
	posts, err := z.fetchAnalyticsPages(ctx, accountID, publishedAt)
	if err != nil {
		return nil, err
	}
	z.analytics.entries[accountID] = zernioAnalyticsEntries{posts: posts, refreshedAt: time.Now()}
	return append([]zernioAnalyticsPost(nil), posts...), nil
}

func (z *ZernioAdapter) fetchAnalyticsPages(ctx context.Context, accountID string, publishedAt time.Time) ([]zernioAnalyticsPost, error) {
	fromDate := publishedAt.AddDate(0, 0, -1)
	if publishedAt.IsZero() {
		fromDate = time.Now().UTC().AddDate(0, 0, -90)
	}
	posts := []zernioAnalyticsPost{}
	for page := 1; ; page++ {
		query := url.Values{
			"platform":  []string{z.zernioPlatform()},
			"accountId": []string{accountID},
			"source":    []string{"all"},
			"limit":     []string{"100"},
			"page":      []string{strconv.Itoa(page)},
			"fromDate":  []string{fromDate.Format(time.DateOnly)},
		}
		body, err := DoRequest(ctx, http.MethodGet, z.endpoint("/v1/analytics?"+query.Encode()), nil, z.headers())
		if err != nil {
			return nil, err
		}
		var response zernioAnalyticsListResponse
		if err := json.Unmarshal(body, &response); err != nil {
			return nil, fmt.Errorf("decoding Zernio analytics list: %w", err)
		}
		posts = append(posts, response.Posts...)
		if response.Pagination.Pages <= page {
			return posts, nil
		}
	}
}

func (z *ZernioAdapter) analyticsFromList(posts []zernioAnalyticsPost, externalID string, input ContentAnalyticsRequest) (AnalyticsValues, bool, error) {
	for _, post := range posts {
		for _, destination := range post.Platforms {
			if destination.PlatformPostID != externalID || destination.Platform != z.zernioPlatform() {
				continue
			}
			if err := zernioAnalyticsSyncError(destination.SyncStatus); err != nil {
				return nil, true, err
			}
			metrics := destination.Analytics
			if metrics == nil {
				metrics = &post.Analytics
			}
			return z.analyticsValues(*metrics, zernioPostHasVideo(post.MediaType, input)), true, nil
		}
	}
	return nil, false, nil
}

func (z *ZernioAdapter) syncExternalPost(ctx context.Context, accountID, externalID string) error {
	_, err := DoJSON(ctx, http.MethodPost, z.endpoint("/v1/posts/sync-external"), map[string]string{
		"accountId": accountID,
		"url":       z.externalPostURL(externalID),
	}, z.headers())
	return err
}

func (z *ZernioAdapter) fetchSinglePostAnalytics(ctx context.Context, externalID string, input ContentAnalyticsRequest) (AnalyticsValues, error) {
	query := url.Values{"postId": []string{externalID}, "platform": []string{z.zernioPlatform()}}
	body, status, _, err := z.doJSONResponse(ctx, http.MethodGet, "/v1/analytics?"+query.Encode(), nil, z.headers())
	if err != nil {
		return nil, zernioAnalyticsHTTPError(status, err)
	}
	var response zernioAnalyticsSingleResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("decoding Zernio post analytics: %w", err)
	}
	if status == http.StatusAccepted {
		return nil, NewAnalyticsError(AnalyticsStatusPending, "zernio_sync_pending")
	}
	if err := zernioAnalyticsSyncError(response.SyncStatus); err != nil {
		return nil, err
	}
	for _, destination := range response.PlatformAnalytics {
		if destination.Platform != z.zernioPlatform() {
			continue
		}
		if err := zernioAnalyticsSyncError(destination.SyncStatus); err != nil {
			return nil, err
		}
		if destination.Analytics != nil {
			return z.analyticsValues(*destination.Analytics, zernioPostHasVideo(response.MediaType, input)), nil
		}
	}
	return z.analyticsValues(response.Analytics, zernioPostHasVideo(response.MediaType, input)), nil
}

func (z *ZernioAdapter) fetchLinkedInPostAnalytics(ctx context.Context, accountID, externalID string, input ContentAnalyticsRequest) (AnalyticsValues, error) {
	path := "/v1/accounts/" + url.PathEscape(accountID) + "/linkedin-post-analytics?urn=" + url.QueryEscape(externalID)
	body, status, _, err := z.doJSONResponse(ctx, http.MethodGet, path, nil, z.headers())
	if err != nil {
		return nil, zernioAnalyticsHTTPError(status, err)
	}
	var response struct {
		Analytics zernioAnalyticsMetrics `json:"analytics"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("decoding Zernio LinkedIn post analytics: %w", err)
	}
	return z.analyticsValues(response.Analytics, zernioPostHasVideo("", input)), nil
}

func (z *ZernioAdapter) analyticsValues(metrics zernioAnalyticsMetrics, includeViews bool) AnalyticsValues {
	values := AnalyticsValues{
		MetricImpressions: metrics.Impressions,
		MetricReach:       metrics.Reach,
		MetricLikes:       metrics.Likes,
		MetricComments:    metrics.Comments,
		MetricShares:      metrics.Shares,
		MetricSaves:       metrics.Saves,
		MetricClicks:      metrics.Clicks,
	}
	if includeViews {
		values[MetricViews] = metrics.Views
	}
	return values
}

func zernioAnalyticsHTTPError(status int, err error) error {
	switch status {
	case http.StatusPaymentRequired:
		return NewAnalyticsError(AnalyticsStatusPermissionRequired, "zernio_analytics_addon")
	case http.StatusNotFound:
		return NewAnalyticsError(AnalyticsStatusNotFound, "zernio_post_not_found")
	case http.StatusFailedDependency:
		return NewAnalyticsError(AnalyticsStatusFailed, "zernio_sync_failed")
	default:
		return err
	}
}

func zernioAnalyticsSyncError(status string) error {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "synced", "partial":
		return nil
	case "pending":
		return NewAnalyticsError(AnalyticsStatusPending, "zernio_sync_pending")
	case "unavailable":
		return NewAnalyticsError(AnalyticsStatusUnsupported, "zernio_analytics_unavailable")
	default:
		return NewAnalyticsError(AnalyticsStatusFailed, "zernio_sync_failed")
	}
}

func (z *ZernioAdapter) isPostID(externalID string) bool {
	if z.platform == providerLinkedIn {
		return strings.HasPrefix(externalID, "urn:li:share:") || strings.HasPrefix(externalID, "urn:li:ugcPost:")
	}
	if externalID == "" {
		return false
	}
	_, err := strconv.ParseUint(externalID, 10, 64)
	return err == nil
}

func (z *ZernioAdapter) externalPostURL(externalID string) string {
	if z.platform == providerLinkedIn {
		return "https://www.linkedin.com/feed/update/" + externalID
	}
	return "https://x.com/i/web/status/" + externalID
}

func zernioPostHasVideo(mediaType string, input ContentAnalyticsRequest) bool {
	if strings.EqualFold(mediaType, "video") {
		return true
	}
	profile := strings.ToLower(input.Profile + " " + input.OutputProfile)
	return strings.Contains(profile, "video") || strings.Contains(profile, "reel")
}
