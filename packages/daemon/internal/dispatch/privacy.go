package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// PrivacyState is the project's placement state, as Dispatch reads it on each request.
type PrivacyState string

const (
	PrivacyPublic  PrivacyState = "public"
	PrivacyClosing PrivacyState = "closing"
	PrivacyPrivate PrivacyState = "private"
)

// Privacy is one successful state read. RouteNotServed is only the v2 router's 404 NO_ROUTE:
// that server predates private projects and refuses every switch to private. Other refusals and
// malformed answers are errors, never public. The timestamps and confirmations stay together so
// a fence from a previous transition cannot open the current one's hold.
//
// AdmittedRepositories is the answer's admitted_repositories, each admitted name with the GitHub id
// Dispatch verified for it, a name standing twice after a reuse. Dispatch gives the key for a
// closing or private project alone, `[]` when it admitted none, so nil is an answer without the
// key: a public project's, or one from a Dispatch older than the key, whose admitted set is unread.
type Privacy struct {
	Project              string                      `json:"project"`
	State                PrivacyState                `json:"state"`
	ClosingSince         *time.Time                  `json:"closing_since"`
	Confirmations        []PrivacyConfirmation       `json:"confirmations"`
	PublicSince          *time.Time                  `json:"public_since"`
	ReturnConfirmations  []PrivacyReturnConfirmation `json:"return_confirmations"`
	AdmittedRepositories []AdmittedRepository        `json:"admitted_repositories"`
	RouteNotServed       bool                        `json:"-"`
}

// AdmittedRepository is one entry of admitted_repositories: an `owner/name` and the GitHub id of
// the repository Dispatch admitted under it.
type AdmittedRepository struct {
	Repository   string `json:"repository"`
	RepositoryID int64  `json:"repository_id"`
}

type PrivacyConfirmation struct {
	Stopper      string    `json:"stopper"`
	ClosingSince time.Time `json:"closing_since"`
	ConfirmedAt  time.Time `json:"confirmed_at"`
}

type PrivacyReturnConfirmation struct {
	Stopper     string    `json:"stopper"`
	PublicSince time.Time `json:"public_since"`
	ConfirmedAt time.Time `json:"confirmed_at"`
}

// PublicReady says whether a public pod may open a public session-store connection: there is no
// return to finish, or the store fence has confirmed precisely the public state read.
func (p Privacy) PublicReady() bool {
	if p.State != PrivacyPublic {
		return false
	}
	if p.PublicSince == nil {
		return true
	}
	for _, confirmation := range p.ReturnConfirmations {
		if confirmation.Stopper == "store-fence" && confirmation.PublicSince.Equal(*p.PublicSince) {
			return true
		}
	}
	return false
}

// PrivateReady says whether the store fence permits private work for this closing state.
func (p Privacy) PrivateReady() bool {
	if p.State == PrivacyPrivate {
		return true
	}
	if p.State != PrivacyClosing || p.ClosingSince == nil {
		return false
	}
	for _, confirmation := range p.Confirmations {
		if confirmation.Stopper == "store-fence" && confirmation.ClosingSince.Equal(*p.ClosingSince) {
			return true
		}
	}
	return false
}

