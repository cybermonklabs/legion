package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

func slotBaseContract() int { return entryNumber(claimStartContract) - 1 }

func slotNewContract() int { return entryNumber(claimStartContract) }

func waitingTree(t *testing.T, h *harness) {
	t.Helper()
	root := "LEGION-208"
	h.recordIssue(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: testProject, Title: root, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"})
}

func exhaustedWorkerInPhase(t *testing.T, h *harness, role claim.Role, at phase.Phase) claim.Token {
	t.Helper()
	waitingTree(t, h)
	token, _ := h.launchIn("LEGION-208", "LEGION-209", role)
	h.ready(token, "ses_"+string(role), 1)
	workingIssue(t, h, at)
	refused := fake.SpawnResult{Err: errors.New("the runtime refused the launch")}
	h.runtime.ScriptResume(refused, refused, refused)
	m, _ := h.supervisor.Machine(token)
	loc := m.Claim().Locator
	if loc == nil {
		t.Fatalf("the ready %s runs no process", role)
	}
	if err := m.Handle(h.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *loc, Kind: runtime.Gone}}); err == nil {
		t.Fatal("the relaunches the runtime refused answered no error")
	}
	if got := h.stored(token); got.State != supervise.StateExhausted || got.Session != "ses_"+string(role) {
		t.Fatalf("the %s is %s recording session %q, want it exhausted on ses_%s", role, got.State, got.Session, role)
	}
	return token
}

func slotOf(t *testing.T, h *harness, issue string) {
	t.Helper()
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutSlot(ctx, tx, record.Slot{Issue: issue, Index: 0, AdmittedAt: time.Date(2026, 9, 22, 11, 0, 0, 0, time.UTC)})
	}); err != nil {
		t.Fatalf("give %s a slot: %v", issue, err)
	}
}

func blockedBy(t *testing.T, h *harness, issue, blocker string) {
	t.Helper()
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker, Project: testDispatchProject, Seq: 1,
			Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)}); err != nil {
			return err
		}
		return records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: issue, Project: testDispatchProject, Seq: 1,
			Status: record.Carry("in_progress"), Parent: record.Carry("LEGION-208"), Blockers: record.Carry([]string{blocker})})
	}); err != nil {
		t.Fatalf("mirror %s blocked by %s: %v", issue, blocker, err)
	}
}

func claimableStarts(t *testing.T, h *harness, issue string) []record.OutboxRow {
	t.Helper()
	var due []record.OutboxRow
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		due, err = record.NewStore().DueRows(ctx, tx, testDispatchProject, issue, []record.OutboxKind{record.OutboxKindSupervise}, time.Now().Add(time.Minute))
		return err
	}); err != nil {
		t.Fatalf("read the due rows of %s: %v", issue, err)
	}
	var starts []record.OutboxRow
	for _, row := range due {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode the due row %d of %s: %v", row.ID, issue, err)
		}
		if request, ok := payload.(record.SuperviseRequest); ok && request.Op == "start" {
			starts = append(starts, row)
		}
	}
	return starts
}

func stating(contract int) http.Header {
	return http.Header{pluginContractHeader: {strconv.Itoa(contract)}}
}

func TestAFreshSessionWhoseStartWaitsForASlotNamesTheWait(t *testing.T) {
	t.Parallel()
	for _, door := range freshSessionDoors() {
		t.Run(door.name, func(t *testing.T) {
			h, _ := freshSessionWorkflow(t)
			token := exhaustedWorkerInPhase(t, h, claim.RoleTester, phase.Testing)
			spawns, resumes := len(h.runtime.CallsOf("Spawn")), len(h.runtime.CallsOf("Resume"))

			recorder := door.ask(t, h, "LEGION-209", claim.RoleTester, nil)

			door.wantStartAnswered(t, recorder)
			want := string(token) + " stays exhausted with its recorded session ses_tester left behind, and the start of its phase testing " +
				"waits for an admission slot of LEGION-209, which holds none; `read_state` (`legion claims list`) shows its state"
			if got := freshSessionNote(t, recorder); got != want {
				t.Errorf("the answer says %q, want %q", got, want)
			}
			if after := h.stored(token); after.State != supervise.StateExhausted || after.Session != "" {
				t.Errorf("the claim is %s recording session %q, want it exhausted with no session", after.State, after.Session)
			}
			if got := len(h.runtime.CallsOf("Spawn")) + len(h.runtime.CallsOf("Resume")); got != spawns+resumes {
				t.Errorf("the runtime was asked for %d launches, want the %d made before: the start waits for the slot", got, spawns+resumes)
			}
		})
		t.Run(door.name+" stating the base contract", func(t *testing.T) {
			h, _ := freshSessionWorkflow(t)
			exhaustedWorkerInPhase(t, h, claim.RoleTester, phase.Testing)

			recorder := door.ask(t, h, "LEGION-209", claim.RoleTester, stating(slotBaseContract()))

			door.wantStartAnswered(t, recorder)
			if got := freshSessionNote(t, recorder); got != "" {
				t.Errorf("the answer to a caller at %d says %q, want nothing, as before", slotBaseContract(), got)
			}
		})
	}
}

