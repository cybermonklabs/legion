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
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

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

func newAcceptanceHarness(t *testing.T, judge AcceptanceJudge, written func(context.Context, string)) (*harness, *factRecorder, *statusRecorder) {
	t.Helper()
	return newAcceptanceHarnessOn(t, judge, written, nil)
}

func newAcceptanceHarnessOn(t *testing.T, judge AcceptanceJudge, written func(context.Context, string), locks *issuelock.Locks) (*harness, *factRecorder, *statusRecorder) {
	t.Helper()
	h := newHarness(t)
	facts := &factRecorder{}
	statuses := &statusRecorder{issues: map[string]dispatch.Issue{"LEGION-208": {Key: "LEGION-208", Status: "needs_review", LastSeq: 7}}}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(), Handlers: []intake.Handler{facts}, Dispatch: statuses,
		Acceptance: judge, AfterSignOffStatusWrite: written, IssueLocks: locks, AcceptanceRetryWait: time.Millisecond,
		Log: slog.New(slog.NewTextHandler(h.serverLog, nil)),
	}).Handler
	seedTree(t, h, "LEGION-208", "LEGION-209")
	recordSaw(t, h, "LEGION-208", "needs_review", "needs_review", 7)
	return h, facts, statuses
}

func recordSaw(t *testing.T, h *harness, key, own, shown string, seq int64) {
	t.Helper()
	if _, err := h.store.Pool().Exec(t.Context(), "update issues set status = $2, dispatch_status = $3, last_dispatch_seq = $4 where key = $1",
		key, own, shown, seq); err != nil {
		t.Fatalf("set what the record of %s saw: %v", key, err)
	}
}

func TestAnAcceptanceIsWrittenInDispatchBeforeItsFact(t *testing.T) {
	t.Parallel()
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
		answer := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil)
		if answer.Code == http.StatusOK {
			return answer.Code, ""
		}
		return answer.Code, refused(t, answer, answer.Code, "SIGNOFF_CHILD_OPEN")
	}

	judge.refusal = &intake.Refusal{Status: http.StatusConflict, Code: "SIGNOFF_OUTSIDE_ACCEPTING", Message: "LEGION-208 is in phase planning"}
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusConflict, "SIGNOFF_OUTSIDE_ACCEPTING")
	if len(statuses.writes) != 0 || len(facts.recorded()) != 0 || len(seen) != 0 {
		t.Fatalf("a sign-off the workflow refused wrote %+v, applied %#v and ran the seam %q, want none", statuses.writes, facts.recorded(), seen)
	}
	if want := []string{"sign_off LEGION-208"}; !reflect.DeepEqual(judge.asked, want) || !judge.judged[0] {
		t.Fatalf("the judgement was asked %q (in a transaction: %v), want %q", judge.asked, judge.judged, want)
	}
	judge.refusal = nil

	statuses.foreignOpen = map[string][]dispatch.ForeignChild{"LEGION-208": {{Key: "OTHR-5", Project: "OTHR", Status: "triage"}, {Key: "OTHR-7", Project: "OTHR", Status: "in_progress"}}}
	status, message := signOff()
	if status != http.StatusConflict || !strings.Contains(message, "OTHR-5 (OTHR, triage), OTHR-7 (OTHR, in_progress)") || !strings.Contains(message, "Sign off again") {
		t.Fatalf("the sign-off over open children of another project = %d %q, want 409 SIGNOFF_CHILD_OPEN naming both", status, message)
	}
	if len(statuses.writes) != 0 || len(facts.recorded()) != 0 || len(seen) != 0 {
		t.Fatalf("a sign-off Dispatch refused wrote %+v, applied %#v and ran the seam %q, want none", statuses.writes, facts.recorded(), seen)
	}
	statuses.foreignOpen = nil

	if status, message := signOff(); status != http.StatusOK {
		t.Fatalf("the sign-off = %d %q, want 200", status, message)
	}
	if want := []string{"LEGION-208=retro"}; !reflect.DeepEqual(statuses.acceptances, want) {
		t.Fatalf("acceptance writes = %q, want %q", statuses.acceptances, want)
	}
	if want := []string{"LEGION-208 retro with "}; !reflect.DeepEqual(seen, want) {
		t.Fatalf("the seam saw %q, want Dispatch at retro and no fact applied yet: %q", seen, want)
	}
	entry := openStepOf(t.Context(), t, h, "LEGION-208")
	if entry == (record.StepEntry{}) {
		t.Fatal("the record of LEGION-208 holds no open run of a step; the sign-off names none and this proves nothing of it")
	}
	if got := facts.recorded(); len(got) != 1 || got[0] != (intake.SignOff{Issue: "LEGION-208", By: architect.token, Generation: treeGeneration, Entry: entry}) {
		t.Fatalf("facts = %#v, want the sign-off naming the run %+v", got, entry)
	}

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

