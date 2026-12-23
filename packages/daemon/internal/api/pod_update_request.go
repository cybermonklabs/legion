package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type PodUpdateRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
}

type PodUpdateResponse struct {
	Round   string `json:"round"`
	Reasons string `json:"reasons"`
	Opened  bool   `json:"opened"`
}

type PodUpdateRefusal int

const (
	PodUpdateNoClaim PodUpdateRefusal = iota + 1
	PodUpdateNoPod
	PodUpdatePodChanging
	PodUpdateLimited
	PodUpdateNotRecorded
	PodUpdateBusy
	PodUpdatePauseHeld
)

type PodUpdateRefused struct {
	Refusal    PodUpdateRefusal
	Message    string
	RetryAfter time.Duration
}

func (r *PodUpdateRefused) Error() string { return r.Message }

func podUpdateRefusal(refusal PodUpdateRefusal) (int, string) {
	switch refusal {
	case PodUpdateNoClaim:
		return http.StatusNotFound, "NO_CLAIM"
	case PodUpdateNoPod:
		return http.StatusNotFound, "NO_POD"
	case PodUpdatePodChanging:
		return http.StatusConflict, "POD_CHANGING"
	case PodUpdateLimited:
		return http.StatusConflict, "POD_UPDATE_LIMITED"
	case PodUpdateNotRecorded:
		return http.StatusServiceUnavailable, "POD_UPDATE_NOT_RECORDED"
	case PodUpdateBusy:
		return http.StatusServiceUnavailable, "POD_UPDATE_BUSY"
	case PodUpdatePauseHeld:
		return http.StatusConflict, "POD_HELD_BY_PAUSE"
	default:
		return http.StatusInternalServerError, "POD_UPDATE_FAILED"
	}
}

func (s *server) issuePodUpdate(w http.ResponseWriter, r *http.Request) {
	var req PodUpdateRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"issue", req.Issue}) {
		return
	}
	if !claim.IsIssueKey(req.Issue) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue must be a Dispatch issue key")
		return
	}
	actor, ok := s.podActorOf(w, r, req.GrantID,
		"a pod update requires a controller grant or the grant of the architect that owns the issue")
	if !ok {
		return
	}
	if !s.ownDispatchIssue(req.Issue) {
		s.writeFailure(w, r, http.StatusNotFound, "NO_CLAIM", fmt.Sprintf(
			"%s is an issue of another project than this daemon's %s, so this daemon runs no claim and no pod of it",
			req.Issue, s.dispatchProject))
		return
	}
	if !s.podOwner(w, r, actor, req.Issue, "asks for the replacement of the pod", " Nothing was opened.") {
		return
	}
	if s.stopped(w, r, "the pod update of "+req.Issue) || s.releaseRefused(w, r, "the pod update of "+req.Issue) {
		return
	}
	if s.refusedForPause(w, r, "the pod update", req.Issue,
		"a paused project opens no update round, which would ask each role of the issue's pod for a turn and could then replace the pod the pause keeps for the roles it stopped",
		"issue", req.Issue) {
		return
	}
	if s.requestPodUpdate == nil {
		s.writeFailure(w, r, http.StatusNotFound, "NO_POD", "this daemon runs no pod update rounds, so it replaces no pod")
		return
	}
	answer, err := s.requestPodUpdate(r.Context(), req.Issue, actor.architect)
	var ownerRefused *record.ArchitectActRefused
	var refused *PodUpdateRefused
	switch {
	case errors.As(err, &ownerRefused):
		s.refusePodOwner(w, r, actor.architect, req.Issue, "asks for the replacement of the pod", " Nothing was opened.", ownerRefused)
		return
	case errors.As(err, &refused):
		status, code := podUpdateRefusal(refused.Refusal)
		if refused.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(refused.RetryAfter.Seconds()))))
		}
		s.writeFailure(w, r, status, code, refused.Message)
		return
	case err != nil:
		s.logRequestFailure(r, err, "api: open the update round of an issue's pod", "issue", req.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "POD_UPDATE_FAILED", err.Error())
		return
	}
	if actor.architect != "" {
		s.log.Info("api: the architect that owns the issue asked for the replacement of an issue's pod", "architect", actor.architect,
			"issue", req.Issue, "round", answer.Round, "opened", answer.Opened, "reasons", answer.Reasons, "status", http.StatusOK)
	} else {
		s.log.Info("api: "+callerName(supervise.SuspendedByController)+" asked for the replacement of an issue's pod",
			"issue", req.Issue, "round", answer.Round, "opened", answer.Opened, "reasons", answer.Reasons, "status", http.StatusOK)
	}
	s.writeAnswer(w, r, AnswerPodUpdate, http.StatusOK, answer)
}

