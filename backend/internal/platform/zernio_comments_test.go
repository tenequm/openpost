package platform

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestZernioListCommentsFlattensRepliesAndMapsLinkedInOwnership(t *testing.T) {
	page := 0
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		switch req.URL.Path {
		case "/api/v1/accounts":
			return jsonResponse(req, strings.ReplaceAll(zernioAccountFixture, `"twitter"`, `"linkedin"`))
		case "/api/v1/accounts/health":
			return jsonResponse(req, zernioHealthFixture)
		case "/api/v1/inbox/comments/urn:li:share:42":
			page++
			if req.URL.Query().Get("limit") != "100" {
				t.Fatalf("unexpected comments query %s", req.URL.RawQuery)
			}
			if page == 1 {
				return jsonResponse(req, `{"comments":[{"id":"parent","message":"root","createdTime":"2026-08-28T10:00:00Z","from":{"id":"someone","name":"Founder","username":"founder","picture":"avatar"},"canReply":true,"replies":[{"id":"reply","message":"nested","createdTime":"2026-08-28T10:01:00Z","from":{"id":"reader","name":"Reader"},"canLike":false,"isHidden":true,"isLiked":true}]}],"pagination":{"hasMore":true,"cursor":"next"}}`)
			}
			if req.URL.Query().Get("cursor") != "next" {
				t.Fatalf("unexpected comments cursor %s", req.URL.RawQuery)
			}
			return jsonResponse(req, `{"comments":[],"pagination":{"hasMore":false}}`)
		default:
			t.Fatalf("unexpected request %s %s", req.Method, req.URL.String())
			return nil
		}
	})
	adapter := NewZernioAdapter("linkedin", "api-key")
	comments, err := adapter.ListComments(t.Context(), "za-1", "user-1", "urn:li:share:42")
	if err != nil {
		t.Fatal(err)
	}
	if len(comments) != 2 || page != 2 {
		t.Fatalf("unexpected comments %#v", comments)
	}
	parent, reply := comments[0], comments[1]
	if !parent.IsOurs || !parent.CanDelete || !parent.CanLike || parent.ParentID != "" || parent.ConversationID != "urn:li:share:42" {
		t.Fatalf("unexpected parent mapping %#v", parent)
	}
	if reply.ParentID != "parent" || !reply.Hidden || !reply.Liked || !reply.LikeStateKnown || !reply.CanLike {
		t.Fatalf("unexpected reply mapping %#v", reply)
	}
	ignored, err := adapter.ListComments(t.Context(), "za-1", "user-1", "urn:li:comment:(urn:li:activity:1,2)")
	if err != nil || ignored != nil {
		t.Fatalf("expected comment URN to be ignored, got %#v: %v", ignored, err)
	}
}

