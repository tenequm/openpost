package platform

import "strings"

// AdapterKey is the registry key for an account: platform, mastodon:<instance>,
// or <platform>:<backend> for non-native backends.
func AdapterKey(platformName, instanceURL, backend string) string {
	provider := strings.ToLower(strings.TrimSpace(platformName))
	if provider == providerMastodon {
		instance := strings.ToLower(strings.TrimRight(strings.TrimSpace(instanceURL), "/"))
		if instance != "" {
			return providerMastodon + ":" + instance
		}
		return providerMastodon
	}

	backend = strings.ToLower(strings.TrimSpace(backend))
	if backend != "" && backend != "native" {
		return provider + ":" + backend
	}
	return provider
}
