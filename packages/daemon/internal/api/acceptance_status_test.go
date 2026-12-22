package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// acceptanceJudge is a stand-in for the workflow's judgement of sign_off and close_root
// (AcceptanceJudge): refusal, nil to take each act; laterStep, a sign-off its plan moves to a
// later step, which accepts nothing; err, when set, the judgement's error, a read of the record
// under it that failed; and every issue it was asked of, each asked in a read-only transaction,
// which judged records, with the fact it was handed.
type acceptanceJudge struct {
	refusal   *intake.Refusal
	laterStep bool
	err       error
	asked     []string
	judged    []bool
	facts     []intake.Fact
}

func (j *acceptanceJudge) judge(tx pgx.Tx, act, issue string, fact intake.Fact) *intake.Refusal {
	j.asked = append(j.asked, act+" "+issue)
	j.judged = append(j.judged, tx.Conn() != nil)
	j.facts = append(j.facts, fact)
	return j.refusal
}

func (j *acceptanceJudge) SignOffRefusal(_ context.Context, tx pgx.Tx, fact intake.SignOff) (*intake.Refusal, bool, error) {
	return j.judge(tx, "sign_off", fact.Issue, fact), !j.laterStep, j.err
}

func (j *acceptanceJudge) CloseRootRefusal(_ context.Context, tx pgx.Tx, fact intake.CloseRoot) (*intake.Refusal, error) {
	return j.judge(tx, "close_root", fact.Issue, fact), j.err
}

// newAcceptanceHarness is newArchitectHarness with judge as the workflow's judgement of sign_off
// and close_root, and written as the sign-off's seam, each nil for none. Dispatch shows the tree
// root LEGION-208 in needs_review at sequence 7, and the record has taken that event.
func newAcceptanceHarness(t *testing.T, judge AcceptanceJudge, written func(context.Context, string)) (*harness, *factRecorder, *statusRecorder) {
	t.Helper()
	return newAcceptanceHarnessOn(t, judge, written, nil)
}

// newAcceptanceHarnessOn is newAcceptanceHarness whose server takes locks as the daemon's issue
// locks (Options.IssueLocks), nil for a set of the server's own.
func newAcceptanceHarnessOn(t *testing.T, judge AcceptanceJudge, written func(context.Context, string), locks *issuelock.Locks) (*harness, *factRecorder, *statusRecorder) {
	t.Helper()
	h := newHarness(t)
	facts := &factRecorder{}
	statuses := &statusRecorder{issues: map[string]dispatch.Issue{"LEGION-208": {Key: "LEGION-208", Status: "needs_review", LastSeq: 7}}}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(), Handlers: []intake.Handler{facts}, Dispatch: statuses,
		Acceptance: judge, AfterSignOffStatusWrite: written, IssueLocks: locks, AcceptanceRetryWait: time.Millisecond,
	}).Handler
	seedTree(t, h, "LEGION-208", "LEGION-209")
	recordSaw(t, h, "LEGION-208", "needs_review", "needs_review", 7)
	return h, facts, statuses
}

// recordSaw sets what the daemon's record of key holds of Dispatch: own, the status the daemon
// holds the issue at (record.Issue.Status), and shown at seq, the status and the sequence of the
// newest Dispatch event the record has taken (DispatchStatus, LastDispatchSeq).
func recordSaw(t *testing.T, h *harness, key, own, shown string, seq int64) {
	t.Helper()
	if _, err := h.store.Pool().Exec(t.Context(), "update issues set status = $2, dispatch_status = $3, last_dispatch_seq = $4 where key = $1",
		key, own, shown, seq); err != nil {
		t.Fatalf("set what the record of %s saw: %v", key, err)
	}
}

// sign_off and close_root write their status in Dispatch, asking it to refuse the write over an
// open child of another project, before they apply their fact: the judgement the workflow makes
// read-only comes first, and its refusal writes nothing; Dispatch's refusal is SIGNOFF_CHILD_OPEN
// naming each such child with its project and status, and applies nothing; and the sign-off's seam
// runs once the write has landed and before the fact.
func TestAnAcceptanceIsWrittenInDispatchBeforeItsFact(t *testing.T) {
	judge := &acceptanceJudge{}
	var seen []string
	var h *harness
	var facts *factRecorder
	var statuses *statusRecorder
	h, facts, statuses = newAcceptanceHarness(t, judge, func(_ context.Context, issue string) {
		seen = append(seen, issue+" "+statuses.issues[issue].Status+" with "+strings.Repeat("a fact ", len(facts.recorded())))
	})
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	signOff := func() (int, string) {
		t.Helper()
		answer := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil)
		if answer.Code == http.StatusOK {
			return answer.Code, ""
		}
		return answer.Code, refused(t, answer, answer.Code, "SIGNOFF_CHILD_OPEN")
	}

	// The workflow refuses: nothing is written.
	judge.refusal = &intake.Refusal{Status: http.StatusConflict, Code: "SIGNOFF_OUTSIDE_ACCEPTING", Message: "LEGION-208 is in phase planning"}
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil),
		http.StatusConflict, "SIGNOFF_OUTSIDE_ACCEPTING")
	if len(statuses.writes) != 0 || len(facts.recorded()) != 0 || len(seen) != 0 {
		t.Fatalf("a sign-off the workflow refused wrote %+v, applied %#v and ran the seam %q, want none", statuses.writes, facts.recorded(), seen)
	}
	if want := []string{"sign_off LEGION-208"}; !reflect.DeepEqual(judge.asked, want) || !judge.judged[0] {
		t.Fatalf("the judgement was asked %q (in a transaction: %v), want %q", judge.asked, judge.judged, want)
	}
	judge.refusal = nil

	// Dispatch refuses over an open child of another project: nothing is applied.
	statuses.foreignOpen = map[string][]dispatch.ForeignChild{"LEGION-208": {{Key: "OTHR-5", Project: "OTHR", Status: "triage"}, {Key: "OTHR-7", Project: "OTHR", Status: "in_progress"}}}
	status, message := signOff()
	if status != http.StatusConflict || !strings.Contains(message, "OTHR-5 (OTHR, triage), OTHR-7 (OTHR, in_progress)") || !strings.Contains(message, "Sign off again") {
		t.Fatalf("the sign-off over open children of another project = %d %q, want 409 SIGNOFF_CHILD_OPEN naming both", status, message)
	}
	if len(statuses.writes) != 0 || len(facts.recorded()) != 0 || len(seen) != 0 {
		t.Fatalf("a sign-off Dispatch refused wrote %+v, applied %#v and ran the seam %q, want none", statuses.writes, facts.recorded(), seen)
	}
	statuses.foreignOpen = nil

	// Taken: retro is written, then the seam runs, then the fact applies.
	if status, message := signOff(); status != http.StatusOK {
		t.Fatalf("the sign-off = %d %q, want 200", status, message)
	}
	if want := []string{"LEGION-208=retro"}; !reflect.DeepEqual(statuses.acceptances, want) {
		t.Fatalf("acceptance writes = %q, want %q", statuses.acceptances, want)
	}
	if want := []string{"LEGION-208 retro with "}; !reflect.DeepEqual(seen, want) {
		t.Fatalf("the seam saw %q, want Dispatch at retro and no fact applied yet: %q", seen, want)
	}
	// The fact names the run of the step the record stands the issue in (openStep), the planner's
	// open run of planning, which the seed's start opened (seedTree, recordtest.SeedAt).
	entry := openStepOf(t.Context(), t, h, "LEGION-208")
	if entry == (record.StepEntry{}) {
		t.Fatal("the record of LEGION-208 holds no open run of a step; the sign-off names none and this proves nothing of it")
	}
	wantSignOff := intake.SignOff{Issue: "LEGION-208", By: architect.token, Generation: treeGeneration, Entry: entry, Commit: headSHA}
	if got := facts.recorded(); len(got) != 1 || got[0] != wantSignOff {
		t.Fatalf("facts = %#v, want the sign-off %+v", got, wantSignOff)
	}

	// close_root is judged as its own act and refused by Dispatch the same way, naming its act.
	// The record takes the sign-off's retro, as the sign-off's own fact makes the daemon's take it.
	recordSaw(t, h, "LEGION-208", "retro", "retro", 8)
	statuses.foreignOpen = map[string][]dispatch.ForeignChild{"LEGION-208": {{Key: "OTHR-6", Project: "OTHR", Status: "backlog"}}}
	answer := h.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "reason": "moot"}, nil)
	if message := refused(t, answer, http.StatusConflict, "SIGNOFF_CHILD_OPEN"); !strings.Contains(message, "OTHR-6 (OTHR, backlog)") ||
		!strings.Contains(message, "is not closed") || !strings.Contains(message, "done write") {
		t.Fatalf("the close over an open child of another project = %q, want it naming OTHR-6 and the done write", message)
	}
	if judge.asked[len(judge.asked)-1] != "close_root LEGION-208" || len(facts.recorded()) != 1 {
		t.Fatalf("the close was judged as %q and applied %#v, want close_root judged and nothing applied", judge.asked, facts.recorded())
	}
}

