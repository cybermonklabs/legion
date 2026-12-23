package api

import (
	"fmt"
	"net/http"
	"regexp"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// StallStoppedRequest is `POST /legion/v1/stall/stopped`' body (entry 20261130090804,
// stall-stopped): a root architect's grant, and the typed facts of its stall watch stopping short
// of the step that would free a stuck tool call. ToolCallID and Tool name the call. Stop is which
// stop it was (stallStops), and Exits, for `exit-cap` alone, how many times the worker had ended
// itself. No field carries words of the architect's.
type StallStoppedRequest struct {
	GrantID    string `json:"grantId"`
	ToolCallID string `json:"toolCallId"`
	Tool       string `json:"tool"`
	Stop       string `json:"stop"`
	Exits      int    `json:"exits,omitempty"`
}

var stallStops = map[string]string{
	"evidence-unwritten":    "the evidence for the call was not written, so its process was not ended",
	"exit-count-unreadable": "its stall exit count could not be read, so its process was not ended",
	"exit-count-unwritable": "its stall exit count could not be written, so its process was not ended",
	"exit-cap":              "it has already ended itself %d times for a stuck call, which is its cap, so its process was not ended",
}

var (
	stallCallID   = regexp.MustCompile(`^[A-Za-z0-9_.:|-]{1,128}$`)
	stallCallPart = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
)

const stallStoppedSource = "stall-stopped"

func (s *server) stallStopped(w http.ResponseWriter, r *http.Request) {
	var req StallStoppedRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"toolCallId", req.ToolCallID}, field{"tool", req.Tool}, field{"stop", req.Stop}) {
		return
	}
	words, known := stallStops[req.Stop]
	if !known || (req.Stop == "exit-cap") != (req.Exits > 0) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_STALL_STOP",
			"stop must be evidence-unwritten, exit-count-unreadable, exit-count-unwritable or exit-cap, and exits is given for exit-cap alone")
		return
	}
	if !stallCallID.MatchString(req.ToolCallID) || !stallCallPart.MatchString(req.Tool) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_STALL_CALL", "toolCallId and tool are each 1 to 128 of A-Z a-z 0-9 _ . : -; toolCallId also allows |")
		return
	}
	grant, ok := s.architectGrant(w, r, req.GrantID)
	if !ok {
		return
	}
	recorded, owned, err := s.ownedIssue(r.Context(), grant.Issue, grant.Claim)
	if s.notOwned(w, r, recorded, owned, err) || s.notRecorded(w, r, recorded) {
		return
	}
	if req.Stop == "exit-cap" {
		words = fmt.Sprintf(words, req.Exits)
	}
	reason := fmt.Sprintf("the architect of %s has a `%s` call %s that its stall watch cannot recover from on its own: %s; "+
		"the evidence for the call is in that session's transcript", grant.Issue, req.Tool, req.ToolCallID, words)
	row, err := record.NewOutboxRow(grant.Issue, record.ControllerNotice{Kind: record.StallStoppedNotice,
		Role: claim.RoleArchitect, Reason: reason}, s.now().UTC())
	if err != nil {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_STALL_STOP", err.Error())
		return
	}
	report := string(grant.Claim) + ":" + req.ToolCallID + ":" + req.Stop
	if err := s.enqueueOnce(r.Context(), stallStoppedSource, report, row); err != nil {
		s.logRequestFailure(r, err, "api: queue a stopped stall watch's alert", "issue", grant.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "STALL_STOPPED_UNAVAILABLE", "could not queue the stopped stall watch's alert")
		return
	}
	s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, EmptyResponse{})
}
