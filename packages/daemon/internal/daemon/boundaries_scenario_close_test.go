package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const unfinishedChildCancelReason = "The parent stops this child's work: none of it is to be delivered."

type unfinishedChildCloseRead struct {
	State          string  `json:"state"`
	Disposition    *string `json:"disposition"`
	CloseRequestID *string `json:"close_request_id"`
	Blockers       []struct {
		Rule string   `json:"rule"`
		Keys []string `json:"keys"`
	} `json:"blockers"`
	Request *unfinishedChildCloseRecord `json:"request"`
}

type unfinishedChildCloseRecord struct {
	RequestID string       `json:"request_id"`
	Actor     scratchActor `json:"actor"`
	Outcome   string       `json:"outcome"`
	Code      *string      `json:"code"`
	Reason    string       `json:"reason"`
}

type unfinishedChildCloseMark struct {
	Disposition string       `json:"disposition"`
	Reason      string       `json:"reason"`
	RequestID   string       `json:"request_id"`
	Actor       scratchActor `json:"actor"`
}

type unfinishedChildEvidence struct {
	issue           scratchIssue
	closes          []unfinishedChildCloseMark
	read            unfinishedChildCloseRead
	verifiedCloses  int
	passes          int
	delegatedResult json.RawMessage
}

type unfinishedChildCloseAnswer struct {
	requestID string
	status    int
	answer    []byte
}

func (s *boundariesRun) closeUnfinishedChild(t *testing.T) {
	architect := s.architect.session
	s.requireManagingArchitect(t, architect)
	before := s.childCloseEvidence(t)
	if before.issue.Status == "done" || len(before.closes) != 0 || before.read.State != "open" || len(before.read.Blockers) == 0 {
		t.Fatalf("premise: %s stands %s with close events %+v and close read %+v, want it open with a blocker of its verified close",
			s.child, before.issue.Status, before.closes, before.read)
	}
	s.requireNoChildDelivery(t, "before any close request", before)

	asArchitect := func(method, path string, body any) (int, []byte) {
		return s.as(t, architect, s.project, method, path, body)
	}
	refused := s.requestChildClose(t, "", asArchitect)
	if refused.status != http.StatusForbidden || refusalCode(refused.answer) != "CLOSE_CALLER_FORBIDDEN" {
		t.Fatalf("the managing architect's close of the unfinished child %s without a reason answered %d %s, want 403 CLOSE_CALLER_FORBIDDEN",
			s.child, refused.status, answerNote(refused.answer))
	}
	afterReasonless := s.childCloseEvidence(t)
	s.requireChildOpenAsBefore(t, "after the managing architect's close without a reason", before, afterReasonless)
	if afterReasonless.read.Request != nil && afterReasonless.read.Request.RequestID == refused.requestID {
		t.Fatalf("the refused close of %s without a reason recorded the close request %+v, want none", s.child, afterReasonless.read.Request)
	}

	asPerson := func(method, path string, body any) (int, []byte) { return s.person(t, method, path, body) }
	held := s.requestChildClose(t, "", asPerson)
	heldCode := refusalCode(held.answer)
	if held.status != http.StatusConflict || !slices.Contains([]string{"CLOSE_DELIVERY_MISSING", "CLOSE_CHECK_PENDING", "CLOSE_CHECK_FAILED"}, heldCode) {
		t.Fatalf("a person's verified close of the unfinished child %s answered %d %s, want 409 for its missing delivery or unpassed check",
			s.child, held.status, answerNote(held.answer))
	}
	afterHeld := s.childCloseEvidence(t)
	s.requireChildOpenAsBefore(t, "after a person's verified close", before, afterHeld)
	if request := afterHeld.read.Request; request == nil || request.RequestID != held.requestID || request.Outcome != "refused" ||
		request.Code == nil || *request.Code != heldCode || request.Actor.ID != boundariesPerson {
		t.Fatalf("after a person's verified close %s reads the close request %+v, want the person's request %s refused with %s",
			s.child, afterHeld.read.Request, held.requestID, heldCode)
	}

	cancelled := s.requestChildClose(t, unfinishedChildCancelReason, asArchitect)
	var record unfinishedChildCloseRecord
	if err := json.Unmarshal(cancelled.answer, &record); err != nil || cancelled.status != http.StatusOK || record.Outcome != "closed" ||
		record.RequestID != cancelled.requestID || record.Reason != unfinishedChildCancelReason || record.Actor != (scratchActor{Kind: "session", ID: architect}) {
		t.Fatalf("the managing architect's close of %s with a reason answered %d %s, want 200 closed for request %s by session %s with its reason",
			s.child, cancelled.status, answerNote(cancelled.answer), cancelled.requestID, architect)
	}
	after := s.childCloseEvidence(t)
	if after.issue.Status != "done" || after.issue.Parent == nil || *after.issue.Parent != s.root {
		t.Fatalf("after its cancellation %s stands %s under %v, want done under %s", s.child, after.issue.Status, after.issue.Parent, s.root)
	}
	if len(after.closes) != 1 || after.closes[0].Disposition != "cancelled" || after.closes[0].Reason != unfinishedChildCancelReason ||
		after.closes[0].RequestID != cancelled.requestID || after.closes[0].Actor.ID != architect {
		t.Fatalf("after its cancellation %s holds the close events %+v, want one cancelled close by %s for request %s with its reason",
			s.child, after.closes, architect, cancelled.requestID)
	}
	read := after.read
	if read.State != "closed" || read.Disposition == nil || *read.Disposition != "cancelled" ||
		read.CloseRequestID == nil || *read.CloseRequestID != cancelled.requestID ||
		read.Request == nil || read.Request.Outcome != "closed" || read.Request.Reason != unfinishedChildCancelReason {
		t.Fatalf("after its cancellation the close read of %s is %+v, want closed as a cancellation by request %s that keeps its reason",
			s.child, read, cancelled.requestID)
	}
	s.requireNoChildDelivery(t, "after its cancellation", after)
}

