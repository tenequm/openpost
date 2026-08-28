package handlers

import (
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/openpost/backend/internal/models"
	"github.com/openpost/backend/internal/platform"
	"github.com/openpost/backend/internal/services/workspaceaccess"
	"github.com/stretchr/testify/require"
)

func TestZernioConnectErrorKeepsReconnectInZernio(t *testing.T) {
	err := zernioConnectError("linkedin", &platform.HTTPError{
		StatusCode: http.StatusForbidden,
		Code:       "zernio_reconnect_required",
	})
	var statusErr huma.StatusError
	require.ErrorAs(t, err, &statusErr)
	require.Equal(t, http.StatusForbidden, statusErr.GetStatus())
	require.True(t, strings.Contains(err.Error(), "reconnection in Zernio"), err.Error())
}

func TestZernioConnectRouteAndAccountMapping(t *testing.T) {
	adapter := platform.NewZernioAdapter("linkedin", "api-key")
	e, handler := newNormServer(t, map[string]platform.Adapter{"linkedin:zernio": adapter})
	routeFound := false
	for _, route := range e.Routes() {
		if route.Method == "POST" && route.Path == "/api/v1/accounts/zernio/connect" {
			routeFound = true
		}
	}
	require.True(t, routeFound, "Zernio connect route must be registered")

	input := &ZernioConnectInput{}
	input.Body.WorkspaceID = "ws-1"
	input.Body.Platform = "linkedin"
	input.Body.AccountID = "urn:li:person:existing"
	account := platform.ZernioAccount{
		ID: "zernio-account", PlatformUserID: "zernio-person", Username: "founder", ProfilePicture: "https://example.com/avatar.png",
	}
	native, err := handler.accountSaver.SaveAccount(t.Context(), workspaceaccess.ActorFacts{UserID: "user-1"}, "linkedin", "ws-1", "urn:li:person:existing", "native-founder", "", &platform.TokenResult{AccessToken: "native-token"})
	require.NoError(t, err)
	require.Equal(t, "native", native.Backend)

	saved, err := handler.saveZernioAccount(t.Context(), "user-1", input, adapter, account)
	require.NoError(t, err)
	require.Equal(t, native.ID, saved.ID, "an explicit account_id must update the existing account in place")
	require.Equal(t, "zernio", saved.Backend)
	require.Equal(t, "urn:li:person:existing", saved.AccountID)
	require.JSONEq(t, `{"backend":"zernio","linkedin_account_type":"person","zernio_account_id":"zernio-account"}`, saved.CapabilityState)

	input.Body.AccountID = ""
	input.Body.Platform = "LINKEDIN"
	account.Username = "updated-founder"
	updated, err := handler.saveZernioAccount(t.Context(), "user-1", input, adapter, account)
	require.NoError(t, err)
	require.Equal(t, "zernio-person", updated.AccountID)
	require.NotEqual(t, saved.ID, updated.ID, "default platform identity creates a separate row from an explicitly adopted identity")

	var stored models.SocialAccount
	require.NoError(t, handler.db.NewSelect().Model(&stored).Where("id = ?", saved.ID).Scan(t.Context()))
	require.Equal(t, "zernio", stored.Backend)
}
