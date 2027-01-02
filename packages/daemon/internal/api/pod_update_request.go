package api

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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
	PodUpdateAdmissionConflict
	PodUpdateDiskIncompatible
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
	case PodUpdateAdmissionConflict:
		return http.StatusConflict, "POD_UPDATE_ADMISSION_CONFLICT"
	case PodUpdateDiskIncompatible:
		return http.StatusConflict, "POD_UPDATE_DISK_INCOMPATIBLE"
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
	grant, ok := s.redeem(w, r, req.GrantID)
	if !ok {
		return
	}
	if !grant.Controller {
		s.writeFailure(w, r, http.StatusForbidden, "CONTROLLER_REQUIRED", "a pod update requires a controller grant")
		return
	}
	if !s.ownDispatchIssue(req.Issue) {
		s.writeFailure(w, r, http.StatusNotFound, "NO_CLAIM", fmt.Sprintf(
			"%s is an issue of another project than this daemon's %s, so this daemon runs no claim and no pod of it",
			req.Issue, s.dispatchProject))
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
	answer, err := s.requestPodUpdate(r.Context(), req.Issue)
	var refused *PodUpdateRefused
	switch {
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
	s.log.Info("api: "+callerName(supervise.AskedByController)+" asked for the replacement of an issue's pod",
		"issue", req.Issue, "round", answer.Round, "opened", answer.Opened, "reasons", answer.Reasons, "status", http.StatusOK)
	s.writeAnswer(w, r, AnswerPodUpdate, http.StatusOK, answer)
}
