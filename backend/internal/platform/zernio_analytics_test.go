package platform

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestZernioFetchContentAnalyticsUsesPagedListAndSkipsReplyIDs(t *testing.T) {
	pages := 0
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		if response := zernioFixtureResponse(req); response.StatusCode != http.StatusNotFound {
			return response
		}
		if req.URL.Path != "/api/v1/analytics" {
			t.Fatalf("unexpected request %s", req.URL.String())
		}
		if req.URL.Query().Get("fromDate") != "2026-08-26" || req.URL.Query().Get("limit") != "100" {
			t.Fatalf("unexpected analytics query %s", req.URL.RawQuery)
		}
		pages++
		if req.URL.Query().Get("page") == "1" {
			return jsonResponse(req, `{"posts":[],"pagination":{"page":1,"pages":2}}`)
		}
		return jsonResponse(req, `{"posts":[{"_id":"post-1","mediaType":"video","platforms":[{"platform":"twitter","platformPostId":"1001","syncStatus":"synced","analytics":{"impressions":10,"reach":9,"likes":4,"comments":3,"shares":2,"saves":1,"clicks":5,"views":8,"reposts":99}}]}],"pagination":{"page":2,"pages":2}}`)
	})
	values, err := NewZernioAdapter("x", "api-key").FetchContentAnalytics(t.Context(), "za-1", ContentAnalyticsRequest{
		AccountID: "user-1", ExternalIDs: []string{"not-a-post", "1001"}, PublishedAt: time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if pages != 2 || values[MetricImpressions] != 10 || values[MetricShares] != 2 || values[MetricViews] != 8 {
		t.Fatalf("unexpected analytics %#v after %d pages", values, pages)
	}
	if _, exists := values[MetricReposts]; exists {
		t.Fatalf("Zernio reposts must not map into OpenPost analytics: %#v", values)
	}
}

func TestZernioFetchContentAnalyticsSyncsThenUsesSinglePostFallback(t *testing.T) {
	listCalls := 0
	syncCalls := 0
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		if response := zernioFixtureResponse(req); response.StatusCode != http.StatusNotFound {
			return response
		}
		switch req.URL.Path {
		case "/api/v1/posts/sync-external":
			syncCalls++
			body := readJSONBody(t, req)
			if body["accountId"] != "za-1" || body["url"] != "https://x.com/i/web/status/2002" {
				t.Fatalf("unexpected sync body %#v", body)
			}
			return jsonResponse(req, `{"found":true}`)
		case "/api/v1/analytics":
			if req.URL.Query().Get("postId") != "" {
				return jsonResponse(req, `{"syncStatus":"synced","mediaType":"image","platformAnalytics":[{"platform":"twitter","platformPostId":"2002","syncStatus":"synced","analytics":{"impressions":20,"likes":7,"views":99}}]}`)
			}
			listCalls++
			return jsonResponse(req, `{"posts":[],"pagination":{"page":1,"pages":1}}`)
		default:
			t.Fatalf("unexpected request %s", req.URL.String())
			return nil
		}
	})
	values, err := NewZernioAdapter("x", "api-key").FetchContentAnalytics(t.Context(), "za-1", ContentAnalyticsRequest{AccountID: "user-1", ExternalIDs: []string{"2002"}})
	if err != nil {
		t.Fatal(err)
	}
	if listCalls != 2 || syncCalls != 1 || values[MetricImpressions] != 20 || values[MetricLikes] != 7 {
		t.Fatalf("unexpected fallback analytics %#v list=%d sync=%d", values, listCalls, syncCalls)
	}
	if _, exists := values[MetricViews]; exists {
		t.Fatalf("image analytics must not expose video views: %#v", values)
	}
}

func TestZernioFetchContentAnalyticsReturnsPending(t *testing.T) {
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		if response := zernioFixtureResponse(req); response.StatusCode != http.StatusNotFound {
			return response
		}
		if req.URL.Path == "/api/v1/posts/sync-external" {
			return jsonResponse(req, `{}`)
		}
		if req.URL.Query().Get("postId") != "" {
			return jsonResponseWithStatus(req, http.StatusAccepted, `{"syncStatus":"pending"}`)
		}
		return jsonResponse(req, `{"posts":[],"pagination":{"page":1,"pages":1}}`)
	})
	_, err := NewZernioAdapter("x", "api-key").FetchContentAnalytics(t.Context(), "za-1", ContentAnalyticsRequest{AccountID: "user-1", ExternalIDs: []string{"3003"}})
	var analyticsErr *AnalyticsError
	if !errors.As(err, &analyticsErr) || analyticsErr.Status != AnalyticsStatusPending || analyticsErr.Code != "zernio_sync_pending" {
		t.Fatalf("unexpected pending error: %v", err)
	}
}