// A fact that does not take after its status was written writes back the status Dispatch showed
// before the write, unless the record no longer holds the issue in the workflow: then something
// closed it since, and the done or the retro Dispatch shows stands.
func TestAnAcceptanceWhoseFactDoesNotTakeWritesTheStatusBack(t *testing.T) {
	h, facts, statuses := newAcceptanceHarness(t, nil, nil)
	facts.refusal = &intake.Refusal{Status: http.StatusConflict, Code: "SIGNOFF_RESTING_ROOT_IN_WORKFLOW", Message: "LEGION-300 rests on LEGION-208"}
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil),
		http.StatusConflict, "SIGNOFF_RESTING_ROOT_IN_WORKFLOW")
	if want := []statusWrite{{"LEGION-208", "retro", 7}, {"LEGION-208", "needs_review", 8}}; !reflect.DeepEqual(statuses.writes, want) {
		t.Fatalf("Dispatch writes = %+v, want retro and then needs_review written back: %+v", statuses.writes, want)
	}

	setIssue(t, h, "LEGION-208", func(issue *record.Issue) { issue.Phase, issue.Status = phase.Done, "done" })
	statuses.writes = nil
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil),
		http.StatusConflict, "SIGNOFF_RESTING_ROOT_IN_WORKFLOW")
	if want := []statusWrite{{"LEGION-208", "retro", 9}}; !reflect.DeepEqual(statuses.writes, want) {
		t.Fatalf("Dispatch writes over an issue the record holds out of the workflow = %+v, want retro alone: %+v", statuses.writes, want)
	}
}

// An acceptance's write is sent under a key of its own, and an answer that settles nothing is sent
// again under the same key and bytes, which Dispatch's keyed layer answers with how the first
// attempt ended. A write whose answer was lost after Dispatch took it is answered landed by the
// repeat, which runs nothing again, and the act goes on to its fact. A write Dispatch never
// settles within the act is answered 502 with nothing applied, and its set-back stands, for the
// outbox to fence the request and undo it if it landed.
func TestAnAcceptanceWhoseAnswerWasLostIsSentAgainUnderItsKey(t *testing.T) {
	h, facts, statuses := newAcceptanceHarness(t, nil, nil)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	signOff := func() *httptest.ResponseRecorder {
		t.Helper()
		return h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil)
	}

	// Dispatch took the write and its answer was lost: the repeat under the key answers it landed.
	statuses.lostAnswer = errors.New("read the answer of PATCH /api/v1/issues/LEGION-208: unexpected EOF")
	if answer := signOff(); answer.Code != http.StatusOK {
		t.Fatalf("the sign-off whose write landed and whose answer was lost = %d: %s, want 200", answer.Code, answer.Body)
	}
	if want := []string{"LEGION-208=retro"}; !slices.Equal(statuses.acceptances, want) || len(facts.recorded()) != 1 || statuses.keyedRuns != 1 {
		t.Fatalf("acceptance writes %q, facts %#v and %d keyed runs; want the one retro, run once, and its sign-off applied", statuses.acceptances, facts.recorded(), statuses.keyedRuns)
	}

	// Dispatch settles nothing within the act: nothing is applied, and the request's set-back stands.
	h, facts, statuses = newAcceptanceHarness(t, nil, nil)
	architect = newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.err = errors.New("dial tcp 127.0.0.1:8080: i/o timeout")
	message := refused(t, signOff(), http.StatusBadGateway, "DISPATCH_FAILED")
	if len(facts.recorded()) != 0 || len(statuses.acceptances) != 0 || !strings.Contains(message, "did not settle") || !strings.Contains(message, "writes needs_review back if it landed") {
		t.Fatalf("with Dispatch settling nothing, facts %#v, writes %q and the answer %q; want nothing applied and the answer naming the settling", facts.recorded(), statuses.acceptances, message)
	}
	setBackQueued(t, h, "LEGION-208", "retro", "needs_review", 7)
}

// A message lands between the act's read and its repeat. The repeat carries the first request's
// key and bytes, so it cannot be fenced at the newer sequence: where the first attempt never ran,
// Dispatch runs the repeat and refuses it ISSUE_CHANGED, a verdict on that request, so it never
// lands; the act reads again, finds the status it read, and sends a new request under a new key at
// the newer sequence, which lands. Where the first attempt landed and its answer was lost, the
// repeat is answered landed, and the act runs nothing again.
func TestAMessageBetweenTheReadAndTheRepeatChangesNothingAKeySettles(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		firstLanded          bool
		wantKeys, wantLanded int64
	}{
		{name: "the first attempt never ran", wantKeys: 2, wantLanded: 9},
		{name: "the first attempt landed and its answer was lost", firstLanded: true, wantKeys: 1, wantLanded: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, statuses := newAcceptanceHarness(t, nil, nil)
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			lost := errors.New("read the answer of PATCH /api/v1/issues/LEGION-208: unexpected EOF")
			statuses.beforeAcceptance = func(write dispatch.AcceptanceWrite, attempt int) (dispatch.Issue, bool, error) {
				if attempt != 1 {
					return dispatch.Issue{}, false, nil
				}
				// The first attempt: it lands or not, its answer is lost, and a message then moves
				// the issue's sequence without changing its status.
				if tc.firstLanded {
					written := statuses.write(write.Issue, write.Status)
					statuses.acceptances = append(statuses.acceptances, write.Issue+"="+write.Status)
					if statuses.keys == nil {
						statuses.keys = map[string]keyedAnswer{}
					}
					statuses.keys[write.Key] = keyedAnswer{issue: written}
				}
				moved := statuses.issues[write.Issue]
				moved.LastSeq++
				statuses.issues[write.Issue] = moved
				return dispatch.Issue{}, true, lost
			}
			if answer := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil); answer.Code != http.StatusOK {
				t.Fatalf("the sign-off = %d: %s, want 200", answer.Code, answer.Body)
			}
			if want := []string{"LEGION-208=retro"}; !slices.Equal(statuses.acceptances, want) || len(facts.recorded()) != 1 {
				t.Fatalf("acceptance writes %q and facts %#v, want the one retro and its sign-off applied", statuses.acceptances, facts.recorded())
			}
			if int64(len(statuses.sentKeys())) != tc.wantKeys || statuses.issues["LEGION-208"].LastSeq != tc.wantLanded {
				t.Fatalf("keys sent %v and Dispatch at sequence %d, want %d keys and the write landed at %d", statuses.sentKeys(), statuses.issues["LEGION-208"].LastSeq, tc.wantKeys, tc.wantLanded)
			}
		})
	}
}

