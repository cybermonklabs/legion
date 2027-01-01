package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type PauseService interface {
	Pause(ctx context.Context, by store.PauseActor, reason string) (store.Pause, error)
	PauseSuspendingRunning(ctx context.Context, by store.PauseActor, reason string) (store.Pause, error)
	Resume(ctx context.Context, by store.PauseActor) (store.Pause, []record.PauseHeldRow, error)
	OpenPause(ctx context.Context) (store.Pause, bool, error)
	LastEndedPause(ctx context.Context) (store.Pause, bool, error)
	Paused() (int64, bool)
}

type ProjectPauseRequest struct {
	GrantID        string `json:"grantId"`
	Reason         string `json:"reason"`
	SuspendRunning bool   `json:"suspendRunning"`
}

type ProjectResumeRequest struct {
	GrantID string `json:"grantId"`
}

type OperatorPauseRequest struct {
	Reason string `json:"reason"`
}

type PauseActorView struct {
	Kind    string `json:"kind"`
	Session string `json:"session,omitempty"`
}

type PauseView struct {
	ID      int64           `json:"id"`
	Since   time.Time       `json:"since"`
	By      PauseActorView  `json:"by"`
	Reason  string          `json:"reason"`
	EndedAt *time.Time      `json:"endedAt,omitempty"`
	EndedBy *PauseActorView `json:"endedBy,omitempty"`
}

type PausedView struct {
	ID      int64           `json:"id"`
	Since   time.Time       `json:"since"`
	By      PauseActorView  `json:"by"`
	Reason  string          `json:"reason"`
	WaitsOn []PauseStopView `json:"waitsOn"`
	Held    []PauseHeldView `json:"held"`
}

type PauseStopView struct {
	Claim   claim.Token `json:"claim"`
	Issue   string      `json:"issue"`
	Role    claim.Role  `json:"role"`
	AskedAt time.Time   `json:"askedAt"`
}

type PauseHeldView struct {
	ID            int64       `json:"id"`
	Kind          string      `json:"kind"`
	Issue         string      `json:"issue"`
	Claim         claim.Token `json:"claim,omitempty"`
	WaitedSeconds int64       `json:"waitedSeconds"`
}

type ProjectPauseResponse struct {
	Pause PauseView `json:"pause"`
}

type ProjectResumeResponse struct {
	Pause    PauseView `json:"pause"`
	Released int       `json:"released"`
}

type PauseFailure struct {
	Failure
	Pause     *PauseView `json:"pause,omitempty"`
	LastPause *PauseView `json:"lastPause,omitempty"`
}

const projectPaused = "PROJECT_PAUSED"

const (
	dispatchSettingsScope = "settings"
	settingsScopeRequired = "SETTINGS_SCOPE_REQUIRED"
	dispatchTokenRefused  = "DISPATCH_TOKEN_REFUSED"
	dispatchUnverified    = "DISPATCH_UNVERIFIED"
)

func (s *server) projectPause(w http.ResponseWriter, r *http.Request) {
	var req ProjectPauseRequest
	body, ok := s.readBodyBytes(w, r, &req, s.redeemIdentityCheck)
	if !ok {
		return
	}
	if by, ok := s.pauseActor(w, r, body, req.GrantID, "a pause of the project requires a controller grant"); ok {
		s.pauseProject(w, r, AnswerProjectPause, by, req.Reason, req.SuspendRunning)
	}
}

func (s *server) projectResume(w http.ResponseWriter, r *http.Request) {
	var req ProjectResumeRequest
	body, ok := s.readBodyBytes(w, r, &req, s.redeemIdentityCheck)
	if !ok {
		return
	}
	if by, ok := s.pauseActor(w, r, body, req.GrantID, "a resume of the project requires a controller grant"); ok {
		s.resumeProject(w, r, AnswerProjectResume, by)
	}
}

