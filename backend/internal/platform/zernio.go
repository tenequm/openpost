package platform

import (
	"context"
	"errors"
	"io"
)

const zernioBaseURL = "https://zernio.com/api"

type ZernioAdapter struct {
	platform string
	apiKey   string
	baseURL  string
}

func NewZernioAdapter(platformName, apiKey string) *ZernioAdapter {
	return &ZernioAdapter{platform: platformName, apiKey: apiKey, baseURL: zernioBaseURL}
}

func (z *ZernioAdapter) Publish(context.Context, string, string, *PublishRequest) (PublishResult, error) {
	return PublishResult{}, errors.New("zernio publishing is not initialized")
}

func (z *ZernioAdapter) UploadMedia(context.Context, string, string, string, io.Reader) (string, error) {
	return "", errors.New("zernio media upload is not initialized")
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

func (z *ZernioAdapter) GetProfile(context.Context, string) (*UserProfile, error) {
	return nil, errors.New("zernio profile lookup is not initialized")
}
