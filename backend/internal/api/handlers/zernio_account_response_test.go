package handlers

import (
	"testing"

	"github.com/openpost/backend/internal/models"
	"github.com/stretchr/testify/require"
)

func TestAccountResponseIncludesZernioBackendAndThreadReplies(t *testing.T) {
	t.Parallel()

	response := accountResponse(models.SocialAccount{Platform: "linkedin", Backend: "zernio"}, true)

	require.Equal(t, "zernio", response.Backend)
	require.True(t, response.ThreadRepliesSupported)
}