func (s *boundariesRun) requireManagingArchitect(t *testing.T, architect string) {
	t.Helper()
	var set struct {
		Holders []dispatch.RoleHolder `json:"holders"`
	}
	var status int
	var answer []byte
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		status, answer = s.person(t, http.MethodGet, "/api/v2/issues/"+s.root+"/role-holder-session-set", nil)
		return status == http.StatusOK && json.Unmarshal(answer, &set) == nil && slices.ContainsFunc(set.Holders, func(h dispatch.RoleHolder) bool {
			return h.Role == string(claim.RoleArchitect) && h.Session == architect
		})
	}) {
		t.Fatalf("premise: Dispatch answers %d %s for the role holders of %s, want the architect session %s among them",
			status, answerNote(answer), s.root, architect)
	}
}

func (s *boundariesRun) requireChildOpenAsBefore(t *testing.T, when string, before, after unfinishedChildEvidence) {
	t.Helper()
	if after.issue.Status != before.issue.Status || after.issue.LastSeq != before.issue.LastSeq || len(after.closes) != 0 ||
		after.read.State != "open" || after.read.Disposition != nil || after.read.CloseRequestID != nil {
		t.Fatalf("%s %s stands %s at revision %d with close events %+v and close read %+v, want it open as before: %s at revision %d",
			when, s.child, after.issue.Status, after.issue.LastSeq, after.closes, after.read, before.issue.Status, before.issue.LastSeq)
	}
	s.requireNoChildDelivery(t, when, after)
}

func (s *boundariesRun) requireNoChildDelivery(t *testing.T, when string, read unfinishedChildEvidence) {
	t.Helper()
	if read.verifiedCloses != 0 || read.passes != 0 || (read.read.Disposition != nil && *read.read.Disposition == "verified") {
		t.Fatalf("%s %s holds %d verified closes and %d passing check results, close disposition %v: want no delivery",
			when, s.child, read.verifiedCloses, read.passes, read.read.Disposition)
	}
	if len(read.delegatedResult) != 0 && string(read.delegatedResult) != "null" {
		t.Fatalf("%s the task %s of %s that binds %s holds the delegated result %s, want none", when, s.childTask, s.root, s.child, read.delegatedResult)
	}
}

func (s *boundariesRun) childCloseEvidence(t *testing.T) unfinishedChildEvidence {
	t.Helper()
	var read unfinishedChildEvidence
	s.read(t, "/api/v1/issues/"+s.child, &read.issue)
	var events []scratchEvent
	s.read(t, "/api/v1/issues/"+s.child+"/events", &events)
	for _, event := range events {
		if event.Type != "issue.closed" {
			continue
		}
		var payload struct {
			Close unfinishedChildCloseMark `json:"close"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode the close event %d of %s: %v", event.Seq, s.child, err)
		}
		read.closes = append(read.closes, payload.Close)
	}
	s.read(t, "/api/v2/issues/"+s.child+"/close", &read.read)
	db, err := pgx.Connect(t.Context(), s.r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	if err := db.QueryRow(t.Context(), `select
		(select count(*) from events where issue_key = $1 and type = 'issue.closed'
			and payload #>> '{close,disposition}' = 'verified' and payload #>> '{close,request_id}' <> ''),
		(select count(*) from check_results where (issue_key = $1 or check_issue_key = $1) and verdict = 'pass')`, s.child).
		Scan(&read.verifiedCloses, &read.passes); err != nil {
		t.Fatalf("read the delivery evidence of %s: %v", s.child, err)
	}
	if s.childTask == "" {
		return read
	}
	var workflow struct {
		Tasks []struct {
			ID              string          `json:"id"`
			Child           json.RawMessage `json:"child"`
			DelegatedResult json.RawMessage `json:"delegated_result"`
		} `json:"tasks"`
	}
	s.read(t, "/api/v2/issues/"+s.root+"/workflow", &workflow)
	for _, task := range workflow.Tasks {
		if task.ID == s.childTask {
			read.delegatedResult = task.DelegatedResult
			return read
		}
	}
	t.Fatalf("the workflow of %s holds no task %s, the one bound to %s", s.root, s.childTask, s.child)
	return read
}

func (s *boundariesRun) requestChildClose(t *testing.T, reason string, send func(method, path string, body any) (int, []byte)) unfinishedChildCloseAnswer {
	t.Helper()
	var issue scratchIssue
	s.read(t, "/api/v1/issues/"+s.child, &issue)
	body := map[string]any{"request_id": uuid.NewString(), "expected_revision": issue.LastSeq}
	if reason != "" {
		body["reason"] = reason
	}
	status, answer := send(http.MethodPost, "/api/v2/issues/"+s.child+"/close", body)
	return unfinishedChildCloseAnswer{requestID: body["request_id"].(string), status: status, answer: answer}
}
