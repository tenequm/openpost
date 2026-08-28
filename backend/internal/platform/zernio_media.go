package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
)

var zernioMediaExtensions = map[string]string{
	"image/jpeg":      ".jpg",
	"image/jpg":       ".jpg",
	"image/png":       ".png",
	"image/webp":      ".webp",
	"image/gif":       ".gif",
	"video/mp4":       ".mp4",
	"video/mpeg":      ".mpeg",
	"video/quicktime": ".mov",
	"video/avi":       ".avi",
	"video/x-msvideo": ".avi",
	"video/webm":      ".webm",
	"video/x-m4v":     ".m4v",
	"application/pdf": ".pdf",
}

type zernioPresignResponse struct {
	UploadURL string `json:"uploadUrl"`
	PublicURL string `json:"publicUrl"`
	Key       string `json:"key"`
	ExpiresIn int    `json:"expiresIn"`
}

func (z *ZernioAdapter) UploadMedia(ctx context.Context, token, accountID, mimeType string, reader io.Reader) (string, error) {
	return z.UploadMediaWithMetadata(ctx, token, accountID, UploadMediaRequest{MimeType: mimeType, Reader: reader})
}

func (z *ZernioAdapter) UploadMediaWithMetadata(ctx context.Context, _, _ string, req UploadMediaRequest) (string, error) {
	mimeType := strings.ToLower(strings.TrimSpace(req.MimeType))
	extension, ok := zernioMediaExtensions[mimeType]
	if !ok {
		return "", terminalZernioMediaError(fmt.Errorf("zernio does not support media type %s", mimeType))
	}
	filename := strings.TrimSpace(req.Filename)
	if filename == "" {
		filename = "upload" + extension
	} else if filepath.Ext(filename) == "" {
		filename += extension
	}
	body, err := DoJSON(ctx, http.MethodPost, z.endpoint("/v1/media/presign"), map[string]interface{}{
		"filename":    filename,
		"contentType": mimeType,
		"size":        req.Size,
	}, z.headers())
	if err != nil {
		return "", err
	}
	var presign zernioPresignResponse
	if err := json.Unmarshal(body, &presign); err != nil {
		return "", terminalZernioMediaError(fmt.Errorf("decoding Zernio media presign response: %w", err))
	}
	if presign.UploadURL == "" || presign.PublicURL == "" {
		return "", terminalZernioMediaError(fmt.Errorf("zernio media presign response is incomplete"))
	}
	upload, err := http.NewRequestWithContext(ctx, http.MethodPut, presign.UploadURL, req.Reader)
	if err != nil {
		return "", terminalZernioMediaError(fmt.Errorf("creating Zernio media upload: %w", err))
	}
	upload.Header.Set(headerContentType, mimeType)
	response, err := httpClient.Do(upload)
	if err != nil {
		return "", fmt.Errorf("uploading media to Zernio: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return "", terminalZernioMediaError(fmt.Errorf("zernio media upload failed with status %d", response.StatusCode))
	}
	return presign.PublicURL, nil
}

func terminalZernioMediaError(err error) error {
	return &MediaUploadError{RetryClassification: MediaRetryTerminal, Err: err}
}
