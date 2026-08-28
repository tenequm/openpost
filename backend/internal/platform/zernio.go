package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	zernioBaseURL    = "https://zernio.com/api"
	zernioAccountTTL = 10 * time.Minute
)

type ZernioAdapter struct {
	platform  string
	apiKey    string
	baseURL   string
	xPremium  bool
	accounts  zernioAccountCache
	analytics zernioAnalyticsCache
	comments  zernioCommentCache
}

type ZernioAccount struct {
	ID                string                 `json:"_id"`
	Platform          string                 `json:"platform"`
	PlatformUserID    string                 `json:"platformUserId"`
	Username          string                 `json:"username"`
	DisplayName       string                 `json:"displayName"`
	ProfilePicture    string                 `json:"profilePicture"`
	ProfileURL        string                 `json:"profileUrl"`
	NeedsReconnection bool                   `json:"needsReconnection"`
	IsActive          bool                   `json:"isActive"`
	Metadata          map[string]interface{} `json:"metadata"`
	CanPost           bool                   `json:"-"`
	CanFetchAnalytics bool                   `json:"-"`
	HealthStatus      string                 `json:"-"`
	HealthIssues      []string               `json:"-"`
}

type zernioAccountCache struct {
	mu                 sync.Mutex
	accounts           []ZernioAccount
	hasAnalyticsAccess bool
	refreshedAt        time.Time
}

type zernioAccountsResponse struct {
	Accounts           []ZernioAccount `json:"accounts"`
	HasAnalyticsAccess bool            `json:"hasAnalyticsAccess"`
}

type zernioAccountHealthResponse struct {
	Accounts []struct {
		AccountID         string   `json:"accountId"`
		Status            string   `json:"status"`
		CanPost           bool     `json:"canPost"`
		CanFetchAnalytics bool     `json:"canFetchAnalytics"`
		TokenValid        bool     `json:"tokenValid"`
		NeedsReconnect    bool     `json:"needsReconnect"`
		Issues            []string `json:"issues"`
	} `json:"accounts"`
}

func NewZernioAdapter(platformName, apiKey string) *ZernioAdapter {
	return &ZernioAdapter{
		platform: strings.ToLower(strings.TrimSpace(platformName)),
		apiKey:   strings.TrimSpace(apiKey),
		baseURL:  zernioBaseURL,
	}
}

func (z *ZernioAdapter) SetXPremium(enabled bool) {
	z.xPremium = enabled
}

func (z *ZernioAdapter) XPremiumEnabled() bool {
	return z.platform == providerX && z.xPremium
}

func (z *ZernioAdapter) GenerateAuthURL(string) (string, map[string]string) {
	return "", nil
}

func (z *ZernioAdapter) ExchangeCode(context.Context, string, map[string]string) (*TokenResult, error) {
	return nil, errors.New("zernio accounts are connected via POST /accounts/zernio/connect")
}

func (z *ZernioAdapter) RefreshCapability() RefreshCapability {
	return RefreshCapability{Supported: false, CredentialSource: RefreshCredentialNone}
}

func (z *ZernioAdapter) RefreshToken(context.Context, RefreshTokenInput) (*TokenResult, error) {
	return nil, errors.New("zernio credentials do not support refresh")
}

func (z *ZernioAdapter) UsesProviderToken() bool {
	return true
}

func (z *ZernioAdapter) AuthorizationGrantDescriptor() AuthorizationGrantDescriptor {
	return AuthorizationGrantDescriptor{
		ProjectID:     "zernio",
		ExecutionMode: "api_key",
		Evidence:      map[string]string{"backend": "zernio"},
	}
}

func (z *ZernioAdapter) GetProfile(ctx context.Context, token string) (*UserProfile, error) {
	account, err := z.resolveAccount(ctx, token, "")
	if err != nil {
		return nil, err
	}
	return &UserProfile{
		ID:              account.PlatformUserID,
		Username:        account.Username,
		DisplayName:     account.DisplayName,
		CapabilityState: z.capabilityState(account.ID),
	}, nil
}