func TestAnAcceptanceWhoseFactDoesNotTakeWritesTheStatusBack(t *testing.T) {
	t.Parallel()
	h, facts, statuses := newAcceptanceHarness(t, nil, nil)
	facts.refusal = &intake.Refusal{Status: http.StatusConflict, Code: "SIGNOFF_RESTING_ROOT_IN_WORKFLOW", Message: "LEGION-300 rests on LEGION-208"}
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusConflict, "SIGNOFF_RESTING_ROOT_IN_WORKFLOW")
	if want := []statusWrite{{"LEGION-208", "retro", 7}, {"LEGION-208", "needs_review", 8}}; !reflect.DeepEqual(statuses.writes, want) {
		t.Fatalf("Dispatch writes = %+v, want retro and then needs_review written back: %+v", statuses.writes, want)
	}

	setIssue(t, h, "LEGION-208", func(issue *record.Issue) { issue.Phase, issue.Status = phase.Done, "done" })
	statuses.writes = nil
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusConflict, "SIGNOFF_RESTING_ROOT_IN_WORKFLOW")
	if want := []statusWrite{{"LEGION-208", "retro", 9}}; !reflect.DeepEqual(statuses.writes, want) {
		t.Fatalf("Dispatch writes over an issue the record holds out of the workflow = %+v, want retro alone: %+v", statuses.writes, want)
	}
}

func TestAnAcceptanceWhoseAnswerWasLostIsSentAgainUnderItsKey(t *testing.T) {
	t.Parallel()
	h, facts, statuses := newAcceptanceHarness(t, nil, nil)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	signOff := func() *httptest.ResponseRecorder {
		t.Helper()
		return h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil)
	}

	statuses.lostAnswer = errors.New("read the answer of PATCH /api/v1/issues/LEGION-208: unexpected EOF")
	if answer := signOff(); answer.Code != http.StatusOK {
		t.Fatalf("the sign-off whose write landed and whose answer was lost = %d: %s, want 200", answer.Code, answer.Body)
	}
	if want := []string{"LEGION-208=retro"}; !slices.Equal(statuses.acceptances, want) || len(facts.recorded()) != 1 || statuses.keyedRuns != 1 {
		t.Fatalf("acceptance writes %q, facts %#v and %d keyed runs; want the one retro, run once, and its sign-off applied", statuses.acceptances, facts.recorded(), statuses.keyedRuns)
	}

	h, facts, statuses = newAcceptanceHarness(t, nil, nil)
	architect = newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.err = errors.New("dial tcp 127.0.0.1:8080: i/o timeout")
	message := refused(t, signOff(), http.StatusBadGateway, "DISPATCH_FAILED")
	if len(facts.recorded()) != 0 || len(statuses.acceptances) != 0 || !strings.Contains(message, "did not settle") || !strings.Contains(message, "writes needs_review back if it landed") {
		t.Fatalf("with Dispatch settling nothing, facts %#v, writes %q and the answer %q; want nothing applied and the answer naming the settling", facts.recorded(), statuses.acceptances, message)
	}
	setBackQueued(t, h, "LEGION-208", "retro", "needs_review", 7)
}

