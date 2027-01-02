package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const (
	issuePodDeletePath          = "/legion/v1/issues/pod-delete"
	AnswerPodDelete    AnswerID = "pod-delete"
)

// PodDeleteRequest names the issue whose pod the controller asks the daemon to end, and why.
type PodDeleteRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
	Reason  string `json:"reason"`
}

// PodDeleteResponse names the pod that was ended. Pod is empty when only the stop of the issue ended, because
// the issue had no pod. TriesGoOn says that the daemon had stopped starting the pod and tries again. Paused says
// that the project is paused, so the issue's agents start after the resume.
type PodDeleteResponse struct {
	Pod       string `json:"pod"`
	TriesGoOn bool   `json:"triesGoOn"`
	Paused    bool   `json:"paused"`
}

func (s *server) deleteIssuePod(w http.ResponseWriter, r *http.Request) {
	var req PodDeleteRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"issue", req.Issue}, field{"reason", req.Reason}) {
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
		s.writeFailure(w, r, http.StatusForbidden, "CONTROLLER_REQUIRED", "the delete of a pod requires a controller grant")
		return
	}
	if !s.ownDispatchIssue(req.Issue) {
		s.writeFailure(w, r, http.StatusNotFound, "NO_POD", fmt.Sprintf(
			"%s is an issue of another project than this daemon's %s, so this daemon runs no pod of it", req.Issue, s.dispatchProject))
		return
	}
	if s.stopped(w, r, "the delete of the pod of "+req.Issue) || s.releaseRefused(w, r, "the delete of the pod of "+req.Issue) {
		return
	}
	if s.deletePodOf == nil {
		s.writeFailure(w, r, http.StatusNotFound, "NO_POD", "this daemon runs its agents in no pod; to start one again, stop it and retry it")
		return
	}
	pod, err := s.deletePodOf(r.Context(), req.Issue, "the project's controller deleted the pod: "+req.Reason)
	switch {
	case errors.Is(err, runtime.ErrTurnBusy):
		s.writeFailure(w, r, http.StatusConflict, "POD_CHANGING", "a start or a replacement of the pod of "+req.Issue+
			" is at work, and nothing was deleted; ask again when it has ended")
		return
	case err != nil:
		s.logRequestFailure(r, err, "api: delete an issue's pod", "issue", req.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "POD_DELETE_FAILED", err.Error())
		return
	}
	// The stop ends last: a start that it let through before would find the old pod.
	goOn, err := s.letPodTriesGoOn(r.Context(), req.Issue, supervise.AskedByController)
	if err != nil {
		s.logRequestFailure(r, err, "api: let the tries to start a deleted pod go on", "issue", req.Issue, "pod", pod)
		s.writeFailure(w, r, http.StatusInternalServerError, "RETRY_FAILED", fmt.Sprintf(
			"the pod is deleted, and whether the daemon starts a new one is not known; retry the issue: %v", err))
		return
	}
	if pod == "" && len(goOn) == 0 {
		s.writeFailure(w, r, http.StatusNotFound, "NO_POD", req.Issue+" has no pod, or its pod is ending already, and the daemon has not stopped starting it")
		return
	}
	answer := PodDeleteResponse{Pod: pod, TriesGoOn: len(goOn) != 0}
	if s.pause != nil {
		_, answer.Paused = s.pause.Paused()
	}
	s.log.Info("api: "+callerName(supervise.AskedByController)+" deleted an issue's pod",
		"issue", req.Issue, "pod", pod, "reason", req.Reason, "triesGoOn", answer.TriesGoOn, "paused", answer.Paused)
	s.writeAnswer(w, r, AnswerPodDelete, http.StatusOK, answer)
}