func (z *ZernioAdapter) ResolveAccountForPlatform(ctx context.Context) (ZernioAccount, error) {
	accounts, err := z.cachedAccounts(ctx)
	if err != nil {
		return ZernioAccount{}, err
	}
	if len(accounts) != 1 {
		return ZernioAccount{}, z.accountSelectionError(accounts)
	}
	return z.requireHealthy(accounts[0])
}

func (z *ZernioAdapter) EnableXCapabilities(ctx context.Context, accountID string) error {
	if z.platform != providerX {
		return fmt.Errorf("zernio X capabilities are unavailable for %s", z.platform)
	}
	_, err := DoJSON(ctx, http.MethodPut, z.endpoint("/v1/accounts/"+url.PathEscape(accountID)), map[string]interface{}{
		"xCapabilities": map[string]bool{"analytics": true, "inbox": true},
	}, z.headers())
	return err
}

func (z *ZernioAdapter) AnalyticsSupport() AnalyticsSupport {
	return z.analyticsSupport(z.cachedAnalyticsAccess())
}

func (z *ZernioAdapter) AnalyticsSupportForAccount(AnalyticsAccountContext) AnalyticsSupport {
	return z.analyticsSupport(z.cachedAnalyticsAccess())
}

func (z *ZernioAdapter) AnalyticsFailureMessage(_ AnalyticsStatus, code string) string {
	if code == "zernio_reconnect_required" {
		return "Reconnect the account in Zernio"
	}
	return ""
}

func (z *ZernioAdapter) EngagementSupport() EngagementSupport {
	return EngagementSupport{
		Enabled:   true,
		CanReply:  true,
		CanHide:   z.platform == providerX,
		CanDelete: z.platform == providerLinkedIn,
		CanLike:   true,
	}
}

func (z *ZernioAdapter) MessagingSupport() MessagingSupport {
	if z.platform == providerX {
		return MessagingSupport{
			Enabled:           true,
			CanSend:           true,
			RequiresOptIn:     true,
			ConversationModel: "direct_message",
			Unavailable:       "X encrypted chats are not visible to any third-party API.",
		}
	}
	return MessagingSupport{Unavailable: "LinkedIn blocks third-party DM access."}
}

func (z *ZernioAdapter) ResolveAccountPublishingCapabilities(context.Context, string, AccountCapabilityInput) (AccountCapabilityResult, error) {
	if z.platform == providerX && z.xPremium {
		return XPublishingCapabilities("premium"), nil
	}
	return AccountCapabilityResult{}, nil
}

func (z *ZernioAdapter) capabilityState(accountID string) map[string]string {
	state := map[string]string{"backend": "zernio", "zernio_account_id": accountID}
	if z.platform == providerLinkedIn {
		state["linkedin_account_type"] = "person"
	}
	if z.XPremiumEnabled() {
		state[XCapabilityStateSubscriptionType] = "premium"
	}
	return state
}

func (z *ZernioAdapter) analyticsSupport(enabled bool) AnalyticsSupport {
	if enabled {
		return AnalyticsSupport{Account: true, Content: true}
	}
	const unavailable = "Zernio analytics access is not enabled"
	return AnalyticsSupport{AccountUnavailable: unavailable, ContentUnavailable: unavailable}
}

func (z *ZernioAdapter) cachedAnalyticsAccess() bool {
	z.accounts.mu.Lock()
	defer z.accounts.mu.Unlock()
	return z.accounts.hasAnalyticsAccess
}

func (z *ZernioAdapter) resolveAccount(ctx context.Context, token, openpostAccountID string) (ZernioAccount, error) {
	accounts, err := z.cachedAccounts(ctx)
	if err != nil {
		return ZernioAccount{}, err
	}
	for _, account := range accounts {
		if token != "" && account.ID == token {
			return z.requireHealthy(account)
		}
	}
	normalizedID := strings.TrimPrefix(openpostAccountID, "urn:li:person:")
	for _, account := range accounts {
		if normalizedID != "" && account.PlatformUserID == normalizedID {
			return z.requireHealthy(account)
		}
	}
	if len(accounts) == 1 {
		return z.requireHealthy(accounts[0])
	}
	return ZernioAccount{}, z.accountSelectionError(accounts)
}

