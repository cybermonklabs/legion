package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A root and child in the same running tree can both show todo while planning.
// The boot repairs the root's stale status but leaves the child's todo alone.
func TestTheBootWritesTheStatusOfAPhaseAnIssueAlreadyStoodIn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedBootTree(t, pool)
	// The child the older daemon left: planning, recorded todo, which is what Dispatch shows.
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "a child the old daemon started", Parent: new("LEGION-208"),
		Phase: phase.Planning, Generation: 4, Status: "todo", DispatchStatus: "todo", Rank: "V"}, phase.Planning)
	// A child whose status is already its phase's is left alone, and so is one out of the workflow.
	seedAt(t, pool, record.Issue{Key: "LEGION-210", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "a child under test", Parent: new("LEGION-208"),
		Phase: phase.Testing, Generation: 4, Status: "testing", DispatchStatus: "testing", Rank: "W"}, phase.Testing)
	seedAt(t, pool, record.Issue{Key: "LEGION-211", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "a parked child", Parent: new("LEGION-208"),
		Phase: phase.Done, Generation: 4, Status: "backlog", DispatchStatus: "backlog", Rank: "X"}, phase.Done)
	seedAt(t, pool, record.Issue{Key: "LEGION-212", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "a child with a stale status", Parent: new("LEGION-208"),
		Phase: phase.Testing, Generation: 4, Status: "in_progress", DispatchStatus: "in_progress", Rank: "Y"}, phase.Testing)

	applyMirrored(t, pool, testEngine(config.DesignGateRootIssues, nil), "boot", intake.DaemonBooted{})

	for _, key := range []string{"LEGION-209", "LEGION-210", "LEGION-211"} {
		if got := statusWrites(t, pool, key); len(got) != 0 {
			t.Errorf("the boot queued %+v for %s, want no status writes", got, key)
		}
	}
	if got := recordedStatus(t, pool, "LEGION-209"); got != "todo" {
		t.Errorf("the record of the planning child = %q, want todo", got)
	}
	want := record.OrdinaryStatusWrite("testing", "in_progress", "")
	if got := statusWrites(t, pool, "LEGION-212"); len(got) != 1 || got[0] != want {
		t.Errorf("the status writes the boot queued for the testing child = %+v, want [%+v]", got, want)
	}
	assertBootRepairedRoot(t, pool)
}

// seedBootTree records the live tree the boot's issues belong to: its root planning in its slot,
// its gate open.
func seedBootTree(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 4, Status: "todo",
		DispatchStatus: "todo", Rank: "U"}, phase.Planning)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
}

func assertBootRepairedRoot(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	want := record.OrdinaryStatusWrite("in_progress", "todo", "")
	if got := statusWrites(t, pool, "LEGION-208"); len(got) != 1 || got[0] != want {
		t.Errorf("the status writes the boot queued for the running root = %+v, want [%+v]", got, want)
	}
	if got := recordedStatus(t, pool, "LEGION-208"); got != "in_progress" {
		t.Errorf("the record of the running root = %q, want in_progress", got)
	}
}

// recordedStatus is the status the record holds for key.
func recordedStatus(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	var status string
	if err := pool.QueryRow(t.Context(), "select status from issues where key = $1", key).Scan(&status); err != nil {
		t.Fatalf("read the status of %s: %v", key, err)
	}
	return status
}

// A root waiting for a slot can stand in a workflow phase of its own: a re-admission leaves the
// phase a hand-over carried (admit's readmit), and the root waits in the line as `todo` until a
// slot reaches it. Only a `todo` root is in that line (record.line), so a status correction of its
// phase would take it out and no slot would ever reach it: the boot leaves such a root, and every
// issue of a tree that holds no slot or lingers, exactly as it stands.
func TestTheBootCorrectsNoStatusOfATreeThatHoldsNoSlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedBootTree(t, pool)
	// The waiting root: handed over in implementing, carrying the phase of its old tree, recorded
	// todo, which is what Dispatch shows and what keeps it in the line. HandedOverFrom is the
	// arrival itself (record.ran): a root carrying a phase of the tree it left queues for a slot
	// of its own, and the promotion that opens its tree clears the mark.
	seedAt(t, pool, record.Issue{Key: "LEGION-300", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-300", Project: "LEGION", Title: "a root waiting for a slot with a carried phase",
		Phase: phase.Implementing, Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "Y", HandedOver: true,
		HandedOverFrom: "LEGION-200"}, phase.Implementing)
	// A child of that waiting root waits with it, and is corrected by no boot either.
	seedAt(t, pool, record.Issue{Key: "LEGION-301", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-300", Project: "LEGION", Title: "a child of the waiting root", Parent: new("LEGION-300"),
		Phase: phase.Planning, Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "Z"}, phase.Planning)
	// A lingering root's tree runs nothing: its statuses are its close's to write.
	until := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
	seedAt(t, pool, record.Issue{Key: "LEGION-310", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-310", Project: "LEGION", Title: "a lingering root", Phase: phase.Testing, Generation: 1,
		Status: "todo", DispatchStatus: "todo", Rank: "ZA", HandedOver: true, LingerUntil: &until}, phase.Testing)
	// The boot leaves this child at todo even though its tree runs.
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "a child the old daemon started", Parent: new("LEGION-208"),
		Phase: phase.Planning, Generation: 4, Status: "todo", DispatchStatus: "todo", Rank: "V"}, phase.Planning)

	applyMirrored(t, pool, testEngine(config.DesignGateRootIssues, nil), "boot", intake.DaemonBooted{})

	for _, key := range []string{"LEGION-300", "LEGION-301", "LEGION-310", "LEGION-209"} {
		if got := statusWrites(t, pool, key); len(got) != 0 {
			t.Errorf("the boot queued %+v for %s, want no status writes", got, key)
		}
		if got := recordedStatus(t, pool, key); got != "todo" {
			t.Errorf("the record of %s = %q, want the todo it stood at", key, got)
		}
	}
	if waiting := waitingNow(t, pool); !slices.Contains(waiting, "LEGION-300") {
		t.Fatalf("the waiting line after the boot = %v, want the carried root LEGION-300 still in it", waiting)
	}
	assertBootRepairedRoot(t, pool)
}

// waitingNow is the keys of the roots in the waiting line as the project stands (record.Waiting),
// the line a slot is taken from.
func waitingNow(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var keys []string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		store := record.NewStore()
		issues, err := store.Issues(t.Context(), tx)
		if err != nil {
			return err
		}
		slots, err := store.Slots(t.Context(), tx)
		if err != nil {
			return err
		}
		facts, err := record.ReadLineFacts(t.Context(), tx, store, "LEGION", issues, config.DesignGateRootIssues.Steps())
		if err != nil {
			return err
		}
		line, _ := record.Waiting(issues, slots, facts)
		for _, issue := range line {
			keys = append(keys, issue.Issue.Key)
		}
		return nil
	})
	return keys
}
