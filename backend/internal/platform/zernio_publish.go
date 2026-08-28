package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

const zernioDefaultRetryAfter = 15 * time.Minute

type zernioPostResponse struct {
	Post         zernioPost `json:"post"`
	ExistingPost zernioPost `json:"existingPost"`
}

type zernioPost struct {
	ID        string                  `json:"_id"`
	Status    string                  `json:"status"`
	Platforms []zernioPostDestination `json:"platforms"`
}

type zernioPostDestination struct {
	Platform              string `json:"platform"`
	Status                string `json:"status"`
	PlatformPostID        string `json:"platformPostId"`
	PlatformPostURL       string `json:"platformPostUrl"`
	RemovedFromPlatformAt string `json:"removedFromPlatformAt"`
	ErrorMessage          string `json:"errorMessage"`
	ErrorCategory         string `json:"errorCategory"`
}

type zernioPublishError struct {
	Code    string `json:"code"`
	Details struct {
		ExistingPostID string `json:"existingPostId"`
	} `json:"details"`
}

type zernioMediaItem struct {
	Type    string `json:"type"`
	URL     string `json:"url"`
	AltText string `json:"altText,omitempty"`
	Title   string `json:"title,omitempty"`
}

func (z *ZernioAdapter) Publish(ctx context.Context, token, accountID string, req *PublishRequest) (PublishResult, error) {
	account, err := z.resolveAccount(ctx, token, accountID)
	if err != nil {
		return PublishResult{}, err
	}
	if z.platform == providerLinkedIn && req.ReplyToID != "" {
		return z.publishLinkedInReply(ctx, account, req)
	}
	body, err := z.publishBody(account, req)
	if err != nil {
		return PublishResult{}, err
	}
	prepared := PublishResult{
		SubmissionState: PublishSubmissionUnknown,
		ProviderState:   "zernio_sending",
		RetrySafety:     PublishRetryIdempotent,
		IdempotencyTTL:  5 * time.Minute,
	}
	if err := req.BeginWrite(prepared); err != nil {
		return PublishResult{}, err
	}
	headers := z.headers()
	headers["x-request-id"] = uuid.NewSHA1(uuid.NameSpaceOID, []byte(req.IdempotencyKey)).String()
	responseBody, status, responseHeaders, err := z.doJSONResponse(ctx, http.MethodPost, "/v1/posts", body, headers)
	if err != nil {
		result, handledErr := z.handlePublishRequestError(ctx, prepared, req, status, responseHeaders, responseBody, err)
		if handledErr != nil {
			return result, handledErr
		}
		if err := req.Checkpoint(result); err != nil {
			return result, err
		}
		return result, nil
	}
	post, err := decodeZernioPostResponse(responseBody)
	if err != nil {
		return prepared, err
	}
	result, err := z.publishResult(post)
	if err != nil {
		return prepared, err
	}
	if err := req.Checkpoint(result); err != nil {
		return result, err
	}
	return result, nil
}

