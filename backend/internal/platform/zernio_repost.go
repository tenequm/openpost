package platform

import (
	"context"
	"net/http"
)

func (z *ZernioAdapter) Repost(ctx context.Context, token, targetAccountID string, request RepostRequest) (RepostResult, error) {
	account, err := z.resolveAccount(ctx, token, targetAccountID)
	if err != nil {
		return RepostResult{}, err
	}
	if z.platform == providerX {
		_, err := DoJSON(ctx, http.MethodPost, z.endpoint("/v1/twitter/retweet"), map[string]string{
			"accountId": account.ID,
			"tweetId":   request.ExternalID,
		}, z.headers())
		if err != nil {
			return RepostResult{}, err
		}
		return RepostResult{ExternalID: request.ExternalID, ExternalURL: request.ExternalURL}, nil
	}
	body, err := DoJSON(ctx, http.MethodPost, z.endpoint("/v1/posts"), map[string]interface{}{
		"publishNow": true,
		"platforms": []map[string]interface{}{{
			"platform": "linkedin", "accountId": account.ID,
			"platformSpecificData": map[string]string{"reshareUrl": request.ExternalID},
		}},
	}, z.headers())
	if err != nil {
		return RepostResult{}, err
	}
	post, err := decodeZernioPostResponse(body)
	if err != nil {
		return RepostResult{}, err
	}
	result, err := z.publishResult(post)
	if err != nil {
		return RepostResult{}, err
	}
	return RepostResult{ExternalID: result.ExternalID, ExternalURL: result.ExternalURL}, nil
}
