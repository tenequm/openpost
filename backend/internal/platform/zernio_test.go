package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const zernioAccountFixture = `{
	"accounts":[{"_id":"za-1","platform":"twitter","platformUserId":"user-1","username":"@founder","displayName":"Founder","profilePicture":"https://example.com/avatar.png","isActive":true}],
	"hasAnalyticsAccess":true
}`

const zernioHealthFixture = `{"accounts":[{"accountId":"za-1","status":"healthy","canPost":true,"canFetchAnalytics":true,"tokenValid":true,"needsReconnect":false,"issues":[]}]}`

func withZernioHTTP(t *testing.T, handler func(*http.Request) *http.Response) {
	t.Helper()
	original := httpClient
	t.Cleanup(func() { httpClient = original })
	httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return handler(req), nil
	})}
}

func zernioFixtureResponse(req *http.Request) *http.Response {
	switch req.URL.Path {
	case "/api/v1/accounts":
		return jsonResponse(req, zernioAccountFixture)
	case "/api/v1/accounts/health":
		return jsonResponse(req, zernioHealthFixture)
	default:
		return jsonResponseWithStatus(req, http.StatusNotFound, `{}`)
	}
}

func zernioPublishedPost(id, externalID string) string {
	return `{"post":{"_id":"` + id + `","status":"published","platforms":[{"platform":"twitter","status":"published","platformPostId":"` + externalID + `","platformPostUrl":"https://x.com/founder/status/` + externalID + `"}]}}`
}