func (z *ZernioAdapter) publishLinkedInReply(ctx context.Context, account ZernioAccount, req *PublishRequest) (PublishResult, error) {
	prepared := PublishResult{
		SubmissionState: PublishSubmissionUnknown,
		ProviderState:   "zernio_sending",
		RetrySafety:     PublishRetryIdempotent,
		IdempotencyTTL:  5 * time.Minute,
	}
	if err := req.BeginWrite(prepared); err != nil {
		return PublishResult{}, err
	}
	headers := z.headers()
	headers["Idempotency-Key"] = req.OperationID
	body, err := DoJSON(ctx, http.MethodPost, z.endpoint("/v1/inbox/comments/"+url.PathEscape(req.ReplyToID)), map[string]string{
		"accountId": account.ID,
		"message":   req.Content,
	}, headers)
	if err != nil {
		return prepared, err
	}
	var response struct {
		Data struct {
			CommentID string `json:"commentId"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return prepared, fmt.Errorf("decoding Zernio comment response: %w", err)
	}
	result := AcceptedPublishResult(response.Data.CommentID)
	result.ProviderState = "published"
	if err := req.Checkpoint(result); err != nil {
		return result, err
	}
	return result, nil
}

func (z *ZernioAdapter) ReconcilePublish(ctx context.Context, _, _, providerReference string) (PublishResult, error) {
	body, err := DoRequest(ctx, http.MethodGet, z.endpoint("/v1/posts/"+url.PathEscape(providerReference)), nil, z.headers())
	if err != nil {
		return PublishResult{}, err
	}
	post, err := decodeZernioPostResponse(body)
	if err != nil {
		return PublishResult{}, err
	}
	return z.publishResult(post)
}

func (z *ZernioAdapter) publishBody(account ZernioAccount, req *PublishRequest) (map[string]interface{}, error) {
	settings, err := z.zernioSettings(req)
	if err != nil {
		return nil, err
	}
	media := z.mediaItems(req)
	if z.platform == providerLinkedIn && zernioHasDocument(media) {
		settings["documentTitle"] = z.documentTitle(req)
	}
	if z.XPremiumEnabled() && zernioHasVideo(media) {
		settings["longVideo"] = true
	}
	destination := map[string]interface{}{"platform": z.zernioPlatform(), "accountId": account.ID}
	if len(settings) > 0 {
		destination["platformSpecificData"] = settings
	}
	body := map[string]interface{}{
		"content":    ContentWithSettingURL(req.Content, req.Settings),
		"publishNow": true,
		"platforms":  []map[string]interface{}{destination},
	}
	if len(media) > 0 {
		body["mediaItems"] = media
	}
	return body, nil
}

func (z *ZernioAdapter) zernioSettings(req *PublishRequest) (map[string]interface{}, error) {
	if z.platform == providerX {
		return z.zernioXSettings(req)
	}
	return z.zernioLinkedInSettings(req)
}

func (z *ZernioAdapter) zernioXSettings(req *PublishRequest) (map[string]interface{}, error) {
	settings := map[string]interface{}{}
	if err := rejectZernioSettings(req.Settings, "community_id", "location_id", "tagged_users"); err != nil {
		return nil, err
	}
	if tagged := zernioTaggedUsers(req.MediaSettings); tagged {
		return nil, unsupportedZernioSetting("tagged_users")
	}
	if req.ReplyToID != "" {
		settings["replyToTweetId"] = req.ReplyToID
	}
	if value := settingString(req.Settings, "reply_settings"); value != "" && req.ReplyToID == "" {
		settings["replySettings"] = value
	}
	if value := settingString(req.Settings, "quote_url"); value != "" {
		settings["quoteTweetId"] = value
	}
	if poll := zernioXPoll(req.Settings); poll != nil {
		settings["poll"] = poll
	}
	if settingBool(req.Settings, "paid_partnership") {
		settings["paidPartnership"] = true
	}
	if settingBool(req.Settings, "made_with_ai") {
		settings["madeWithAi"] = true
	}
	return settings, nil
}

func (z *ZernioAdapter) zernioLinkedInSettings(req *PublishRequest) (map[string]interface{}, error) {
	if err := rejectZernioSettings(req.Settings, "visibility", "reshare_disabled", "article_title", "article_description"); err != nil {
		return nil, err
	}
	settings := map[string]interface{}{}
	if value := settingString(req.Settings, "first_comment"); value != "" {
		settings["firstComment"] = value
	}
	if poll := zernioLinkedInPoll(req.Content, req.Settings); poll != nil {
		settings["poll"] = poll
	}
	if value := settingString(req.Settings, "document_title"); value != "" {
		settings["documentTitle"] = value
	}
	return settings, nil
}

func rejectZernioSettings(settings map[string]interface{}, keys ...string) error {
	for _, key := range keys {
		if settingString(settings, key) != "" {
			return unsupportedZernioSetting(key)
		}
	}
	return nil
}

func unsupportedZernioSetting(key string) error {
	return &HTTPError{StatusCode: http.StatusUnprocessableEntity, Code: "zernio_unsupported_setting_" + key}
}

func zernioXPoll(settings map[string]interface{}) map[string]interface{} {
	options := separatedSettingValues(settings, "poll_options")
	if len(options) == 0 {
		return nil
	}
	duration := settingInt(settings, "poll_duration_minutes")
	if duration <= 0 {
		duration = 1440
	}
	return map[string]interface{}{"options": options, "duration_minutes": duration}
}

func zernioLinkedInPoll(content string, settings map[string]interface{}) map[string]interface{} {
	options := separatedSettingValues(settings, "poll_options")
	if len(options) == 0 {
		return nil
	}
	duration := firstNonEmptyString(settingString(settings, "poll_duration"), "SEVEN_DAYS")
	return map[string]interface{}{"question": strings.TrimSpace(content), "options": options, "duration": duration}
}

func zernioTaggedUsers(mediaSettings []map[string]interface{}) bool {
	for _, settings := range mediaSettings {
		if settingString(settings, "tagged_users") != "" {
			return true
		}
	}
	return false
}

func (z *ZernioAdapter) mediaItems(req *PublishRequest) []zernioMediaItem {
	items := make([]zernioMediaItem, 0, len(req.PlatformMediaIDs))
	for index, mediaURL := range req.PlatformMediaIDs {
		item := zernioMediaItem{Type: zernioMediaType(req, index), URL: mediaURL}
		if index < len(req.MediaAltTexts) {
			item.AltText = req.MediaAltTexts[index]
		}
		if title := zernioMediaTitle(req, index); title != "" {
			item.Title = title
		}
		if item.Type == "document" && item.Title == "" {
			item.Title = z.documentTitle(req)
		}
		items = append(items, item)
	}
	return items
}

func zernioMediaType(req *PublishRequest, index int) string {
	if index >= len(req.Media) {
		return "image"
	}
	mimeType := strings.ToLower(req.Media[index].MimeType)
	switch {
	case mimeType == "image/gif":
		return "gif"
	case strings.HasPrefix(mimeType, "video/"):
		return "video"
	case mimeType == "application/pdf":
		return "document"
	default:
		return "image"
	}
}

func zernioMediaTitle(req *PublishRequest, index int) string {
	if title := strings.TrimSpace(req.Title); title != "" {
		return title
	}
	if index < len(req.Media) {
		return strings.TrimSpace(req.Media[index].OriginalFilename)
	}
	return ""
}

func (z *ZernioAdapter) documentTitle(req *PublishRequest) string {
	filename := ""
	if len(req.Media) > 0 {
		filename = strings.TrimSpace(req.Media[0].OriginalFilename)
	}
	if title := firstNonEmptyString(settingString(req.Settings, "document_title"), strings.TrimSpace(req.Title), filename); title != "" {
		return title
	}
	line, _, _ := strings.Cut(strings.TrimSpace(req.Content), "\n")
	return line
}

func zernioHasVideo(items []zernioMediaItem) bool {
	for _, item := range items {
		if item.Type == "video" {
			return true
		}
	}
	return false
}

func zernioHasDocument(items []zernioMediaItem) bool {
	for _, item := range items {
		if item.Type == "document" {
			return true
		}
	}
	return false
}

func (z *ZernioAdapter) doJSONResponse(ctx context.Context, method, path string, payload interface{}, headers map[string]string) ([]byte, int, http.Header, error) {
	var requestBody io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, 0, nil, fmt.Errorf("marshaling Zernio request: %w", err)
		}
		requestBody = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, z.endpoint(path), requestBody)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("creating Zernio request: %w", err)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("requesting Zernio: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, resp.Header, fmt.Errorf("reading Zernio response: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return body, resp.StatusCode, resp.Header, NewHTTPError(resp.StatusCode, resp.Header, body)
	}
	return body, resp.StatusCode, resp.Header, nil
}

func (z *ZernioAdapter) handlePublishRequestError(ctx context.Context, prepared PublishResult, req *PublishRequest, status int, headers http.Header, body []byte, requestErr error) (PublishResult, error) {
	if status == http.StatusConflict {
		var response zernioPublishError
		if json.Unmarshal(body, &response) == nil && response.Details.ExistingPostID != "" {
			return z.ReconcilePublish(ctx, "", "", response.Details.ExistingPostID)
		}
	}
	httpErr, ok := requestErr.(*HTTPError)
	if !ok {
		return prepared, requestErr
	}
	if status == http.StatusForbidden && strings.EqualFold(httpErr.Code, "ACCOUNT_DISCONNECTED") {
		return prepared, &HTTPError{StatusCode: status, Code: "zernio_reconnect_required"}
	}
	if status == http.StatusTooManyRequests {
		prepared.RetrySafety = PublishRetryReconcileOnly
		retryAfter := httpErr.RetryAfter
		if retryAfter == 0 {
			retryAfter = zernioDefaultRetryAfter
		}
		return prepared, &HTTPError{StatusCode: status, Code: httpErr.Code, RetryAfter: retryAfter}
	}
	if len(req.PlatformMediaIDs) > 0 && zernioMediaFetchFailure(status, body) {
		return prepared, fmt.Errorf("zernio could not fetch the uploaded media; re-attach the media and publish again: %w", &HTTPError{
			StatusCode: http.StatusUnprocessableEntity,
			Code:       "zernio_media_unavailable_reattach",
		})
	}
	_ = headers
	return prepared, requestErr
}

func zernioMediaFetchFailure(status int, body []byte) bool {
	if status != http.StatusBadRequest && status != http.StatusUnprocessableEntity {
		return false
	}
	message := strings.ToLower(string(body))
	return strings.Contains(message, "media") && (strings.Contains(message, "url") || strings.Contains(message, "fetch") || strings.Contains(message, "download"))
}

func decodeZernioPostResponse(body []byte) (zernioPost, error) {
	var response zernioPostResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return zernioPost{}, fmt.Errorf("decoding Zernio post response: %w", err)
	}
	if response.Post.ID != "" {
		return response.Post, nil
	}
	if response.ExistingPost.ID != "" {
		return response.ExistingPost, nil
	}
	return zernioPost{}, fmt.Errorf("zernio post response did not include a post")
}

func (z *ZernioAdapter) publishResult(post zernioPost) (PublishResult, error) {
	destination, err := z.postDestination(post)
	if err != nil {
		return PublishResult{}, err
	}
	switch destination.Status {
	case "published":
		if destination.RemovedFromPlatformAt != "" {
			return PublishResult{}, &HTTPError{StatusCode: http.StatusGone, Code: "zernio_post_removed"}
		}
		return PublishResult{
			ExternalID:        destination.PlatformPostID,
			ExternalURL:       destination.PlatformPostURL,
			SubmissionState:   PublishSubmissionAccepted,
			ProviderState:     "published",
			ProviderReference: post.ID,
			RetrySafety:       PublishRetryNever,
		}, nil
	case "pending", "publishing":
		return PublishResult{
			SubmissionState:   PublishSubmissionPending,
			ProviderState:     destination.Status,
			ProviderReference: post.ID,
			RetrySafety:       PublishRetryReconcileOnly,
			ReconcileAfter:    30 * time.Second,
		}, nil
	case "failed":
		return PublishResult{}, zernioCategoryError(destination.ErrorCategory)
	default:
		return PublishResult{}, &HTTPError{StatusCode: http.StatusInternalServerError, Code: "zernio_unknown_post_status"}
	}
}

func (z *ZernioAdapter) postDestination(post zernioPost) (zernioPostDestination, error) {
	for _, destination := range post.Platforms {
		if destination.Platform == z.zernioPlatform() {
			return destination, nil
		}
	}
	return zernioPostDestination{}, fmt.Errorf("zernio post %s did not include %s", post.ID, z.zernioPlatform())
}

func zernioCategoryError(category string) error {
	status, code, retryAfter := zernioCategoryStatus(category)
	return &HTTPError{StatusCode: status, Code: code, RetryAfter: retryAfter}
}

func zernioCategoryStatus(category string) (int, string, time.Duration) {
	switch category {
	case "auth_expired":
		return http.StatusForbidden, "zernio_reconnect_required", 0
	case "user_content", "platform_rejected":
		return http.StatusUnprocessableEntity, "zernio_" + category, 0
	case "user_abuse", "platform_rate_limit", "quota_exhausted":
		return http.StatusTooManyRequests, "zernio_" + category, zernioDefaultRetryAfter
	case "account_issue":
		return http.StatusForbidden, "zernio_account_issue", 0
	case "platform_error":
		return http.StatusBadGateway, "zernio_platform_error", 0
	case "system_error", "unknown":
		return http.StatusInternalServerError, "zernio_" + category, 0
	default:
		return http.StatusInternalServerError, "zernio_unknown", 0
	}
}
