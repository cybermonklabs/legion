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

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

// accessTokensBody is the permission set sent to GitHub. Omitting repositories gives the token
// the installation's full repository reach.
type accessTokensBody struct {
	Permissions  map[string]string `json:"permissions"`
	Repositories []string          `json:"repositories,omitempty"`
}

// mintedToken is GitHub's answer to a token exchange.
type mintedToken struct {
	Token       string            `json:"token"`
	ExpiresAt   string            `json:"expires_at"`
	Permissions map[string]string `json:"permissions"`
}

// narrowedTo reports that GitHub's answer describes a token holding no more than permissions
// does: no permission the request did not ask for, nor one above the access it asked at. GitHub
// applies the body and refuses what it cannot grant, so an answer past it means the body was
// dropped or widened between the daemon and GitHub, leaving a lease wider than the one asked
// for; it is refused rather than served, as the secrets broker refuses one its narrowing does
// not hold (heldBy). The refusal names what was asked for and the permission the answer named,
// never a value the answer carries that a request did not, which for this answer is the token.
//
// An answer naming no permission at all is refused too: GitHub names every permission a token
// holds, and the token it mints for a request whose permissions were dropped on the way holds
// every permission the installation is granted — the token at the installation's full strength
// that this package exists to stop — which no later read of the answer could tell from a
// narrowed one.
//
// An access the answer names that this daemon cannot order (accessOrder) is refused as well: it
// cannot be held to be no wider than the one asked for, and an answer naming it is no answer
// GitHub makes to a request that asked for a word of its own.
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

// askedFor names the permissions a token request carried.
func askedFor(permissions map[string]string) string {
	named := make([]string, 0, len(permissions))
	for _, permission := range slices.Sorted(maps.Keys(permissions)) {
		named = append(named, permission+": "+permissions[permission])
	}
	return "permissions " + strings.Join(named, ", ")
}

// exchange asks GitHub for an installation token at the supplied permissions.
// The response's permissions are held against that request before the lease is served.
//
// A 403 says nothing here about a suspension. The read before the exchange finds a suspended
// installation from the installation's own suspended_at, never from the words of this answer
// (grantedPermissions). So a 403 is GitHub's secondary rate limit, which transient reads off the
// headers and the body, or a refusal like any other. An account that suspends the installation
// between that read and this request fails this one mint, and the next mint's read finds the
// suspension.
func (m *Manager) exchange(ctx context.Context, jwt, installation string, permissions map[string]string, repo ghrepo.Repository) (Lease, error) {
	body := accessTokensBody{Permissions: permissions}
	if !repo.IsZero() {
		body.Repositories = []string{repo.Name()}
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return Lease{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		m.baseURL+"/app/installations/"+url.PathEscape(installation)+"/access_tokens", bytes.NewReader(encoded))
	if err != nil {
		return Lease{}, err
	}
	m.appHeaders(request, jwt)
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
			// GitHub documents its rate limits on a 429 and a 403 (githubrest.RateLimited), but
			// the headers or the secondary-limit text of a limit on a 422 are that limit too,
			// and no verdict on what the request asked for: the same request may pass later, so
			// it is GitHub's trouble and never the installation's grant. githubrest names
			// no rate limit in it (RateLimited is false), so it is made a TransientError here,
			// alone, which a mint's callers read as GitHub's trouble and never as a refusal of
			// the narrowing (NarrowingRefused).
			if githubrest.RateLimitSignals(response, body) {
				return Lease{}, &TransientError{Err: refused}
			}
			// A non-rate-limited 422 refuses the permission set. The grant may have changed
			// between the installation read and the exchange.
			return Lease{}, fmt.Errorf("%w (%s): %w", ErrNarrowingRefused, askedFor(permissions), refused)
		}
		return Lease{}, refused
	}
	answer, err := readBody(response, "GitHub App token exchange", exchangeAnswerBound)
	if err != nil {
		return Lease{}, err
	}
	var payload mintedToken
	if err := json.Unmarshal(answer, &payload); err != nil {
		return Lease{}, fmt.Errorf("GitHub App token exchange returned an invalid response")
	}
	expiresAt, err := time.Parse(time.RFC3339, payload.ExpiresAt)
	if err != nil || payload.Token == "" {
		return Lease{}, fmt.Errorf("GitHub App token exchange returned an invalid response")
	}
	if err := payload.narrowedTo(permissions); err != nil {
		return Lease{}, err
	}
	if !repo.IsZero() {
		var scope struct {
			Selection    string `json:"repository_selection"`
			Repositories []struct {
				FullName string `json:"full_name"`
			} `json:"repositories"`
		}
		if err := json.Unmarshal(answer, &scope); err != nil || scope.Selection != "selected" ||
			len(scope.Repositories) != 1 || !strings.EqualFold(scope.Repositories[0].FullName, repo.String()) {
			return Lease{}, fmt.Errorf("GitHub App token exchange did not attest scope to exactly %s", repo)
		}
	}
	m.register(payload.Token, installation)
	return Lease{Token: payload.Token, ExpiresAt: expiresAt, Minted: m.now(), Installation: installation}, nil
}
