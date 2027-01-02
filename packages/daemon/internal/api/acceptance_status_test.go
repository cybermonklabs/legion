package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/credential"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/issuelock"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

type acceptanceJudge struct {
	refusal *intake.Refusal
	err     error
	asked   []string
	judged  []bool
	facts   []intake.Fact
}

func (j *acceptanceJudge) judge(tx pgx.Tx, act, issue string, fact intake.Fact) *intake.Refusal {
	j.asked = append(j.asked, act+" "+issue)
	j.judged = append(j.judged, tx.Conn() != nil)
	j.facts = append(j.facts, fact)
	return j.refusal
}

func (j *acceptanceJudge) SignOffRefusal(_ context.Context, tx pgx.Tx, fact intake.SignOff) (*intake.Refusal, error) {
	return j.judge(tx, "sign_off", fact.Issue, fact), j.err
}

func (j *acceptanceJudge) CloseRootRefusal(_ context.Context, tx pgx.Tx, fact intake.CloseRoot) (*intake.Refusal, error) {
	return j.judge(tx, "close_root", fact.Issue, fact), j.err
}

func newAcceptanceHarness(t *testing.T, judge AcceptanceJudge) (*harness, *factRecorder, *statusRecorder) {
	t.Helper()
	return newAcceptanceHarnessOn(t, judge, nil)
}

func newAcceptanceHarnessOn(t *testing.T, judge AcceptanceJudge, locks *issuelock.Locks) (*harness, *factRecorder, *statusRecorder) {
	t.Helper()
	h := newHarness(t)
	facts := &factRecorder{}
	statuses := &statusRecorder{issues: map[string]dispatch.Issue{"LEGION-208": {Key: "LEGION-208", Status: "needs_review", LastSeq: 7}}}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(), Handlers: []intake.Handler{facts}, Dispatch: statuses,
		Acceptance: judge, IssueLocks: locks, Log: slog.New(slog.NewTextHandler(h.serverLog, nil)),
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

func TestAnAcceptanceIsJudgedBeforeItsFactAndWritesNoStatus(t *testing.T) {
	t.Parallel()
	judge := &acceptanceJudge{}
	h, facts, statuses := newAcceptanceHarness(t, judge)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)

	judge.refusal = &intake.Refusal{Status: http.StatusConflict, Code: "SIGNOFF_OUTSIDE_ACCEPTING", Message: "LEGION-208 is in phase planning"}
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusConflict, "SIGNOFF_OUTSIDE_ACCEPTING")
	if len(statuses.writes) != 0 || len(facts.recorded()) != 0 {
		t.Fatalf("a sign-off the workflow refused wrote %+v and applied %#v, want none", statuses.writes, facts.recorded())
	}
	if want := []string{"sign_off LEGION-208"}; !reflect.DeepEqual(judge.asked, want) || !judge.judged[0] {
		t.Fatalf("the judgement was asked %q (in a transaction: %v), want %q", judge.asked, judge.judged, want)
	}
	judge.refusal = nil

	if answer := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil); answer.Code != http.StatusOK {
		t.Fatalf("the sign-off = %d %s, want 200", answer.Code, answer.Body)
	}
	entry := openStepOf(t.Context(), t, h, "LEGION-208")
	if entry == (record.StepEntry{}) {
		t.Fatal("the record of LEGION-208 holds no open run of a step; the sign-off names none and this proves nothing of it")
	}
	if got := facts.recorded(); len(got) != 1 || got[0] != (intake.SignOff{Issue: "LEGION-208", By: architect.token, Generation: treeGeneration, Entry: entry}) {
		t.Fatalf("facts = %#v, want the sign-off naming the run %+v", got, entry)
	}

	if answer := h.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208", "reason": "moot"}, nil); answer.Code != http.StatusOK {
		t.Fatalf("the close = %d %s, want 200", answer.Code, answer.Body)
	}
	if judge.asked[len(judge.asked)-1] != "close_root LEGION-208" {
		t.Fatalf("the judgements asked = %q, want close_root judged last", judge.asked)
	}
	if got := facts.recorded(); len(got) != 2 || got[1] != (intake.CloseRoot{Issue: "LEGION-208", Reason: "moot", By: architect.token, Generation: treeGeneration}) {
		t.Fatalf("facts = %#v, want the sign-off and then the close", got)
	}
	if len(statuses.writes) != 0 {
		t.Fatalf("Dispatch status writes = %+v, want none: the acts write no status", statuses.writes)
	}
}

type judgedThen struct {
	AcceptanceJudge
	then func(ctx context.Context, issue string)
}

func (j judgedThen) SignOffRefusal(ctx context.Context, tx pgx.Tx, fact intake.SignOff) (*intake.Refusal, error) {
	refusal, err := j.AcceptanceJudge.SignOffRefusal(ctx, tx, fact)
	j.then(ctx, fact.Issue)
	return refusal, err
}

