package appauth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

type accessTokensBody struct {
	Permissions  map[string]string `json:"permissions"`
	Repositories []string          `json:"repositories,omitempty"`
}

type mintedToken struct {
	Token               string            `json:"token"`
	ExpiresAt           string            `json:"expires_at"`
	Permissions         map[string]string `json:"permissions"`
	RepositorySelection string            `json:"repository_selection"`
	Repositories        []struct {
		Name     string `json:"name"`
		FullName string `json:"full_name"`
	} `json:"repositories"`
}

func (t mintedToken) selectsRepository(repo ghrepo.Repository, requireFullName bool) bool {
	if t.RepositorySelection != "selected" || len(t.Repositories) != 1 {
		return false
	}
	selected := t.Repositories[0]
	if requireFullName || selected.FullName != "" {
		return strings.EqualFold(selected.FullName, repo.String())
	}
	return strings.EqualFold(selected.Name, repo.Name())
}

func (t mintedToken) narrowedTo(permissions map[string]string) error {
	if len(t.Permissions) == 0 {
		return fmt.Errorf("GitHub App token exchange returned a token wider than the permissions asked for (%s): it names no permission",
			askedFor(permissions))
	}
	for _, permission := range slices.Sorted(maps.Keys(t.Permissions)) {
		access := t.Permissions[permission]
		if rank := accessOrder[access]; rank == 0 || rank > accessOrder[permissions[permission]] {
			return fmt.Errorf("GitHub App token exchange returned a token wider than the permissions asked for (%s): it holds %s: %s",
				askedFor(permissions), permission, access)
		}
	}
	return nil
}

func askedFor(permissions map[string]string) string {
	named := make([]string, 0, len(permissions))
	for _, permission := range slices.Sorted(maps.Keys(permissions)) {
		named = append(named, permission+": "+permissions[permission])
	}
	return "permissions " + strings.Join(named, ", ")
}

const TokenMintCaller = "token_mint"

func (m *Manager) exchange(ctx context.Context, appID, jwt, installation string, permissions map[string]string, repo ghrepo.Repository, requireFullName bool) (Lease, error) {
	grant := accessTokensBody{Permissions: permissions}
	if !repo.IsZero() {
		grant.Repositories = []string{repo.Name()}
	}
	encoded, err := json.Marshal(grant)
	if err != nil {
		return Lease{}, err
	}
	request, err := m.appRequest(githubrate.WithCaller(ctx, TokenMintCaller), appID, jwt, http.MethodPost,
		m.baseURL+"/app/installations/"+url.PathEscape(installation)+"/access_tokens", bytes.NewReader(encoded))
	if err != nil {
		return Lease{}, err
	}
	request.Header.Set("Accept", "application/vnd.github+v3+json")
	request.Header.Set("Content-Type", "application/json")
	response, err := m.client.Do(request)
	if err != nil {
		return Lease{}, &TransientError{Err: fmt.Errorf("GitHub App token exchange: %w", err)}
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		body := refusalBody(response)
		failed := fmt.Errorf("GitHub App token exchange failed (%d): %s", response.StatusCode, strings.TrimSpace(string(body)))
		if response.StatusCode == http.StatusNotFound {
			return Lease{}, fmt.Errorf("%w: %w", errInstallationGone, m.answered(response, body, failed))
		}
		refused := m.transient(response, body, failed)
		if response.StatusCode == http.StatusUnprocessableEntity {
			if githubrest.RateLimitSignals(response, body) {
				if answered, ok := refused.(*AnswerError); ok {
					answered.Answer.RateLimited = true
					answered.Answer.RetryAfter, _ = answered.Answer.Limit.WaitAt(time.Now())
				}
				return Lease{}, &TransientError{Err: refused}
			}
			return Lease{}, fmt.Errorf("%w (%s): %w", ErrNarrowingRefused, askedFor(permissions), refused)
		}
		return Lease{}, refused
	}
	body, err := readBody(response, "GitHub App token exchange", exchangeAnswerBound)
	if err != nil {
		return Lease{}, err
	}
	var payload mintedToken
	if err := json.Unmarshal(body, &payload); err != nil {
		return Lease{}, fmt.Errorf("GitHub App token exchange returned an invalid response")
	}
	expiresAt, err := time.Parse(time.RFC3339, payload.ExpiresAt)
	if err != nil || payload.Token == "" {
		return Lease{}, fmt.Errorf("GitHub App token exchange returned an invalid response")
	}
	if err := payload.narrowedTo(permissions); err != nil {
		return Lease{}, err
	}
	if !repo.IsZero() && !payload.selectsRepository(repo, requireFullName) {
		return Lease{}, fmt.Errorf("%w: the GitHub App exchange did not restrict the token to %s", ErrNarrowingRefused, repo)
	}
	m.register(payload.Token, installation)
	return Lease{Token: payload.Token, ExpiresAt: expiresAt, Minted: m.now(), Installation: installation}, nil
}