// setBackQueued fails the test unless the one outbox row of issue is the set-back of an act's
// request (queueSetBack): old written back over act, a record.ReassertStatusRow observed at seq,
// the sequence the request was fenced on, and carrying nothing of the request's key.
func setBackQueued(t *testing.T, h *harness, issue, act, old string, seq int64) {
	t.Helper()
	if rows := outboxRowsOf(t, h, issue); rows != 1 {
		t.Fatalf("outbox rows of %s = %d, want the one set-back of the act's request", issue, rows)
	}
	var kind, writes, over string
	var at int64
	if err := h.store.Pool().QueryRow(t.Context(), "select payload->>'kind', payload->>'status', payload->>'observedStatus', (payload->>'observedSeq')::bigint from outbox where issue = $1", issue).
		Scan(&kind, &writes, &over, &at); err != nil || kind != string(record.ReassertStatusRow) || writes != old || over != act || at != seq {
		t.Fatalf("the queued row of %s = kind %q writing %q over %q at %d (%v), want the set-back of %s over %s at %d", issue, kind, writes, over, at, err, old, act, seq)
	}
}

// An acceptance's key fits Dispatch's bound on a key (dispatch.IdempotencyKeyMax, generated from
// packages/contracts), for the longest act name and a long issue key, and two keys of one act
// differ, since each names one request.
func TestAnAcceptanceKeyFitsDispatchsBound(t *testing.T) {
	act := acceptAct{act: "close_root", issue: "LONGPROJECTKEY-1234567"}
	first, second := acceptanceKey(act), acceptanceKey(act)
	if len(first) > dispatch.IdempotencyKeyMax || first == second {
		t.Fatalf("acceptance keys %q and %q: want each at most %d characters and the two different", first, second, dispatch.IdempotencyKeyMax)
	}
}

// A refusal that names no key back is no verdict of Dispatch's keyed layer on the request, so its
// code must not decide the act: an unechoed 409 FOREIGN_CHILD_OPEN is answered 502
// DISPATCH_FAILED, not SIGNOFF_CHILD_OPEN "nothing was written", and the request's set-back stays
// queued, since the write may still land.
func TestAnUnechoedRefusalIsNoVerdictOnTheRequest(t *testing.T) {
	h, facts, statuses := newAcceptanceHarness(t, nil, nil)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.beforeAcceptance = func(dispatch.AcceptanceWrite, int) (dispatch.Issue, bool, error) {
		return dispatch.Issue{}, true, &dispatch.Error{Status: http.StatusConflict, Code: dispatch.ForeignChildOpen, Message: "LEGION-208 has an open child of another project",
			Issues: []dispatch.ForeignChild{{Key: "OTHR-5", Project: "OTHR", Status: "triage"}}}
	}
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil),
		http.StatusBadGateway, "DISPATCH_FAILED")
	if len(facts.recorded()) != 0 {
		t.Fatalf("facts = %#v, want none applied", facts.recorded())
	}
	setBackQueued(t, h, "LEGION-208", "retro", "needs_review", 7)
}

// KEY_COMMITTED says a transaction of the key's request committed, which a close's settlement of
// its documents does before its status. Where the issue's event log after the request's sequence
// shows no status change of the daemon's, the status may still commit, so the request is answered
// unsettled and its set-back stands, for the outbox's fence to settle; where it shows the daemon's
// change, the write landed and the act goes on.
func TestAKeyCommittedWithNoStatusChangeKeepsTheSetBack(t *testing.T) {
	h, facts, statuses := newAcceptanceHarness(t, nil, nil)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.beforeAcceptance = func(dispatch.AcceptanceWrite, int) (dispatch.Issue, bool, error) {
		return dispatch.Issue{}, true, &dispatch.Error{Status: http.StatusConflict, Code: dispatch.IdempotencyKeyCommitted, Echoed: true}
	}
	message := refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil),
		http.StatusBadGateway, "DISPATCH_FAILED")
	if len(facts.recorded()) != 0 || !strings.Contains(message, "KEY_COMMITTED") || !strings.Contains(message, "fences that write") {
		t.Fatalf("with KEY_COMMITTED and no status change, facts %#v and the answer %q; want nothing applied and the answer naming the fence", facts.recorded(), message)
	}
	setBackQueued(t, h, "LEGION-208", "retro", "needs_review", 7)
}

// Dispatch's refusal of the exact request means it never lands, so its set-back is deleted: left,
// the outbox would post a fence on the issue for a write that is not coming.
func TestAnAcceptanceDeletesItsSetBackWhereDispatchRefusedTheWrite(t *testing.T) {
	h, _, statuses := newAcceptanceHarness(t, nil, nil)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.foreignOpen = map[string][]dispatch.ForeignChild{"LEGION-208": {{Key: "OTHR-5", Project: "OTHR", Status: "triage"}}}
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil),
		http.StatusConflict, "SIGNOFF_CHILD_OPEN")
	if rows := outboxRowsOf(t, h, "LEGION-208"); rows != 0 {
		t.Fatalf("outbox rows of LEGION-208 after Dispatch refused the write = %d, want its set-back deleted", rows)
	}
}

// The set-back of each request is queued before the act's write, so the write never lands with
// nothing to undo it. A close_root whose fact is refused and whose write back fails too leaves
// Dispatch at done for an issue the daemon still runs, which the status repair passes over: the
// set-back stands, for the outbox to run once the act releases the issue. A write back that lands
// deletes it, and a sign-off sees it queued already when its write has landed (the seam).
func TestAnAcceptanceQueuesItsSetBackBeforeItsWrite(t *testing.T) {
	h, facts, statuses := newAcceptanceHarness(t, nil, nil)
	facts.refusal = &intake.Refusal{Status: http.StatusConflict, Code: "CLOSE_AFTER_PHASE_STARTED", Message: "LEGION-208 started its first phase"}
	statuses.writeBackErr = errors.New("dial tcp 127.0.0.1:8080: i/o timeout")
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	close := func() string {
		t.Helper()
		return refused(t, h.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "reason": "moot"}, nil),
			http.StatusConflict, "CLOSE_AFTER_PHASE_STARTED")
	}
	message := close()
	if want := []string{"LEGION-208=done"}; !slices.Equal(statuses.acceptances, want) || statuses.issues["LEGION-208"].Status != "done" {
		t.Fatalf("acceptance writes %q, Dispatch at %s; want the close's done standing, its write back failed (%s)", statuses.acceptances, statuses.issues["LEGION-208"].Status, message)
	}
	setBackQueued(t, h, "LEGION-208", "done", "needs_review", 7)

	h, facts, statuses = newAcceptanceHarness(t, nil, nil)
	facts.refusal = &intake.Refusal{Status: http.StatusConflict, Code: "CLOSE_AFTER_PHASE_STARTED", Message: "LEGION-208 started its first phase"}
	architect = newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	close()
	if rows := outboxRowsOf(t, h, "LEGION-208"); rows != 0 || statuses.issues["LEGION-208"].Status != "needs_review" {
		t.Fatalf("after a refused close whose write back landed, %d outbox rows and Dispatch at %s; want the record retired and needs_review back", rows, statuses.issues["LEGION-208"].Status)
	}

	var queued int
	var signed *harness
	signed, _, _ = newAcceptanceHarness(t, nil, func(ctx context.Context, issue string) {
		queued = outboxRowsOf(t, signed, issue)
	})
	signer := newLiveClaim(t, signed, "LEGION-208", claim.RoleArchitect)
	if answer := signed.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": signer.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil); answer.Code != http.StatusOK {
		t.Fatalf("the sign-off = %d: %s, want 200", answer.Code, answer.Body)
	}
	if queued != 1 {
		t.Fatalf("outbox rows of LEGION-208 once the sign-off's write landed = %d, want its set-back queued before the write", queued)
	}
}

