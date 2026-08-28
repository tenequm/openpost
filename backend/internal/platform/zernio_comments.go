package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

type zernioCommentCache struct {
	mu       sync.Mutex
	postByID map[string]string
}

type zernioComment struct {
	ID          string `json:"id"`
	Message     string `json:"message"`
	CreatedTime string `json:"createdTime"`
	From        struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Username string `json:"username"`
		Picture  string `json:"picture"`
		IsOwner  bool   `json:"isOwner"`
	} `json:"from"`
	Replies   []zernioComment `json:"replies"`
	CanReply  bool            `json:"canReply"`
	CanDelete bool            `json:"canDelete"`
	CanHide   bool            `json:"canHide"`
	CanLike   bool            `json:"canLike"`
	IsHidden  bool            `json:"isHidden"`
	IsLiked   *bool           `json:"isLiked"`
}

type zernioCommentsResponse struct {
	Comments   []zernioComment `json:"comments"`
	Pagination struct {
		HasMore bool   `json:"hasMore"`
		Cursor  string `json:"cursor"`
	} `json:"pagination"`
}

type zernioCommentedPostsPage struct {
	posts        []string
	nextCursor   string
	rateLimitErr error
}

func (z *ZernioAdapter) ListComments(ctx context.Context, token, accountID, externalID string) ([]Comment, error) {
	if !z.isPostID(externalID) {
		return nil, nil
	}
	account, err := z.resolveAccount(ctx, token, accountID)
	if err != nil {
		return nil, err
	}
	comments, _, err := z.listCommentsForPost(ctx, account, externalID)
	return comments, err
}