func TestAPlainRetryWhoseStartWaitsForASlotNamesTheWait(t *testing.T) {
	t.Parallel()
	h, _ := freshSessionWorkflow(t)
	token := exhaustedWorkerInPhase(t, h, claim.RoleTester, phase.Testing)

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)

	if recorder.Code != http.StatusAccepted {
		t.Fatalf("the retry = %d, want 202; body %s", recorder.Code, recorder.Body)
	}
	want := string(token) + " stays exhausted, and the start of its phase testing " +
		"waits for an admission slot of LEGION-209, which holds none; `read_state` (`legion claims list`) shows its state"
	if got := freshSessionNote(t, recorder); got != want {
		t.Errorf("the answer says %q, want %q", got, want)
	}
	if after := h.stored(token); after.State != supervise.StateExhausted || after.Session != "ses_tester" {
		t.Errorf("the claim is %s recording session %q, want it exhausted on the session it recorded", after.State, after.Session)
	}
}

func TestTheControllersRetryWhoseStartWaitsForASlotNamesTheWait(t *testing.T) {
	t.Parallel()
	t.Run("the issue holds no slot", func(t *testing.T) {
		h, _ := freshSessionWorkflow(t)
		token := exhaustedWorkerInPhase(t, h, claim.RoleTester, phase.Testing)

		wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/retry", "LEGION-209", claim.RoleTester),
			http.StatusAccepted, AgentActionResponse{State: string(ClaimExhausted), PhaseNotRestarted: string(token) + " stays exhausted, and the start of its phase testing " +
				"waits for an admission slot of LEGION-209, which holds none; `read_state` (`legion claims list`) shows its state"})
	})
	t.Run("the issue holds its slot", func(t *testing.T) {
		h, _ := freshSessionWorkflow(t)
		exhaustedWorkerInPhase(t, h, claim.RoleTester, phase.Testing)
		slotOf(t, h, "LEGION-209")

		recorder := askAgentAction(t, h, "/legion/v1/agents/retry", "LEGION-209", claim.RoleTester)
		var got AgentActionResponse
		decodeInto(t, recorder, &got)
		if recorder.Code != http.StatusAccepted || got.PhaseNotRestarted != "" {
			t.Fatalf("the retry = %d with phaseNotRestarted %q, want 202 and none; body %s", recorder.Code, got.PhaseNotRestarted, recorder.Body)
		}
	})
	t.Run("a caller below the new contract", func(t *testing.T) {
		h, _ := freshSessionWorkflow(t)
		exhaustedWorkerInPhase(t, h, claim.RoleTester, phase.Testing)

		recorder := h.request(http.MethodPost, "/legion/v1/agents/retry",
			ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Role: string(claim.RoleTester)}, stating(slotBaseContract()))
		if recorder.Code != http.StatusAccepted || strings.Contains(recorder.Body.String(), "phaseNotRestarted") {
			t.Fatalf("the retry asked at %d = %d, want 202 and no phaseNotRestarted; body %s", slotBaseContract(), recorder.Code, recorder.Body)
		}
	})
}

func TestRetryOfRetiredReviewerUsesItsIssuesCurrentTree(t *testing.T) {
	t.Parallel()
	retryOfRetiredReviewerUsesItsIssuesCurrentTree(t, false)
}

func TestRetryDoesNotJoinALaterOperatorLifetimeOfThePreviousTree(t *testing.T) {
	t.Parallel()
	retryOfRetiredReviewerUsesItsIssuesCurrentTree(t, true)
}

