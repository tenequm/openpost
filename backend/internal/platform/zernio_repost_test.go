package platform

import (
	"net/http"
	"strings"
	"testing"
)

func TestZernioRepostXUsesRetweetEndpoint(t *testing.T) {
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		if response := zernioFixtureResponse(req); response.StatusCode != http.StatusNotFound {
			return response
		}
		if req.URL.Path != "/api/v1/twitter/retweet" {
			t.Fatalf("unexpected request %s", req.URL.String())
		}
		body := readJSONBody(t, req)
		if body["accountId"] != "za-1" || body["tweetId"] != "9001" {
			t.Fatalf("unexpected retweet body %#v", body)
		}
		return jsonResponse(req, `{"status":"success","tweetId":"9001","retweeted":true}`)
	})
	result, err := NewZernioAdapter("x", "api-key").Repost(t.Context(), "za-1", "user-1", RepostRequest{ExternalID: "9001", ExternalURL: "https://x.com/example/status/9001"})
	if err != nil || result.ExternalID != "9001" || result.ExternalURL != "https://x.com/example/status/9001" {
		t.Fatalf("unexpected retweet result %#v: %v", result, err)
	}
}

func TestZernioRepostLinkedInPublishesTextFreeReshare(t *testing.T) {
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		switch req.URL.Path {
		case "/api/v1/accounts":
			return jsonResponse(req, strings.ReplaceAll(zernioAccountFixture, `"twitter"`, `"linkedin"`))
		case "/api/v1/accounts/health":
			return jsonResponse(req, zernioHealthFixture)
		case "/api/v1/posts":
			body := readJSONBody(t, req)
			if _, exists := body["content"]; exists {
				t.Fatalf("LinkedIn reshare must not contain text: %#v", body)
			}
			platforms := body["platforms"].([]interface{})
			destination := platforms[0].(map[string]interface{})
			settings := destination["platformSpecificData"].(map[string]interface{})
			if body["publishNow"] != true || destination["platform"] != "linkedin" || destination["accountId"] != "za-1" || settings["reshareUrl"] != "urn:li:share:42" {
				t.Fatalf("unexpected reshare body %#v", body)
			}
			return jsonResponse(req, `{"post":{"_id":"post-1","status":"published","platforms":[{"platform":"linkedin","status":"published","platformPostId":"urn:li:share:43","platformPostUrl":"https://linkedin.com/feed/update/urn:li:share:43"}]}}`)
		default:
			t.Fatalf("unexpected request %s", req.URL.String())
			return nil
		}
	})
	result, err := NewZernioAdapter("linkedin", "api-key").Repost(t.Context(), "za-1", "user-1", RepostRequest{ExternalID: "urn:li:share:42"})
	if err != nil || result.ExternalID != "urn:li:share:43" || !strings.Contains(result.ExternalURL, "urn:li:share:43") {
		t.Fatalf("unexpected reshare result %#v: %v", result, err)
	}
}