func readJSONBody(t *testing.T, req *http.Request) map[string]interface{} {
	t.Helper()
	var body map[string]interface{}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestZernioAdapterAccountResolutionAndCapabilities(t *testing.T) {
	withZernioHTTP(t, zernioFixtureResponse)
	adapter := NewZernioAdapter("x", "api-key")
	adapter.SetXPremium(true)

	profile, err := adapter.GetProfile(t.Context(), "za-1")
	if err != nil {
		t.Fatal(err)
	}
	if profile.ID != "user-1" || profile.CapabilityState["backend"] != "zernio" {
		t.Fatalf("unexpected profile: %#v", profile)
	}
	account, err := adapter.ResolveAccountForPlatform(t.Context())
	if err != nil || account.ID != "za-1" {
		t.Fatalf("unexpected resolved account %#v: %v", account, err)
	}
	if !adapter.UsesProviderToken() || !adapter.XPremiumEnabled() {
		t.Fatal("expected provider token and X premium capability")
	}
	if support := adapter.AnalyticsSupport(); !support.Account || !support.Content {
		t.Fatalf("unexpected analytics support: %#v", support)
	}
	if support := adapter.AnalyticsSupportForAccount(AnalyticsAccountContext{}); !support.Account {
		t.Fatalf("unexpected account analytics support: %#v", support)
	}
	if message := adapter.AnalyticsFailureMessage(AnalyticsStatusPermissionRequired, "zernio_reconnect_required"); message != "Reconnect the account in Zernio" {
		t.Fatalf("unexpected failure message %q", message)
	}
	if support := adapter.EngagementSupport(); !support.CanHide || support.CanDelete {
		t.Fatalf("unexpected engagement support: %#v", support)
	}
	if support := adapter.MessagingSupport(); !support.Enabled || !support.CanSend || !support.RequiresOptIn {
		t.Fatalf("unexpected messaging support: %#v", support)
	}
	capabilities, err := adapter.ResolveAccountPublishingCapabilities(t.Context(), "za-1", AccountCapabilityInput{})
	if err != nil || capabilities.State[XCapabilityStateSubscriptionType] != XSubscriptionTypePremium {
		t.Fatalf("unexpected X capabilities %#v: %v", capabilities, err)
	}
	grant := adapter.AuthorizationGrantDescriptor()
	if grant.ProjectID != "zernio" || grant.ExecutionMode != "api_key" || grant.Evidence["backend"] != "zernio" {
		t.Fatalf("unexpected grant descriptor: %#v", grant)
	}
}

func TestZernioAdapterAuthAndSupportContracts(t *testing.T) {
	adapter := NewZernioAdapter("linkedin", "api-key")
	if authURL, extra := adapter.GenerateAuthURL("state"); authURL != "" || extra != nil {
		t.Fatalf("unexpected auth response %q %#v", authURL, extra)
	}
	if _, err := adapter.ExchangeCode(t.Context(), "code", nil); err == nil {
		t.Fatal("expected exchange to be unavailable")
	}
	if capability := adapter.RefreshCapability(); capability.Supported || capability.CredentialSource != RefreshCredentialNone {
		t.Fatalf("unexpected refresh capability: %#v", capability)
	}
	if _, err := adapter.RefreshToken(t.Context(), RefreshTokenInput{}); err == nil {
		t.Fatal("expected refresh to be unavailable")
	}
	if support := adapter.AnalyticsSupport(); support.Account || support.AccountUnavailable == "" {
		t.Fatalf("expected analytics unavailable before account discovery: %#v", support)
	}
	if support := adapter.EngagementSupport(); !support.CanDelete || support.CanHide {
		t.Fatalf("unexpected LinkedIn engagement support: %#v", support)
	}
	if support := adapter.MessagingSupport(); support.Enabled || support.Unavailable == "" {
		t.Fatalf("unexpected LinkedIn messaging support: %#v", support)
	}
	capabilities, err := adapter.ResolveAccountPublishingCapabilities(t.Context(), "", AccountCapabilityInput{})
	if err != nil || capabilities.State != nil {
		t.Fatalf("unexpected LinkedIn publishing capabilities: %#v %v", capabilities, err)
	}
}

func TestZernioAccountResolutionUsesPlatformUserIDAndRejectsAmbiguity(t *testing.T) {
	accounts := `{"accounts":[
		{"_id":"za-1","platform":"linkedin","platformUserId":"person-one","username":"one"},
		{"_id":"za-2","platform":"linkedin","platformUserId":"person-two","username":"two"}
	],"hasAnalyticsAccess":false}`
	health := `{"accounts":[
		{"accountId":"za-1","tokenValid":true},{"accountId":"za-2","tokenValid":true}
	]}`
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		switch req.URL.Path {
		case "/api/v1/accounts":
			return jsonResponse(req, accounts)
		case "/api/v1/accounts/health":
			return jsonResponse(req, health)
		case "/api/v1/posts":
			return jsonResponse(req, strings.ReplaceAll(zernioPublishedPost("post-1", "share-1"), `"twitter"`, `"linkedin"`))
		default:
			return jsonResponseWithStatus(req, http.StatusNotFound, `{}`)
		}
	})
	adapter := NewZernioAdapter("linkedin", "api-key")
	result, err := adapter.Publish(t.Context(), "missing", "urn:li:person:person-two", &PublishRequest{Content: "hello"})
	if err != nil || result.ExternalID != "share-1" {
		t.Fatalf("expected platform user id resolution to publish, got %#v: %v", result, err)
	}
	if _, err := adapter.ResolveAccountForPlatform(t.Context()); err == nil || !strings.Contains(err.Error(), "one (za-1)") || !strings.Contains(err.Error(), "two (za-2)") {
		t.Fatalf("expected candidate-rich ambiguity error, got %v", err)
	}
}

func TestZernioAccountHealthRequiresReconnect(t *testing.T) {
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		if req.URL.Path == "/api/v1/accounts" {
			return jsonResponse(req, zernioAccountFixture)
		}
		return jsonResponse(req, `{"accounts":[{"accountId":"za-1","tokenValid":false,"needsReconnect":true}]}`)
	})
	_, err := NewZernioAdapter("x", "api-key").GetProfile(t.Context(), "za-1")
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusForbidden || httpErr.Code != "zernio_reconnect_required" {
		t.Fatalf("unexpected reconnect error: %v", err)
	}
}