func retryOfRetiredReviewerUsesItsIssuesCurrentTree(t *testing.T, reopenOldTree bool) {
	t.Helper()
	h, _ := freshSessionWorkflow(t)
	const issue, oldTree, newTree = "LEGION-209", "LEGION-208", "LEGION-210"
	const session = "ses_reviewer"
	token, _ := h.launchIn(oldTree, issue, claim.RoleReviewer)
	h.ready(token, session, 1)
	if stopped := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); stopped.Code != http.StatusOK {
		t.Fatalf("stop reviewer = %d: %s", stopped.Code, stopped.Body)
	}
	if before := h.stored(token); before.State != supervise.StateQueued || before.Tree != oldTree || before.Session != session {
		t.Fatalf("before retry: state = %s, tree = %s, session = %s", before.State, before.Tree, before.Session)
	}

	parent := newTree
	h.recordIssue(record.Issue{Key: issue, Project: testDispatchProject, Tree: newTree, Parent: &parent,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: issue,
		Generation: 4, Phase: phase.Implementing, Status: "in_progress"})
	if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, newTree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	linger := time.Now().Add(-time.Minute)
	h.recordIssue(record.Issue{Key: oldTree, Project: testDispatchProject, Tree: oldTree, Title: oldTree,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
		Generation: 1, Phase: phase.Done, Status: "done", LingerUntil: &linger})
	closed, reserved, err := h.store.ReserveWorkflowTreeCleanup(h.ctx, testProject, oldTree, 1)
	if err != nil || !reserved {
		t.Fatalf("reserve previous tree cleanup: reserved = %t, err = %v", reserved, err)
	}
	if err := h.store.CleanupReservedTree(h.ctx, testProject, oldTree, closed.Epoch, h.runtime); err != nil {
		t.Fatalf("confirm previous tree cleanup: %v", err)
	}
	if reopenOldTree {
		later, err := h.store.OpenTreeLifecycle(h.ctx, testProject, oldTree, treelifecycle.AuthorityOperator)
		if err != nil || !later.HeldByOperator() || later.Epoch != closed.Epoch+1 {
			t.Fatalf("reopen previous tree for the operator: lifecycle = %+v, err = %v", later, err)
		}
	}

	retried := askAgentAction(t, h, "/legion/v1/agents/retry", issue, claim.RoleReviewer)
	if retried.Code != http.StatusAccepted {
		t.Fatalf("retry = %d, want 202: %s", retried.Code, retried.Body)
	}
	startEnded(h, token)
	after := h.stored(token)
	if after.State != supervise.StateLaunching || after.Tree != newTree || after.OperatorTree || after.Session != session {
		t.Fatalf("after retry: state = %s, tree = %s (the operator's %t), session = %s; want launching in the workflow's %s on %s",
			after.State, after.Tree, after.OperatorTree, after.Session, newTree, session)
	}
}

func TestRetryKeepsTheTreeAnOperatorStillHolds(t *testing.T) {
	t.Parallel()
	h, _ := freshSessionWorkflow(t)
	const issue, operatorTree, workflowTree = "LEGION-209", "LEGION-208", "LEGION-210"
	const session = "ses_reviewer"
	if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, operatorTree, treelifecycle.AuthorityOperator); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, workflowTree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	parent := workflowTree
	h.recordIssue(record.Issue{Key: issue, Project: testDispatchProject, Tree: workflowTree, Parent: &parent,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: issue,
		Generation: 4, Phase: phase.Implementing, Status: "in_progress"})

	spawned := h.operator(http.MethodPost, "/legion/v1/operator/claims",
		SpawnRequest{Tree: operatorTree, Issue: issue, Role: claim.RoleReviewer})
	if spawned.Code != http.StatusCreated {
		t.Fatalf("spawn reviewer = %d, want 201: %s", spawned.Code, spawned.Body)
	}
	token, err := claim.NewToken(testProject, issue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	h.ready(token, session, 1)
	if stopped := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); stopped.Code != http.StatusOK {
		t.Fatalf("stop reviewer = %d: %s", stopped.Code, stopped.Body)
	}
	if before := h.stored(token); before.State != supervise.StateQueued || before.Tree != operatorTree || before.Session != session {
		t.Fatalf("before retry: state = %s, tree = %s, session = %s", before.State, before.Tree, before.Session)
	}

	retried := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
	if retried.Code != http.StatusAccepted {
		t.Fatalf("retry = %d, want 202: %s", retried.Code, retried.Body)
	}
	startEnded(h, token)
	after := h.stored(token)
	if after.State != supervise.StateLaunching || after.Tree != operatorTree || !after.OperatorTree || after.Session != session {
		t.Fatalf("after retry: state = %s, tree = %s (the operator's %t), session = %s; want launching in the operator's %s on %s",
			after.State, after.Tree, after.OperatorTree, after.Session, operatorTree, session)
	}
}