func (s *server) pauseActor(w http.ResponseWriter, r *http.Request, body []byte, grantID, refusal string) (store.PauseActor, bool) {
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !bearer || token == "" || namesGrant(body) {
		return s.controllerActor(w, r, grantID, refusal)
	}
	return s.settingsTokenActor(w, r, token)
}

func namesGrant(body []byte) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return true
	}
	for name := range fields {
		if strings.EqualFold(name, "grantId") {
			return true
		}
	}
	return false
}

func (s *server) settingsTokenActor(w http.ResponseWriter, r *http.Request, token string) (store.PauseActor, bool) {
	if s.dispatchURL == "" {
		s.log.Warn("api: refused a Dispatch token for the project's pause", "route", r.URL.Path, "reason", "no dispatch_url")
		s.writeFailure(w, r, http.StatusBadGateway, dispatchUnverified,
			"this daemon names no dispatch_url, so it cannot ask Dispatch whether the token holds the settings scope; nothing changed")
		return store.PauseActor{}, false
	}
	holder, err := dispatch.CallerOf(r.Context(), s.dispatchURL, DaemonAPIVersion(), token)
	var refusal *dispatch.Error
	switch {
	case errors.As(err, &refusal) && (refusal.Status == http.StatusUnauthorized || refusal.Status == http.StatusForbidden):
		s.log.Warn("api: refused a Dispatch token for the project's pause", "route", r.URL.Path, "reason", "Dispatch refused the token")
		s.writeFailure(w, r, http.StatusForbidden, dispatchTokenRefused, fmt.Sprintf(
			"Dispatch refused the token (%s); nothing changed", dispatch.ReadFailureDetail(err)))
	case err != nil:
		s.log.Warn("api: refused a Dispatch token for the project's pause", "route", r.URL.Path, "reason", "Dispatch did not verify the token",
			"detail", dispatch.ReadFailureDetail(err))
		s.writeFailure(w, r, http.StatusBadGateway, dispatchUnverified, fmt.Sprintf(
			"Dispatch did not verify the token (%s); nothing changed", dispatch.ReadFailureDetail(err)))
	case !slices.Contains(holder.Scopes, dispatchSettingsScope):
		s.log.Warn("api: refused a Dispatch token for the project's pause", "route", r.URL.Path, "reason", "no settings scope")
		s.writeFailure(w, r, http.StatusForbidden, settingsScopeRequired,
			"Dispatch says the token does not hold the settings scope; nothing changed")
	case holder.ProjectLost || holder.Project != nil && *holder.Project != s.dispatchProject:
		s.log.Warn("api: refused a Dispatch token for the project's pause", "route", r.URL.Path, "reason", "another project")
		s.writeFailure(w, r, http.StatusForbidden, settingsScopeRequired, fmt.Sprintf(
			"Dispatch says the token is limited to a project other than this daemon's project %s, or was held to a project and lost it; nothing changed", s.dispatchProject))
	default:
		s.log.Info("api: a Dispatch token with the settings scope acts on the project's pause", "route", r.URL.Path)
		return store.PauseActor{Kind: store.PauseByOperator}, true
	}
	return store.PauseActor{}, false
}

func (s *server) operatorProjectPause(w http.ResponseWriter, r *http.Request) {
	var req OperatorPauseRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	s.pauseProject(w, r, answerUnparsed, store.PauseActor{Kind: store.PauseByOperator}, req.Reason, false)
}

func (s *server) operatorProjectResume(w http.ResponseWriter, r *http.Request) {
	var req struct{}
	if !s.readOptionalBody(w, r, &req) {
		return
	}
	s.resumeProject(w, r, answerUnparsed, store.PauseActor{Kind: store.PauseByOperator})
}

func (s *server) controllerActor(w http.ResponseWriter, r *http.Request, grantID, refusal string) (store.PauseActor, bool) {
	if !s.requireFailureFields(w, r, field{"grantId", grantID}) {
		return store.PauseActor{}, false
	}
	grant, ok := s.redeem(w, r, grantID)
	if !ok {
		return store.PauseActor{}, false
	}
	if !grant.Controller {
		s.writeFailure(w, r, http.StatusForbidden, "CONTROLLER_REQUIRED", refusal)
		return store.PauseActor{}, false
	}
	if grant.Operator {
		return store.PauseActor{Kind: store.PauseByOperator}, true
	}
	return store.PauseActor{Kind: store.PauseByController, Session: grant.Session}, true
}

