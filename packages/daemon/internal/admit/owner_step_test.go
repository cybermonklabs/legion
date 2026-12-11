package admit

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// endSeededRun ends the run the seed opened at key's place, as the settle of a lingering tree's
// runs ends it, and fails the test unless that run is open.
func endSeededRun(t *testing.T, pool *pgxpool.Pool, key string, place record.StepPlace) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		run, found, err := records.LatestRun(t.Context(), tx, key, place)
		if err != nil || !found || run.Mark != record.RunOpen {
			t.Fatalf("the seeded run of %s at %+v = %+v (found %t, %v), want it open", key, place, run, found, err)
		}
		if _, _, err := records.EndRun(t.Context(), tx, run.Ref, ""); err != nil {
			t.Fatal(err)
		}
	})
}

func standAtOwnersStep(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		member, err := records.Issue(t.Context(), tx, key)
		if err != nil || member == nil {
			t.Fatalf("member = %+v,%v", member, err)
		}
		member.Hold, member.Status, member.DispatchStatus = nil, "in_progress", "in_progress"
		if err := seedIssueAt(t.Context(), tx, records, *member, phase.Admitted); err != nil {
			t.Fatal(err)
		}
	})
	seedKeptSlotPlan(t, pool, key, 1, "implementer:owner", "reviewer")
	// The tree's close ended the runs of its members (the settle of a lingering tree's runs), so
	// the member stands at its step with no open run, which the promotion's start of the step
	// begins (workflow's StartStepRecord). The seed opened one, as the entry into a phase does.
	endSeededRun(t, pool, key, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1})
}

func TestATreeAdmittedAgainTellsTheOwnerItsStep(t *testing.T) {
	t.Parallel()
	pool, admission, engine := seedFinishingTree(t)
	const key = planning
	closeFinishingTree(t, pool, admission, engine)
	standAtOwnersStep(t, pool, key)
	reopenFinishingTree(t, pool, admission, engine)
	if root := issue(t, pool, finishedRoot); root.Generation != 2 || root.Lingers() {
		t.Fatalf("root = %+v, want readmitted generation 2", root)
	}
	got := issue(t, pool, key)
	if got.Phase != phase.Implementing || len(got.Running) != 1 || got.Running[0].Role != claim.RoleArchitect {
		t.Fatalf("readmitted owner step = %+v", got)
	}
	told := gateNotices(t, pool, key, record.OwnerStepNotice)
	if len(told) != 1 || told[0].Role != claim.RoleImplementer || told[0].Phase != phase.Implementing {
		t.Fatalf("owner notices = %+v", told)
	}
	if step := told[0].OwnerStep; step == nil || step.Task != "a" || step.Kind != record.PlaceStep || step.Place != 1 {
		t.Fatalf("owner run = %+v", step)
	}
	if starts := roleStarts(t, pool, key, claim.RoleImplementer); len(starts) != 0 {
		t.Fatalf("substitute implementer starts = %+v", starts)
	}
	// The finishing tree's own seed wrote the step records of its default plan before the close;
	// the records of task a are the promotion's alone.
	var writes []record.StepRecord
	for _, write := range stepWrites(t, pool, key) {
		if write.Task == "a" {
			writes = append(writes, write)
		}
	}
	if len(writes) != 1 || writes[0].Kind != record.PlaceStep || writes[0].Step != 1 || writes[0].EndedAt != nil {
		t.Fatalf("start records of task a = %+v", writes)
	}
	run := entryRun(t, pool, key, claim.RoleArchitect)
	// The stored worker is the architect; the work it reports is the implementer's.
	if run.Entry.Entry != 1 || run.Ref.Position() != 1 || run.Ref.Task().String() != "a" || run.Entry.Task != told[0].Reason || run.Claim != claim.Token(writes[0].Agent) || run.Kept.Role != string(claim.RoleImplementer) {
		t.Fatalf("started owner run = %+v, want entry 1 under the recorded owner with the notice's task", run)
	}
}
