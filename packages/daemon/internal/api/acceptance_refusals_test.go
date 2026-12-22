package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// acceptanceRoute is one of the two routes that write an acceptance's status in Dispatch ahead of
// its fact (acceptStatus): the act its refusals name, its path, the status it writes, the words its
// SIGNOFF_CHILD_OPEN refusal asks the act again with (foreignChildOpenRefusal), and what its body
// carries beside the grant and the issue.
type acceptanceRoute struct {
	act, path, writes, again string
	body                     map[string]any
}

var acceptanceRoutes = []acceptanceRoute{
	{act: "sign_off", path: "/legion/v1/signoff", writes: "retro", again: "Sign off again"},
	{act: "close_root", path: "/legion/v1/roots/close", writes: "done", again: "Close the tree again",
		body: map[string]any{"reason": "The human decided no change is needed."}},
}

// setBackUnqueued is a record store whose EnqueueID fails with err; every other queue of an outbox
// row goes through the embedded store. An acceptance queues no row before its request's set-back
// (queueSetBack), so the set-back is the queue that fails.
type setBackUnqueued struct {
	record.Store
	err error
}

func (s setBackUnqueued) EnqueueID(context.Context, pgx.Tx, record.OutboxRow) (int64, error) {
	return 0, s.err
}

// Every refusal sign_off and close_root answer from their read of Dispatch on (acceptStatus), for an
// act that writes its status in Dispatch ahead of its fact, the workflow's own refusal aside, names
// its cause and what the architect does next, for each act: a read of the record to judge the act
// that failed, a move of the issue the daemon has not taken, a move since the act's read, a change
// under each write, each read or write of Dispatch that failed or that Dispatch left unsettled,
// Dispatch's refusal under its own code or none, a child that holds the act, a set-back that could
// not be queued, and a fact that could not be applied, its write back made or left unsettled. A
// sign-off its plan moves to a later step writes nothing ahead and is applied as any fact
// (applyFact), whose answers are the fact routes' own and no row of this test. A read after
// Dispatch refused the write ISSUE_CHANGED that fails is answered as that read's failure,
// DISPATCH_FAILED, whatever code the read carries: Dispatch refused no write for it. Dispatch shows
// the issue in needs_review at sequence 7 to each act, and the record has taken that event
// (newAcceptanceHarness), until a row's arrange changes it. A fact whose apply fails is none the
// fake keeps (factRecorder.err), so every row holds that no fact was applied. A refusal that loses
// its cause still has its step checked, so a row reports each one it lost.
func TestEachAcceptanceRefusalNamesItsCauseAndItsNextStep(t *testing.T) {
	refusedConnection := errors.New("dial tcp 127.0.0.1:8080: connect: connection refused")
	unavailable := &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "Dispatch is starting"}
	notFound := &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "issue not found"}
	// movedUntaken is a person's move of LEGION-208 to backlog at sequence 8, which the record has
	// not taken.
	movedUntaken := func(statuses *statusRecorder) {
		statuses.issues["LEGION-208"] = dispatch.Issue{Key: "LEGION-208", Status: "backlog", LastSeq: 8}
		statuses.events = map[string][]statusEvent{"LEGION-208": {{seq: 8, kind: "user", id: "alice"}}}
	}
	// rereadFails lands a message on LEGION-208 under the act's first write, so Dispatch refuses it
	// ISSUE_CHANGED, and fails every read of the issue after it with err.
	rereadFails := func(err error) func(*statusRecorder) {
		return func(statuses *statusRecorder) {
			statuses.before = map[string]func(){"LEGION-208": func() {
				statuses.eventWithoutStatus("LEGION-208")
				statuses.readFails = map[string]error{"LEGION-208": err}
			}}
		}
	}
	// keyCommitted answers each acceptance write KEY_COMMITTED, naming its key back, once then has
	// run, nil for nothing.
	keyCommitted := func(statuses *statusRecorder, then func()) {
		statuses.beforeAcceptance = func(dispatch.AcceptanceWrite, int) (dispatch.Issue, bool, error) {
			if then != nil {
				then()
			}
			return dispatch.Issue{}, true, &dispatch.Error{Status: http.StatusConflict, Code: dispatch.IdempotencyKeyCommitted, Echoed: true}
		}
	}
	const dispatchRefusedStep = "read the issue, and make the {act} again only once that cause is gone"
	for _, row := range []struct {
		name string
		// only, when set, is the one act the row drives; it drives both otherwise.
		only string
		// arrange, when set, sets what the fake Dispatch shows and answers before the act.
		arrange func(statuses *statusRecorder)
		// judgeErr, when set, fails the judgement's read of the record (acceptanceJudge.err);
		// setBackErr, the queue of the request's set-back (setBackUnqueued); and applyErr, the
		// apply of the act's fact (factRecorder.err).
		judgeErr, setBackErr, applyErr error
		status                         int
		code                           string
		cause, step                    string
	}{
		{name: "a person's move the daemon has not taken yet", arrange: movedUntaken,
			status: http.StatusConflict, code: "ISSUE_CHANGED",
			cause: "a move user:alice made at sequence 8 that the daemon has not taken yet",
			step:  "once read_record shows the move, make the {act} again only where it still stands for it"},
		{name: "a person's move since the act's read", arrange: func(statuses *statusRecorder) {
			statuses.before = map[string]func(){"LEGION-208": func() { statuses.moved("LEGION-208", "backlog") }}
		}, status: http.StatusConflict, code: "ISSUE_CHANGED",
			cause: "Dispatch shows LEGION-208 backlog, moved since this {act} read it at needs_review",
			step:  "read the issue, and make the {act} again only where it still stands for it"},
		{name: "a message under each write", arrange: func(statuses *statusRecorder) {
			statuses.beforeAcceptance = func(write dispatch.AcceptanceWrite, _ int) (dispatch.Issue, bool, error) {
				statuses.eventWithoutStatus(write.Issue)
				return dispatch.Issue{}, false, nil
			}
		}, status: http.StatusConflict, code: "ISSUE_CHANGED",
			cause: "LEGION-208 changed in Dispatch under each of the 3 {writes} writes of its {act}",
			step:  "retry {act}"},

		{name: "the read before the write fails", arrange: func(statuses *statusRecorder) {
			statuses.readFails = map[string]error{"LEGION-208": unavailable}
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED",
			cause: "the Dispatch read of LEGION-208 before its {act} failed, so nothing was written or recorded: UNAVAILABLE: Dispatch is starting",
			step:  "retry {act}"},
		{name: "the event log read after a move the daemon has not taken fails", arrange: func(statuses *statusRecorder) {
			movedUntaken(statuses)
			statuses.eventsErr = refusedConnection
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED",
			cause: "its events after sequence 7 could not be read to tell whose move that is, so nothing was written or recorded: " + refusedConnection.Error(),
			step:  "retry {act}"},
		{name: "Dispatch settles no answer under the key", arrange: func(statuses *statusRecorder) {
			statuses.err = refusedConnection
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED",
			cause: "Dispatch did not settle the {writes} write of LEGION-208's {act}",
			step:  "retry {act}"},
		{name: "KEY_COMMITTED with no status change of the daemon's in the log", arrange: func(statuses *statusRecorder) {
			keyCommitted(statuses, nil)
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED",
			cause: "KEY_COMMITTED, and the log after the request's sequence shows no status change of the daemon's yet), so nothing was recorded",
			step:  "retry {act}"},
		{name: "KEY_COMMITTED whose event log read fails", arrange: func(statuses *statusRecorder) {
			keyCommitted(statuses, nil)
			statuses.eventsErr = refusedConnection
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED",
			cause: "KEY_COMMITTED, and the issue's event log after the request's sequence could not be read (" + refusedConnection.Error() + ")",
			step:  "retry {act}"},
		{name: "KEY_COMMITTED whose read after the daemon's status change fails", arrange: func(statuses *statusRecorder) {
			statuses.events = map[string][]statusEvent{"LEGION-208": {{seq: 8, kind: "session", id: dispatch.DaemonSession("LEGION-208")}}}
			keyCommitted(statuses, func() { statuses.readFails = map[string]error{"LEGION-208": unavailable} })
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED",
			cause: "KEY_COMMITTED, and the log after the request's sequence shows the daemon's status change, but the issue could not be read (UNAVAILABLE: Dispatch is starting)",
			step:  "retry {act}"},
		{name: "the read after ISSUE_CHANGED fails 404 NOT_FOUND", arrange: rereadFails(notFound),
			status: http.StatusBadGateway, code: "DISPATCH_FAILED",
			cause: "the Dispatch read of LEGION-208 after Dispatch refused the {writes} write of its {act} (ISSUE_CHANGED) failed, so nothing was written or recorded: " +
				"the issue could not be read again after it changed under the write: NOT_FOUND: issue not found",
			step: "retry {act}"},
		{name: "the read after ISSUE_CHANGED fails 503 UNAVAILABLE", arrange: rereadFails(unavailable),
			status: http.StatusBadGateway, code: "DISPATCH_FAILED",
			cause: "the Dispatch read of LEGION-208 after Dispatch refused the {writes} write of its {act} (ISSUE_CHANGED) failed, so nothing was written or recorded: " +
				"the issue could not be read again after it changed under the write: UNAVAILABLE: Dispatch is starting",
			step: "retry {act}"},
		{name: "the read after ISSUE_CHANGED meets a refused connection", arrange: rereadFails(refusedConnection),
			status: http.StatusBadGateway, code: "DISPATCH_FAILED",
			cause: "the Dispatch read of LEGION-208 after Dispatch refused the {writes} write of its {act} (ISSUE_CHANGED) failed, so nothing was written or recorded: " +
				"the issue could not be read again after it changed under the write: " + refusedConnection.Error(),
			step: "retry {act}"},
		{name: "Dispatch refuses the write with no code", arrange: func(statuses *statusRecorder) {
			statuses.beforeAcceptance = func(dispatch.AcceptanceWrite, int) (dispatch.Issue, bool, error) {
				return dispatch.Issue{}, true, &dispatch.Error{Status: http.StatusBadRequest, Message: "400 Bad Request", Echoed: true}
			}
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED",
			cause: "Dispatch refused the {writes} write of LEGION-208's {act}, so nothing was recorded: 400 Bad Request",
			step:  dispatchRefusedStep},

		{name: "Dispatch refuses the write ISSUE_CLOSED", arrange: func(statuses *statusRecorder) {
			statuses.err = &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CLOSED", Message: "issue is closed"}
		}, status: http.StatusBadGateway, code: "ISSUE_CLOSED",
			cause: "Dispatch refused the {writes} write of LEGION-208's {act}, so nothing was recorded: issue is closed",
			step:  dispatchRefusedStep},
		{name: "Dispatch answers the checks code with 400", only: "close_root", arrange: func(statuses *statusRecorder) {
			statuses.err = &dispatch.Error{Status: http.StatusBadRequest, Code: "ISSUE_CHECKS_NOT_PASSING", Message: "bad request"}
		}, status: http.StatusBadGateway, code: "ISSUE_CHECKS_NOT_PASSING",
			cause: "Dispatch refused the {writes} write of LEGION-208's {act}, so nothing was recorded: bad request",
			step:  dispatchRefusedStep},
		{name: "Dispatch's parent status rule refuses the close naming no child", only: "close_root", arrange: func(statuses *statusRecorder) {
			statuses.err = &dispatch.Error{Status: http.StatusConflict, Code: dispatch.ParentStatusConflict,
				Message: "this change would leave a parent's status out of line with its children's."}
		}, status: http.StatusBadGateway, code: dispatch.ParentStatusConflict,
			cause: "Dispatch refused the {writes} write of LEGION-208's {act}, so nothing was recorded: this change would leave a parent's status out of line with its children's",
			step:  dispatchRefusedStep},

		{name: "Dispatch names an open child of another project", arrange: func(statuses *statusRecorder) {
			statuses.foreignOpen = map[string][]dispatch.ForeignChild{"LEGION-208": {{Key: "OTHR-5", Project: "OTHR", Status: "triage"}}}
		}, status: http.StatusConflict, code: "SIGNOFF_CHILD_OPEN",
			cause: "these Dispatch children of it in other projects are open: OTHR-5 (OTHR, triage)",
			step:  "{again} once each one is done or in icebox"},
		{name: "Dispatch names no open child of another project", arrange: func(statuses *statusRecorder) {
			statuses.err = &dispatch.Error{Status: http.StatusConflict, Code: dispatch.ForeignChildOpen, Message: "LEGION-208 has an open child of another project"}
		}, status: http.StatusConflict, code: "SIGNOFF_CHILD_OPEN",
			cause: "Dispatch refused the {writes} write of LEGION-208's {act} while a child of another project is open",
			step:  "{again} once each open child of another project is done or in icebox"},
		// A close is refused for each open child and for the nearest open issue below each closed
		// child (relation descendant), which the daemon's Dispatch client keeps in one list.
		{name: "Dispatch's parent status rule names the issues below it", only: "close_root", arrange: func(statuses *statusRecorder) {
			statuses.err = &dispatch.Error{Status: http.StatusConflict, Code: dispatch.ParentStatusConflict,
				Message: "this change would leave a parent's status out of line with its children's.",
				Issues:  []dispatch.ForeignChild{{Key: "LEGION-209", Project: "LEGION", Status: "in_progress"}, {Key: "OTHR-7", Project: "OTHR", Status: "todo"}}}
		}, status: http.StatusConflict, code: "SIGNOFF_CHILD_OPEN",
			cause: "these Dispatch issues below it are not done: LEGION-209 (LEGION, in_progress), OTHR-7 (OTHR, todo). Dispatch's parent status rule refused the {writes} write",
			step:  "{again} once each one is done"},

		{name: "the judgement's read of the record fails", judgeErr: errors.New("the read of the record failed"),
			status: http.StatusInternalServerError, code: "RECORD_UNAVAILABLE",
			cause: "the daemon could not read its record of LEGION-208 to judge this {act}, so nothing was written or recorded. The daemon's log names the cause",
			step:  "retry {act}"},
		{name: "the request's set-back cannot be queued", setBackErr: errors.New("the queue of the set-back failed"),
			status: http.StatusInternalServerError, code: "RECORD_UNAVAILABLE",
			cause: "could not queue the set-back of the {act} of LEGION-208 before its {writes} write, so nothing was written or recorded",
			step:  "retry {act}"},
		{name: "the fact's apply fails, and its write back is made", applyErr: errors.New("the apply of the fact failed"),
			status: http.StatusInternalServerError, code: "FACT_APPLY_FAILED",
			cause: "the daemon could not record the {act} of LEGION-208, and the daemon's log names the cause; the retry is safe",
			step:  "retry {act}"},
		{name: "the fact's apply fails, and its write back meets a refused connection", applyErr: errors.New("the apply of the fact failed"), arrange: func(statuses *statusRecorder) {
			statuses.writeBackErr = refusedConnection
		}, status: http.StatusInternalServerError, code: "FACT_APPLY_FAILED",
			cause: "the daemon could not record the {act} of LEGION-208, and the daemon's log names the cause. " +
				"Dispatch may still show LEGION-208 {writes}, which the daemon does not record: Dispatch did not settle the write of needs_review back (" +
				refusedConnection.Error() + "), so it may have landed; the set-back stands, and the outbox writes needs_review back where Dispatch still shows {writes}",
			step: "retry {act}"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, route := range acceptanceRoutes {
				if row.only != "" && row.only != route.act {
					continue
				}
				t.Run(route.act, func(t *testing.T) {
					judge := &acceptanceJudge{err: row.judgeErr}
					h, facts, statuses := newAcceptanceHarness(t, judge, nil)
					facts.err = row.applyErr
					if row.setBackErr != nil {
						// newAcceptanceHarness's server, over a record store that queues no set-back.
						h.handler = NewServer("127.0.0.1", 8437, Options{
							Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
							Grants: credential.New(nil), Pool: h.store.Pool(), Record: setBackUnqueued{Store: record.NewStore(), err: row.setBackErr},
							Handlers: []intake.Handler{facts}, Dispatch: statuses, Acceptance: judge, AcceptanceRetryWait: time.Millisecond,
						}).Handler
					}
					if row.arrange != nil {
						row.arrange(statuses)
					}
					architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
					body := map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}
					for key, value := range route.body {
						body[key] = value
					}
					message := refused(t, h.request(http.MethodPost, route.path, body, nil), row.status, row.code)
					say := strings.NewReplacer("{act}", route.act, "{writes}", route.writes, "{again}", route.again).Replace
					if cause := say(row.cause); !strings.Contains(message, cause) {
						t.Errorf("the %s refusal says %q, want it naming its cause, %q", row.code, message, cause)
					}
					if step := say(row.step); !strings.Contains(message, step) {
						t.Errorf("the %s refusal says %q, want it naming the next step, %q", row.code, message, step)
					}
					if row.status == http.StatusBadGateway && strings.Contains(h.serverLog.String(), "code=CLOSE_CHECKS_NOT_PASSING") {
						t.Errorf("a gateway failure logged a checks conflict:\n%s", h.serverLog)
					}
					if got := facts.recorded(); len(got) != 0 {
						t.Fatalf("facts = %#v, want none applied", got)
					}
				})
			}
		})
	}
}

func TestCloseRootAnswersAChecksRefusalWith409(t *testing.T) {
	const issue = "LEGION-208"
	const message = "Check c-tests has not passed."
	h, facts, statuses := loggedAcceptanceHarness(t, nil)
	before := readIssue(t, h, issue)
	if before == nil {
		t.Fatal("close fixture has no issue record")
	}
	statuses.err = &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHECKS_NOT_PASSING", Message: message}
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)

	answer := h.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{
		"grantId": architect.grant(t), "issue": issue, "reason": "moot",
	}, nil)
	detail := refused(t, answer, http.StatusConflict, "CLOSE_CHECKS_NOT_PASSING")
	for _, part := range []string{message, "record each check's pass", "change the issue's Verification document", "make the close_root again"} {
		if !strings.Contains(detail, part) {
			t.Errorf("close refusal says %q, want it to include %q", detail, part)
		}
	}
	const logMessage = "api: Dispatch refused a close for its checks; nothing was written or recorded"
	lines := jsonLogLines(t, h.serverLog.String(), logMessage)
	if len(lines) != 1 {
		t.Fatalf("the log holds %d lines %q, want one:\n%s", len(lines), logMessage, h.serverLog)
	}
	line := lines[0]
	if line["code"] != "CLOSE_CHECKS_NOT_PASSING" || line["issue"] != issue || line["act"] != "close_root" {
		t.Errorf("log = %v, want CLOSE_CHECKS_NOT_PASSING for %s's close_root", line, issue)
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none applied", got)
	}
	if after := readIssue(t, h, issue); after == nil || after.Phase != before.Phase || after.Status != before.Status {
		t.Fatalf("issue after refusal = %+v, want phase %s and status %s unchanged", after, before.Phase, before.Status)
	}
}