func TestAFreshSessionWhoseStartWaitsNamesTheIssueItWaitsOn(t *testing.T) {
	t.Parallel()
	for _, door := range freshSessionDoors() {
		t.Run(door.name, func(t *testing.T) {
			h, _ := freshSessionWorkflow(t)
			token := exhaustedWorkerInPhase(t, h, claim.RoleImplementer, phase.Implementing)
			blockedBy(t, h, "LEGION-209", "LEGION-300")

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)

			door.wantStartAnswered(t, recorder)
			want := string(token) + " stays exhausted with its recorded session ses_implementer left behind, and the start of its phase implementing " +
				"waits for an admission slot of LEGION-209, which holds none and waits on LEGION-300; `read_state` (`legion claims list`) shows its state"
			if got := freshSessionNote(t, recorder); got != want {
				t.Errorf("the answer says %q, want %q", got, want)
			}
		})
	}
}

func TestAFreshSessionOfAWorkerWhoseIssueHoldsNoSlotStartsNoProcessBesideTheOneThatRuns(t *testing.T) {
	t.Parallel()
	for _, door := range freshSessionDoors() {
		for _, tc := range []struct {
			name    string
			start   func(t *testing.T, h *harness) claim.Token
			blocker string
			says    string
			state   supervise.ClaimState
			spawns  int
		}{
			{"an ended worker stays queued", endedImplementer, "",
				"stays queued with its recorded session ses_implementer left behind, and the start of its phase", supervise.StateQueued, 0},
			{"an ended worker of a blocked issue stays queued", endedImplementer, "LEGION-300",
				"stays queued with its recorded session ses_implementer left behind, and the start of its phase", supervise.StateQueued, 0},
			{"a ready worker's process is replaced", readyImplementer, "",
				"is back in a new session, and the task of its phase", supervise.StateLaunching, 1},
		} {
			t.Run(door.name+": "+tc.name, func(t *testing.T) {
				h, _ := freshSessionWorkflow(t)
				waitingTree(t, h)
				token := tc.start(t, h)
				none := "holds none"
				if tc.blocker != "" {
					blockedBy(t, h, "LEGION-209", tc.blocker)
					none += " and waits on " + tc.blocker
				}
				spawns := len(h.runtime.CallsOf("Spawn"))

				recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)

				door.wantStartAnswered(t, recorder)
				want := string(token) + " " + tc.says + " implementing waits for an admission slot of LEGION-209, which " + none +
					"; `read_state` (`legion claims list`) shows its state"
				if got := freshSessionNote(t, recorder); got != want {
					t.Errorf("the answer says %q, want %q", got, want)
				}
				if after := startEnded(h, token); after.State != tc.state || after.Session != "" {
					t.Errorf("the claim is %s recording session %q, want it %s with no session", after.State, after.Session, tc.state)
				}
				if got := len(h.runtime.CallsOf("Spawn")) - spawns; got != tc.spawns {
					t.Errorf("the fresh session made %d spawns, want %d", got, tc.spawns)
				}
			})
		}
	}
}

func TestAFreshSessionOfAWorkerWhoseIssueHoldsItsSlotNamesNoWait(t *testing.T) {
	t.Parallel()
	for _, door := range freshSessionDoors() {
		t.Run(door.name, func(t *testing.T) {
			h, _ := freshSessionWorkflow(t)
			exhaustedWorkerInPhase(t, h, claim.RoleTester, phase.Testing)
			slotOf(t, h, "LEGION-209")

			recorder := door.ask(t, h, "LEGION-209", claim.RoleTester, nil)

			door.wantStartAnswered(t, recorder)
			if got := freshSessionNote(t, recorder); got != "" {
				t.Errorf("the answer says %q, want nothing: the issue holds its slot", got)
			}
			if starts := claimableStarts(t, h, "LEGION-209"); len(starts) != 1 {
				t.Errorf("LEGION-209 has %d start rows a lane may run now, want the tester's one: %+v", len(starts), starts)
			}
		})
	}
}

func refusedAfterTheForget(token claim.Token, session, refusal string, state supervise.ClaimState) string {
	return string(token) + " left its recorded session " + session + " behind for a fresh session, and its start was refused: " +
		refusal + ". It is " + string(state) + " now, with no session recorded; `read_state` (`legion claims list`) shows its state"
}

func exhaustedImplementer(t *testing.T, handler intake.Handler) (*harness, claim.Token) {
	t.Helper()
	h := freshSessionHarness(t, handler)
	return h, exhaustedWorkerInPhase(t, h, claim.RoleImplementer, phase.Implementing)
}

