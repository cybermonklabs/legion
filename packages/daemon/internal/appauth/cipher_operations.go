package appauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/sjawhar/envoy/cipherappops"
	"github.com/sjawhar/envoy/fileerr"
	"github.com/sjawhar/envoy/httpoutage"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

type appOperationsAccountFile string

func (f appOperationsAccountFile) Read() (string, error) {
	raw, err := os.ReadFile(string(f))
	if err != nil {
		return "", fmt.Errorf("read app_operations_token_file: %w", fileerr.Err(err))
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", errors.New("app_operations_token_file is empty")
	}
	return token, nil
}

func newAppOperationsClient(app config.GitHubApp) *cipherappops.Client {
	client := cipherappops.New(app.AppOperationsURL, appOperationsAccountFile(app.AppOperationsTokenFile))
	// A redirect is not an App operation answer, and the account token belongs to Cipher alone.
	client.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client
}

func cipherAppSlug(ctx context.Context, client *cipherappops.Client, appID string) (string, error) {
	answer, err := client.GetApp(ctx)
	if err := appOperationError("getApp", "/app", answer, err); err != nil {
		return "", err
	}
	var app struct {
		ID   json.RawMessage `json:"id"`
		Slug string          `json:"slug"`
	}
	if json.Unmarshal(answer.Body, &app) != nil || app.Slug == "" {
		return "", errors.New("Cipher getApp: GitHub answered no App slug")
	}
	id, err := installationID(app.ID)
	if err != nil {
		return "", errors.New("Cipher getApp: GitHub answered no App id")
	}
	if id != appID {
		return "", fmt.Errorf("Cipher getApp answered App %s, not the configured app_id %s", id, appID)
	}
	return app.Slug, nil
}

func listCipherInstallations(ctx context.Context, client *cipherappops.Client, appID string) (AppInstallations, error) {
	var list AppInstallations
	for page := 1; ; page++ {
		answer, err := client.ListInstallations(ctx, page, 100)
		if err := appOperationError("listInstallations", "/app/installations", answer, err); err != nil {
			return AppInstallations{}, fmt.Errorf("page %d: %w", page, err)
		}
		if _, err := appendInstallations(&list, answer.Body, appID); err != nil {
			return AppInstallations{}, fmt.Errorf("Cipher listInstallations page %d: %w", page, err)
		}
		if !hasNextInstallationPage(answer.Header) {
			return list, nil
		}
	}
}

func hasNextInstallationPage(headers http.Header) bool {
	for _, value := range headers.Values("Link") {
		for link := range strings.SplitSeq(value, ",") {
			_, params, _ := strings.Cut(link, ";")
			for param := range strings.SplitSeq(params, ";") {
				if strings.TrimSpace(param) == `rel="next"` {
					return true
				}
			}
		}
	}
	return false
}

func appOperationError(operation, path string, answer cipherappops.Answer, err error) error {
	if err != nil {
		wrapped := fmt.Errorf("Cipher %s: %w", operation, err)
		var refused *cipherappops.RefusedError
		if errors.As(err, &refused) {
			switch refused.Code {
			case "APP_OPERATIONS_UNBOUND", "APP_SOURCE_UNSERVED", "APP_BINDING_MISMATCH":
				return wrapped
			}
			if !httpoutage.Is(refused.Status) {
				return wrapped
			}
		}
		return &TransientError{Err: wrapped}
	}
	if answer.Status >= http.StatusOK && answer.Status < http.StatusMultipleChoices {
		return nil
	}
	// Carry GitHub's rate-limit headers into the boot's existing wait policy. A GitHub refusal is
	// not the broker's refusal, even when both have the same HTTP status.
	response := &http.Response{StatusCode: answer.Status, Header: answer.Header}
	refused := &AnswerError{
		Err:    fmt.Errorf("Cipher %s: GitHub answered %d", operation, answer.Status),
		Answer: githubrest.AnswerOf(http.MethodGet, path, response, answer.Body),
	}
	if httpoutage.Is(answer.Status) || refused.Answer.RateLimited {
		return &TransientError{Err: refused}
	}
	return refused
}
