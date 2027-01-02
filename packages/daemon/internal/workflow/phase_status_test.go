package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestEachPhaseShowsItsOwnDispatchStatus(t *testing.T) {
	t.Parallel()
	want := map[phase.Phase]string{
		phase.Admitted:         "",
		phase.AwaitingPerson:   "",
		phase.AwaitingChildren: "in_progress",
		phase.Planning:         "in_progress",
		phase.Implementing:     "in_progress",
		phase.Testing:          "in_progress",
		phase.Reviewing:        "in_progress",
		phase.Step:             "in_progress",
		phase.Accepting:        "in_progress",
		phase.Retro:            "retro",
		phase.Merging:          "retro",
		phase.Verifying:        "in_progress",
		phase.Done:             "done",
		phase.Held:             "",
	}
	for at, status := range want {
		if got := PhaseStatus(at); got != status {
			t.Errorf("PhaseStatus(%s) = %q, want %q", at, got, status)
		}
	}
	for at := range phaseStatus {
		if _, named := want[at]; !named {
			t.Errorf("the mapping holds %s, which this test does not name; add it here with the status Dispatch should show for it", at)
		}
	}
}

func TestEveryPhaseHasAStatusEntry(t *testing.T) {
	t.Parallel()
	for _, at := range phase.All {
		if _, ok := phaseStatus[at]; !ok {
			t.Errorf("phase %s has no entry in phaseStatus; an issue standing in it would keep whatever status it arrived with", at)
		}
	}
}

func TestATransitionWritesTheStatusOfThePhaseItEnters(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	parent := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Planning)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 1, ApprovedVersion: new(1)})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
	engine := testEngine(config.DesignGateRootIssues, nil)

	applyRefusingNothing(t, pool, engine, intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 1, Type: "issue.updated",
		Status: "todo", Title: "child", Parent: "LEGION-208", Rank: "V"})
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
		t.Fatalf("the child = %s once the gate's tree recorded it, want admitted: its first phase waits for a slot of its own", got)
	}
	assertNoStatusWrites(t, pool)

	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "V"}, phase.Planning)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RolePlanner, Claim: wakeTokenOf(t, "LEGION-209", claim.RolePlanner)})
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: "LEGION-209", Role: claim.RolePlanner, Claim: wakeTokenOf(t, "LEGION-209", claim.RolePlanner),
		Summary: "the plan", HandoffRecord: "plan", HandoffVersion: 1})
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Implementing {
		t.Fatalf("the child = %s once its planner completed, want implementing", got)
	}
	if got := issueRecord(t, pool, "LEGION-209"); got.Status != "in_progress" {
		t.Fatalf("the child in implementing carries status %q, want in_progress", got.Status)
	}
	assertNoStatusWrites(t, pool)
}

func TestTaskThroughVerifiedCloseWritesNoArchitectDisplayStage(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")

	check := func(at phase.Phase) {
		t.Helper()
		issue := rig.issue(waitRoot)
		if issue.Phase != at {
			t.Fatalf("issue stands in %s, want %s", issue.Phase, at)
		}
		switch issue.Status {
		case "", "testing", "needs_review":
			t.Errorf("daemon stored status %q on the issue in %s", issue.Status, at)
		}
		for _, write := range statusWrites(t, rig.pool, waitRoot) {
			switch write.Status {
			case "", "testing", "needs_review":
				t.Errorf("daemon queued Dispatch status %q in %s: %+v", write.Status, at, write)
			}
		}
	}
	check(phase.Implementing)
	for _, step := range []struct {
		trigger TriggerKind
		to      phase.Phase
	}{
		{TriggerImplementationReady, phase.Testing},
		{TriggerTesterPassed, phase.Reviewing},
		{TriggerReviewApproved, phase.Accepting},
		{TriggerSignOff, phase.Retro},
		{TriggerRetroCompleted, phase.Merging},
	} {
		move(t, rig.pool, rig.engine, waitRoot, step.trigger, record.TaskPlace{}, record.PhaseRow{})
		check(step.to)
	}
	takeMergeIssue(t, rig.pool, rig.engine, waitRoot, waitRepo, waitRootNumber, waitRootMerge, headOne)
	check(phase.Verifying)
	for _, write := range queuedStatusRows(t, rig.pool, waitRoot) {
		if write.Kind == record.CloseStatusRow {
			t.Fatalf("a close request already waits before the verified-close check: %+v", write)
		}
	}
	issue := rig.issue(waitRoot)
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.CloseDelivered(ctx, tx, waitRoot, issue.DispatchStatus)
	})
	check(phase.Verifying)
	event := queuedCloseEvent(t, rig.pool, waitRoot)
	open := rig.issue(waitRoot)
	if open.Status == record.DoneStatus || open.ClosedOnChecksAt != nil {
		t.Fatalf("before the Dispatch close event, the issue has status %q and verification time %v, want open and nil",
			open.Status, open.ClosedOnChecksAt)
	}
	verified := rig.now.Add(17 * time.Second).Truncate(time.Microsecond)
	event.VerifiedCloseAt = &verified
	mustTake(t, "Dispatch's verified close", rig.fact(event))
	check(phase.Done)
	closed := rig.issue(waitRoot)
	if closed.Status != record.DoneStatus || closed.ClosedOnChecksAt == nil || !closed.ClosedOnChecksAt.Equal(verified) {
		t.Fatalf("Dispatch's verified close left status %q and verification time %v, want done and %s",
			closed.Status, closed.ClosedOnChecksAt, verified)
	}
}

func assertNoStatusWrites(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var queued []string
	rows, err := pool.Query(t.Context(), `select issue || ': ' || payload::text from outbox where kind = $1 order by id`, string(record.OutboxKindDispatchStatus))
	if err != nil {
		t.Fatalf("read the queued status writes: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("scan a queued status write: %v", err)
		}
		queued = append(queued, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the queued status writes: %v", err)
	}
	if len(queued) != 0 {
		t.Fatalf("queued status writes = %q, want none", queued)
	}
}

func assertQueuedStatusWrites(t *testing.T, pool *pgxpool.Pool, want ...statusRow) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select issue, payload->>'status', payload->>'observedStatus'
		from outbox where kind = $1 order by id`, string(record.OutboxKindDispatchStatus))
	if err != nil {
		t.Fatalf("read the queued status writes: %v", err)
	}
	defer rows.Close()
	got := []statusRow{}
	for rows.Next() {
		var row statusRow
		if err := rows.Scan(&row.issue, &row.status, &row.observed); err != nil {
			t.Fatalf("scan a queued status write: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the queued status writes: %v", err)
	}
	if !reflect.DeepEqual(got, append([]statusRow{}, want...)) {
		t.Fatalf("queued status writes = %+v, want %+v", got, want)
	}
}