func TestAMessageBetweenTheReadAndTheRepeatChangesNothingAKeySettles(t *testing.T) {
	t.Parallel()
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
			if answer := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil); answer.Code != http.StatusOK {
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

func TestAnAcceptanceKeyFitsDispatchsBound(t *testing.T) {
	t.Parallel()
	act := acceptAct{act: "close_root", issue: "LONGPROJECTKEY-1234567"}
	first, second := acceptanceKey(act), acceptanceKey(act)
	if len(first) > dispatch.IdempotencyKeyMax || first == second {
		t.Fatalf("acceptance keys %q and %q: want each at most %d characters and the two different", first, second, dispatch.IdempotencyKeyMax)
	}
}

func TestAnUnechoedRefusalIsNoVerdictOnTheRequest(t *testing.T) {
	t.Parallel()
	h, facts, statuses := newAcceptanceHarness(t, nil, nil)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.beforeAcceptance = func(dispatch.AcceptanceWrite, int) (dispatch.Issue, bool, error) {
		return dispatch.Issue{}, true, &dispatch.Error{Status: http.StatusConflict, Code: dispatch.ForeignChildOpen, Message: "LEGION-208 has an open child of another project",
			Issues: []dispatch.ForeignChild{{Key: "OTHR-5", Project: "OTHR", Status: "triage"}}}
	}
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusBadGateway, "DISPATCH_FAILED")
	if len(facts.recorded()) != 0 {
		t.Fatalf("facts = %#v, want none applied", facts.recorded())
	}
	setBackQueued(t, h, "LEGION-208", "retro", "needs_review", 7)
}

func TestAKeyCommittedWithNoStatusChangeKeepsTheSetBack(t *testing.T) {
	t.Parallel()
	h, facts, statuses := newAcceptanceHarness(t, nil, nil)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.beforeAcceptance = func(dispatch.AcceptanceWrite, int) (dispatch.Issue, bool, error) {
		return dispatch.Issue{}, true, &dispatch.Error{Status: http.StatusConflict, Code: dispatch.IdempotencyKeyCommitted, Echoed: true}
	}
	message := refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusBadGateway, "DISPATCH_FAILED")
	if len(facts.recorded()) != 0 || !strings.Contains(message, "KEY_COMMITTED") || !strings.Contains(message, "fences that write") {
		t.Fatalf("with KEY_COMMITTED and no status change, facts %#v and the answer %q; want nothing applied and the answer naming the fence", facts.recorded(), message)
	}
	setBackQueued(t, h, "LEGION-208", "retro", "needs_review", 7)
}

func TestAnAcceptanceDeletesItsSetBackWhereDispatchRefusedTheWrite(t *testing.T) {
	t.Parallel()
	h, _, statuses := newAcceptanceHarness(t, nil, nil)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.foreignOpen = map[string][]dispatch.ForeignChild{"LEGION-208": {{Key: "OTHR-5", Project: "OTHR", Status: "triage"}}}
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusConflict, "SIGNOFF_CHILD_OPEN")
	if rows := outboxRowsOf(t, h, "LEGION-208"); rows != 0 {
		t.Fatalf("outbox rows of LEGION-208 after Dispatch refused the write = %d, want its set-back deleted", rows)
	}
}

func TestAnAcceptanceQueuesItsSetBackBeforeItsWrite(t *testing.T) {
	t.Parallel()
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
	if answer := signed.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": signer.grant(t), "issue": "LEGION-208"}, nil); answer.Code != http.StatusOK {
		t.Fatalf("the sign-off = %d: %s, want 200", answer.Code, answer.Body)
	}
	if queued != 1 {
		t.Fatalf("outbox rows of LEGION-208 once the sign-off's write landed = %d, want its set-back queued before the write", queued)
	}
}

func TestASignOffBeforeAnotherStepWritesNothingAhead(t *testing.T) {
	t.Parallel()
	h, facts, statuses := newAcceptanceHarness(t, &acceptanceJudge{laterStep: true}, nil)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	if answer := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil); answer.Code != http.StatusOK {
		t.Fatalf("the sign-off before a later step = %d: %s, want 200", answer.Code, answer.Body)
	}
	if len(statuses.writes) != 0 || len(facts.recorded()) != 1 || outboxRowsOf(t, h, "LEGION-208") != 0 {
		t.Fatalf("Dispatch writes %+v, facts %#v and %d outbox rows; want no write, the sign-off applied and nothing to settle", statuses.writes, facts.recorded(), outboxRowsOf(t, h, "LEGION-208"))
	}
}