func TestZernioEnableXCapabilities(t *testing.T) {
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		if req.Method != http.MethodPut || req.URL.Path != "/api/v1/accounts/za-1" {
			t.Fatalf("unexpected request %s %s", req.Method, req.URL.Path)
		}
		var body struct {
			Capabilities map[string]bool `json:"xCapabilities"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if !body.Capabilities["analytics"] || !body.Capabilities["inbox"] {
			t.Fatalf("unexpected capability body: %#v", body)
		}
		return jsonResponse(req, `{}`)
	})
	if err := NewZernioAdapter("x", "api-key").EnableXCapabilities(t.Context(), "za-1"); err != nil {
		t.Fatal(err)
	}
	if err := NewZernioAdapter("linkedin", "api-key").EnableXCapabilities(t.Context(), "za-1"); err == nil {
		t.Fatal("expected non-X capability update to fail")
	}
}

func TestZernioPublishXMapsBodyAndPublishedResult(t *testing.T) {
	var began, checkpointed PublishResult
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		if response := zernioFixtureResponse(req); response.StatusCode != http.StatusNotFound {
			return response
		}
		if req.Method != http.MethodPost || req.URL.Path != "/api/v1/posts" {
			t.Fatalf("unexpected request %s %s", req.Method, req.URL.Path)
		}
		if req.Header.Get("x-request-id") == "" || req.Header.Get("Authorization") != "Bearer api-key" {
			t.Fatalf("missing Zernio request headers: %#v", req.Header)
		}
		var body map[string]interface{}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		platforms := body["platforms"].([]interface{})
		destination := platforms[0].(map[string]interface{})
		settings := destination["platformSpecificData"].(map[string]interface{})
		if body["publishNow"] != true || destination["platform"] != "twitter" || destination["accountId"] != "za-1" || settings["replyToTweetId"] != "parent-1" {
			t.Fatalf("unexpected publish body: %#v", body)
		}
		media := body["mediaItems"].([]interface{})[0].(map[string]interface{})
		if media["type"] != "video" || media["altText"] != "diagram" || media["title"] != "Launch" || settings["longVideo"] != true {
			t.Fatalf("unexpected media body: %#v", media)
		}
		return jsonResponseWithStatus(req, http.StatusCreated, zernioPublishedPost("post-1", "tweet-1"))
	})
	req := &PublishRequest{
		Content:          "hello",
		Title:            "Launch",
		ReplyToID:        "parent-1",
		IdempotencyKey:   "operation-key",
		PlatformMediaIDs: []string{"https://media.example/image.png"},
		MediaAltTexts:    []string{"diagram"},
		Media:            []MediaItem{{MimeType: "video/mp4"}},
	}
	req.SetWriteFence(func(result PublishResult) error { began = result; return nil }, func(result PublishResult) error { checkpointed = result; return nil })
	adapter := NewZernioAdapter("x", "api-key")
	adapter.SetXPremium(true)
	result, err := adapter.Publish(t.Context(), "za-1", "user-1", req)
	if err != nil {
		t.Fatal(err)
	}
	if began.ProviderReference != "" || began.RetrySafety != PublishRetryIdempotent || began.IdempotencyTTL != 5*time.Minute {
		t.Fatalf("unexpected write boundary: %#v", began)
	}
	if result.ExternalID != "tweet-1" || result.ExternalURL == "" || result.ProviderReference != "post-1" || checkpointed != result {
		t.Fatalf("unexpected publish result %#v checkpoint %#v", result, checkpointed)
	}
}

func TestZernioPublishSettingsAndRegressions(t *testing.T) {
	t.Run("x reply omits root-only reply settings", func(t *testing.T) {
		settings, err := NewZernioAdapter("x", "api-key").zernioXSettings(&PublishRequest{
			ReplyToID: "parent", Settings: map[string]interface{}{"reply_settings": "verified"},
		})
		if err != nil || settings["replyToTweetId"] != "parent" {
			t.Fatalf("unexpected reply settings %#v: %v", settings, err)
		}
		if _, exists := settings["replySettings"]; exists {
			t.Fatalf("replySettings cannot be combined with replyToTweetId: %#v", settings)
		}
	})

	t.Run("x mapped settings", func(t *testing.T) {
		withZernioHTTP(t, func(req *http.Request) *http.Response {
			if response := zernioFixtureResponse(req); response.StatusCode != http.StatusNotFound {
				return response
			}
			var body map[string]interface{}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["content"] != "post\nhttps://example.com" {
				t.Fatalf("expected setting URL in content, got %#v", body["content"])
			}
			destination := body["platforms"].([]interface{})[0].(map[string]interface{})
			settings := destination["platformSpecificData"].(map[string]interface{})
			for _, key := range []string{"replySettings", "quoteTweetId", "poll", "paidPartnership", "madeWithAi"} {
				if _, ok := settings[key]; !ok {
					t.Fatalf("missing mapped setting %s in %#v", key, settings)
				}
			}
			return jsonResponse(req, zernioPublishedPost("post-1", "tweet-1"))
		})
		_, err := NewZernioAdapter("x", "api-key").Publish(t.Context(), "za-1", "user-1", &PublishRequest{
			Content: "post", IdempotencyKey: "settings",
			Settings: map[string]interface{}{
				"url": "https://example.com", "reply_settings": "verified", "quote_url": "123",
				"poll_options": "yes,no", "poll_duration_minutes": 60,
				"paid_partnership": true, "made_with_ai": true,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("linkedin mapped settings", func(t *testing.T) {
		withZernioHTTP(t, func(req *http.Request) *http.Response {
			switch req.URL.Path {
			case "/api/v1/accounts":
				return jsonResponse(req, strings.ReplaceAll(zernioAccountFixture, `"twitter"`, `"linkedin"`))
			case "/api/v1/accounts/health":
				return jsonResponse(req, zernioHealthFixture)
			case "/api/v1/posts":
				var body map[string]interface{}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if body["content"] != "question\nhttps://example.com" {
					t.Fatalf("expected setting URL in content, got %#v", body["content"])
				}
				destination := body["platforms"].([]interface{})[0].(map[string]interface{})
				settings := destination["platformSpecificData"].(map[string]interface{})
				for _, key := range []string{"firstComment", "poll", "documentTitle"} {
					if _, ok := settings[key]; !ok {
						t.Fatalf("missing mapped setting %s in %#v", key, settings)
					}
				}
				return jsonResponse(req, strings.ReplaceAll(zernioPublishedPost("post-1", "share-1"), `"twitter"`, `"linkedin"`))
			default:
				return jsonResponseWithStatus(req, http.StatusNotFound, `{}`)
			}
		})
		_, err := NewZernioAdapter("linkedin", "api-key").Publish(t.Context(), "za-1", "user-1", &PublishRequest{
			Content: "question", IdempotencyKey: "linkedin-settings",
			Settings: map[string]interface{}{
				"url": "https://example.com", "first_comment": "first", "poll_options": "yes,no",
				"poll_duration": "THREE_DAYS", "document_title": "Document",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	for _, key := range []string{"community_id", "location_id", "tagged_users"} {
		t.Run("x rejects "+key, func(t *testing.T) {
			withZernioHTTP(t, zernioFixtureResponse)
			_, err := NewZernioAdapter("x", "api-key").Publish(t.Context(), "za-1", "user-1", &PublishRequest{Settings: map[string]interface{}{key: "value"}})
			assertZernioUnsupportedSetting(t, err, key)
		})
	}

	for _, key := range []string{"visibility", "reshare_disabled", "article_title", "article_description"} {
		t.Run("linkedin rejects "+key, func(t *testing.T) {
			withZernioHTTP(t, func(req *http.Request) *http.Response {
				if req.URL.Path == "/api/v1/accounts" {
					return jsonResponse(req, strings.ReplaceAll(zernioAccountFixture, `"twitter"`, `"linkedin"`))
				}
				return jsonResponse(req, zernioHealthFixture)
			})
			_, err := NewZernioAdapter("linkedin", "api-key").Publish(t.Context(), "za-1", "user-1", &PublishRequest{Settings: map[string]interface{}{key: "value"}})
			assertZernioUnsupportedSetting(t, err, key)
		})
	}
}

func assertZernioUnsupportedSetting(t *testing.T, err error, key string) {
	t.Helper()
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusUnprocessableEntity || httpErr.Code != "zernio_unsupported_setting_"+key {
		t.Fatalf("unexpected error for %s: %v", key, err)
	}
}

func TestZernioPublishLinkedInReply(t *testing.T) {
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		if req.URL.Path == "/api/v1/accounts" {
			return jsonResponse(req, strings.ReplaceAll(zernioAccountFixture, `"twitter"`, `"linkedin"`))
		}
		if req.URL.Path == "/api/v1/accounts/health" {
			return jsonResponse(req, zernioHealthFixture)
		}
		if req.Method != http.MethodPost || !strings.HasPrefix(req.URL.Path, "/api/v1/inbox/comments/") || req.Header.Get("Idempotency-Key") != "operation-1" {
			t.Fatalf("unexpected LinkedIn reply request %s %s %#v", req.Method, req.URL.Path, req.Header)
		}
		return jsonResponse(req, `{"data":{"commentId":"urn:li:comment:1"}}`)
	})
	result, err := NewZernioAdapter("linkedin", "api-key").Publish(t.Context(), "za-1", "user-1", &PublishRequest{Content: "reply", ReplyToID: "urn:li:share:1", OperationID: "operation-1"})
	if err != nil || result.ExternalID != "urn:li:comment:1" || result.ExternalURL != "" {
		t.Fatalf("unexpected LinkedIn reply result %#v: %v", result, err)
	}
}

func TestZernioPublishReplayDuplicateAndPending(t *testing.T) {
	tests := []struct {
		name       string
		postReply  *http.Response
		getReply   string
		externalID string
		state      PublishSubmissionState
	}{
		{name: "idempotency replay", postReply: nil, externalID: "tweet-replay", state: PublishSubmissionAccepted},
		{name: "content duplicate", postReply: nil, getReply: zernioPublishedPost("post-existing", "tweet-existing"), externalID: "tweet-existing", state: PublishSubmissionAccepted},
		{name: "pending", postReply: nil, state: PublishSubmissionPending},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			withZernioHTTP(t, func(req *http.Request) *http.Response {
				if response := zernioFixtureResponse(req); response.StatusCode != http.StatusNotFound {
					return response
				}
				if req.Method == http.MethodGet {
					return jsonResponse(req, test.getReply)
				}
				switch test.name {
				case "idempotency replay":
					return jsonResponse(req, strings.Replace(zernioPublishedPost("post-replay", "tweet-replay"), `"post"`, `"existingPost"`, 1))
				case "content duplicate":
					return jsonResponseWithStatus(req, http.StatusConflict, `{"details":{"existingPostId":"post-existing"}}`)
				default:
					return jsonResponse(req, `{"post":{"_id":"post-pending","platforms":[{"platform":"twitter","status":"publishing"}]}}`)
				}
			})
			result, err := NewZernioAdapter("x", "api-key").Publish(t.Context(), "za-1", "user-1", &PublishRequest{IdempotencyKey: test.name})
			if err != nil || result.ExternalID != test.externalID || result.SubmissionState != test.state {
				t.Fatalf("unexpected result %#v: %v", result, err)
			}
			if test.state == PublishSubmissionPending && (result.ReconcileAfter != 30*time.Second || result.RetrySafety != PublishRetryReconcileOnly) {
				t.Fatalf("unexpected pending result: %#v", result)
			}
		})
	}
}

func TestZernioPublishMapsFailureCategories(t *testing.T) {
	tests := []struct {
		category string
		status   int
		code     string
	}{
		{"auth_expired", 403, "zernio_reconnect_required"},
		{"user_content", 422, "zernio_user_content"},
		{"user_abuse", 429, "zernio_user_abuse"},
		{"account_issue", 403, "zernio_account_issue"},
		{"platform_rejected", 422, "zernio_platform_rejected"},
		{"platform_error", 502, "zernio_platform_error"},
		{"platform_rate_limit", 429, "zernio_platform_rate_limit"},
		{"quota_exhausted", 429, "zernio_quota_exhausted"},
		{"system_error", 500, "zernio_system_error"},
		{"unknown", 500, "zernio_unknown"},
	}
	for _, test := range tests {
		t.Run(test.category, func(t *testing.T) {
			withZernioHTTP(t, func(req *http.Request) *http.Response {
				if response := zernioFixtureResponse(req); response.StatusCode != http.StatusNotFound {
					return response
				}
				return jsonResponse(req, `{"post":{"_id":"failed","platforms":[{"platform":"twitter","status":"failed","errorCategory":"`+test.category+`"}]}}`)
			})
			_, err := NewZernioAdapter("x", "api-key").Publish(t.Context(), "za-1", "user-1", &PublishRequest{IdempotencyKey: test.category})
			var httpErr *HTTPError
			if !errors.As(err, &httpErr) || httpErr.StatusCode != test.status || httpErr.Code != test.code {
				t.Fatalf("unexpected category mapping: %v", err)
			}
		})
	}
}

func TestZernioPublishMapsTopLevelErrors(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		code       string
		retryAfter time.Duration
		media      bool
	}{
		{"disconnected", 403, `{"code":"ACCOUNT_DISCONNECTED"}`, "zernio_reconnect_required", 0, false},
		{"rate limited", 429, `{}`, "", zernioDefaultRetryAfter, false},
		{"expired temporary media", 422, `{"error":"Could not fetch media URL"}`, "zernio_media_unavailable_reattach", 0, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			withZernioHTTP(t, func(req *http.Request) *http.Response {
				if response := zernioFixtureResponse(req); response.StatusCode != http.StatusNotFound {
					return response
				}
				return jsonResponseWithStatus(req, test.status, test.body)
			})
			request := &PublishRequest{IdempotencyKey: test.name}
			if test.media {
				request.PlatformMediaIDs = []string{"https://media.example/temp/file"}
			}
			result, err := NewZernioAdapter("x", "api-key").Publish(t.Context(), "za-1", "user-1", request)
			var httpErr *HTTPError
			if !errors.As(err, &httpErr) || httpErr.Code != test.code || httpErr.RetryAfter != test.retryAfter {
				t.Fatalf("unexpected top-level error %#v result %#v", httpErr, result)
			}
			if test.status == 429 && result.RetrySafety != PublishRetryReconcileOnly {
				t.Fatalf("expected reconcile-only retry, got %#v", result)
			}
		})
	}
}

func TestZernioUploadMediaWithMetadata(t *testing.T) {
	putSeen := false
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		switch {
		case req.Method == http.MethodPost && req.URL.Path == "/api/v1/media/presign":
			var body map[string]interface{}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["filename"] != "upload.png" || body["contentType"] != "image/png" {
				t.Fatalf("unexpected presign body: %#v", body)
			}
			return jsonResponse(req, `{"uploadUrl":"https://upload.example/file","publicUrl":"https://media.example/temp/file","key":"temp/file","expiresIn":3600}`)
		case req.Method == http.MethodPut && req.URL.Host == "upload.example":
			data, err := io.ReadAll(req.Body)
			if err != nil || string(data) != "image-data" || req.Header.Get("Content-Type") != "image/png" || req.Header.Get("Authorization") != "" {
				t.Fatalf("unexpected upload request body=%q headers=%#v err=%v", data, req.Header, err)
			}
			putSeen = true
			return jsonResponse(req, ``)
		default:
			t.Fatalf("unexpected request %s %s", req.Method, req.URL.String())
			return nil
		}
	})
	adapter := NewZernioAdapter("x", "api-key")
	publicURL, err := adapter.UploadMedia(t.Context(), "za-1", "user-1", "image/png", bytes.NewBufferString("image-data"))
	if err != nil || publicURL != "https://media.example/temp/file" || !putSeen {
		t.Fatalf("unexpected upload result %q: %v", publicURL, err)
	}
	_, err = adapter.UploadMediaWithMetadata(t.Context(), "za-1", "user-1", UploadMediaRequest{MimeType: "text/plain", Reader: strings.NewReader("bad")})
	classification, ok := MediaRetryClassificationForError(err)
	if !ok || classification != MediaRetryTerminal {
		t.Fatalf("expected terminal unsupported media error, got %v", err)
	}
}

func TestZernioReconcileDetectsRemovedPost(t *testing.T) {
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		return jsonResponse(req, `{"post":{"_id":"post-removed","platforms":[{"platform":"twitter","status":"published","platformPostId":"tweet-1","removedFromPlatformAt":"2026-08-28T10:00:00Z"}]}}`)
	})
	_, err := NewZernioAdapter("x", "api-key").ReconcilePublish(t.Context(), "za-1", "user-1", "post-removed")
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusGone || httpErr.Code != "zernio_post_removed" {
		t.Fatalf("unexpected removed post result: %v", err)
	}
}

func TestZernioHTTPClientErrorsRemainErrors(t *testing.T) {
	original := httpClient
	t.Cleanup(func() { httpClient = original })
	httpClient = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, context.Canceled
	})}
	_, err := NewZernioAdapter("x", "api-key").GetProfile(t.Context(), "za-1")
	if err == nil {
		t.Fatal("expected transport error")
	}
}
