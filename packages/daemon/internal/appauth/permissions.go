package appauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

var writePermissions = map[AppRole]map[string]string{
	Implement: {"actions": "write", "attestations": "read", "checks": "read", "contents": "write", "issues": "write", "metadata": "read", "pull_requests": "write", "security_events": "read", "statuses": "read", "workflows": "write"},
	Review:    {"actions": "write", "attestations": "read", "checks": "read", "contents": "write", "issues": "write", "metadata": "read", "pull_requests": "write", "security_events": "write", "statuses": "read", "workflows": "write"},
}

var readPermissions = map[string]string{
	"contents":      "read",
	"metadata":      "read",
	"pull_requests": "read",
	"issues":        "read",
	"actions":       "read",
	"checks":        "read",
	"statuses":      "read",
	"attestations":  "read",
}

var accessOrder = map[string]int{"read": 1, "write": 2, "admin": 3}

type grantShortfall struct {
	permission string
	asked      string
	granted    string
}

func (s grantShortfall) granting() string {
	if s.granted == "" {
		return "no " + s.permission
	}
	return s.permission + ": " + s.granted
}

func (s grantShortfall) minting() string {
	if accessOrder[s.granted] == 0 {
		return "without it"
	}
	return "with " + s.permission + ": " + s.granted
}

func narrowToGranted(asked, granted map[string]string) (map[string]string, []grantShortfall) {
	narrowed := make(map[string]string, len(asked))
	var short []grantShortfall
	for _, permission := range slices.Sorted(maps.Keys(asked)) {
		access, held := asked[permission], granted[permission]
		switch {
		case accessOrder[held] == 0:
			short = append(short, grantShortfall{permission: permission, asked: access, granted: held})
		case accessOrder[held] < accessOrder[access]:
			narrowed[permission] = held
			short = append(short, grantShortfall{permission: permission, asked: access, granted: held})
		default:
			narrowed[permission] = access
		}
	}
	return narrowed, short
}

const shortfallMessage = "appauth: the %s App's installation on %s is granted %s, where its token asks for %s: %s, so the token is minted %s; grant the App %s: %s and approve it on that account"

type saidShortfall struct {
	role  AppRole
	owner string
	grantShortfall
}

func (m *Manager) exchangeGranted(ctx context.Context, appID, jwt, installation string, request mintRequest) (Lease, error) {
	listed, fresh := m.listedGrant(appID, installation, request)
	var refused error
	if fresh {
		lease, err := m.exchangeWithin(ctx, appID, jwt, installation, request, listed)
		if !grantRefused(err) {
			return lease, err
		}
		m.dropListedGrant(appID, installation)
		refused = err
	}
	granted, err := m.grantedPermissions(ctx, appID, jwt, installation)
	if err != nil {
		return Lease{}, err
	}
	if refused != nil && sameAsk(request.permissions, listed, granted) {
		return Lease{}, refused
	}
	return m.exchangeWithin(ctx, appID, jwt, installation, request, granted)
}

func sameAsk(asked, listed, granted map[string]string) bool {
	fromList, _ := narrowToGranted(asked, listed)
	fromRead, _ := narrowToGranted(asked, granted)
	return maps.Equal(fromList, fromRead)
}

func (m *Manager) exchangeWithin(ctx context.Context, appID, jwt, installation string, request mintRequest, granted map[string]string) (Lease, error) {
	permissions, short := narrowToGranted(request.permissions, granted)
	m.sayShortfalls(request.role, request.owner, short)
	if len(permissions) == 0 {
		return Lease{}, fmt.Errorf("the %s App's installation on %s is granted none of the permissions its token asks for (%s), and a token request naming no permission holds every permission the installation has: %w",
			request.role, request.owner, askedFor(request.permissions), errGrantedNone)
	}
	return m.exchange(ctx, appID, jwt, installation, permissions, request.repository)
}

func (m *Manager) listedGrant(appID, installation string, request mintRequest) (map[string]string, bool) {
	if !request.repository.IsZero() {
		return nil, false
	}
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	listing := m.listings[appID]
	granted, listed := listing.granted[installation]
	return granted, listed && listing.staleAt.IsZero() && now.Sub(listing.at) < listedGrantFresh
}

func (m *Manager) dropListedGrant(appID, installation string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.listings[appID].granted, installation)
}

func grantRefused(err error) bool {
	var trouble *TransientError
	var answered *AnswerError
	switch {
	case errors.Is(err, errGrantedNone):
		return true
	case errors.As(err, &trouble) || !errors.As(err, &answered) || answered.Answer == nil:
		return false
	}
	return answered.Answer.Status == http.StatusForbidden || answered.Answer.Status == http.StatusUnprocessableEntity
}

var errGrantedNone = errors.New("the installation is granted none of the permissions asked for")

var errInstallationSuspended = errors.New("the installation is suspended")

func (m *Manager) grantedPermissions(ctx context.Context, appID, jwt, installation string) (map[string]string, error) {
	request, err := m.appRequest(ctx, appID, jwt, http.MethodGet, m.baseURL+"/app/installations/"+url.PathEscape(installation), nil)
	if err != nil {
		return nil, err
	}
	response, err := m.client.Do(request)
	if err != nil {
		return nil, &TransientError{Err: fmt.Errorf("GitHub App installation permissions read: %w", err)}
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		body := refusalBody(response)
		failed := fmt.Errorf("GitHub App installation permissions read failed (%d): %s", response.StatusCode, strings.TrimSpace(string(body)))
		if response.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %w", errInstallationGone, m.answered(response, body, failed))
		}
		return nil, m.transient(response, body, failed)
	}
	body, err := readBody(response, "GitHub App installation permissions read", responseBound)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Permissions map[string]string `json:"permissions"`
		SuspendedAt *string           `json:"suspended_at"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("GitHub App installation permissions read returned an invalid response")
	}
	if payload.SuspendedAt != nil {
		return nil, fmt.Errorf("%w: GitHub answers installation %s with suspended_at %s", errInstallationSuspended, installation, *payload.SuspendedAt)
	}
	return payload.Permissions, nil
}

func (m *Manager) sayShortfalls(role AppRole, owner string, short []grantShortfall) {
	for _, shortfall := range short {
		key := saidShortfall{role: role, owner: strings.ToLower(strings.TrimSpace(owner)), grantShortfall: shortfall}
		m.mu.Lock()
		said := m.saidShortfalls[key]
		m.saidShortfalls[key] = true
		m.mu.Unlock()
		if said {
			continue
		}
		m.log.Warn(fmt.Sprintf(shortfallMessage, role, owner, shortfall.granting(),
			shortfall.permission, shortfall.asked, shortfall.minting(), shortfall.permission, shortfall.asked),
			"app", string(role), "owner", owner, "permission", shortfall.permission,
			"asked", shortfall.asked, "granted", shortfall.granted)
	}
}