func TestAnAcceptanceTheRequestFenceRefusesWritesNothing(t *testing.T) {
	t.Parallel()
	h, statuses := newWorkflowAcceptanceHarness(t, func(context.Context, *harness, *workflow.Engine) {})
	if _, err := h.store.Pool().Exec(t.Context(), "update issues set generation = 1 where key = 'LEGION-208'"); err != nil {
		t.Fatalf("put LEGION-208 on generation 1: %v", err)
	}
	statuses.beforeRead = func(ctx context.Context, issue string) {
		statuses.beforeRead = nil
		if _, err := h.store.Pool().Exec(ctx, "update issues set generation = generation + 1 where key = $1", issue); err != nil {
			t.Errorf("move %s to its next generation: %v", issue, err)
		}
	}
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusConflict, "SIGNOFF_STALE_GENERATION")
	if len(statuses.writes) != 0 || outboxRowsOf(t, h, "LEGION-208") != 0 {
		t.Fatalf("Dispatch writes %+v and %d outbox rows, want none: the request fence refuses before anything is written", statuses.writes, outboxRowsOf(t, h, "LEGION-208"))
	}
	if at := recordedPhase(t, h, "LEGION-208"); at != phase.Accepting {
		t.Fatalf("LEGION-208 is recorded in %s, want accepting still", at)
	}
}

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

func recordedPhase(t *testing.T, h *harness, issue string) phase.Phase {
	t.Helper()
	var at string
	if err := h.store.Pool().QueryRow(t.Context(), "select phase from issues where key = $1", issue).Scan(&at); err != nil {
		t.Fatalf("read the phase of %s: %v", issue, err)
	}
	return phase.Phase(at)
}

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

func TestASignOffThatLosesToAnotherLeavesTheAcceptanceInDispatch(t *testing.T) {
	t.Parallel()
	h, statuses := newWorkflowAcceptanceHarness(t, func(ctx context.Context, h *harness, engine *workflow.Engine) {
		entry := openStepOf(ctx, t, h, "LEGION-208")
		result, err := intake.ApplyFact(ctx, h.store.Pool(), "api", "the-other-sign-off",
			intake.SignOff{Issue: "LEGION-208", By: rootArchitect208, Entry: entry}, engine)
		if err != nil || result.Refusal != nil {
			t.Fatalf("the other sign-off = %+v, %v; want it taken", result.Refusal, err)
		}
	})
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusConflict, "SIGNOFF_STALE_ENTRY")
	if at := recordedPhase(t, h, "LEGION-208"); at != phase.Retro {
		t.Fatalf("LEGION-208 is recorded in %s, want retro, the other sign-off's", at)
	}
	if got := statuses.issues["LEGION-208"].Status; got != "retro" {
		t.Fatalf("Dispatch shows LEGION-208 %s while the daemon records it accepted, in retro: the losing sign-off wrote back the status it read before its write", got)
	}
}

func TestASignOffRefusedInPlaceWritesBackTheStatusItReplaced(t *testing.T) {
	t.Parallel()
	h, statuses := newWorkflowAcceptanceHarness(t, func(ctx context.Context, h *harness, _ *workflow.Engine) {
		parent := "LEGION-208"
		recordtest.Seed(t, h.store.Pool(), record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: "LEGION-208", Project: testProject, Title: "LEGION-209", Parent: &parent, Generation: 1, Status: "in_progress"}, phase.Planning)
	})
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusConflict, "SIGNOFF_CHILD_IN_WORKFLOW")
	if at := recordedPhase(t, h, "LEGION-208"); at != phase.Accepting {
		t.Fatalf("LEGION-208 is recorded in %s, want accepting still", at)
	}
	if want := []statusWrite{{"LEGION-208", "retro", 7}, {"LEGION-208", "needs_review", 8}}; !reflect.DeepEqual(statuses.writes, want) {
		t.Fatalf("Dispatch writes = %+v, want retro and then needs_review written back: %+v", statuses.writes, want)
	}
}