// A sign-off whose plan moves the issue to a later step (`implementer acceptance:owner reviewer`)
// accepts nothing, so nothing is written in Dispatch ahead of it and nothing is recorded to settle: its
// fact is applied as any fact, and its transition's status row writes the next step's status.
// Written ahead, retro would stand in Dispatch for an issue the daemon has not accepted, refusing
// every registration on it and ending other projects' waits on it.
func TestASignOffBeforeAnotherStepWritesNothingAhead(t *testing.T) {
	h, facts, statuses := newAcceptanceHarness(t, &acceptanceJudge{laterStep: true}, nil)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	if answer := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil); answer.Code != http.StatusOK {
		t.Fatalf("the sign-off before a later step = %d: %s, want 200", answer.Code, answer.Body)
	}
	if len(statuses.writes) != 0 || len(facts.recorded()) != 1 || outboxRowsOf(t, h, "LEGION-208") != 0 {
		t.Fatalf("Dispatch writes %+v, facts %#v and %d outbox rows; want no write, the sign-off applied and nothing to settle", statuses.writes, facts.recorded(), outboxRowsOf(t, h, "LEGION-208"))
	}
}

// The judgement meets the fences of the architect's request before anything is written: a
// sign-off on a generation the issue left since its route read it is refused
// SIGNOFF_STALE_GENERATION, and Dispatch is not written.
func TestAnAcceptanceTheRequestFenceRefusesWritesNothing(t *testing.T) {
	h, statuses := newWorkflowAcceptanceHarness(t, func(context.Context, *harness, *workflow.Engine) {})
	// The route reads generation 1; a generation of 0 is one the fence does not judge.
	if _, err := h.store.Pool().Exec(t.Context(), "update issues set generation = 1 where key = 'LEGION-208'"); err != nil {
		t.Fatalf("put LEGION-208 on generation 1: %v", err)
	}
	// A new generation of the issue commits after the route read the record and before its
	// judgement, as a re-parent or a new run does: at the route's read of Dispatch.
	statuses.beforeRead = func(ctx context.Context, issue string) {
		statuses.beforeRead = nil
		if _, err := h.store.Pool().Exec(ctx, "update issues set generation = generation + 1 where key = $1", issue); err != nil {
			t.Errorf("move %s to its next generation: %v", issue, err)
		}
	}
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil),
		http.StatusConflict, "SIGNOFF_STALE_GENERATION")
	if len(statuses.writes) != 0 || outboxRowsOf(t, h, "LEGION-208") != 0 {
		t.Fatalf("Dispatch writes %+v and %d outbox rows, want none: the request fence refuses before anything is written", statuses.writes, outboxRowsOf(t, h, "LEGION-208"))
	}
	if at := recordedPhase(t, h, "LEGION-208"); at != phase.Accepting {
		t.Fatalf("LEGION-208 is recorded in %s, want accepting still", at)
	}
}

// newWorkflowAcceptanceHarness is newAcceptanceHarness with the workflow itself as the judgement
// and as the handler of each fact, and LEGION-208 recorded in accepting at generation 1, as an
// admitted issue is, so a sign-off is taken or refused as the daemon takes it. written is the
// sign-off's seam, given the harness and the engine. Dispatch shows LEGION-208 in needs_review at
// sequence 7, and the record has taken that event.
func newWorkflowAcceptanceHarness(t *testing.T, written func(ctx context.Context, h *harness, engine *workflow.Engine)) (*harness, *statusRecorder) {
	t.Helper()
	h := newHarness(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testDispatchProject}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	statuses := &statusRecorder{issues: map[string]dispatch.Issue{"LEGION-208": {Key: "LEGION-208", Status: "needs_review", LastSeq: 7}}}
	seedTree(t, h, "LEGION-208")
	setIssue(t, h, "LEGION-208", func(issue *record.Issue) { issue.Phase = phase.Accepting })
	recordSaw(t, h, "LEGION-208", "needs_review", "needs_review", 7)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Grants: credential.New(nil), Pool: h.store.Pool(), Record: records, Handlers: []intake.Handler{engine}, Dispatch: statuses,
		Acceptance: engine, AfterSignOffStatusWrite: func(ctx context.Context, _ string) { written(ctx, h, engine) }, AcceptanceRetryWait: time.Millisecond,
	}).Handler
	return h, statuses
}

// recordedPhase is the phase the daemon records issue in.
func recordedPhase(t *testing.T, h *harness, issue string) phase.Phase {
	t.Helper()
	var at string
	if err := h.store.Pool().QueryRow(t.Context(), "select phase from issues where key = $1", issue).Scan(&at); err != nil {
		t.Fatalf("read the phase of %s: %v", issue, err)
	}
	return phase.Phase(at)
}

// openStepOf is the run of the step issue stands in, read as the routes of an architect's request
// about that step read it (openStep, record.Store.OpenStep), in a read-only transaction of its own.
func openStepOf(ctx context.Context, t *testing.T, h *harness, issue string) record.StepEntry {
	t.Helper()
	var entry record.StepEntry
	if err := store.TransactWith(ctx, h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := record.NewStore().Issue(ctx, tx, issue)
		if err != nil || recorded == nil {
			return fmt.Errorf("read %s: %v (recorded %t)", issue, err, recorded != nil)
		}
		entry, err = record.NewStore().OpenStep(ctx, tx, issue, recorded.Generation, "")
		return err
	}); err != nil {
		t.Fatalf("read the run %s stands in: %v", issue, err)
	}
	return entry
}

// Two sign-offs of one issue can both pass the judgement before either records. Here the other
// one's fact takes the issue to retro while this one waits between its Dispatch write and its own
// fact, which the workflow then refuses: the run of accepting it read no longer stands
// (SIGNOFF_STALE_ENTRY, the fence every architect's request about that run meets). Dispatch keeps
// the retro the daemon records, not the needs_review this sign-off read before its write.
func TestASignOffThatLosesToAnotherLeavesTheAcceptanceInDispatch(t *testing.T) {
	h, statuses := newWorkflowAcceptanceHarness(t, func(ctx context.Context, h *harness, engine *workflow.Engine) {
		// The other sign-off is built as the route builds it: its architect's claim and the run of
		// accepting it read (openStep).
		entry := openStepOf(ctx, t, h, "LEGION-208")
		result, err := intake.ApplyFact(ctx, h.store.Pool(), "api", "the-other-sign-off",
			intake.SignOff{Issue: "LEGION-208", By: rootArchitect208, Entry: entry, Commit: headSHA}, engine)
		if err != nil || result.Refusal != nil {
			t.Fatalf("the other sign-off = %+v, %v; want it taken", result.Refusal, err)
		}
	})
	seedApproval(t, h, "LEGION-208", headSHA)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil),
		http.StatusConflict, "SIGNOFF_STALE_ENTRY")
	if at := recordedPhase(t, h, "LEGION-208"); at != phase.Retro {
		t.Fatalf("LEGION-208 is recorded in %s, want retro, the other sign-off's", at)
	}
	if got := statuses.issues["LEGION-208"].Status; got != "retro" {
		t.Fatalf("Dispatch shows LEGION-208 %s while the daemon records it accepted, in retro: the losing sign-off wrote back the status it read before its write", got)
	}
}

