package api

import (
	"net/http"
	"regexp"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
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

// stallStops is the closed set of watch failures the typed alert can report.
var stallStops = map[string]struct{}{
	"evidence-unwritten":    {},
	"exit-count-unreadable": {},
	"exit-count-unwritable": {},
	"exit-cap":              {},
}

// Tool call IDs can contain a pipe between provider-specific parts. Tool names cannot.
// Bound both fields so the alert carries identifiers, not free-form text.
var (
	stallCallID   = regexp.MustCompile(`^[A-Za-z0-9_.:|-]{1,128}$`)
	stallCallPart = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
)

// stallStoppedSource is the source a report is marked processed under (record.Store.MarkProcessed),
// as `<architect's claim>:<toolCallId>:<stop>`, so one stop of one call queues one alert however
// often it is reported.
const stallStoppedSource = "stall-stopped"

// stallStopped queues a root architect's stopped stall watch as an alert: one controller notice of
// kind stall-stopped on the architect's own issue (record.StallStoppedNotice), whose class is an
// alert, so the outbox delivers it to the daemon's alert route and never to the controller. An
// alert with no topic reaches no one and is logged as undelivered (alertline.ErrNoTopic).
// A repeat of the same claim, call and stop queues nothing and is answered
// the same, so a caller may send it again. Its text is the daemon's own, built from the report's
// typed fields. It takes an architect's grant alone (`403 ARCHITECT_REQUIRED`) whose claim is an
// architect of its own issue's tree now (`403 ISSUE_OUTSIDE_TREE`, `404 ISSUE_NOT_FOUND`), a known
// stop (`400 INVALID_STALL_STOP`) and a bounded call id and tool name (`400 INVALID_STALL_CALL`).
// The mark of the report and the notice are written in one transaction.
func (s *server) stallStopped(w http.ResponseWriter, r *http.Request) {
	var req StallStoppedRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"toolCallId", req.ToolCallID}, field{"tool", req.Tool}, field{"stop", req.Stop}) {
		return
	}
	_, known := stallStops[req.Stop]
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
	notice, err := record.ControllerNoticeOf(texts.StallStoppedRecord{
		NoticeHead: texts.NoticeHead{Kind: texts.StallStopped, Issue: grant.Issue},
		Role:       claim.RoleArchitect, CallTool: req.Tool, CallID: req.ToolCallID, Stop: req.Stop, Exits: req.Exits,
	})
	if err != nil {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_STALL_STOP", err.Error())
		return
	}
	row, err := record.NewOutboxRow(grant.Issue, notice, s.now().UTC())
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
