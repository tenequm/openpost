package platform

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAdapterKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		platform    string
		instanceURL string
		backend     string
		want        string
	}{
		{name: "plain", platform: " X ", want: "x"},
		{name: "native backend", platform: "linkedin", backend: " native ", want: "linkedin"},
		{name: "mastodon instance", platform: " MASTODON ", instanceURL: " HTTPS://Masto.PT/ ", want: "mastodon:https://masto.pt"},
		{name: "mastodon without instance", platform: "mastodon", want: "mastodon"},
		{name: "zernio", platform: " LinkedIn ", backend: " ZERNIO ", want: "linkedin:zernio"},
		{name: "mastodon backend keeps instance precedence", platform: "mastodon", instanceURL: "https://masto.pt/", backend: "zernio", want: "mastodon:https://masto.pt"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.want, AdapterKey(test.platform, test.instanceURL, test.backend))
		})
	}
}