func TestASignOffRefusedAfterAnotherMoveWritesBackTheStatusItReplaced(t *testing.T) {
	t.Parallel()
	var h *harness
	h, facts, statuses := newAcceptanceHarness(t, nil, func(ctx context.Context, issue string) {
		setIssue(t, h, issue, func(stands *record.Issue) {
			stands.Phase = phase.AwaitingChildren
			stands.ChildrenWait = &record.ChildrenWait{Start: phase.Testing, Task: "Run the tests.", Reason: "OTHR-5 is open", Since: time.Now()}
		})
	})
	facts.refusal = &intake.Refusal{Status: http.StatusConflict, Code: "WAITING_ON_CHILDREN", Message: "LEGION-208 waits on its children"}
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusConflict, "WAITING_ON_CHILDREN")
	if want := []statusWrite{{"LEGION-208", "retro", 7}, {"LEGION-208", "needs_review", 8}}; !reflect.DeepEqual(statuses.writes, want) {
		t.Fatalf("Dispatch writes = %+v, want retro and then needs_review written back: %+v", statuses.writes, want)
	}
}

func TestARefusedSignOffLeavesAPersonsLaterCloseInDispatch(t *testing.T) {
	t.Parallel()
	var statuses *statusRecorder
	h, facts, shown := newAcceptanceHarness(t, nil, func(_ context.Context, issue string) {
		statuses.moved(issue, "done")
	})
	statuses = shown
	facts.refusal = &intake.Refusal{Status: http.StatusConflict, Code: "SIGNOFF_CHILD_IN_WORKFLOW", Message: "LEGION-209 is still in the workflow"}
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusConflict, "SIGNOFF_CHILD_IN_WORKFLOW")
	if got := statuses.issues["LEGION-208"].Status; got != "done" {
		t.Fatalf("Dispatch shows LEGION-208 %s, want the person's done: the write back landed over it", got)
	}
}

func TestARefusedSignOffWritesBackOverAnEventThatKeptItsStatus(t *testing.T) {
	t.Parallel()
	var statuses *statusRecorder
	h, facts, shown := newAcceptanceHarness(t, nil, func(_ context.Context, issue string) {
		moved := statuses.issues[issue]
		moved.LastSeq++
		statuses.issues[issue] = moved
	})
	statuses = shown
	facts.refusal = &intake.Refusal{Status: http.StatusConflict, Code: "SIGNOFF_CHILD_IN_WORKFLOW", Message: "LEGION-209 is still in the workflow"}
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusConflict, "SIGNOFF_CHILD_IN_WORKFLOW")
	if got := statuses.issues["LEGION-208"]; got.Status != "needs_review" || got.LastSeq != 10 {
		t.Fatalf("Dispatch shows LEGION-208 %s at sequence %d, want needs_review written back at 10, past the message at 9", got.Status, got.LastSeq)
	}
}

func TestASignOffWhoseCallerWentAwayAfterItsWriteFinishesTheAct(t *testing.T) {
	t.Parallel()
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
			body, err := json.Marshal(map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"})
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

func TestASecondAcceptanceOfAnIssueWaitsForTheFirstToSettle(t *testing.T) {
	t.Parallel()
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
			second <- h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": grants[1], "issue": "LEGION-208"}, nil)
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
			if _, err := h.store.Pool().Exec(context.Background(),
				"update issues set status = 'retro', dispatch_status = 'retro', last_dispatch_seq = 8 where key = 'LEGION-208'"); err != nil {
				t.Errorf("record LEGION-208's retro: %v", err)
			}
		case <-testwait.Context(t).Done():
			t.Error("the second sign-off neither wrote, ended nor waited on the issue's lock before the test binary's deadline")
		}
	}, locks)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	grants = [2]string{architect.grant(t), architect.grant(t)}
	if first := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": grants[0], "issue": "LEGION-208"}, nil); first.Code != http.StatusOK {
		t.Fatalf("the first sign-off = %d %s, want 200", first.Code, first.Body)
	}
	if answer := testwait.Receive(t, "the second sign-off to end after the first", second); answer.Code != http.StatusOK {
		t.Fatalf("the second sign-off = %d %s, want 200", answer.Code, answer.Body)
	}
	if want := []string{"LEGION-208=retro", "LEGION-208=retro"}; !reflect.DeepEqual(statuses.acceptances, want) {
		t.Fatalf("acceptance writes = %q, want %q", statuses.acceptances, want)
	}
}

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

