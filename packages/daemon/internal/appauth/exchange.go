package appauth

// The token exchange: POST /app/installations/{id}/access_tokens, the one call that mints a
// lease in key mode. Every request carries a body naming the repositories the token reaches and
// the permissions it holds, and the answer is held against both before a lease is served
// (narrowedTo, heldTo).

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

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// accessTokensBody is GitHub's POST /app/installations/{id}/access_tokens body: the repositories
// the token reaches, by their names under the installation's account, and the permissions it
// holds, which every mint names, and nothing else. GitHub reads a body naming no repository as
// every repository the installation holds, so no mint sends one (Manager.lease).
type accessTokensBody struct {
	Repositories []string          `json:"repositories"`
	Permissions  map[string]string `json:"permissions"`
}

// mintedToken is GitHub's answer to a token exchange: the token, its expiry, the permissions
// GitHub says the token holds and the repositories it says the token reaches, which the mint
// holds against what it asked for (narrowedTo, heldTo).
type mintedToken struct {
	Token               string            `json:"token"`
	ExpiresAt           string            `json:"expires_at"`
	Permissions         map[string]string `json:"permissions"`
	RepositorySelection string            `json:"repository_selection"`
	Repositories        []struct {
		Name string `json:"name"`
	} `json:"repositories"`
}

// narrowedTo reports that GitHub's answer describes a token holding no more than permissions
// does: no permission the request did not ask for, nor one above the access it asked at. GitHub
// applies the body and refuses what it cannot grant, so an answer past it means the body was
// dropped or widened between the daemon and GitHub, leaving a lease wider than the one asked
// for; it is refused rather than served, as the secrets broker refuses one its narrowing does
// not hold (heldBy). The refusal names what was asked for, and the permission the answer named
// only from two closed sets (heldWords), the request's own permission names and the accesses
// accessOrder ranks: whatever answers in GitHub's place can echo the request back, the App's JWT
// and all, as a permission's name or as its access.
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
func (t mintedToken) narrowedTo(permissions map[string]string, repositories []string) error {
	if len(t.Permissions) == 0 {
		return fmt.Errorf("GitHub App token exchange returned a token wider than the permissions asked for (%s): it names no permission",
			askedFor(permissions, repositories))
	}
	for _, permission := range slices.Sorted(maps.Keys(t.Permissions)) {
		access := t.Permissions[permission]
		if rank := accessOrder[access]; rank == 0 || rank > accessOrder[permissions[permission]] {
			return fmt.Errorf("GitHub App token exchange returned a token wider than the permissions asked for (%s): it holds %s",
				askedFor(permissions, repositories), heldWords(permissions, permission, access))
		}
	}
	return nil
}

// heldTo reports that GitHub's answer describes a token reaching no repository the request did
// not name: a selection of the repositories named (repository_selection `selected`), each one it
// lists among them, compared without case as GitHub compares a repository's name. GitHub applies
// the body and refuses a repository the installation does not hold, so an answer past it means
// the body was dropped or widened between the daemon and GitHub; it is refused rather than served,
// as the secrets broker refuses one its narrowing does not hold (heldBy). An answer of every
// repository (`all`), or one naming no selection at all, is the token a body naming no repository
// gets, the installation's whole reach, and is refused too. A list shorter than the request names
// a narrower token, and is served. The refusal prints the selection only as a word GitHub
// documents there (githubrest.ShownWord) and never the repository the answer named, as narrowedTo
// prints the answer's words only from closed sets.
func (t mintedToken) heldTo(permissions map[string]string, repositories []string) error {
	if t.RepositorySelection != "selected" {
		return fmt.Errorf("GitHub App token exchange returned a token wider than the repositories asked for (%s): its repository selection is %s, not the repositories named",
			askedFor(permissions, repositories), githubrest.ShownWord(t.RepositorySelection, "all", "selected"))
	}
	for _, answered := range t.Repositories {
		if !slices.ContainsFunc(repositories, func(name string) bool { return strings.EqualFold(name, answered.Name) }) {
			return fmt.Errorf("GitHub App token exchange returned a token wider than the repositories asked for (%s): it reaches a repository the request did not name",
				askedFor(permissions, repositories))
		}
	}
	return nil
}

// The phrases heldWords prints in place of a permission or an access the answer wrote that is
// not one of the closed set it may print.
const (
	notAskedPermission = "(a permission the request did not name)"
	unorderedAccess    = "(an access this daemon cannot order)"
)