func (z *ZernioAdapter) ReplyToComment(ctx context.Context, token, accountID, commentID, message string) (string, error) {
	account, err := z.resolveAccount(ctx, token, accountID)
	if err != nil {
		return "", err
	}
	postID, err := z.postIDForComment(ctx, account, commentID)
	if err != nil {
		return "", err
	}
	headers := z.headers()
	headers["Idempotency-Key"] = uuid.NewSHA1(uuid.NameSpaceOID, []byte(account.ID+"\x00"+commentID+"\x00"+message)).String()
	body, err := DoJSON(ctx, http.MethodPost, z.endpoint("/v1/inbox/comments/"+url.PathEscape(postID)), map[string]string{
		"accountId": account.ID,
		"message":   message,
		"commentId": commentID,
	}, headers)
	if err != nil {
		return "", err
	}
	var response struct {
		Data struct {
			CommentID string `json:"commentId"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return "", fmt.Errorf("decoding Zernio comment reply: %w", err)
	}
	z.rememberCommentPost(response.Data.CommentID, postID)
	return response.Data.CommentID, nil
}

func (z *ZernioAdapter) HideComment(ctx context.Context, token, accountID, commentID string) error {
	if z.platform != providerX {
		return ErrUnsupportedCommentAction
	}
	account, postID, err := z.commentActionTarget(ctx, token, accountID, commentID)
	if err != nil {
		return err
	}
	_, err = DoJSON(ctx, http.MethodPost, z.commentActionPath(postID, commentID, "hide"), map[string]string{"accountId": account.ID}, z.headers())
	return err
}

func (z *ZernioAdapter) DeleteComment(ctx context.Context, token, accountID, commentID string) error {
	if z.platform != providerLinkedIn {
		return ErrUnsupportedCommentAction
	}
	account, postID, err := z.commentActionTarget(ctx, token, accountID, commentID)
	if err != nil {
		return err
	}
	query := url.Values{"accountId": []string{account.ID}, "commentId": []string{commentID}}
	_, err = DoRequest(ctx, http.MethodDelete, z.endpoint("/v1/inbox/comments/"+url.PathEscape(postID)+"?"+query.Encode()), nil, z.headers())
	return err
}

func (z *ZernioAdapter) LikeComment(ctx context.Context, token, accountID, commentID string) error {
	account, postID, err := z.commentActionTarget(ctx, token, accountID, commentID)
	if err != nil {
		return err
	}
	_, err = DoJSON(ctx, http.MethodPost, z.commentActionPath(postID, commentID, "like"), map[string]string{"accountId": account.ID}, z.headers())
	return z.mapLinkedInReconnect(err)
}

func (z *ZernioAdapter) UnlikeComment(ctx context.Context, token, accountID, commentID string) error {
	account, postID, err := z.commentActionTarget(ctx, token, accountID, commentID)
	if err != nil {
		return err
	}
	path := z.commentActionPath(postID, commentID, "like") + "?accountId=" + url.QueryEscape(account.ID)
	_, err = DoRequest(ctx, http.MethodDelete, path, nil, z.headers())
	return z.mapLinkedInReconnect(err)
}

func (z *ZernioAdapter) listCommentsForPost(ctx context.Context, account ZernioAccount, postID string) ([]Comment, error, error) {
	comments := []Comment{}
	cursor := ""
	for {
		query := url.Values{"accountId": []string{account.ID}, "limit": []string{"100"}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		body, _, headers, err := z.doJSONResponse(ctx, http.MethodGet, "/v1/inbox/comments/"+url.PathEscape(postID)+"?"+query.Encode(), nil, z.headers())
		if err != nil {
			return nil, nil, err
		}
		rateLimitErr := zernioRateLimitError(headers)
		var response zernioCommentsResponse
		if err := json.Unmarshal(body, &response); err != nil {
			return nil, nil, fmt.Errorf("decoding Zernio comments: %w", err)
		}
		for _, item := range response.Comments {
			comments = z.flattenComment(comments, account, postID, "", item)
		}
		if !response.Pagination.HasMore || response.Pagination.Cursor == "" {
			return comments, rateLimitErr, nil
		}
		if rateLimitErr != nil {
			return comments, rateLimitErr, nil
		}
		cursor = response.Pagination.Cursor
	}
}

func (z *ZernioAdapter) flattenComment(target []Comment, account ZernioAccount, postID, parentID string, source zernioComment) []Comment {
	comment := z.mapComment(account, postID, parentID, source)
	target = append(target, comment)
	for _, reply := range source.Replies {
		target = z.flattenComment(target, account, postID, source.ID, reply)
	}
	return target
}

func (z *ZernioAdapter) mapComment(account ZernioAccount, postID, parentID string, source zernioComment) Comment {
	isOurs := source.From.IsOwner
	canDelete := source.CanDelete
	canLike := source.CanLike
	if z.platform == providerLinkedIn {
		isOurs = isOurs || source.From.ID == account.PlatformUserID || (source.From.Name != "" && source.From.Name == account.DisplayName)
		canDelete = isOurs
		canLike = true
	}
	z.rememberCommentPost(source.ID, postID)
	liked := false
	likeKnown := source.IsLiked != nil
	if likeKnown {
		liked = *source.IsLiked
	}
	return Comment{
		ID: source.ID, ParentID: parentID, ConversationID: postID,
		AuthorID: source.From.ID, AuthorName: source.From.Name, AuthorHandle: source.From.Username,
		AuthorAvatarURL: source.From.Picture, Text: source.Message, CreatedAt: source.CreatedTime,
		IsOurs: isOurs, Hidden: source.IsHidden, CanReply: source.CanReply, CanHide: source.CanHide,
		CanDelete: canDelete, CanLike: canLike, CanUnlike: canLike, Liked: liked, LikeStateKnown: likeKnown,
	}
}

func (z *ZernioAdapter) postIDForComment(ctx context.Context, account ZernioAccount, commentID string) (string, error) {
	if postID := z.cachedCommentPost(commentID); postID != "" {
		return postID, nil
	}
	cursor := ""
	for {
		page, err := z.commentedPostsPage(ctx, account.ID, cursor)
		if err != nil {
			return "", err
		}
		if page.rateLimitErr != nil {
			return "", page.rateLimitErr
		}
		for _, postID := range page.posts {
			comments, rateLimitErr, err := z.listCommentsForPost(ctx, account, postID)
			if err != nil {
				return "", err
			}
			for _, comment := range comments {
				if comment.ID == commentID {
					return postID, nil
				}
			}
			if rateLimitErr != nil {
				return "", rateLimitErr
			}
		}
		if page.nextCursor == "" {
			break
		}
		cursor = page.nextCursor
	}
	return "", &HTTPError{StatusCode: http.StatusNotFound, Code: "zernio_comment_not_found"}
}

func (z *ZernioAdapter) commentedPostsPage(ctx context.Context, accountID, cursor string) (zernioCommentedPostsPage, error) {
	query := url.Values{
		"accountId": []string{accountID}, "platform": []string{z.zernioPlatform()}, "limit": []string{"100"},
	}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	body, _, headers, err := z.doJSONResponse(ctx, http.MethodGet, "/v1/inbox/comments?"+query.Encode(), nil, z.headers())
	if err != nil {
		return zernioCommentedPostsPage{}, err
	}
	var response struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		Pagination struct {
			HasMore    bool   `json:"hasMore"`
			NextCursor string `json:"nextCursor"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return zernioCommentedPostsPage{}, fmt.Errorf("decoding Zernio commented posts: %w", err)
	}
	posts := make([]string, 0, len(response.Data))
	for _, item := range response.Data {
		posts = append(posts, item.ID)
	}
	page := zernioCommentedPostsPage{posts: posts, rateLimitErr: zernioRateLimitError(headers)}
	if response.Pagination.HasMore {
		page.nextCursor = response.Pagination.NextCursor
	}
	return page, nil
}

func (z *ZernioAdapter) commentActionTarget(ctx context.Context, token, accountID, commentID string) (ZernioAccount, string, error) {
	account, err := z.resolveAccount(ctx, token, accountID)
	if err != nil {
		return ZernioAccount{}, "", err
	}
	postID, err := z.postIDForComment(ctx, account, commentID)
	return account, postID, err
}

func (z *ZernioAdapter) commentActionPath(postID, commentID, action string) string {
	return z.endpoint("/v1/inbox/comments/" + url.PathEscape(postID) + "/" + url.PathEscape(commentID) + "/" + action)
}

func (z *ZernioAdapter) rememberCommentPost(commentID, postID string) {
	if commentID == "" || postID == "" {
		return
	}
	z.comments.mu.Lock()
	defer z.comments.mu.Unlock()
	if z.comments.postByID == nil {
		z.comments.postByID = map[string]string{}
	}
	z.comments.postByID[commentID] = postID
}

func (z *ZernioAdapter) cachedCommentPost(commentID string) string {
	z.comments.mu.Lock()
	defer z.comments.mu.Unlock()
	return z.comments.postByID[commentID]
}

func (z *ZernioAdapter) mapLinkedInReconnect(err error) error {
	if err == nil || z.platform != providerLinkedIn {
		return err
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) && strings.EqualFold(httpErr.Code, "linkedin_reconnect_required") {
		return &HTTPError{StatusCode: http.StatusForbidden, Code: "zernio_reconnect_required"}
	}
	return err
}

func zernioRateLimitError(headers http.Header) error {
	if strings.TrimSpace(headers.Get("X-RateLimit-Remaining")) != "0" {
		return nil
	}
	reset, err := strconv.ParseInt(strings.TrimSpace(headers.Get("X-RateLimit-Reset")), 10, 64)
	if err != nil {
		return nil
	}
	retryAfter := time.Until(time.Unix(reset, 0))
	if retryAfter < 0 {
		retryAfter = 0
	}
	return &HTTPError{StatusCode: http.StatusTooManyRequests, Code: "zernio_rate_limited", RetryAfter: retryAfter}
}