// The control of the race above, on the same workflow: the sign-off's fact is refused for an issue
// beneath it that entered the workflow after the judgement, the record still holds the issue in
// accepting, and Dispatch gets back the needs_review it showed before the write.
func TestASignOffRefusedInPlaceWritesBackTheStatusItReplaced(t *testing.T) {
	h, statuses := newWorkflowAcceptanceHarness(t, func(ctx context.Context, h *harness, _ *workflow.Engine) {
		parent := "LEGION-208"
		recordtest.Seed(t, h.store.Pool(), record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: "LEGION-208", Project: testProject, Title: "LEGION-209", Parent: &parent, Generation: 1, Status: "in_progress"}, phase.Planning)
	})
	seedApproval(t, h, "LEGION-208", headSHA)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil),
		http.StatusConflict, "SIGNOFF_CHILD_IN_WORKFLOW")
	if at := recordedPhase(t, h, "LEGION-208"); at != phase.Accepting {
		t.Fatalf("LEGION-208 is recorded in %s, want accepting still", at)
	}
	if want := []statusWrite{{"LEGION-208", "retro", 7}, {"LEGION-208", "needs_review", 8}}; !reflect.DeepEqual(statuses.writes, want) {
		t.Fatalf("Dispatch writes = %+v, want retro and then needs_review written back: %+v", statuses.writes, want)
	}
}

// The admission pass can move the issue from accepting to awaiting_children between the judgement
// and the fact, which the workflow then refuses. The record holds no acceptance, and a phase that
// waits writes no status of its own (workflow.PhaseStatus), so only the write back takes Dispatch
// off the retro that every other project's daemon reads as an acceptance.
func TestASignOffRefusedAfterAnotherMoveWritesBackTheStatusItReplaced(t *testing.T) {
	var h *harness
	h, facts, statuses := newAcceptanceHarness(t, nil, func(ctx context.Context, issue string) {
		setIssue(t, h, issue, func(stands *record.Issue) {
			stands.Phase = phase.AwaitingChildren
			stands.ChildrenWait = &record.ChildrenWait{Start: phase.Testing, Task: "Run the tests.", Reason: "OTHR-5 is open", Since: time.Now()}
		})
	})
	facts.refusal = &intake.Refusal{Status: http.StatusConflict, Code: "WAITING_ON_CHILDREN", Message: "LEGION-208 waits on its children"}
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil),
		http.StatusConflict, "WAITING_ON_CHILDREN")
	if want := []statusWrite{{"LEGION-208", "retro", 7}, {"LEGION-208", "needs_review", 8}}; !reflect.DeepEqual(statuses.writes, want) {
		t.Fatalf("Dispatch writes = %+v, want retro and then needs_review written back: %+v", statuses.writes, want)
	}
}

// A person closes the issue in Dispatch after the sign-off's retro write and before the event of
// that close reaches the daemon, and the sign-off's fact is then refused. Dispatch no longer shows
// the sign-off's own write, so nothing is written back over the person's done.
func TestARefusedSignOffLeavesAPersonsLaterCloseInDispatch(t *testing.T) {
	var statuses *statusRecorder
	h, facts, shown := newAcceptanceHarness(t, nil, func(_ context.Context, issue string) {
		statuses.moved(issue, "done")
	})
	statuses = shown
	facts.refusal = &intake.Refusal{Status: http.StatusConflict, Code: "SIGNOFF_CHILD_IN_WORKFLOW", Message: "LEGION-209 is still in the workflow"}
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil),
		http.StatusConflict, "SIGNOFF_CHILD_IN_WORKFLOW")
	if got := statuses.issues["LEGION-208"].Status; got != "done" {
		t.Fatalf("Dispatch shows LEGION-208 %s, want the person's done: the write back landed over it", got)
	}
}

// An event that leaves the status as the sign-off wrote it, a message on the issue, moves the
// sequence between the write and the write back. The write back is refused at the write's sequence
// (ISSUE_CHANGED), reads the issue again, finds the sign-off's retro still there, and writes back
// at the sequence it read.
func TestARefusedSignOffWritesBackOverAnEventThatKeptItsStatus(t *testing.T) {
	var statuses *statusRecorder
	h, facts, shown := newAcceptanceHarness(t, nil, func(_ context.Context, issue string) {
		moved := statuses.issues[issue]
		moved.LastSeq++
		statuses.issues[issue] = moved
	})
	statuses = shown
	facts.refusal = &intake.Refusal{Status: http.StatusConflict, Code: "SIGNOFF_CHILD_IN_WORKFLOW", Message: "LEGION-209 is still in the workflow"}
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil),
		http.StatusConflict, "SIGNOFF_CHILD_IN_WORKFLOW")
	if got := statuses.issues["LEGION-208"]; got.Status != "needs_review" || got.LastSeq != 10 {
		t.Fatalf("Dispatch shows LEGION-208 %s at sequence %d, want needs_review written back at 10, past the message at 9", got.Status, got.LastSeq)
	}
}

// A sign-off whose caller goes away after its retro write finishes the act all the same: the write
// landed in Dispatch, so a caller leaving must not undo it. Its fact is applied, and Dispatch keeps
// the retro the daemon then records; a fact the workflow refuses still writes the status back,
// since that write back repairs what the daemon itself wrote in Dispatch.
func TestASignOffWhoseCallerWentAwayAfterItsWriteFinishesTheAct(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refusal *intake.Refusal
		code    int
		shows   string
		applied int
	}{
		{name: "the fact is taken", code: http.StatusOK, shows: "retro", applied: 1},
		{name: "the fact is refused", refusal: &intake.Refusal{Status: http.StatusConflict, Code: "SIGNOFF_CHILD_IN_WORKFLOW", Message: "LEGION-209 is still in the workflow"},
			code: http.StatusConflict, shows: "needs_review", applied: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h, facts, statuses := newAcceptanceHarness(t, nil, func(context.Context, string) { cancel() })
			facts.refusal = tc.refusal
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			body, err := json.Marshal(map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA})
			if err != nil {
				t.Fatal(err)
			}
			answer := httptest.NewRecorder()
			h.handler.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/legion/v1/signoff", bytes.NewReader(body)).WithContext(ctx))
			signOffs := 0
			for _, fact := range facts.recorded() {
				if _, ok := fact.(intake.SignOff); ok {
					signOffs++
				}
			}
			if answer.Code != tc.code || signOffs != tc.applied {
				t.Fatalf("the sign-off whose caller went away = %d %s with facts %#v, want %d and the sign-off applied", answer.Code, answer.Body, facts.recorded(), tc.code)
			}
			if got := statuses.issues["LEGION-208"].Status; got != tc.shows {
				t.Fatalf("Dispatch shows LEGION-208 %s once its caller went away, want %s", got, tc.shows)
			}
		})
	}
}