func TestAnAcceptanceWritesNothingOverAPersonsMoveSinceItsRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, route, writes, moved string
		body                       map[string]any
	}{
		{name: "sign_off under a person's close", route: "/legion/v1/signoff", writes: "retro", moved: "done"},
		{name: "sign_off with no move", route: "/legion/v1/signoff", writes: "retro"},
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

func TestAnAcceptanceWritesAtANewReadOverAnEventThatKeptTheStatus(t *testing.T) {
	t.Parallel()
	var statuses *statusRecorder
	judge := movedWhileJudged{AcceptanceJudge: &acceptanceJudge{}, move: func(_ context.Context, issue string) {
		moved := statuses.issues[issue]
		moved.LastSeq++
		statuses.issues[issue] = moved
	}}
	h, facts, shown := newAcceptanceHarness(t, judge, nil)
	statuses = shown
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	answer := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil)
	if answer.Code != http.StatusOK || len(facts.recorded()) != 1 {
		t.Fatalf("the sign-off = %d %s with facts %#v, want 200 and its fact", answer.Code, answer.Body, facts.recorded())
	}
	if got := statuses.issues["LEGION-208"]; got.Status != "retro" || got.LastSeq != 9 {
		t.Fatalf("Dispatch shows LEGION-208 %s at sequence %d, want retro written at 9, past the message at 8", got.Status, got.LastSeq)
	}
}

func TestAnAcceptanceWritesNothingOverAPersonsMoveTheDaemonHasNotTaken(t *testing.T) {
	t.Parallel()
	closeBody := map[string]any{"reason": "The human decided no change is needed."}
	person := statusEvent{seq: 8, kind: "user", id: "alice"}
	daemon := statusEvent{seq: 8, kind: "session", id: dispatch.DaemonSession("LEGION-208")}
	for _, tc := range []struct {
		name, route, writes string
		body                map[string]any
		own, saw, shows     string
		sawSeq, at          int64
		log                 []statusEvent
		moved               bool
	}{
		{name: "sign_off over a person's close", route: "/legion/v1/signoff", writes: "retro",
			own: "needs_review", saw: "needs_review", sawSeq: 7, shows: "done", at: 8, log: []statusEvent{person}, moved: true},
		{name: "sign_off over a person's move to backlog", route: "/legion/v1/signoff", writes: "retro",
			own: "needs_review", saw: "needs_review", sawSeq: 7, shows: "backlog", at: 8, log: []statusEvent{person}, moved: true},
		{name: "close_root over a person's move to icebox", route: "/legion/v1/roots/close", writes: "done", body: closeBody,
			own: "todo", saw: "todo", sawSeq: 7, shows: "icebox", at: 8, log: []statusEvent{person}, moved: true},
		{name: "sign_off over the status the daemon holds, before its echo", route: "/legion/v1/signoff", writes: "retro",
			own: "needs_review", saw: "testing", sawSeq: 7, shows: "needs_review", at: 8},
		{name: "sign_off over the daemon's own earlier write, its event still on its way", route: "/legion/v1/signoff", writes: "retro",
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

func TestAnAcceptanceWriteRefusedWithNoCodeAnswersDispatchFailed(t *testing.T) {
	t.Parallel()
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
			refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
				http.StatusBadGateway, tc.code)
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("facts = %#v, want none applied", got)
			}
		})
	}
}

func TestACloseRootRefusedByTheParentStatusRuleNamesTheChildrenThatHoldIt(t *testing.T) {
	t.Parallel()
	var patches []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if key := r.Header.Get(dispatch.IdempotencyKeyHeader); key != "" {
			w.Header().Set(dispatch.IdempotencyKeyHeader, key)
		}
		switch {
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
		Dispatch: dispatch.New(server.URL, DaemonAPIVersion(), dispatch.BearerTransport("dispatch-test-token", nil)), Acceptance: &acceptanceJudge{},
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

func TestTheSignOffAndCloseRoutesOfAHeldPlanAnswerTheHold(t *testing.T) {
	t.Parallel()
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
			answer := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil)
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