func (z *ZernioAdapter) cachedAccounts(ctx context.Context) ([]ZernioAccount, error) {
	z.accounts.mu.Lock()
	defer z.accounts.mu.Unlock()
	if !z.accounts.refreshedAt.IsZero() && time.Since(z.accounts.refreshedAt) < zernioAccountTTL {
		return append([]ZernioAccount(nil), z.accounts.accounts...), nil
	}
	response, err := z.fetchAccounts(ctx)
	if err != nil {
		return nil, err
	}
	if err := z.applyAccountHealth(ctx, response.Accounts); err != nil {
		return nil, err
	}
	z.accounts.accounts = response.Accounts
	z.accounts.hasAnalyticsAccess = response.HasAnalyticsAccess
	z.accounts.refreshedAt = time.Now()
	return append([]ZernioAccount(nil), response.Accounts...), nil
}

func (z *ZernioAdapter) fetchAccounts(ctx context.Context) (zernioAccountsResponse, error) {
	path := "/v1/accounts?platform=" + url.QueryEscape(z.zernioPlatform())
	body, err := DoRequest(ctx, http.MethodGet, z.endpoint(path), nil, z.headers())
	if err != nil {
		return zernioAccountsResponse{}, err
	}
	var response zernioAccountsResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return response, fmt.Errorf("decoding Zernio accounts: %w", err)
	}
	return response, nil
}

func (z *ZernioAdapter) applyAccountHealth(ctx context.Context, accounts []ZernioAccount) error {
	path := "/v1/accounts/health?platform=" + url.QueryEscape(z.zernioPlatform())
	body, err := DoRequest(ctx, http.MethodGet, z.endpoint(path), nil, z.headers())
	if err != nil {
		return err
	}
	var response zernioAccountHealthResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return fmt.Errorf("decoding Zernio account health: %w", err)
	}
	byID := make(map[string]int, len(accounts))
	for index := range accounts {
		byID[accounts[index].ID] = index
	}
	for _, health := range response.Accounts {
		index, ok := byID[health.AccountID]
		if !ok {
			continue
		}
		accounts[index].CanPost = health.CanPost
		accounts[index].CanFetchAnalytics = health.CanFetchAnalytics
		accounts[index].HealthStatus = health.Status
		accounts[index].HealthIssues = append([]string(nil), health.Issues...)
		accounts[index].NeedsReconnection = health.NeedsReconnect || !health.TokenValid
	}
	return nil
}

func (z *ZernioAdapter) requireHealthy(account ZernioAccount) (ZernioAccount, error) {
	if account.NeedsReconnection {
		return ZernioAccount{}, &HTTPError{StatusCode: http.StatusForbidden, Code: "zernio_reconnect_required"}
	}
	return account, nil
}

func (z *ZernioAdapter) accountSelectionError(accounts []ZernioAccount) error {
	candidates := make([]string, 0, len(accounts))
	for _, account := range accounts {
		label := firstNonEmptyString(account.Username, account.DisplayName, account.ID)
		candidates = append(candidates, label+" ("+account.ID+")")
	}
	return fmt.Errorf("select one Zernio %s account from %s: %w", z.platform, strings.Join(candidates, ", "), &HTTPError{StatusCode: http.StatusNotFound, Code: "zernio_account_ambiguous"})
}

func (z *ZernioAdapter) zernioPlatform() string {
	if z.platform == providerX {
		return "twitter"
	}
	return z.platform
}

func (z *ZernioAdapter) endpoint(path string) string {
	return strings.TrimRight(z.baseURL, "/") + path
}

func (z *ZernioAdapter) headers() map[string]string {
	return map[string]string{headerAuthorization: bearerPrefix + z.apiKey, headerContentType: contentTypeJSON}
}