func TestZernioFetchContentAnalyticsMapsFallbackHTTPStatuses(t *testing.T) {
	tests := []struct {
		name   string
		status int
		want   AnalyticsStatus
		code   string
	}{
		{"add-on required", http.StatusPaymentRequired, AnalyticsStatusPermissionRequired, "zernio_analytics_addon"},
		{"not found", http.StatusNotFound, AnalyticsStatusNotFound, "zernio_post_not_found"},
		{"sync failed", http.StatusFailedDependency, AnalyticsStatusFailed, "zernio_sync_failed"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			withZernioHTTP(t, func(req *http.Request) *http.Response {
				if response := zernioFixtureResponse(req); response.StatusCode != http.StatusNotFound {
					return response
				}
				if req.URL.Path == "/api/v1/posts/sync-external" {
					return jsonResponse(req, `{}`)
				}
				if req.URL.Query().Get("postId") != "" {
					return jsonResponseWithStatus(req, test.status, `{}`)
				}
				return jsonResponse(req, `{"posts":[],"pagination":{"page":1,"pages":1}}`)
			})
			_, err := NewZernioAdapter("x", "api-key").FetchContentAnalytics(t.Context(), "za-1", ContentAnalyticsRequest{AccountID: "user-1", ExternalIDs: []string{"4004"}})
			var analyticsErr *AnalyticsError
			if !errors.As(err, &analyticsErr) || analyticsErr.Status != test.want || analyticsErr.Code != test.code {
				t.Fatalf("unexpected analytics error: %v", err)
			}
		})
	}
}

func TestZernioFetchContentAnalyticsMapsUnavailable200(t *testing.T) {
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		if response := zernioFixtureResponse(req); response.StatusCode != http.StatusNotFound {
			return response
		}
		if req.URL.Path == "/api/v1/posts/sync-external" {
			return jsonResponse(req, `{}`)
		}
		if req.URL.Query().Get("postId") != "" {
			return jsonResponse(req, `{"syncStatus":"unavailable"}`)
		}
		return jsonResponse(req, `{"posts":[],"pagination":{"page":1,"pages":1}}`)
	})
	_, err := NewZernioAdapter("x", "api-key").FetchContentAnalytics(t.Context(), "za-1", ContentAnalyticsRequest{AccountID: "user-1", ExternalIDs: []string{"5005"}})
	var analyticsErr *AnalyticsError
	if !errors.As(err, &analyticsErr) || analyticsErr.Status != AnalyticsStatusUnsupported || analyticsErr.Code != "zernio_analytics_unavailable" {
		t.Fatalf("unexpected unavailable error: %v", err)
	}
}

func TestZernioFetchLinkedInAnalyticsUsesURNFallbackAndSkipsCommentURN(t *testing.T) {
	syncCalls := 0
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		switch req.URL.Path {
		case "/api/v1/accounts":
			return jsonResponse(req, strings.ReplaceAll(zernioAccountFixture, `"twitter"`, `"linkedin"`))
		case "/api/v1/accounts/health":
			return jsonResponse(req, zernioHealthFixture)
		case "/api/v1/analytics":
			return jsonResponse(req, `{"posts":[],"pagination":{"page":1,"pages":1}}`)
		case "/api/v1/posts/sync-external":
			syncCalls++
			body := readJSONBody(t, req)
			if body["url"] != "https://www.linkedin.com/feed/update/urn:li:share:42" {
				t.Fatalf("unexpected LinkedIn sync body %#v", body)
			}
			return jsonResponse(req, `{}`)
		case "/api/v1/accounts/za-1/linkedin-post-analytics":
			if req.URL.Query().Get("urn") != "urn:li:share:42" {
				t.Fatalf("unexpected URN query %s", req.URL.RawQuery)
			}
			return jsonResponse(req, `{"analytics":{"impressions":42,"reach":30,"likes":8,"comments":2,"shares":1,"saves":3,"clicks":4,"views":11}}`)
		default:
			t.Fatalf("unexpected request %s", req.URL.String())
			return nil
		}
	})
	values, err := NewZernioAdapter("linkedin", "api-key").FetchContentAnalytics(t.Context(), "za-1", ContentAnalyticsRequest{
		AccountID: "user-1", ExternalIDs: []string{"urn:li:comment:(urn:li:activity:1,2)", "urn:li:share:42"}, OutputProfile: "linkedin.video",
	})
	if err != nil || syncCalls != 1 || values[MetricImpressions] != 42 || values[MetricViews] != 11 {
		t.Fatalf("unexpected LinkedIn analytics %#v sync=%d: %v", values, syncCalls, err)
	}
}

func TestZernioFetchAccountAnalyticsMapsFollowerStats(t *testing.T) {
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		if response := zernioFixtureResponse(req); response.StatusCode != http.StatusNotFound {
			return response
		}
		if req.URL.Path != "/api/v1/accounts/follower-stats" || req.URL.Query().Get("accountIds") != "za-1" {
			t.Fatalf("unexpected follower request %s", req.URL.String())
		}
		return jsonResponse(req, `{"accounts":[{"_id":"za-1","currentFollowers":1250,"accountStats":{"followingCount":321,"tweetCount":99}}]}`)
	})
	values, err := NewZernioAdapter("x", "api-key").FetchAccountAnalytics(t.Context(), "za-1", AccountAnalyticsRequest{AccountID: "user-1"})
	if err != nil || values[MetricFollowers] != 1250 || values[MetricFollowing] != 321 || values[MetricPosts] != 99 {
		t.Fatalf("unexpected follower analytics %#v: %v", values, err)
	}
}
