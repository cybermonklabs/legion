package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type PauseService interface {
	Pause(ctx context.Context, by store.PauseActor, reason string) (store.Pause, error)
	Resume(ctx context.Context, by store.PauseActor) (store.Pause, []record.PauseHeldRow, error)
	OpenPause(ctx context.Context) (store.Pause, bool, error)
	LastEndedPause(ctx context.Context) (store.Pause, bool, error)
	Paused() (int64, bool)
}

type ProjectPauseRequest struct {
	GrantID string `json:"grantId"`
	Reason  string `json:"reason"`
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
	Setting   string             `json:"setting,omitempty"`
	Pause     *PauseView         `json:"pause,omitempty"`
	LastPause *PauseView         `json:"lastPause,omitempty"`
	HeldPods  []PauseHeldPodView `json:"heldPods,omitempty"`
}

type PauseHeldPodView struct {
	Issue  string        `json:"issue"`
	Pause  int64         `json:"pause"`
	HeldAt time.Time     `json:"heldAt"`
	Claims []claim.Token `json:"claims"`
}

const projectPaused = "PROJECT_PAUSED"

func (s *server) projectPause(w http.ResponseWriter, r *http.Request) {
	var req ProjectPauseRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) {
		return
	}
	if by, ok := s.controllerActor(w, r, req.GrantID, "a pause of the project requires a controller grant"); ok {
		s.pauseProject(w, r, AnswerProjectPause, by, req.Reason)
	}
}

func (s *server) projectResume(w http.ResponseWriter, r *http.Request) {
	var req ProjectResumeRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) {
		return
	}
	if by, ok := s.controllerActor(w, r, req.GrantID, "a resume of the project requires a controller grant"); ok {
		s.resumeProject(w, r, AnswerProjectResume, by)
	}
}

func (s *server) operatorProjectPause(w http.ResponseWriter, r *http.Request) {
	var req OperatorPauseRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	s.pauseProject(w, r, answerUnparsed, store.PauseActor{Kind: store.PauseByOperator}, req.Reason)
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
	return controllerGrantActor(grant), true
}

func controllerGrantActor(grant credential.Grant) store.PauseActor {
	if grant.Operator {
		return store.PauseActor{Kind: store.PauseByOperator}
	}
	return store.PauseActor{Kind: store.PauseByController, Session: grant.Session}
}

func (s *server) pauseProject(w http.ResponseWriter, r *http.Request, answer AnswerID, by store.PauseActor, reason string) {
	if s.pause == nil {
		s.refuseWithoutPause(w, r, "pause")
		return
	}
	began, err := s.pause.Pause(r.Context(), by, reason)
	var (
		unavailable *pause.UnavailableError
		standing    *store.AlreadyPausedError
		releasing   *store.ProjectReleasingError
	)
	switch {
	case err == nil:
		s.writeAnswer(w, r, answer, http.StatusOK, ProjectPauseResponse{Pause: pauseViewOf(began)})
	case errors.Is(err, pause.ErrReasonRequired):
		s.writeFailure(w, r, http.StatusBadRequest, pause.CodeReasonRequired,
			"a pause needs a reason: say in reason why the project is paused; nothing was paused")
	case errors.As(err, &unavailable):
		s.writeAnswer(w, r, AnswerRefusal, http.StatusConflict, PauseFailure{
			Failure: Failure{Code: pause.CodeUnavailable, Error: unavailable.Error() + "; nothing was paused"},
			Setting: string(unavailable.Setting),
		})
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
			"project release %d runs (started %s, bound %s): it reads each pod's unpushed work through a running role and asks those roles to push it, and a pause would stop them, so the release would read their pods only through their launchers, with a narrower count, and delete them with nobody asked to push; nothing was paused and no role was stopped. Pause once the release has finished (legion project release reads it)",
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
	var notPaused *store.NotPausedError
	switch {
	case err == nil:
		s.writeAnswer(w, r, answer, http.StatusOK, ProjectResumeResponse{Pause: pauseViewOf(ended), Released: len(released)})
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

func (s *server) refuseWithoutPause(w http.ResponseWriter, r *http.Request, act string) {
	s.writeAnswer(w, r, AnswerRefusal, http.StatusConflict, PauseFailure{Failure: Failure{Code: pause.CodeUnavailable, Error: fmt.Sprintf(
		"this daemon cannot %s its project: it runs no workflow (legion.yaml names no dispatch_url), and a pause stops the project's roles and holds their work through the workflow's outbox; nothing changed",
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
