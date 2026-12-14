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

// A child that was already planning when the daemon that writes its phase's status was deployed
// shows `todo` in Dispatch, and no transition is coming to correct it: the boot writes it
// (dispatch://INFRA-714/spec R4). The write is the phase's own status, conditional on the status
// the record held, and the record takes that status with it.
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

	applyMirrored(t, pool, testEngine(config.DesignGateRootIssues, nil), "boot", intake.DaemonBooted{})

	want := []record.StatusWrite{record.OrdinaryStatusWrite("in_progress", "todo", "")}
	if got := statusWrites(t, pool, "LEGION-209"); len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("the status writes the boot queued for the planning child = %+v, want %+v", got, want)
	}
	for _, key := range []string{"LEGION-208", "LEGION-210", "LEGION-211"} {
		if got := statusWrites(t, pool, key); len(got) != 0 {
			t.Fatalf("the boot queued %+v for %s, want nothing: its status is already its phase's or it is out of the workflow", got, key)
		}
	}
	if got := recordedStatus(t, pool, "LEGION-209"); got != "in_progress" {
		t.Fatalf("the record of the planning child = %q, want the status the boot wrote, in_progress", got)
	}
}

// seedBootTree records the live tree the boot's issues belong to: its root planning in its slot,
// its gate open.
func seedBootTree(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 4, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "U"}, phase.Planning)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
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
// phase an orphan's carry brought (admit's readmit), and the root waits in the line as `todo`
// until a slot reaches it. Only a `todo` root is in that line (record.line), so a status
// correction of its phase would take it out and no slot would ever reach it: the boot leaves such
// a root, and every issue of a tree that holds no slot or has left the workflow, exactly as it
// stands.
func TestTheBootCorrectsNoStatusOfATreeThatHoldsNoSlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedBootTree(t, pool)
	// The waiting root: an orphan carried in implementing, with the phase of its old tree, recorded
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
	// A closed tree runs nothing: its root is done, and the member its close left in testing keeps
	// the status it stands at.
	seedAt(t, pool, record.Issue{Key: "LEGION-310", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-310", Project: "LEGION", Title: "a closed root", Phase: phase.Done, Generation: 1,
		Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "ZA", HandedOver: true}, phase.Done)
	seedAt(t, pool, record.Issue{Key: "LEGION-311", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-310", Project: "LEGION", Title: "a member of the closed tree", Parent: new("LEGION-310"),
		Phase: phase.Testing, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "ZB"}, phase.Testing)
	// The child of the live tree is corrected all the same, so the skip is the tree's and not a
	// correction switched off.
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "a child the old daemon started", Parent: new("LEGION-208"),
		Phase: phase.Planning, Generation: 4, Status: "todo", DispatchStatus: "todo", Rank: "V"}, phase.Planning)

	applyMirrored(t, pool, testEngine(config.DesignGateRootIssues, nil), "boot", intake.DaemonBooted{})

	for _, key := range []string{"LEGION-300", "LEGION-301", "LEGION-311"} {
		if got := statusWrites(t, pool, key); len(got) != 0 {
			t.Errorf("the boot queued %+v for %s, want nothing: its tree holds no slot", got, key)
		}
		if got := recordedStatus(t, pool, key); got != "todo" {
			t.Errorf("the record of %s = %q, want the todo it stood at: a write would take a waiting root out of the line", key, got)
		}
	}
	if waiting := waitingNow(t, pool); !slices.Contains(waiting, "LEGION-300") {
		t.Fatalf("the waiting line after the boot = %v, want the carried root LEGION-300 still in it", waiting)
	}
	want := []record.StatusWrite{record.OrdinaryStatusWrite("in_progress", "todo", "")}
	if got := statusWrites(t, pool, "LEGION-209"); len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("the status writes the boot queued for the live tree's planning child = %+v, want %+v", got, want)
	}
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