// ProjectPrivacy uses the daemon's own transport, not a role's or a transition credential. Only
// the v2 router's NO_ROUTE is old-server public; a hidden or missing project, an outage, an
// unknown state and a malformed answer all fail closed. Client remains the workflow's narrow
// surface: privacy readers depend on this method alone rather than widening every workflow fake.
func (c *HTTPClient) ProjectPrivacy(ctx context.Context, project string) (Privacy, error) {
	path := "/api/v2/projects/" + url.PathEscape(project) + "/privacy"
	payload, err := c.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		var refusal *Error
		if errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == "NO_ROUTE" {
			return Privacy{Project: project, State: PrivacyPublic, RouteNotServed: true}, nil
		}
		return Privacy{}, err
	}
	// Raw timestamp fields distinguish a missing member from an explicit null. In particular,
	// losing public_since must not turn a pending return into an ordinary public project.
	var answer struct {
		Project              string                       `json:"project"`
		State                PrivacyState                 `json:"state"`
		ClosingSince         json.RawMessage              `json:"closing_since"`
		Confirmations        *[]PrivacyConfirmation       `json:"confirmations"`
		PublicSince          json.RawMessage              `json:"public_since"`
		ReturnConfirmations  *[]PrivacyReturnConfirmation `json:"return_confirmations"`
		AdmittedRepositories *[]AdmittedRepository        `json:"admitted_repositories"`
	}
	if err := json.Unmarshal(payload, &answer); err != nil {
		return Privacy{}, fmt.Errorf("decode Dispatch privacy response: %w", err)
	}
	if answer.Project != project {
		return Privacy{}, errors.New("Dispatch privacy response names another project or no project")
	}
	switch answer.State {
	case PrivacyPublic, PrivacyClosing, PrivacyPrivate:
	default:
		return Privacy{}, errors.New("Dispatch privacy response names no known state")
	}
	if len(answer.ClosingSince) == 0 || len(answer.PublicSince) == 0 || answer.Confirmations == nil || answer.ReturnConfirmations == nil {
		return Privacy{}, errors.New("Dispatch privacy response omits transition fields")
	}
	p := Privacy{Project: answer.Project, State: answer.State, Confirmations: *answer.Confirmations, ReturnConfirmations: *answer.ReturnConfirmations}
	if answer.AdmittedRepositories != nil {
		p.AdmittedRepositories = *answer.AdmittedRepositories
	}
	if err := json.Unmarshal(answer.ClosingSince, &p.ClosingSince); err != nil {
		return Privacy{}, fmt.Errorf("decode Dispatch privacy closing_since: %w", err)
	}
	if err := json.Unmarshal(answer.PublicSince, &p.PublicSince); err != nil {
		return Privacy{}, fmt.Errorf("decode Dispatch privacy public_since: %w", err)
	}
	if p.State == PrivacyClosing && (p.ClosingSince == nil || p.ClosingSince.IsZero()) {
		return Privacy{}, errors.New("Dispatch closing privacy response has no closing_since")
	}
	for _, confirmation := range p.Confirmations {
		if confirmation.Stopper == "" || confirmation.ClosingSince.IsZero() || confirmation.ConfirmedAt.IsZero() {
			return Privacy{}, errors.New("Dispatch privacy response has a malformed closing confirmation")
		}
	}
	for _, confirmation := range p.ReturnConfirmations {
		if confirmation.Stopper == "" || confirmation.PublicSince.IsZero() || confirmation.ConfirmedAt.IsZero() {
			return Privacy{}, errors.New("Dispatch privacy response has a malformed return confirmation")
		}
	}
	// An entry with no name or no positive id admits nothing Dispatch verified, so the answer is
	// malformed and fails the read, as a malformed confirmation does.
	for _, admitted := range p.AdmittedRepositories {
		if admitted.Repository == "" || admitted.RepositoryID <= 0 {
			return Privacy{}, errors.New("Dispatch privacy response has a malformed admitted repository")
		}
	}
	return p, nil
}

// ConfirmClosing confirms only the closing state the daemon actually read. Dispatch proves the
// daemon from its own broker credential; this route carries no caller-supplied actor.
func (c *HTTPClient) ConfirmClosing(ctx context.Context, project string, closingSince time.Time) error {
	return c.request(ctx, http.MethodPut, "/api/v2/projects/"+url.PathEscape(project)+"/privacy/confirmations/daemon", struct {
		ClosingSince time.Time `json:"closing_since"`
	}{ClosingSince: closingSince}, nil)
}

// ConfirmReturn names precisely the public transition whose private writers have drained.
func (c *HTTPClient) ConfirmReturn(ctx context.Context, project string, publicSince time.Time) error {
	return c.request(ctx, http.MethodPut, "/api/v2/projects/"+url.PathEscape(project)+"/privacy/return-confirmations/daemon", struct {
		PublicSince time.Time `json:"public_since"`
	}{PublicSince: publicSince}, nil)
}
