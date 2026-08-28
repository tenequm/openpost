package platform

import (
	"net/http"
	"testing"
	"time"
)

func TestZernioFetchMessagesMapsConversations(t *testing.T) {
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		if response := zernioFixtureResponse(req); response.StatusCode != http.StatusNotFound {
			return response
		}
		switch req.URL.Path {
		case "/api/v1/inbox/conversations":
			if req.URL.Query().Get("platform") != "twitter" || req.URL.Query().Get("accountId") != "za-1" || req.URL.Query().Get("limit") != "3" || req.URL.Query().Get("cursor") != "cursor-1" {
				t.Fatalf("unexpected conversation query %s", req.URL.RawQuery)
			}
			return jsonResponse(req, `{"data":[{"id":"conversation-1","participantId":"reader","participantName":"Reader","participantPicture":"avatar","lastMessage":"hello","updatedTime":"2026-08-28T12:00:00Z","unreadCount":2}],"pagination":{"nextCursor":"cursor-2"}}`)
		case "/api/v1/inbox/conversations/conversation-1/messages":
			if req.URL.Query().Get("limit") != "50" || req.URL.Query().Get("sortOrder") != "desc" {
				t.Fatalf("unexpected messages query %s", req.URL.RawQuery)
			}
			return jsonResponse(req, `{"messages":[{"id":"message-1","message":"hello","senderId":"reader","direction":"incoming","createdAt":"2026-08-28T11:59:00Z","attachments":[{"type":"image","url":"https://example.com/image","filename":"image.png","previewUrl":"https://example.com/preview"}]},{"id":"message-2","message":"hi","senderId":"user-1","direction":"outgoing","createdAt":"2026-08-28T12:00:00Z"}]}`)
		default:
			t.Fatalf("unexpected request %s", req.URL.String())
			return nil
		}
	})
	result, err := NewZernioAdapter("x", "api-key").FetchMessages(t.Context(), "za-1", FetchMessagesRequest{AccountID: "user-1", Cursor: "cursor-1", Limit: 3})
	if err != nil || result.NextCursor != "cursor-2" || len(result.Conversations) != 1 {
		t.Fatalf("unexpected fetch result %#v: %v", result, err)
	}
	conversation := result.Conversations[0]
	if conversation.ID != "conversation-1" || conversation.CounterpartRemoteID != "reader" || conversation.LastMessageAt != time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC) || len(conversation.Messages) != 2 {
		t.Fatalf("unexpected conversation %#v", conversation)
	}
	if conversation.Messages[0].Direction != "inbound" || conversation.Messages[0].Attachments[0].Name != "image.png" || conversation.Messages[1].Direction != "outbound" {
		t.Fatalf("unexpected messages %#v", conversation.Messages)
	}
}

func TestZernioSendMessageSupportsExistingAndNewConversations(t *testing.T) {
	calls := 0
	withZernioHTTP(t, func(req *http.Request) *http.Response {
		if response := zernioFixtureResponse(req); response.StatusCode != http.StatusNotFound {
			return response
		}
		calls++
		body := readJSONBody(t, req)
		if req.Header.Get("Idempotency-Key") == "" || body["accountId"] != "za-1" || body["message"] != "hello" {
			t.Fatalf("unexpected message request %#v headers=%#v", body, req.Header)
		}
		switch req.URL.Path {
		case "/api/v1/inbox/conversations/conversation-1/messages":
			if _, exists := body["participantId"]; exists {
				t.Fatalf("existing conversation included participant: %#v", body)
			}
			return jsonResponse(req, `{"data":{"messageId":"message-1"}}`)
		case "/api/v1/inbox/conversations":
			if body["participantId"] != "reader" {
				t.Fatalf("new conversation missing participant: %#v", body)
			}
			return jsonResponse(req, `{"data":{"messageId":"message-2"}}`)
		default:
			t.Fatalf("unexpected request %s", req.URL.String())
			return nil
		}
	})
	adapter := NewZernioAdapter("x", "api-key")
	existing, err := adapter.SendMessage(t.Context(), "za-1", SendMessageRequest{AccountID: "user-1", RemoteConversationID: "conversation-1", Body: "hello"})
	if err != nil || existing.RemoteMessageID != "message-1" || existing.CreatedAt.IsZero() {
		t.Fatalf("unexpected existing result %#v: %v", existing, err)
	}
	created, err := adapter.SendMessage(t.Context(), "za-1", SendMessageRequest{AccountID: "user-1", CounterpartRemoteID: "reader", Body: "hello"})
	if err != nil || created.RemoteMessageID != "message-2" || calls != 2 {
		t.Fatalf("unexpected new result %#v calls=%d: %v", created, calls, err)
	}
}