// Two acceptances of one issue run one after the other: the second reads Dispatch, is judged and
// writes only once the first has settled, so it never reads the first one's write as the status
// to write back. The second is seen blocked on the issue's lock through issuelock.Locks.Waiting
// while the first stands between its own write and its fact, so the test times no window: either
// the second writes or ends while the first holds the lock, which fails at once, or it is seen
// waiting on that lock.
func TestASecondAcceptanceOfAnIssueWaitsForTheFirstToSettle(t *testing.T) {
	var calls atomic.Int32
	overlapped := make(chan struct{}, 1)
	second := make(chan *httptest.ResponseRecorder, 1)
	waiting := make(chan string, 1)
	locks := &issuelock.Locks{Waiting: func(issue string) { waiting <- issue }}
	var h *harness
	var grants [2]string
	h, _, statuses := newAcceptanceHarnessOn(t, &acceptanceJudge{}, func(context.Context, string) {
		if calls.Add(1) > 1 {
			overlapped <- struct{}{}
			return
		}
		go func() {
			second <- h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": grants[1], "issue": "LEGION-208", "commit": headSHA}, nil)
		}()
		select {
		case <-overlapped:
			t.Error("the second sign-off wrote retro while the first stood between its own write and its fact")
		case answer := <-second:
			t.Errorf("the second sign-off ended %d %s while the first stood between its own write and its fact", answer.Code, answer.Body)
			second <- answer
		case issue := <-waiting:
			if issue != "LEGION-208" {
				t.Errorf("the second sign-off waited on the lock of %s, want LEGION-208", issue)
			}
			// The first's fact has the daemon take its retro, which the stand-in handler does not
			// record: the second then reads a retro the record holds, not a move it has not taken.
			if _, err := h.store.Pool().Exec(context.Background(),
				"update issues set status = 'retro', dispatch_status = 'retro', last_dispatch_seq = 8 where key = 'LEGION-208'"); err != nil {
				t.Errorf("record LEGION-208's retro: %v", err)
			}
		case <-time.After(time.Minute):
			t.Error("the second sign-off neither wrote, ended nor waited on the issue's lock within a minute")
		}
	}, locks)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	grants = [2]string{architect.grant(t), architect.grant(t)}
	if first := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": grants[0], "issue": "LEGION-208", "commit": headSHA}, nil); first.Code != http.StatusOK {
		t.Fatalf("the first sign-off = %d %s, want 200", first.Code, first.Body)
	}
	select {
	case answer := <-second:
		if answer.Code != http.StatusOK {
			t.Fatalf("the second sign-off = %d %s, want 200", answer.Code, answer.Body)
		}
	case <-time.After(time.Minute):
		t.Fatal("the second sign-off did not end within a minute of the first")
	}
	if want := []string{"LEGION-208=retro", "LEGION-208=retro"}; !reflect.DeepEqual(statuses.acceptances, want) {
		t.Fatalf("acceptance writes = %q, want %q", statuses.acceptances, want)
	}
}

// movedWhileJudged is a judgement of sign_off and close_root before which move runs: what someone
// does in Dispatch after the route read the issue and before the route's own write.
type movedWhileJudged struct {
	AcceptanceJudge
	move func(ctx context.Context, issue string)
}

func (j movedWhileJudged) SignOffRefusal(ctx context.Context, tx pgx.Tx, fact intake.SignOff) (*intake.Refusal, bool, error) {
	j.move(ctx, fact.Issue)
	return j.AcceptanceJudge.SignOffRefusal(ctx, tx, fact)
}

func (j movedWhileJudged) CloseRootRefusal(ctx context.Context, tx pgx.Tx, fact intake.CloseRoot) (*intake.Refusal, error) {
	j.move(ctx, fact.Issue)
	return j.AcceptanceJudge.CloseRootRefusal(ctx, tx, fact)
}

// A person moves the issue in Dispatch after the route read it and before the route's own write:
// closes it under a sign-off, parks it under a close_root. The route writes at the sequence of its
// read, so Dispatch refuses the write, nothing is written over the person's move and nothing is
// recorded, and the route answers 409 ISSUE_CHANGED naming the status the person set. The control
// of each act moves nothing, and the act is taken.
func TestAnAcceptanceWritesNothingOverAPersonsMoveSinceItsRead(t *testing.T) {
	for _, tc := range []struct {
		name, route, writes, moved string
		body                       map[string]any
	}{
		{name: "sign_off under a person's close", route: "/legion/v1/signoff", writes: "retro", moved: "done", body: map[string]any{"commit": headSHA}},
		{name: "sign_off with no move", route: "/legion/v1/signoff", writes: "retro", body: map[string]any{"commit": headSHA}},
		{name: "close_root under a person's park", route: "/legion/v1/roots/close", writes: "done", moved: "backlog",
			body: map[string]any{"reason": "The human decided no change is needed."}},
		{name: "close_root with no move", route: "/legion/v1/roots/close", writes: "done",
			body: map[string]any{"reason": "The human decided no change is needed."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var statuses *statusRecorder
			judge := movedWhileJudged{AcceptanceJudge: &acceptanceJudge{}, move: func(ctx context.Context, issue string) {
				if tc.moved == "" {
					return
				}
				statuses.moved(issue, tc.moved)
			}}
			h, facts, shown := newAcceptanceHarness(t, judge, nil)
			statuses = shown
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			body := map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}
			for key, value := range tc.body {
				body[key] = value
			}
			answer := h.request(http.MethodPost, tc.route, body, nil)
			if tc.moved == "" {
				if answer.Code != http.StatusOK || statuses.issues["LEGION-208"].Status != tc.writes || len(facts.recorded()) != 1 {
					t.Fatalf("%s = %d %s, Dispatch %s, facts %#v; want 200, %s and the act's fact", tc.route, answer.Code, answer.Body,
						statuses.issues["LEGION-208"].Status, facts.recorded(), tc.writes)
				}
				return
			}
			if got := statuses.issues["LEGION-208"].Status; got != tc.moved {
				t.Fatalf("Dispatch shows LEGION-208 %s after %s answered %d %s, want the person's %s: the act's %s was written over it",
					got, tc.route, answer.Code, answer.Body, tc.moved, tc.writes)
			}
			if message := refused(t, answer, http.StatusConflict, "ISSUE_CHANGED"); !strings.Contains(message, tc.moved) {
				t.Fatalf("the refusal = %q, want it naming the person's %s", message, tc.moved)
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("facts = %#v, want none applied", got)
			}
		})
	}
}

// An event that leaves the status as the route read it, a message, moves the sequence between the
// read and the write. Dispatch refuses the write at the read's sequence; the route reads the issue
// again, finds the status it read there, and writes at that read's sequence.
func TestAnAcceptanceWritesAtANewReadOverAnEventThatKeptTheStatus(t *testing.T) {
	var statuses *statusRecorder
	judge := movedWhileJudged{AcceptanceJudge: &acceptanceJudge{}, move: func(_ context.Context, issue string) {
		moved := statuses.issues[issue]
		moved.LastSeq++
		statuses.issues[issue] = moved
	}}
	h, facts, shown := newAcceptanceHarness(t, judge, nil)
	statuses = shown
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	answer := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil)
	if answer.Code != http.StatusOK || len(facts.recorded()) != 1 {
		t.Fatalf("the sign-off = %d %s with facts %#v, want 200 and its fact", answer.Code, answer.Body, facts.recorded())
	}
	if got := statuses.issues["LEGION-208"]; got.Status != "retro" || got.LastSeq != 9 {
		t.Fatalf("Dispatch shows LEGION-208 %s at sequence %d, want retro written at 9, past the message at 8", got.Status, got.LastSeq)
	}
}

