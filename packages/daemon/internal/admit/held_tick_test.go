package admit

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// registerControllerFor registers the controller under the project's role token, not its Dispatch key.
func registerControllerFor(t *testing.T, pool *pgxpool.Pool, project string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := st.MintController(ctx, token, []byte("capability"))
	if err != nil {
		t.Fatalf("mint the controller capability of %s: %v", project, err)
	}
	if ok, err := st.RegisterController(ctx, token, generation, "ses-"+project, []byte("secret"), time.Now(), 0); err != nil || !ok {
		t.Fatalf("register the controller of %s = %t, %v", project, ok, err)
	}
}

func TestAdmissionStateReportsHeldAndBlockedIssues(t *testing.T) {
	t.Parallel()
	const parked, parkedMember = "LEGION-PARKED", "LEGION-PARKED-MEMBER"
	const gated, gatedChild = "LEGION-GATED", "LEGION-GATED-CHILD"
	const triaged, triagedMember = "LEGION-TRIAGED", "LEGION-TRIAGED-MEMBER"
	const blockedRoot, blocker = "LEGION-BLOCKED", "LEGION-BLOCKER"
	const otherProject, otherRoot = "OPS", "OPS-1"

	pool := migratedPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	admission := newAdmission(t, 2, log)
	registerController(t, pool)

	member := func(key, tree string, at phase.Phase, status string) record.Issue {
		parent := tree
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testProject, Title: key, Tree: tree, Parent: &parent, Phase: at, Generation: 1,
			Status: status, Rank: "M", HandedOver: true}
	}

	// A tree a person parked: its root is out of the workflow at backlog, and the member the park
	// left behind is in it, held by the tree rather than by anything of its own.
	putIssue(t, pool, record.Issue{Key: parked, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: parked, Tree: parked, Phase: phase.Admitted, Generation: 1,
		Status: "backlog", Rank: "A", HandedOver: true})
	seedLifecycle(t, pool, parked)
	putIssue(t, pool, member(parkedMember, parked, phase.Admitted, "todo"))
	// A tree whose design gate stands shut: its root holds a slot and no step of its gate is
	// registered, so its child waits for the gate.
	seedSlotted(t, pool, gated, "B")
	putIssue(t, pool, member(gatedChild, gated, phase.Admitted, "todo"))
	// No subject stands for `at_work`, which an issue in accepting, retro or merging reads where
	// it is not held (record.HeldAtWork); this fixture builds none.
	approved := 1
	// A tree whose root a person took out of the workflow at triage, with a person's approval
	// standing on its design gate. Its root stands at phase done, so the tick's live read leaves
	// it out (record.Store.LiveIssues) and the member's tree is read from the records that read
	// leaves behind (record.ReadTreeRoots), while the state's read holds the root itself: the
	// two readers meet one issue over two reads, and the gates of those roots are read where the
	// facts are built (record.ReadLineFacts), so both classify over the same gates. Nothing of
	// the tree is closed, parked or waiting on a person and the gate is open, so no word above
	// `unclassified` is true of the member, in either reader.
	putIssue(t, pool, record.Issue{Key: triaged, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: triaged, Tree: triaged, Phase: phase.Done, Generation: 1,
		Status: "triage", Rank: "E", HandedOver: true})
	seedGate(t, pool, record.DesignGate{Issue: triaged, ArtifactID: "artifact-triaged", LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true})
	putIssue(t, pool, member(triagedMember, triaged, phase.Admitted, "todo"))
	// An unfinished blocker leaves its root in the queue, not among the held issues.
	seedWaiting(t, pool, blockedRoot, "D")
	seedMirror(t, pool, blockedRoot, "todo", blocker)
	seedMirror(t, pool, blocker, "in_progress")

	tick(t, pool, admission, "tick-held")

	wantBlocked := []record.BlockedIssue{{Issue: blockedRoot, BlockedBy: []string{blocker}}}
	wantHeld := []record.HeldIssue{
		{Issue: gatedChild, Reason: record.HeldDesignGate, HeldBy: []string{gated}},
		{Issue: parkedMember, Reason: record.HeldTreeParked, HeldBy: []string{parked}},
		{Issue: triagedMember, Reason: record.HeldUnclassified},
	}
	assertState := func(admission *Admission, held []record.HeldIssue, blocked []record.BlockedIssue) {
		t.Helper()
		inTx(t, pool, func(tx pgx.Tx) {
			state, err := projection.Project(t.Context(), projection.Inputs{
				Tx: tx, Store: record.NewStore(), Project: admission.project,
				Steps: admission.engine.GatedSteps(), Now: fixedNow, Cap: admission.cap,
			})
			if err != nil {
				t.Fatalf("project the state: %v", err)
			}
			if !slices.EqualFunc(state.Admission.Held, held, func(got, want record.HeldIssue) bool { return reflect.DeepEqual(got, want) }) ||
				!slices.EqualFunc(state.Admission.Blocked, blocked, func(got, want record.BlockedIssue) bool { return reflect.DeepEqual(got, want) }) {
				t.Fatalf("%s state has held %+v and blocked %+v, want held %+v and blocked %+v",
					admission.project, state.Admission.Held, state.Admission.Blocked, held, blocked)
			}
		})
	}
	assertState(admission, wantHeld, wantBlocked)

	other := newAdmissionForProject(t, otherProject, 1, nil, log)
	registerControllerFor(t, pool, otherProject)
	seedSlottedForProject(t, pool, otherProject, otherRoot, "A")
	tick(t, pool, other, "tick-other")
	assertState(other, nil, nil)
	assertControllerNotices(t, pool, nil)
}

// An issue the record holds in the workflow that no word is true of takes its place in the list
// with the word `unclassified`, and the daemon writes one line for it: the state body already
// names the issue, so the line is the daemon's own record of the gap and is written once for
// that issue and run, as a children-first wait is told once. A second tick over the same record
// writes nothing more.
func TestAnUnclassifiedHeldIssueIsLoggedOnceForTheRun(t *testing.T) {
	t.Parallel()
	const root, stranded = "LEGION-4010", "LEGION-4011"
	pool := migratedPool(t)
	var lines strings.Builder
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(&lines, nil)))
	registerController(t, pool)

	// A tree that runs with its gate open, and a member of it standing mid-phase with no slot:
	// nothing holds it that the ladder has a word for, and nothing starts it either.
	seedSlotted(t, pool, root, "A")
	approved := 1
	seedGate(t, pool, record.DesignGate{Issue: root, ArtifactID: "artifact-open", LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true})
	parent := root
	putIssue(t, pool, record.Issue{Key: stranded, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: stranded, Tree: root, Parent: &parent, Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "B", HandedOver: true})

	tick(t, pool, admission, "tick-1")

	want := []record.HeldIssue{{Issue: stranded, Reason: record.HeldUnclassified}}
	if got := admissionBlockNow(t, pool, admission).Held; !reflect.DeepEqual(got, want) {
		t.Fatalf("admission.held = %#v, want %#v", got, want)
	}

	tick(t, pool, admission, "tick-2")

	const line = "no held word is true of"
	if got := strings.Count(lines.String(), line); got != 1 {
		t.Fatalf("the daemon logged the unclassified issue %d times over two ticks, want once for the run: %s", got, lines.String())
	}
	for _, named := range []string{stranded, string(phase.Implementing), "in_progress", string(record.HeldUnclassified)} {
		if !strings.Contains(lines.String(), named) {
			t.Fatalf("the line does not name %q: %s", named, lines.String())
		}
	}
}