func (s *server) pauseProject(w http.ResponseWriter, r *http.Request, answer AnswerID, by store.PauseActor, reason string, suspendRunning bool) {
	if s.pause == nil {
		s.refuseWithoutPause(w, r, "pause")
		return
	}
	begin := s.pause.Pause
	if suspendRunning {
		begin = s.pause.PauseSuspendingRunning
	}
	began, err := begin(r.Context(), by, reason)
	var (
		standing  *store.AlreadyPausedError
		releasing *store.ProjectReleasingError
		sandboxes *pause.SandboxesError
	)
	switch {
	case err == nil:
		s.writeAnswer(w, r, answer, http.StatusOK, ProjectPauseResponse{Pause: pauseViewOf(began)})
	case errors.As(err, &sandboxes):
		s.writeSandboxesFailure(w, r, sandboxes, pause.CodeSandboxesNotSuspended)
	case errors.Is(err, pause.ErrReasonRequired):
		s.writeFailure(w, r, http.StatusBadRequest, pause.CodeReasonRequired,
			"a pause needs a reason: say in reason why the project is paused; nothing was paused")
	case errors.As(err, &standing):
		view := pauseViewOf(standing.Standing)
		s.writeAnswer(w, r, AnswerRefusal, http.StatusConflict, PauseFailure{
			Failure: Failure{Code: pause.CodeAlreadyPaused, Error: fmt.Sprintf(
				"the project is already paused (%s); this pause changed nothing", describePause(standing.Standing))},
			Pause: &view,
		})
	case errors.As(err, &releasing):
		release := releasing.Release
		s.log.Info("api: refused a pause: a project release runs", "release", release.ID, "by", string(by.Kind), "by_session", by.Session)
		s.writeFailure(w, r, http.StatusConflict, pause.CodeReleasing, fmt.Sprintf(
			"project release %d runs (started %s, bound %s). Pause once the release has finished (legion project release reads it)",
			release.ID, release.StartedAt.UTC().Format(time.RFC3339), release.BoundAt.UTC().Format(time.RFC3339)))
	default:
		s.logRequestFailure(r, err, "api: the project's pause failed", "by", string(by.Kind), "by_session", by.Session)
		s.writeFailure(w, r, http.StatusInternalServerError, "PAUSE_FAILED", "the project's pause failed: "+err.Error())
	}
}

func (s *server) resumeProject(w http.ResponseWriter, r *http.Request, answer AnswerID, by store.PauseActor) {
	if s.pause == nil {
		s.refuseWithoutPause(w, r, "resume")
		return
	}
	ended, released, err := s.pause.Resume(r.Context(), by)
	var (
		notPaused *store.NotPausedError
		sandboxes *pause.SandboxesError
	)
	switch {
	case err == nil:
		s.writeAnswer(w, r, answer, http.StatusOK, ProjectResumeResponse{Pause: pauseViewOf(ended), Released: len(released)})
	case errors.As(err, &sandboxes):
		s.writeSandboxesFailure(w, r, sandboxes, pause.CodeSandboxesNotRestored)
	case errors.As(err, &notPaused):
		body := PauseFailure{Failure: Failure{Code: pause.CodeNotPaused,
			Error: "the project is not paused, and no pause of it has ended; this resume changed nothing"}}
		last, found, err := s.pause.LastEndedPause(r.Context())
		switch {
		case err != nil:
			s.logRequestFailure(r, err, "api: read the project's last pause for a refused resume")
			body.Error = "the project is not paused; this resume changed nothing"
		case found:
			view := pauseViewOf(last)
			body.LastPause = &view
			body.Error = fmt.Sprintf("the project is not paused: its last pause (%s) ended %s by %s; this resume changed nothing",
				describePause(last), last.EndedAt.UTC().Format(time.RFC3339), describeActor(last.EndedBy))
		}
		s.writeAnswer(w, r, AnswerRefusal, http.StatusConflict, body)
	default:
		s.logRequestFailure(r, err, "api: the project's resume failed", "by", string(by.Kind), "by_session", by.Session)
		s.writeFailure(w, r, http.StatusInternalServerError, "RESUME_FAILED", "the project's resume failed: "+err.Error())
	}
}