// A person moved the issue in Dispatch before the route read it, and the daemon has not taken that
// move yet: Dispatch shows, past the newest event the record took, a status that is neither the one
// that event showed nor the one the daemon holds the issue at, and its log names someone other than
// the daemon as the one who changed it. The route writes nothing over the move and records nothing,
// and answers 409 ISSUE_CHANGED naming the status Dispatch shows and who moved it. Written over, a
// person's close would be reopened as retro, and its event, once taken, would take the record out
// of the workflow while Dispatch kept the retro, which no repair puts back. A status the daemon
// itself holds the issue at, which Dispatch shows before its echo comes back, the daemon's own
// earlier write whose event is still on its way, and an event that kept the status, a message, are
// no such move: the act is taken over each.
func TestAnAcceptanceWritesNothingOverAPersonsMoveTheDaemonHasNotTaken(t *testing.T) {
	closeBody := map[string]any{"reason": "The human decided no change is needed."}
	signOffBody := map[string]any{"commit": headSHA}
	person := statusEvent{seq: 8, kind: "user", id: "alice"}
	daemon := statusEvent{seq: 8, kind: "session", id: dispatch.DaemonSession("LEGION-208")}
	for _, tc := range []struct {
		name, route, writes string
		body                map[string]any
		// own, saw and sawSeq are what the record holds (recordSaw); shows and at are what
		// Dispatch shows when the route reads it, and log is its status changes after sawSeq.
		own, saw, shows string
		sawSeq, at      int64
		log             []statusEvent
		moved           bool
	}{
		{name: "sign_off over a person's close", route: "/legion/v1/signoff", writes: "retro", body: signOffBody,
			own: "needs_review", saw: "needs_review", sawSeq: 7, shows: "done", at: 8, log: []statusEvent{person}, moved: true},
		{name: "sign_off over a person's move to backlog", route: "/legion/v1/signoff", writes: "retro", body: signOffBody,
			own: "needs_review", saw: "needs_review", sawSeq: 7, shows: "backlog", at: 8, log: []statusEvent{person}, moved: true},
		{name: "close_root over a person's move to icebox", route: "/legion/v1/roots/close", writes: "done", body: closeBody,
			own: "todo", saw: "todo", sawSeq: 7, shows: "icebox", at: 8, log: []statusEvent{person}, moved: true},
		{name: "sign_off over the status the daemon holds, before its echo", route: "/legion/v1/signoff", writes: "retro", body: signOffBody,
			own: "needs_review", saw: "testing", sawSeq: 7, shows: "needs_review", at: 8},
		{name: "sign_off over the daemon's own earlier write, its event still on its way", route: "/legion/v1/signoff", writes: "retro", body: signOffBody,
			own: "needs_review", saw: "needs_review", sawSeq: 7, shows: "in_progress", at: 8, log: []statusEvent{daemon}},
		{name: "close_root after a message the record has not taken", route: "/legion/v1/roots/close", writes: "done", body: closeBody,
			own: "todo", saw: "todo", sawSeq: 7, shows: "todo", at: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, statuses := newAcceptanceHarness(t, &acceptanceJudge{}, nil)
			recordSaw(t, h, "LEGION-208", tc.own, tc.saw, tc.sawSeq)
			statuses.issues["LEGION-208"] = dispatch.Issue{Key: "LEGION-208", Status: tc.shows, LastSeq: tc.at}
			statuses.events = map[string][]statusEvent{"LEGION-208": tc.log}
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			body := map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}
			for key, value := range tc.body {
				body[key] = value
			}
			answer := h.request(http.MethodPost, tc.route, body, nil)
			if !tc.moved {
				if answer.Code != http.StatusOK || statuses.issues["LEGION-208"].Status != tc.writes || len(facts.recorded()) != 1 {
					t.Fatalf("%s = %d %s, Dispatch %s, facts %#v; want 200, %s and the act's fact", tc.route, answer.Code, answer.Body,
						statuses.issues["LEGION-208"].Status, facts.recorded(), tc.writes)
				}
				return
			}
			if len(statuses.writes) != 0 || statuses.issues["LEGION-208"].Status != tc.shows {
				t.Fatalf("%s wrote %+v and Dispatch shows %s, want nothing written over the person's %s",
					tc.route, statuses.writes, statuses.issues["LEGION-208"].Status, tc.shows)
			}
			if message := refused(t, answer, http.StatusConflict, "ISSUE_CHANGED"); !strings.Contains(message, tc.shows) || !strings.Contains(message, tc.saw) {
				t.Fatalf("the refusal = %q, want it naming the %s Dispatch shows and the %s the daemon last took", message, tc.shows, tc.saw)
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("facts = %#v, want none applied", got)
			}
		})
	}
}

// Dispatch's refusal of the write that lacks Dispatch's own body, a proxy's 5xx in front of it,
// names no code (dispatch.Error.Code is empty). The route still answers a code a caller can branch
// on, DISPATCH_FAILED, and records nothing; a refusal Dispatch coded keeps its code.
func TestAnAcceptanceWriteRefusedWithNoCodeAnswersDispatchFailed(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  *dispatch.Error
		code string
	}{
		{name: "a proxy's 5xx with no body", err: &dispatch.Error{Status: http.StatusBadGateway, Message: "502 Bad Gateway"}, code: "DISPATCH_FAILED"},
		{name: "a coded refusal", err: &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CLOSED", Message: "issue is closed"}, code: "ISSUE_CLOSED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, statuses := newAcceptanceHarness(t, &acceptanceJudge{}, nil)
			statuses.err = tc.err
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil),
				http.StatusBadGateway, tc.code)
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("facts = %#v, want none applied", got)
			}
		})
	}
}

// With Dispatch's parent status rule on (R24), close_root's flagged done is refused 409
// PARENT_STATUS_CONFLICT, ahead of the open-child check, naming every issue that holds the rule
// with its relation. Over the daemon's real Dispatch client, against a stand-in Dispatch that
// answers so, close_root answers 409 SIGNOFF_CHILD_OPEN naming the children, an iceboxed child of
// another project among them, and not the parent; it applies no fact, writes nothing back and
// leaves the record as it was. With the rule off, a flagged write is refused FOREIGN_CHILD_OPEN,
// which TestAnAcceptanceIsWrittenInDispatchBeforeItsFact pins.
func TestACloseRootRefusedByTheParentStatusRuleNamesTheChildrenThatHoldIt(t *testing.T) {
	var patches []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Dispatch's keyed layer names a keyed request's key back on every answer.
		if key := r.Header.Get(dispatch.IdempotencyKeyHeader); key != "" {
			w.Header().Set(dispatch.IdempotencyKeyHeader, key)
		}
		switch {
		// The daemon reads one issue through its row (dispatch.Client.IssueRow).
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/LEGION-208" && r.URL.RawQuery == "exclude=artifacts":
			_, _ = w.Write([]byte(`{"key":"LEGION-208","title":"LEGION-208","status":"todo","last_seq":7}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/issues/LEGION-208":
			var patch map[string]any
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
				t.Errorf("decode the PATCH: %v", err)
			}
			patches = append(patches, patch)
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"PARENT_STATUS_CONFLICT","error":"this change would leave a parent's status out of line with its children's.","issues":[` +
				`{"key":"OTHR-5","title":"Tidal gauge","status":"icebox","relation":"child"},` +
				`{"key":"LEGION-209","title":"LEGION-209","status":"in_progress","relation":"child"},` +
				`{"key":"OTHR-1","title":"Billing","status":"backlog","relation":"parent"}]}`))
		default:
			t.Errorf("unexpected Dispatch call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	h := newHarness(t)
	facts := &factRecorder{}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(), Handlers: []intake.Handler{facts},
		Dispatch: dispatch.New(server.URL, dispatch.BearerTransport("dispatch-test-token", nil)), Acceptance: &acceptanceJudge{},
	}).Handler
	seedTree(t, h, "LEGION-208", "LEGION-209")
	recordSaw(t, h, "LEGION-208", "todo", "todo", 7)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)

	answer := h.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208",
		"reason": "The human decided no change is needed."}, nil)
	message := refused(t, answer, http.StatusConflict, "SIGNOFF_CHILD_OPEN")
	if !strings.Contains(message, "OTHR-5 (OTHR, icebox)") || !strings.Contains(message, "LEGION-209 (LEGION, in_progress)") || strings.Contains(message, "OTHR-1") {
		t.Fatalf("the refusal = %q, want it naming OTHR-5 and LEGION-209, the children, and not OTHR-1, the parent", message)
	}
	if len(patches) != 1 || patches[0]["status"] != "done" || patches[0]["refuse_open_foreign_children"] != true {
		t.Fatalf("Dispatch writes = %#v, want the one flagged done and no write back", patches)
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none applied", got)
	}
	var status, shown string
	var seq int64
	if err := h.store.Pool().QueryRow(t.Context(), "select status, dispatch_status, last_dispatch_seq from issues where key = 'LEGION-208'").Scan(&status, &shown, &seq); err != nil ||
		status != "todo" || shown != "todo" || seq != 7 {
		t.Fatalf("the record of LEGION-208 = %s, %s at %d (%v), want todo, todo at 7 as it was", status, shown, seq, err)
	}
}

