package record

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// RunOfClaim names an open run of the claim before any ended one, whatever their starts: the copy's
// premise that a merger's report, whose task is the task of RunOfClaim's run (api/handoff_position.go
// RunOfClaim), names a task that holds an open merger run, so a report whose task has no merge finds
// none. A merger's claim is role-only (claim.NewToken, no key: no plan step names the merger, since
// plan validation refuses a Legion name as a plan role, plan/validate.go roleReasons, and a merge is
// no plan step), so every merger run of an issue holds one claim. Task t lost its merge to task m by
// a plan version while stopped, which ended t's merger run (the engine's endStoppedRun); m's merger
// run is open. t's ended run started LATER than m's open one, so a read that ignored the open-first
// order would name t, the wrong task.
func TestPremiseRunOfClaimNamesAnOpenRunFirst(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	const issue = "LEGION-1"
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	merger, err := claim.NewToken(project, issue, claim.RoleMerger)
	if err != nil {
		t.Fatal(err)
	}
	if merger != claim.Token("legion-legion-legion-1-merger") {
		t.Fatalf("the merger's token is %q, want the role-only token with no key", merger)
	}
	early := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	late := early.Add(time.Hour)
	inTx(t, st, func(tx pgx.Tx) {
		ctx := t.Context()
		mergeOf := func(task string, at time.Time) (TaskID, StepRef) {
			id := runTask(t, tx, issue, 2, task)
			run, err := records.StartRun(ctx, tx, id, TaskPlace{Kind: PlaceMerge}, runStart(StepPlace{Task: task, Kind: PlaceMerge}, merger, at))
			if err != nil {
				t.Fatalf("start the merger's run of %s: %v", task, err)
			}
			return id, run.Ref
		}
		mergeOf("m", early)
		_, tRef := mergeOf("t", late)
		if _, ended, err := records.EndRun(ctx, tx, tRef, "c-t"); err != nil || !ended {
			t.Fatalf("end t's merger run: ended %t, %v", ended, err)
		}
		run, ran, err := records.RunOfClaim(ctx, tx, issue, 2, merger)
		if err != nil {
			t.Fatal(err)
		}
		if !ran || run.Ref.Task().String() != "m" {
			t.Fatalf("RunOfClaim named run %+v (ran %t); want m's open run, not t's later-started ended one", run, ran)
		}
		if run.Role != claim.RoleMerger {
			t.Fatalf("the run RunOfClaim named has role %q, want the merger", run.Role)
		}
	})
}
