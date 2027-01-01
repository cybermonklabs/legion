package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

type childStanding struct {
	Tree, Status string
	Phase        phase.Phase
	Generation   uint64
	Slot         bool
}

// A child that a person sets to `todo` after its root closed becomes a root of its own, in a new run, and waits for a slot.
// When the person then sets the closed root to `todo` too, the turn that the child's tester began in that tree may act
// again. A move back from that turn is refused, so the child keeps its place in the line and its step starts again once it
// has a slot.
func TestAMoveBackFromAnEndedRunLeavesTheChildWaitingForItsSlot(t *testing.T) {
	t.Parallel()
	const ended, child, running = "LEGION-200", "LEGION-208", "LEGION-300"
	h, engine, _ := newWorkflowHarness(t, workflow.Config{Project: testDispatchProject, Repositories: testRepositories, Linger: time.Hour})
	records := record.NewStore()
	admission := admit.New(records, engine, 1, testDispatchProject, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var reads []string
	admission.UseTaskReader(func(issue string) { reads = append(reads, issue) })
	handlers := admit.Handlers(records, testDispatchProject, engine, admission)
	apply := func(id string, fact intake.Fact) {
		t.Helper()
		if result, err := intake.ApplyFact(t.Context(), h.store.Pool(), "dispatch", id, fact, handlers...); err != nil || result.Refusal != nil {
			t.Fatalf("apply %s: refusal %+v, %v", id, result.Refusal, err)
		}
		settleOwedPasses(t, h.store.Pool(), handlers...)
	}
	expect := func(when string, want childStanding) {
		t.Helper()
		stored := recordedChild(t, h, child)
		got := childStanding{Tree: stored.Tree, Status: stored.Status, Phase: stored.Phase, Generation: stored.Generation}
		if err := h.store.Pool().QueryRow(t.Context(), "select exists (select 1 from slots where issue = $1)", child).Scan(&got.Slot); err != nil {
			t.Fatalf("read the slot of %s: %v", child, err)
		}
		if got != want {
			t.Errorf("%s %s is %+v, want %+v", when, child, got, want)
		}
	}

	now := time.Now()
	h.recordIssue(record.Issue{Key: ended, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: ended,
		Project: testDispatchProject, Title: ended, Phase: phase.Done, Generation: 1, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
		Rank: "D", HandedOver: true, LastDispatchSeq: 3, LingerUntil: new(now.Add(time.Hour))})
	h.recordIssue(record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: ended, Parent: new(ended),
		Project: testDispatchProject, Title: child, Phase: phase.Testing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "C", HandedOver: true, LastDispatchSeq: 4})
	h.recordIssue(record.Issue{Key: running, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: running,
		Project: testDispatchProject, Title: running, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "B", HandedOver: true, LastDispatchSeq: 4})
	h.openTree(t, testProject, running)
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.ConfirmNeverMerged(ctx, tx, ended); err != nil {
			return err
		}
		if err := records.PutRankState(ctx, tx, testDispatchProject,
			record.RankState{Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: now}}); err != nil {
			return err
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: running, Index: 0, AdmittedAt: now})
	}); err != nil {
		t.Fatalf("seed what merged of %s, the order of the line and the slot of %s: %v", ended, running, err)
	}
	tester := newLiveClaimIn(t, h, ended, child, claim.RoleTester)
	moveBack := func() {
		t.Helper()
		answer := h.request(http.MethodPost, "/legion/v1/phase/backward",
			PhaseBackwardRequest{GrantID: tester.grant(t), To: phase.Implementing, Reason: "the change drops a line"}, nil)
		var failure Failure
		decodeInto(t, answer, &failure)
		if answer.Code != http.StatusConflict || failure.Code != "BACKWARD_STALE_GENERATION" {
			t.Errorf("the move back of the ended run was answered %d %+v, want 409 BACKWARD_STALE_GENERATION", answer.Code, failure)
		}
	}

	waiting := childStanding{Tree: child, Status: "todo", Phase: phase.Testing, Generation: 2}
	started := childStanding{Tree: child, Status: "in_progress", Phase: phase.Testing, Generation: 2, Slot: true}
	apply("todo-of-the-child", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "todo",
		Title: child, Parent: ended, Rank: "C", HandedOver: true, PersonActor: "smoke", StatusChanged: true})
	apply("todo-of-the-closed-root", intake.DispatchIssue{Key: ended, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated", Status: "todo",
		Title: ended, Rank: "D", HandedOver: true, PersonActor: "smoke", StatusChanged: true})
	expect("before the move back", waiting)

	moveBack()
	apply("tick-after-the-move", intake.ControllerTick{})
	expect("after the move back", waiting)

	reads = nil
	apply("close-of-the-running-root", intake.DispatchIssue{Key: running, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.closed",
		Status: record.DoneStatus, Title: running, Rank: "B", HandedOver: true, PersonActor: "smoke", StatusChanged: true})
	apply("tick-after-the-close", intake.ControllerTick{})
	expect("once a slot is free", started)
	if !slices.Contains(reads, child) {
		t.Errorf("admission asked for the tasks of %q once a slot was free, want %s among them: that read starts its tester", reads, child)
	}

	moveBack()
	expect("after a second move back from the ended run", started)
}