// seedSinksPlan replaces the plan rows of LEGION-208 at treeGeneration with tasks a and b, each
// waiting at no act, and, for oneSink, a third task z that needs both, so the plan has one task
// that no task needs; without it a and b are two such tasks, which holds the issue
// (record.SinksHold). The rows are written directly, since no writer of a plan stores two such
// tasks.
func seedSinksPlan(t *testing.T, h *harness, oneSink bool) {
	t.Helper()
	const key = "LEGION-208"
	version := record.PlanVersion{Issue: key, Generation: treeGeneration, Version: 5, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: rootArchitect208, GivenAt: time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)}
	tasks := []record.PlanTask{
		{Issue: key, Generation: treeGeneration, Task: "a", PlanVersion: 5, BlockText: "Task a.", State: record.TaskWaiting},
		{Issue: key, Generation: treeGeneration, Task: "b", PlanVersion: 5, BlockText: "Task b.", State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: treeGeneration, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-a"},
		{Issue: key, Generation: treeGeneration, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-b"},
	}
	if oneSink {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: treeGeneration, Task: "z", PlanVersion: 5, BlockText: "Task z.",
			Needs: []string{"a", "b"}, State: record.TaskWaiting})
		steps = append(steps, record.PlanStep{Issue: key, Generation: treeGeneration, Task: "z", Position: 1, Role: "implementer",
			Type: "implementation", Agent: "implementer-z"})
	}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "delete from plan_tasks where issue = $1 and generation = $2", key, int64(treeGeneration)); err != nil {
			return err
		}
		return record.NewStore().PutPlan(ctx, tx, version, tasks, steps)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
}

// The two routes whose judgement runs before the fact (SignOffRefusal, CloseRootRefusal) answer
// the hold of an issue for its plan's tasks that no task needs right after the request's fences,
// as the fact does (Engine.apply), so the owning architect's sign_off and close_root of a held
// issue are answered 409 PLAN_SINKS_HELD with the words that name the version that ends the hold,
// and nothing is written in Dispatch or the outbox. Before, each route's judgement went on past
// the fences to its own refusals, which read the plan's tasks without the hold: a sign-off was
// refused for the step the issue stands in, and the close of a held root went on to read its
// branches from GitHub. The close runs on heldRootWorkflowHarness, whose GitHub answers every
// compare 500, so the held root is answered before its branches are read, and GitHub is asked
// nothing. The control of each is the same call on a plan of one such task, which the hold does
// not answer: its close reads GitHub and is answered 502 CLOSE_BRANCHES_UNREAD, as
// TestTheRecordsRefusalOfAHeldRootComesBeforeTheReadOfItsBranches's control is.
func TestTheSignOffAndCloseRoutesOfAHeldPlanAnswerTheHold(t *testing.T) {
	for _, tc := range []struct {
		name    string
		oneSink bool
	}{
		{name: "held"},
		{name: "control: one sink", oneSink: true},
	} {
		t.Run("sign_off: "+tc.name, func(t *testing.T) {
			h, statuses := newWorkflowAcceptanceHarness(t, func(context.Context, *harness, *workflow.Engine) {})
			seedSinksPlan(t, h, tc.oneSink)
			rows := outboxRowsOf(t, h, "LEGION-208")
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			answer := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "commit": headSHA}, nil)
			heldAnswer := answer.Code == http.StatusConflict && strings.Contains(answer.Body.String(), "PLAN_SINKS_HELD")
			switch {
			case !tc.oneSink && (!heldAnswer || !strings.Contains(answer.Body.String(), "registers a new version of the plan (register_plan)")):
				t.Fatalf("the owning architect's sign_off of the held LEGION-208 = %d %s, want 409 PLAN_SINKS_HELD with the words that name the version",
					answer.Code, answer.Body)
			case tc.oneSink && heldAnswer:
				t.Fatalf("the sign_off of the one-sink LEGION-208 = %d %s, want no answer of the hold", answer.Code, answer.Body)
			}
			if !tc.oneSink && (len(statuses.writes) != 0 || outboxRowsOf(t, h, "LEGION-208") != rows) {
				t.Fatalf("Dispatch writes %+v and %d outbox rows (%d before), want none written: the hold is answered before anything is written",
					statuses.writes, outboxRowsOf(t, h, "LEGION-208"), rows)
			}
		})
		t.Run("close_root: "+tc.name, func(t *testing.T) {
			github := newHeldRootGitHub(t)
			github.compareStatus = http.StatusInternalServerError
			h, statuses, architect := heldRootWorkflowHarness(t, github)
			seedSinksPlan(t, h, tc.oneSink)
			rows := outboxRowsOf(t, h, "LEGION-208")
			answer := h.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{
				"grantId": architect.grant(t), "issue": "LEGION-208", "reason": "The person answered: close it.",
			}, nil)
			if tc.oneSink {
				refused(t, answer, http.StatusBadGateway, "CLOSE_BRANCHES_UNREAD")
				if len(github.paths()) == 0 {
					t.Fatalf("the close of the one-sink LEGION-208 asked GitHub nothing, want its branches read")
				}
			} else {
				if answer.Code != http.StatusConflict || !strings.Contains(answer.Body.String(), "PLAN_SINKS_HELD") ||
					!strings.Contains(answer.Body.String(), "registers a new version of the plan (register_plan)") {
					t.Fatalf("the owning architect's close_root of the held LEGION-208 = %d %s, want 409 PLAN_SINKS_HELD with the words that name the version",
						answer.Code, answer.Body)
				}
				if paths := github.paths(); len(paths) != 0 {
					t.Fatalf("the close of the held LEGION-208 asked GitHub for %q, want nothing: the hold is answered before the branches are read", paths)
				}
			}
			if len(statuses.writes) != 0 || len(statuses.acceptances) != 0 || outboxRowsOf(t, h, "LEGION-208") != rows {
				t.Fatalf("Dispatch writes %+v, acceptances %q and %d outbox rows (%d before), want none written", statuses.writes, statuses.acceptances,
					outboxRowsOf(t, h, "LEGION-208"), rows)
			}
		})
	}
}