func TestARestartRefusedAfterTheForgetAnswersTheRefusal(t *testing.T) {
	t.Parallel()
	for _, door := range freshSessionDoors() {
		t.Run(door.name, func(t *testing.T) {
			const reason = "the worker's step is no longer current"
			facts := &factRecorder{refusal: &intake.Refusal{Status: http.StatusConflict, Code: "PHASE_NOT_RESTARTED", Message: reason}}
			h, token := exhaustedImplementer(t, facts)

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)

			if recorder.Code != http.StatusOK {
				t.Fatalf("the fresh session = %d, want 200: the forget changed the claim; body %s", recorder.Code, recorder.Body)
			}
			wantOnlyRestartFact(t, facts, intake.RestartPhase{Issue: "LEGION-209", Role: claim.RoleImplementer, Claim: token, FreshSession: true})
			want := refusedAfterTheForget(token, "ses_implementer", reason, supervise.StateExhausted)
			if got := freshSessionNote(t, recorder); got != want {
				t.Errorf("the answer says %q, want %q", got, want)
			}
			if after := h.stored(token); after.State != supervise.StateExhausted || after.Session != "" || after.SessionFile != "" {
				t.Errorf("the claim is %s recording session %q (%q), want it exhausted with no session", after.State, after.Session, after.SessionFile)
			}
		})
	}
}

type failingRestarter struct{ factRecorder }

func (r *failingRestarter) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	result, err := r.factRecorder.Apply(ctx, tx, fact)
	if _, restart := fact.(intake.RestartPhase); restart && err == nil {
		return intake.Result{}, errors.New("the store took no write")
	}
	return result, err
}

func TestARestartThatFailsAfterTheForgetStaysAFailure(t *testing.T) {
	t.Parallel()
	for _, door := range freshSessionDoors() {
		t.Run(door.name, func(t *testing.T) {
			h, token := exhaustedImplementer(t, &failingRestarter{})

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)

			if recorder.Code != http.StatusInternalServerError {
				t.Fatalf("the fresh session = %d, want 500: the store took no write; body %s", recorder.Code, recorder.Body)
			}
			for _, want := range []string{"the store took no write", string(token) + " had already left its recorded session ses_implementer behind for a fresh session"} {
				if !strings.Contains(recorder.Body.String(), want) {
					t.Errorf("the error says %s, want it to say %q", recorder.Body, want)
				}
			}
			if after := h.stored(token); after.Session != "" {
				t.Errorf("the claim records session %q, want none: the forget ran before the failure", after.Session)
			}
		})
	}
}

// failedArchitect fails a running architect as the daemon fails a claim whose session name another
// claim holds (supervise.SessionConflict). An architect spends no budget: the launches the runtime
// refuses keep it launching, so a test reaches a failed architect through an end that spends none.
func failedArchitect(t *testing.T, h *harness, token claim.Token) supervise.Claim {
	t.Helper()
	m, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("the supervisor holds no machine of %s", token)
	}
	if err := m.Handle(h.ctx, supervise.SessionConflict{Claim: token, Reason: "session name not its own: session " + m.Claim().Session}); err != nil {
		t.Fatalf("fail %s over a session name not its own: %v", token, err)
	}
	failed := h.stored(token)
	if failed.State != supervise.StateFailed {
		t.Fatalf("the architect is %s, want it failed over a session name not its own", failed.State)
	}
	return failed
}

// wantArchitectStillRetrying checks what the launches the runtime refused leave of an architect,
// which spends no budget: it stays launching with no process and no failure, counting the refused
// launches, and holds the wake that launches it again.
func wantArchitectStillRetrying(t *testing.T, h *harness, token claim.Token, failures int) supervise.Claim {
	t.Helper()
	m, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("the supervisor holds no machine of %s", token)
	}
	stored := h.stored(token)
	if stored.State != supervise.StateLaunching || stored.Locator != nil || stored.Failure != "" || stored.Budgets.LaunchFailures != failures {
		t.Fatalf("the architect whose launches the runtime refused is %s over %+v failing %q with budgets %+v, "+
			"want it launching with no process and no failure, counting %d refused launches", stored.State, stored.Locator, stored.Failure, stored.Budgets, failures)
	}
	if held := m.View().WakeWaiting; held == nil || held.Kind != supervise.WakeLaunchHeld {
		t.Fatalf("the architect holds wake %+v, want a %s wake that launches it again", held, supervise.WakeLaunchHeld)
	}
	return stored
}

func failedRoot(t *testing.T, h *harness) claim.Token {
	t.Helper()
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()); recorder.Code != http.StatusCreated {
		t.Fatalf("spawn the root = %d, want 201; body %s", recorder.Code, recorder.Body)
	}
	h.ready(architectToken, "ses_architect", 1)
	if got := failedArchitect(t, h, architectToken); got.Session != "ses_architect" {
		t.Fatalf("the failed root records session %q, want ses_architect", got.Session)
	}
	return architectToken
}