// heldWords is a permission and its access, as GitHub's answer named them, as a refusal may print
// them: the permission where it is one of the request's own (permissions' keys), the access where
// it is one accessOrder ranks, and a fixed phrase in place of either otherwise. The answer's words
// decide the refusal as they came; only these closed sets print.
func heldWords(permissions map[string]string, permission, access string) string {
	if _, asked := permissions[permission]; !asked {
		permission = notAskedPermission
	}
	if accessOrder[access] == 0 {
		access = unorderedAccess
	}
	return permission + ": " + access
}

// askedFor is what a token request carried, for a refusal to say what GitHub turned down: its
// permissions, named in a fixed order so one refusal reads like the next, and the repositories it
// named, in the order a request names them. A request body carries no token, so neither does
// this.
func askedFor(permissions map[string]string, repositories []string) string {
	named := make([]string, 0, len(permissions))
	for _, permission := range slices.Sorted(maps.Keys(permissions)) {
		named = append(named, permission+": "+permissions[permission])
	}
	return "permissions " + strings.Join(named, ", ") + " on the repositories " + strings.Join(repositories, ", ")
}

// exchange asks GitHub for installation's token with permissions on repositories, the names under
// the installation's account the access_tokens body names beside them. GitHub reads a request
// naming no permission as every permission the installation is granted, and one naming no
// repository as every repository it holds, which are tokens no caller here asks for, so a request
// naming both is no proof of a token held to them: what GitHub says it minted is held against what
// was asked (narrowedTo, heldTo) and a wider lease is refused rather than served.
//
// A 403 says nothing here about a suspension. The read before the exchange finds a suspended
// installation from the installation's own suspended_at, never from the words of this answer
// (grantedPermissions). So a 403 is GitHub's secondary rate limit, which transient reads off the
// headers and the body, or a refusal like any other. An account that suspends the installation
// between that read and this request fails this one mint, and the next mint's read finds the
// suspension.
func (m *Manager) exchange(ctx context.Context, jwt, installation string, permissions map[string]string, repositories []string) (Lease, error) {
	encoded, err := json.Marshal(accessTokensBody{Repositories: repositories, Permissions: permissions})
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
		return Lease{}, &TransientError{Err: fmt.Errorf("GitHub App token exchange: %w", redact.Unanswered(err, request, ""))}
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		body := refusalBody(response)
		failed := fmt.Errorf("GitHub App token exchange failed (%d): %s", response.StatusCode, body.Words())
		if response.StatusCode == http.StatusNotFound {
			return Lease{}, fmt.Errorf("%w: %w", errInstallationGone, m.answered(response, body, failed))
		}
		refused := m.transient(response, body, failed)
		if response.StatusCode == http.StatusUnprocessableEntity {
			// GitHub documents its rate limits on a 429 and a 403 (githubrest's
			// Answer.RateLimited), but the headers or the secondary-limit text of a limit on a
			// 422 are that limit too, and no verdict on what the request asked for: the same
			// request may pass later, so it is GitHub's trouble and never the installation's
			// grant. githubrest names no rate limit in it (its answer's RateLimited is false),
			// so it is made a TransientError here, alone, which a mint's callers read as
			// GitHub's trouble and never as a refusal of the narrowing (NarrowingRefused).
			if githubrest.RateLimitSignals(response, body) {
				return Lease{}, &TransientError{Err: refused}
			}
			// Every other 422 is the narrowing this request carried: a repository it names that
			// the installation does not hold, or the installation being granted less than the
			// request asked for of a permission — which a mint asks for as the installation was
			// granted it a moment before (exchangeGranted), so that is a grant that changed
			// between the two calls. GitHub's text is never quoted as a cause, so the refusal
			// names what was asked for and an operator reads what it was.
			return Lease{}, fmt.Errorf("%w (%s): %w", ErrNarrowingRefused, askedFor(permissions, repositories), refused)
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
	if err := payload.narrowedTo(permissions, repositories); err != nil {
		return Lease{}, err
	}
	if err := payload.heldTo(permissions, repositories); err != nil {
		return Lease{}, err
	}
	m.register(payload.Token, installation)
	return Lease{Token: payload.Token, ExpiresAt: expiresAt, Minted: m.now(), Installation: installation}, nil
}
