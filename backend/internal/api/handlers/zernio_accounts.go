package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/openpost/backend/internal/api/middleware"
	"github.com/openpost/backend/internal/models"
	"github.com/openpost/backend/internal/platform"
	account_saver "github.com/openpost/backend/internal/services/account_saver"
	"github.com/openpost/backend/internal/services/providerreadiness"
)

type ZernioConnectInput struct {
	Body struct {
		WorkspaceID           string `json:"workspace_id" doc:"Workspace ID"`
		Platform              string `json:"platform" enum:"linkedin,x" doc:"OpenPost platform backed by Zernio"`
		AccountID             string `json:"account_id,omitempty" doc:"Existing OpenPost provider account ID to update in place"`
		Intent                string `json:"intent,omitempty" enum:"production,certification_test" doc:"Typed execution intent; certification_test requires an unscoped instance administrator"`
		AccountManagementMode string `json:"account_management_mode,omitempty" enum:"direct,settings" doc:"Where the user started the connection flow"`
	}
}

type ZernioConnectOutput struct {
	Body AccountConnectionResponse
}

func (h *OAuthHandler) ZernioConnect(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "zernio-connect",
		Method:      http.MethodPost,
		Path:        "/accounts/zernio/connect",
		Summary:     "Connect a Zernio-managed account",
		Tags:        []string{tagAccounts},
		Middlewares: huma.Middlewares{middleware.AuthMiddleware(api, h.auth)},
		Errors:      []int{400, 403, 409},
	}, func(ctx context.Context, input *ZernioConnectInput) (*ZernioConnectOutput, error) {
		userID := middleware.GetUserID(ctx)
		intent, err := h.connectionIntent(ctx, input.Body.Intent)
		if err != nil {
			return nil, err
		}
		if err := h.ensureCanStartAccountConnection(ctx, input.Body.WorkspaceID, userID); err != nil {
			return nil, err
		}
		platformName := strings.ToLower(strings.TrimSpace(input.Body.Platform))
		adapter, err := h.zernioAdapter(ctx, platformName, intent)
		if err != nil {
			return nil, err
		}
		account, err := adapter.ResolveAccountForPlatform(ctx)
		if err != nil {
			return nil, zernioConnectError(platformName, err)
		}
		if err := h.requireProviderConnectionCompletion(ctx, platformName, "", string(intent), userID); err != nil {
			return nil, err
		}
		if platformName == "x" {
			if err := adapter.EnableXCapabilities(ctx, account.ID); err != nil {
				return nil, zernioConnectError(platformName, err)
			}
		}
		saved, err := h.saveZernioAccount(ctx, userID, input, adapter, account)
		if err != nil {
			log.Printf("[ZernioConnect] Failed to save account: %v", err)
			return nil, huma.Error403Forbidden(accountConnectionErrorMessage(err))
		}
		response := h.normalizedAccountConnectionResponse(ctx, input.Body.WorkspaceID, []*models.SocialAccount{saved}, saved.ClaimedFirst, userID)
		return &ZernioConnectOutput{Body: response}, nil
	})
}

func (h *OAuthHandler) zernioAdapter(ctx context.Context, platformName string, intent providerreadiness.ExecutionIntent) (*platform.ZernioAdapter, error) {
	if platformName != "x" && platformName != "linkedin" {
		return nil, huma.Error400BadRequest("zernio supports only linkedin and x")
	}
	adapter, ok := h.providers[platformName+":zernio"]
	if !ok {
		return nil, huma.Error400BadRequest("zernio backend not configured for " + platformName)
	}
	if err := h.requireProviderConnection(ctx, platformName, "", intent); err != nil {
		return nil, err
	}
	zernio, ok := adapter.(*platform.ZernioAdapter)
	if !ok {
		return nil, huma.Error500InternalServerError("zernio adapter type mismatch")
	}
	return zernio, nil
}

func (h *OAuthHandler) saveZernioAccount(ctx context.Context, userID string, input *ZernioConnectInput, adapter *platform.ZernioAdapter, account platform.ZernioAccount) (*models.SocialAccount, error) {
	platformName := strings.ToLower(strings.TrimSpace(input.Body.Platform))
	accountID := strings.TrimSpace(input.Body.AccountID)
	if accountID == "" {
		accountID = strings.TrimSpace(account.PlatformUserID)
	}
	if accountID == "" {
		return nil, fmt.Errorf("zernio account %s has no platform user id; pass account_id explicitly", account.ID)
	}
	capabilityState := map[string]string{"backend": "zernio", "zernio_account_id": account.ID}
	if platformName == "linkedin" {
		capabilityState["linkedin_account_type"] = "person"
	}
	if adapter.XPremiumEnabled() {
		capabilityState[platform.XCapabilityStateSubscriptionType] = "premium"
	}
	return h.accountSaver.SaveAccountFromInput(ctx, account_saver.SaveAccountInput{
		Actor:            workspaceActor(ctx, userID),
		UserID:           userID,
		PlatformName:     platformName,
		WorkspaceID:      input.Body.WorkspaceID,
		AccountID:        accountID,
		AccountUsername:  account.Username,
		AccountAvatarURL: account.ProfilePicture,
		Backend:          "zernio",
		Token:            &platform.TokenResult{AccessToken: account.ID, TokenType: "bearer"},
		CapabilityState:  capabilityState,
		Grant:            authorizationGrantInput(adapter, account.ID),
	})
}

func zernioConnectError(platformName string, err error) error {
	var providerErr *platform.HTTPError
	if errors.As(err, &providerErr) {
		switch providerErr.StatusCode {
		case http.StatusUnauthorized:
			return huma.Error403Forbidden("Zernio rejected the configured credentials or the " + platformName + " account needs reconnection in Zernio")
		case http.StatusForbidden:
			if providerErr.Code == "zernio_reconnect_required" {
				return huma.Error403Forbidden("The " + platformName + " account needs reconnection in Zernio")
			}
			return huma.Error403Forbidden("Zernio denied access to the " + platformName + " account")
		case http.StatusConflict:
			return huma.Error409Conflict("Zernio account connection conflicted with existing state")
		}
	}
	return huma.Error400BadRequest(err.Error())
}