func TestAMachineRetryRefusedAfterTheForgetAnswersTheRefusal(t *testing.T) {
	t.Parallel()
	for _, door := range freshSessionDoors() {
		t.Run(door.name, func(t *testing.T) {
			h := freshSessionHarness(t, &phaseRestarter{})
			token := failedRoot(t, h)
			if _, err := h.store.Pool().Exec(h.ctx, "update tree_lifecycles set cleanup_started = true where tree = 'LEGION-208'"); err != nil {
				t.Fatalf("reserve the tree's cleanup: %v", err)
			}

			recorder := door.ask(t, h, "LEGION-208", claim.RoleArchitect, nil)

			if recorder.Code != http.StatusOK {
				t.Fatalf("the fresh session = %d, want 200: the forget changed the claim; body %s", recorder.Code, recorder.Body)
			}
			note := freshSessionNote(t, recorder)
			prefix := string(token) + " left its recorded session ses_architect behind for a fresh session, and its start was refused: "
			suffix := ". It is failed now, with no session recorded; `read_state` (`legion claims list`) shows its state"
			if !strings.HasPrefix(note, prefix) || !strings.HasSuffix(note, suffix) || len(note) == len(prefix)+len(suffix) {
				t.Errorf("the answer says %q, want %q, the machine's refusal, then %q", note, prefix, suffix)
			}
			if after := h.stored(token); after.State != supervise.StateFailed || after.Session != "" {
				t.Errorf("the claim is %s recording session %q, want it failed with no session", after.State, after.Session)
			}
		})
	}
}

func TestAFreshSessionRefusedForAnEndedClaimLeavesTheClaimAsItWas(t *testing.T) {
	t.Parallel()
	for _, door := range freshSessionDoors() {
		t.Run(door.name, func(t *testing.T) {
			h := freshSessionHarness(t, &phaseRestarter{})
			token := holdingItsSlot(endedImplementer)(t, h)
			if _, err := h.store.Pool().Exec(h.ctx, "update tree_lifecycles set cleanup_started = true where tree = 'LEGION-208'"); err != nil {
				t.Fatalf("reserve the tree's cleanup: %v", err)
			}

			recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)

			if recorder.Code < 400 {
				t.Fatalf("the fresh session = %d, want the refusal: nothing of the claim changed; body %s", recorder.Code, recorder.Body)
			}
			if after := h.stored(token); after.State != supervise.StateQueued || after.Session != "ses_implementer" {
				t.Errorf("the claim is %s recording session %q, want it queued on ses_implementer as before", after.State, after.Session)
			}
		})
	}
}

func TestACallerBelowTheNewContractIsAnsweredAsBefore(t *testing.T) {
	t.Parallel()
	for _, door := range freshSessionDoors() {
		for _, contract := range []int{slotBaseContract(), slotNewContract()} {
			t.Run(door.name+": a start that waits for a slot, stating "+strconv.Itoa(contract), func(t *testing.T) {
				h, _ := freshSessionWorkflow(t)
				exhaustedWorkerInPhase(t, h, claim.RoleTester, phase.Testing)

				recorder := door.ask(t, h, "LEGION-209", claim.RoleTester, stating(contract))

				door.wantStartAnswered(t, recorder)
				note := freshSessionNote(t, recorder)
				if contract == slotBaseContract() && note != "" {
					t.Errorf("the answer to a caller at %d says %q, want nothing, as before", contract, note)
				}
				if contract != slotBaseContract() && !strings.Contains(note, "waits for an admission slot of LEGION-209") {
					t.Errorf("the answer to a caller at %d says %q, want the wait named", contract, note)
				}
			})
			t.Run(door.name+": a restart refused after the forget, stating "+strconv.Itoa(contract), func(t *testing.T) {
				const refusal = "the worker's step is no longer current"
				facts := &factRecorder{refusal: &intake.Refusal{Status: http.StatusConflict, Code: "PHASE_NOT_RESTARTED", Message: refusal}}
				h, token := exhaustedImplementer(t, facts)

				recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer, stating(contract))

				wantOnlyRestartFact(t, facts, intake.RestartPhase{Issue: "LEGION-209", Role: claim.RoleImplementer, Claim: token, FreshSession: true})
				if after := h.stored(token); after.State != supervise.StateExhausted || after.Session != "" || after.SessionFile != "" {
					t.Errorf("refused restart left the claim %s recording session %q (%q)", after.State, after.Session, after.SessionFile)
				}
				if contract == slotBaseContract() {
					wantRefusal(t, recorder, http.StatusConflict, refusal)
					return
				}
				if recorder.Code != http.StatusOK {
					t.Fatalf("the fresh session asked at %d = %d, want 200; body %s", contract, recorder.Code, recorder.Body)
				}
				if got, want := freshSessionNote(t, recorder), refusedAfterTheForget(token, "ses_implementer", refusal, supervise.StateExhausted); got != want {
					t.Errorf("the answer says %q, want %q", got, want)
				}
			})
		}
	}
}