func TestZernioCommentActionsUseColdStartResolverAndCache(t *testing.T) {
	actions := map[string]int{}
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		if response := zernioFixtureResponse(req); response.StatusCode != http.StatusNotFound {
			return response
		}
		switch req.URL.Path {
		case "/api/v1/inbox/comments":
			if req.URL.Query().Get("platform") != "twitter" || req.URL.Query().Get("accountId") != "za-1" {
				t.Fatalf("unexpected resolver query %s", req.URL.RawQuery)
			}
			return jsonResponse(req, `{"data":[{"id":"9001"}],"pagination":{"hasMore":false}}`)
		case "/api/v1/inbox/comments/9001":
			if req.Method == http.MethodGet {
				return jsonResponse(req, `{"comments":[{"id":"8001","message":"hello","from":{"id":"reader"}}],"pagination":{"hasMore":false}}`)
			}
			actions["reply"]++
			body := readJSONBody(t, req)
			if body["accountId"] != "za-1" || body["commentId"] != "8001" || body["message"] != "thanks" || req.Header.Get("Idempotency-Key") == "" {
				t.Fatalf("unexpected reply request %#v headers=%#v", body, req.Header)
			}
			return jsonResponse(req, `{"data":{"commentId":"7001"}}`)
		case "/api/v1/inbox/comments/9001/8001/hide":
			actions["hide"]++
			return jsonResponse(req, `{}`)
		case "/api/v1/inbox/comments/9001/8001/like":
			if req.Method == http.MethodPost {
				actions["like"]++
				return jsonResponse(req, `{}`)
			}
			actions["unlike"]++
			if req.URL.Query().Get("accountId") != "za-1" {
				t.Fatalf("unexpected unlike query %s", req.URL.RawQuery)
			}
			return jsonResponse(req, `{}`)
		default:
			t.Fatalf("unexpected request %s %s", req.Method, req.URL.String())
			return nil
		}
	})
	adapter := NewZernioAdapter("x", "api-key")
	replyID, err := adapter.ReplyToComment(t.Context(), "za-1", "user-1", "8001", "thanks")
	if err != nil || replyID != "7001" {
		t.Fatalf("unexpected reply %q: %v", replyID, err)
	}
	for name, call := range map[string]func() error{
		"hide":   func() error { return adapter.HideComment(t.Context(), "za-1", "user-1", "8001") },
		"like":   func() error { return adapter.LikeComment(t.Context(), "za-1", "user-1", "8001") },
		"unlike": func() error { return adapter.UnlikeComment(t.Context(), "za-1", "user-1", "8001") },
	} {
		if err := call(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if actions["reply"] != 1 || actions["hide"] != 1 || actions["like"] != 1 || actions["unlike"] != 1 {
		t.Fatalf("unexpected actions %#v", actions)
	}
	if err := adapter.DeleteComment(t.Context(), "za-1", "user-1", "8001"); !errors.Is(err, ErrUnsupportedCommentAction) {
		t.Fatalf("expected X delete to be unsupported, got %v", err)
	}
}

func TestZernioLinkedInDeleteAndReconnectMapping(t *testing.T) {
	deleted := false
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		switch req.URL.Path {
		case "/api/v1/accounts":
			return jsonResponse(req, strings.ReplaceAll(zernioAccountFixture, `"twitter"`, `"linkedin"`))
		case "/api/v1/accounts/health":
			return jsonResponse(req, zernioHealthFixture)
		case "/api/v1/inbox/comments/urn:li:share:42":
			if req.Method == http.MethodGet {
				return jsonResponse(req, `{"comments":[{"id":"urn:li:comment:7","message":"ours","from":{"name":"Founder"}}],"pagination":{"hasMore":false}}`)
			}
			deleted = true
			if req.URL.Query().Get("accountId") != "za-1" || req.URL.Query().Get("commentId") != "urn:li:comment:7" {
				t.Fatalf("unexpected delete query %s", req.URL.RawQuery)
			}
			return jsonResponse(req, `{}`)
		case "/api/v1/inbox/comments/urn:li:share:42/urn:li:comment:7/like":
			return jsonResponseWithStatus(req, http.StatusForbidden, `{"code":"linkedin_reconnect_required"}`)
		default:
			t.Fatalf("unexpected request %s %s", req.Method, req.URL.String())
			return nil
		}
	})
	adapter := NewZernioAdapter("linkedin", "api-key")
	if _, err := adapter.ListComments(t.Context(), "za-1", "user-1", "urn:li:share:42"); err != nil {
		t.Fatal(err)
	}
	if err := adapter.DeleteComment(t.Context(), "za-1", "user-1", "urn:li:comment:7"); err != nil || !deleted {
		t.Fatalf("unexpected delete result deleted=%v: %v", deleted, err)
	}
	if err := adapter.HideComment(t.Context(), "za-1", "user-1", "urn:li:comment:7"); !errors.Is(err, ErrUnsupportedCommentAction) {
		t.Fatalf("expected LinkedIn hide to be unsupported, got %v", err)
	}
	err := adapter.LikeComment(t.Context(), "za-1", "user-1", "urn:li:comment:7")
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.Code != "zernio_reconnect_required" || httpErr.StatusCode != http.StatusForbidden {
		t.Fatalf("unexpected reconnect mapping: %v", err)
	}
}

func TestZernioRateLimitHeadersStopColdStartBeforeNextRequest(t *testing.T) {
	postCalls := 0
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		if response := zernioFixtureResponse(req); response.StatusCode != http.StatusNotFound {
			return response
		}
		switch req.URL.Path {
		case "/api/v1/inbox/comments":
			response := jsonResponse(req, `{"data":[{"id":"9001"},{"id":"9002"}],"pagination":{"hasMore":false}}`)
			response.Header.Set("X-RateLimit-Remaining", "0")
			response.Header.Set("X-RateLimit-Reset", "4102444800")
			return response
		case "/api/v1/inbox/comments/9001", "/api/v1/inbox/comments/9002":
			postCalls++
			return jsonResponse(req, `{"comments":[],"pagination":{"hasMore":false}}`)
		default:
			t.Fatalf("unexpected request %s", req.URL.String())
			return nil
		}
	})
	_, err := NewZernioAdapter("x", "api-key").ReplyToComment(t.Context(), "za-1", "user-1", "missing", "hello")
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.Code != "zernio_rate_limited" || postCalls != 0 {
		t.Fatalf("unexpected rate limit result calls=%d: %v", postCalls, err)
	}
}

func TestZernioCommentActionURLsEscapeIdentifiers(t *testing.T) {
	adapter := NewZernioAdapter("linkedin", "key")
	path := adapter.commentActionPath("urn:li:share:1", "urn:li:comment:(1,2)", "like")
	parsed, err := url.Parse(path)
	if err != nil || parsed.Path != "/api/v1/inbox/comments/urn:li:share:1/urn:li:comment:(1,2)/like" {
		t.Fatalf("unexpected action URL %q: %v", path, err)
	}
}