type podActor struct {
	by        store.PauseActor
	architect claim.Token
}

const (
	controllerOrArchitectRequired = "CONTROLLER_OR_ARCHITECT_REQUIRED"
	issueNotOwned                 = "ISSUE_NOT_OWNED"
)

func (s *server) podActorOf(w http.ResponseWriter, r *http.Request, grantID, refusal string) (podActor, bool) {
	grant, ok := s.redeem(w, r, grantID)
	if !ok {
		return podActor{}, false
	}
	return s.actorOfGrant(w, r, grant, refusal)
}

func (s *server) actorOfGrant(w http.ResponseWriter, r *http.Request, grant credential.Grant, refusal string) (podActor, bool) {
	if grant.Controller {
		return podActor{by: controllerGrantActor(grant)}, true
	}
	if grant.Role != claim.RoleArchitect {
		s.writeFailure(w, r, http.StatusForbidden, controllerOrArchitectRequired, refusal)
		return podActor{}, false
	}
	machine, supervised := s.supervisor.Machine(grant.Claim)
	if !supervised {
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
		return podActor{}, false
	}
	return podActor{by: store.PauseActor{Kind: store.PodReleaseByArchitect, Session: machine.Claim().Session}, architect: grant.Claim}, true
}

func (s *server) podOwner(w http.ResponseWriter, r *http.Request, actor podActor, issue, act, nothing string) bool {
	if actor.architect == "" {
		return true
	}
	recorded, owner, err := s.issueOwner(r.Context(), issue)
	if err == nil && recorded && owner == actor.architect {
		return true
	}
	s.refusePodOwner(w, r, actor.architect, issue, act, nothing, &record.ArchitectActRefused{Recorded: recorded, Owner: owner, Cause: err})
	return false
}

func (s *server) refusePodOwner(w http.ResponseWriter, r *http.Request, architect claim.Token, issue, act, nothing string, refused *record.ArchitectActRefused) {
	switch {
	case refused.Cause != nil:
		s.logRequestFailure(r, refused.Cause, "api: read the architect that owns an issue", "issue", issue, "architect", architect)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "The daemon could not read the architect that owns "+issue+"."+nothing)
	case !refused.Recorded:
		s.writeFailure(w, r, http.StatusNotFound, "ISSUE_NOT_FOUND", "The daemon has no record of "+issue+"."+nothing)
	default:
		s.writeFailure(w, r, http.StatusForbidden, issueNotOwned, fmt.Sprintf(
			"You do not own %s now: the architect that owns it is %s. An architect %s of its own issue only.%s", issue, refused.Owner, act, nothing))
	}
	s.log.Info("api: refused an architect's act on an issue it does not own", "issue", issue, "architect", architect,
		"owner", refused.Owner, "recorded", refused.Recorded)
}

func (s *server) issueOwner(ctx context.Context, issue string) (recorded bool, owner claim.Token, err error) {
	if s.pool == nil || s.records == nil {
		return false, "", errors.New("record dependencies are unavailable")
	}
	err = store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		recorded, owner, err = record.IssueArchitect(ctx, s.records, tx, s.project, issue)
		return err
	})
	return recorded, owner, err
}