type hungStart struct {
	gate chan struct{}
	once sync.Once
}

func hangStarts(t *testing.T, h *harness, fail error) *hungStart {
	t.Helper()
	hung := &hungStart{gate: make(chan struct{})}
	hook := func(ctx context.Context) error {
		select {
		case <-hung.gate:
			return fail
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	h.runtime.OnSpawn, h.runtime.OnResume = hook, hook
	t.Cleanup(hung.release)
	return hung
}

func (s *hungStart) release() { s.once.Do(func() { close(s.gate) }) }

func answerWithin(t *testing.T, what string, ask func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- ask() }()
	return testwait.Receive(t, what+" to answer while its start hung", answered)
}

func startEnded(h *harness, token claim.Token) supervise.Claim {
	m, _ := h.supervisor.Machine(token)
	return m.Claim()
}

func operatorLaunching(t *testing.T, recorder *httptest.ResponseRecorder, before uint64) OperatorClaim {
	t.Helper()
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("the answer = %d, want 202: the start is under way; body %s", recorder.Code, recorder.Body)
	}
	var got OperatorClaim
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode %s: %v", recorder.Body, err)
	}
	if got.State != string(ClaimStarting) || got.InTurn || got.Generation <= before {
		t.Fatalf("the answer is %s (in a turn %t) at generation %d, want starting, in no turn, above generation %d", got.State, got.InTurn, got.Generation, before)
	}
	return got
}

func retryEndsAfterItsAnswer(t *testing.T, h *harness, ended error, level slog.Level) claim.Token {
	t.Helper()
	token := failedRoot(t, h)
	before := h.stored(token).Generation
	hung := hangStarts(t, h, ended)
	recorder := answerWithin(t, "the retry of the failed architect", func() *httptest.ResponseRecorder {
		return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
	})
	operatorLaunching(t, recorder, before)
	hung.release()
	lines := h.serverLog.waitLines(t, testwait.Context(t), "api: a start answered while it ran ended in an error")
	if len(lines) != 1 || !strings.Contains(lines[0], "level="+level.String()+" ") || !strings.Contains(lines[0], "claim="+string(token)) {
		t.Fatalf("the start's end was logged as %q, want one line at %s naming %s", lines, level, token)
	}
	if errorLines := h.serverLog.lines("level=ERROR"); level != slog.LevelError && len(errorLines) != 0 {
		t.Fatalf("the start's end logged %q at Error, want nothing at Error", errorLines)
	}
	return token
}

func TestARetryOfAFailedArchitectAnswersWhileItsStartRuns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := failedRoot(t, h)
	before := h.stored(token).Generation
	hung := hangStarts(t, h, nil)

	recorder := answerWithin(t, "the retry of the failed architect", func() *httptest.ResponseRecorder {
		return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
	})

	got := operatorLaunching(t, recorder, before)
	hung.release()
	startEnded(h, token)
	h.ready(token, "ses_architect", got.Generation)
	if after := h.stored(token); after.State != supervise.StateReady {
		t.Errorf("the architect is %s once its start ended, want ready", after.State)
	}
}

func TestAStartAnsweredWhileItRanThatEndsInALaunchWaitIsLoggedAsAWarning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ended error
		level slog.Level
	}{
		{"a launch that waits for what its spec reads",
			fmt.Errorf("Dispatch no longer allows the architect to start: %w", supervise.ErrLaunchWaits), slog.LevelWarn},
		{"an issue that stopped before its process was made",
			fmt.Errorf("spawn the architect: %w", runtime.ErrProcessStartStopped), slog.LevelWarn},
		{"a launch wait joined to a fault",
			errors.Join(supervise.ErrLaunchWaits, errors.New("the store did not answer")), slog.LevelError},
		{"control: a refusal that is no wait", errors.New("the runtime refused the start"), slog.LevelError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			token := retryEndsAfterItsAnswer(t, h, tc.ended, tc.level)
			if got := h.stored(token); tc.level == slog.LevelWarn && got.State != supervise.StateLaunching {
				t.Fatalf("the architect whose launch waits is %s, want launching: it is tried again after retryAfter", got.State)
			}
		})
	}
}

