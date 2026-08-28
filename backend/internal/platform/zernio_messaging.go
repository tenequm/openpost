package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/google/uuid"
)

type zernioConversation struct {
	ID                 string `json:"id"`
	ParticipantID      string `json:"participantId"`
	ParticipantName    string `json:"participantName"`
	ParticipantPicture string `json:"participantPicture"`
	LastMessage        string `json:"lastMessage"`
	UpdatedTime        string `json:"updatedTime"`
	UnreadCount        int    `json:"unreadCount"`
}

type zernioMessage struct {
	ID          string `json:"id"`
	Message     string `json:"message"`
	SenderID    string `json:"senderId"`
	Direction   string `json:"direction"`
	CreatedAt   string `json:"createdAt"`
	Attachments []struct {
		Type       string `json:"type"`
		URL        string `json:"url"`
		Filename   string `json:"filename"`
		PreviewURL string `json:"previewUrl"`
	} `json:"attachments"`
}

func (z *ZernioAdapter) FetchMessages(ctx context.Context, token string, input FetchMessagesRequest) (FetchMessagesResult, error) {
	if z.platform != providerX {
		return FetchMessagesResult{}, fmt.Errorf("zernio messaging is unavailable for %s", z.platform)
	}
	account, err := z.resolveAccount(ctx, token, input.AccountID)
	if err != nil {
		return FetchMessagesResult{}, err
	}
	limit := input.Limit
	if limit <= 0 {
		limit = 20
	}
	query := url.Values{
		"platform": []string{"twitter"}, "accountId": []string{account.ID}, "limit": []string{strconv.Itoa(limit)},
	}
	if input.Cursor != "" {
		query.Set("cursor", input.Cursor)
	}
	body, err := DoRequest(ctx, http.MethodGet, z.endpoint("/v1/inbox/conversations?"+query.Encode()), nil, z.headers())
	if err != nil {
		return FetchMessagesResult{}, err
	}
	var response struct {
		Data       []zernioConversation `json:"data"`
		Pagination struct {
			NextCursor string `json:"nextCursor"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return FetchMessagesResult{}, fmt.Errorf("decoding Zernio conversations: %w", err)
	}
	result := FetchMessagesResult{NextCursor: response.Pagination.NextCursor}
	for _, conversation := range response.Data {
		mapped, err := z.fetchConversation(ctx, account.ID, conversation)
		if err != nil {
			return FetchMessagesResult{}, err
		}
		result.Conversations = append(result.Conversations, mapped)
	}
	return result, nil
}

func (z *ZernioAdapter) SendMessage(ctx context.Context, token string, input SendMessageRequest) (SendMessageResult, error) {
	if z.platform != providerX {
		return SendMessageResult{}, fmt.Errorf("zernio messaging is unavailable for %s", z.platform)
	}
	account, err := z.resolveAccount(ctx, token, input.AccountID)
	if err != nil {
		return SendMessageResult{}, err
	}
	headers := z.headers()
	idempotencySource := account.ID + "\x00" + input.RemoteConversationID + "\x00" + input.CounterpartRemoteID + "\x00" + input.Body
	headers["Idempotency-Key"] = uuid.NewSHA1(uuid.NameSpaceOID, []byte(idempotencySource)).String()
	path := "/v1/inbox/conversations"
	payload := map[string]string{"accountId": account.ID, "message": input.Body}
	if input.RemoteConversationID != "" {
		path += "/" + url.PathEscape(input.RemoteConversationID) + "/messages"
	} else {
		payload["participantId"] = input.CounterpartRemoteID
	}
	body, err := DoJSON(ctx, http.MethodPost, z.endpoint(path), payload, headers)
	if err != nil {
		return SendMessageResult{}, err
	}
	var response struct {
		Data struct {
			MessageID string `json:"messageId"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return SendMessageResult{}, fmt.Errorf("decoding Zernio message response: %w", err)
	}
	return SendMessageResult{RemoteMessageID: response.Data.MessageID, CreatedAt: time.Now().UTC()}, nil
}

func (z *ZernioAdapter) fetchConversation(ctx context.Context, accountID string, source zernioConversation) (ProviderConversation, error) {
	query := url.Values{"accountId": []string{accountID}, "limit": []string{"50"}, "sortOrder": []string{"desc"}}
	path := "/v1/inbox/conversations/" + url.PathEscape(source.ID) + "/messages?" + query.Encode()
	body, err := DoRequest(ctx, http.MethodGet, z.endpoint(path), nil, z.headers())
	if err != nil {
		return ProviderConversation{}, err
	}
	var response struct {
		Messages []zernioMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return ProviderConversation{}, fmt.Errorf("decoding Zernio messages: %w", err)
	}
	conversation := ProviderConversation{
		ID: source.ID, CounterpartRemoteID: source.ParticipantID, CounterpartName: source.ParticipantName,
		CounterpartAvatarURL: source.ParticipantPicture, LastMessageAt: parseZernioTime(source.UpdatedTime),
		LastMessagePreview: source.LastMessage, UnreadCount: source.UnreadCount,
	}
	for _, message := range response.Messages {
		conversation.Messages = append(conversation.Messages, mapZernioMessage(message))
	}
	return conversation, nil
}

func mapZernioMessage(source zernioMessage) ProviderMessage {
	direction := "inbound"
	if source.Direction == "outgoing" {
		direction = "outbound"
	}
	message := ProviderMessage{
		ID: source.ID, Direction: direction, AuthorRemoteID: source.SenderID,
		Body: source.Message, RemoteCreatedAt: parseZernioTime(source.CreatedAt),
	}
	for _, attachment := range source.Attachments {
		message.Attachments = append(message.Attachments, MessageAttachment{
			Type: attachment.Type, URL: attachment.URL, Name: attachment.Filename, Thumbnail: attachment.PreviewURL,
		})
	}
	return message
}

func parseZernioTime(value string) time.Time {
	parsed, _ := time.Parse(time.RFC3339, value)
	return parsed
}