func (j judgedThen) CloseRootRefusal(ctx context.Context, tx pgx.Tx, fact intake.CloseRoot) (*intake.Refusal, error) {
	refusal, err := j.AcceptanceJudge.CloseRootRefusal(ctx, tx, fact)
	j.then(ctx, fact.Issue)
	return refusal, err
}

func TestAnAcceptanceTheRequestFenceRefusesWritesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testDispatchProject}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	statuses := &statusRecorder{issues: map[string]dispatch.Issue{"LEGION-208": {Key: "LEGION-208", Status: "needs_review", LastSeq: 7}}}
	seedTree(t, h, "LEGION-208")
	setIssue(t, h, "LEGION-208", func(issue *record.Issue) { issue.Phase = phase.Accepting })
	recordSaw(t, h, "LEGION-208", "needs_review", "needs_review", 7)
	if _, err := h.store.Pool().Exec(t.Context(), "update issues set generation = 1 where key = 'LEGION-208'"); err != nil {
		t.Fatalf("put LEGION-208 on generation 1: %v", err)
	}
	var moved atomic.Bool
	judge := judgedThen{AcceptanceJudge: engine, then: func(ctx context.Context, issue string) {
		pg.OnCommit(ctx, func() {
			var generation uint64
			err := h.store.Pool().QueryRow(t.Context(), `update issues set generation = generation + 1
				where key = $1 returning generation`, issue).Scan(&generation)
			if err != nil || generation != 2 {
				t.Fatalf("move %s after judgment: generation %d, error %v, want generation 2", issue, generation, err)
			}
			moved.Store(true)
		})
	}}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Grants: credential.New(nil), Pool: h.store.Pool(), Record: records, Handlers: []intake.Handler{engine}, Dispatch: statuses, Acceptance: judge,
	}).Handler
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	refused(t, h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208"}, nil),
		http.StatusConflict, "SIGNOFF_STALE_GENERATION")
	if !moved.Load() {
		t.Fatal("the generation never moved between the judgement and the fact; this proves nothing of the fence")
	}
	if len(statuses.writes) != 0 || outboxRowsOf(t, h, "LEGION-208") != 0 {
		t.Fatalf("Dispatch writes %+v and %d outbox rows, want none: the request fence refuses before anything is written", statuses.writes, outboxRowsOf(t, h, "LEGION-208"))
	}
	if at := recordedPhase(t, h, "LEGION-208"); at != phase.Accepting {
		t.Fatalf("LEGION-208 is recorded in %s, want accepting still", at)
	}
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

func TestASecondAcceptanceOfAnIssueWaitsForTheFirstToSettle(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	overlapped := make(chan struct{}, 1)
	second := make(chan *httptest.ResponseRecorder, 1)
	waiting := make(chan string, 1)
	locks := &issuelock.Locks{Waiting: func(issue string) { waiting <- issue }}
	var h *harness
	var grants [2]string
	judge := judgedThen{AcceptanceJudge: &acceptanceJudge{}, then: func(context.Context, string) {
		if calls.Add(1) > 1 {
			overlapped <- struct{}{}
			return
		}
		go func() {
			second <- h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": grants[1], "issue": "LEGION-208"}, nil)
		}()
		select {
		case <-overlapped:
			t.Error("the second sign-off was judged while the first stood between its judgement and its fact")
		case answer := <-second:
			t.Errorf("the second sign-off ended %d %s while the first stood between its judgement and its fact", answer.Code, answer.Body)
			second <- answer
		case issue := <-waiting:
			if issue != "LEGION-208" {
				t.Errorf("the second sign-off waited on the lock of %s, want LEGION-208", issue)
			}
		case <-testwait.Context(t).Done():
			t.Error("the second sign-off neither was judged, ended nor waited on the issue's lock before the test binary's deadline")
		}
	}}
	h, facts, _ := newAcceptanceHarnessOn(t, judge, locks)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	grants = [2]string{architect.grant(t), architect.grant(t)}
	if first := h.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": grants[0], "issue": "LEGION-208"}, nil); first.Code != http.StatusOK {
		t.Fatalf("the first sign-off = %d %s, want 200", first.Code, first.Body)
	}
	if answer := testwait.Receive(t, "the second sign-off to end after the first", second); answer.Code != http.StatusOK {
		t.Fatalf("the second sign-off = %d %s, want 200", answer.Code, answer.Body)
	}
	signOffs := 0
	for _, fact := range facts.recorded() {
		if _, ok := fact.(intake.SignOff); ok {
			signOffs++
		}
	}
	if signOffs != 2 {
		t.Fatalf("facts = %#v, want both sign-offs applied, one after the other", facts.recorded())
	}
}