func TestAFreshSessionOfAnArchitectAnswersWhileItsStartRuns(t *testing.T) {
	t.Parallel()
	idle := freshSessionCaseNamed(t, "an idle root architect")
	for _, door := range freshSessionDoors() {
		for _, arm := range []struct {
			name  string
			start func(t *testing.T, h *harness) claim.Token
		}{
			{"a failed root architect", failedRoot},
			{idle.name, idle.start},
		} {
			t.Run(door.name+": "+arm.name, func(t *testing.T) {
				h := freshSessionHarness(t, &phaseRestarter{})
				token := arm.start(t, h)
				before := h.stored(token).Generation
				hung := hangStarts(t, h, nil)

				recorder := answerWithin(t, "the fresh session of the architect", func() *httptest.ResponseRecorder {
					return door.ask(t, h, "LEGION-208", claim.RoleArchitect, nil)
				})

				door.wantStartAnswered(t, recorder)
				if note := freshSessionNote(t, recorder); note != "" {
					t.Errorf("the answer says %q, want nothing: the start is under way", note)
				}
				m, _ := h.supervisor.Machine(token)
				view := m.View()
				if view.State != supervise.StateLaunching || view.Generation <= before || view.Session != "" {
					t.Fatalf("the claim is %s at generation %d recording session %q, want it launching above %d in a new session",
						view.State, view.Generation, view.Session, before)
				}
				hung.release()
				startEnded(h, token)
				h.ready(token, "ses_architect_fresh", view.Generation)
				if after := h.stored(token); after.State != supervise.StateReady || after.Session != "ses_architect_fresh" {
					t.Errorf("the architect is %s on session %q once its start ended, want ready on ses_architect_fresh", after.State, after.Session)
				}
			})
		}
	}
}

func TestAnOperatorsDeliverToAnEndedClaimQueuesTheTaskAndStartsNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()); recorder.Code != http.StatusCreated {
		t.Fatalf("spawn the root = %d, want 201; body %s", recorder.Code, recorder.Body)
	}
	h.ready(architectToken, "ses_architect", 1)
	ended(t, h, architectToken)
	launches := len(h.runtime.CallsOf("Spawn")) + len(h.runtime.CallsOf("Resume"))

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/deliver", DeliverRequest{Task: "Look at the tree again."})

	if recorder.Code != http.StatusOK {
		t.Fatalf("the deliver = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	after := h.stored(architectToken)
	if after.State != supervise.StateQueued || after.Pending == nil || after.Pending.Task != "Look at the tree again." {
		t.Errorf("the architect is %s holding %+v, want it queued holding the operator's task", after.State, after.Pending)
	}
	if got := len(h.runtime.CallsOf("Spawn")) + len(h.runtime.CallsOf("Resume")); got != launches {
		t.Errorf("the deliver asked the runtime for %d launches, want none", got-launches)
	}
}

func TestAStartThatFailsAfterTheAnswerReachesTheClaimsStateWhileTheArchitectRetries(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := failedRoot(t, h)
	before := h.stored(token).Generation
	hung := hangStarts(t, h, errors.New("the runtime refused the start"))

	recorder := answerWithin(t, "the retry of the failed architect", func() *httptest.ResponseRecorder {
		return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
	})

	operatorLaunching(t, recorder, before)
	hung.release()
	startEnded(h, token)
	wantArchitectStillRetrying(t, h, token, 3)
	listed := h.operator(http.MethodGet, "/legion/v1/operator/claims", nil)
	if listed.Code != http.StatusOK {
		t.Fatalf("list = %d, want 200; body %s", listed.Code, listed.Body)
	}
	var list OperatorClaims
	if err := json.Unmarshal(listed.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode the list %s: %v", listed.Body, err)
	}
	for _, c := range list.Claims {
		if c.Token != token {
			continue
		}
		if c.State != string(ClaimStarting) || !strings.Contains(c.LastStartFailure, "the runtime refused the start") || c.Failure != nil {
			t.Fatalf("the list shows %s with start failure %q and failure %+v, want it starting again, showing the start's refusal and no failure", c.State, c.LastStartFailure, c.Failure)
		}
		return
	}
	t.Fatalf("the list holds no claim %s: %s", token, listed.Body)
}

func freshSessionCaseNamed(t *testing.T, name string) freshSessionCase {
	t.Helper()
	for _, c := range freshSessionCases() {
		if c.name == name {
			return c
		}
	}
	t.Fatalf("freshSessionCases has no case %q", name)
	return freshSessionCase{}
}

func (d freshSessionDoor) wantStartAnswered(t *testing.T, recorder *httptest.ResponseRecorder) {
	t.Helper()
	want := http.StatusAccepted
	if d.by == supervise.AskedByController {
		want = http.StatusOK
	}
	if recorder.Code != want {
		t.Fatalf("the fresh session through %s = %d, want %d; body %s", d.name, recorder.Code, want, recorder.Body)
	}
}