func (s *server) writeSandboxesFailure(w http.ResponseWriter, r *http.Request, failed *pause.SandboxesError, code string) {
	s.logRequestFailure(r, failed, "api: the pause's Sandboxes failed", "pause", failed.Pause.ID)
	view := pauseViewOf(failed.Pause)
	s.writeAnswer(w, r, AnswerRefusal, http.StatusBadGateway, PauseFailure{
		Failure: Failure{Code: code, Error: failed.Error()},
		Pause:   &view,
	})
}

func (s *server) refuseWithoutPause(w http.ResponseWriter, r *http.Request, act string) {
	s.writeAnswer(w, r, AnswerRefusal, http.StatusConflict, PauseFailure{Failure: Failure{Code: pause.CodeUnavailable, Error: fmt.Sprintf(
		"this daemon cannot %s its project: it runs no workflow (legion.yaml names no dispatch_url), and the workflow's outbox holds task delivery during a pause",
		act)}})
}

func PauseStateTx(ctx context.Context, tx pgx.Tx, project string, now time.Time) (*PausedView, *PauseView, error) {
	p, found, err := store.OpenOrLastPauseTx(ctx, tx, project)
	if err != nil || !found {
		return nil, nil, err
	}
	if p.Ended() {
		view := pauseViewOf(p)
		return nil, &view, nil
	}
	stops, err := store.OpenPauseStopsTx(ctx, tx, p.ID)
	if err != nil {
		return nil, nil, err
	}
	held, err := record.NewStore().PauseHeldRows(ctx, tx, project, now)
	if err != nil {
		return nil, nil, err
	}
	return pausedViewOf(p, stops, held), nil, nil
}

func pauseActorViewOf(a store.PauseActor) PauseActorView {
	return PauseActorView{Kind: string(a.Kind), Session: a.Session}
}

func pauseViewOf(p store.Pause) PauseView {
	view := PauseView{ID: p.ID, Since: p.Since.UTC(), By: pauseActorViewOf(p.By), Reason: p.Reason}
	if p.Ended() {
		endedAt, endedBy := p.EndedAt.UTC(), pauseActorViewOf(p.EndedBy)
		view.EndedAt, view.EndedBy = &endedAt, &endedBy
	}
	return view
}

func pausedViewOf(open store.Pause, stops []store.PauseStop, held []record.PauseHeldRow) *PausedView {
	view := &PausedView{ID: open.ID, Since: open.Since.UTC(), By: pauseActorViewOf(open.By), Reason: open.Reason,
		WaitsOn: make([]PauseStopView, len(stops)), Held: make([]PauseHeldView, len(held))}
	for i, stop := range stops {
		view.WaitsOn[i] = PauseStopView{Claim: stop.Claim, Issue: stop.Issue, Role: stop.Role, AskedAt: stop.AskedAt.UTC()}
	}
	for i, row := range held {
		view.Held[i] = PauseHeldView{ID: row.ID, Kind: string(row.Kind), Issue: row.Issue, Claim: row.Claim,
			WaitedSeconds: row.WaitedSeconds}
	}
	return view
}

func describePause(p store.Pause) string {
	return fmt.Sprintf("pause %d, by %s since %s: %s", p.ID, describeActor(p.By), p.Since.UTC().Format(time.RFC3339), p.Reason)
}

func describeActor(a store.PauseActor) string {
	if a.Kind == store.PauseByController {
		return "the controller (session " + a.Session + ")"
	}
	return "the " + string(a.Kind)
}
