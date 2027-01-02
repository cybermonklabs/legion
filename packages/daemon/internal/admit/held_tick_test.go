package admit

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func registerControllerFor(t *testing.T, pool *pgxpool.Pool, project string) {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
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

func tickReadingOf(t *testing.T, pool *pgxpool.Pool, admission *Admission) tickReading {
	t.Helper()
	var reading tickReading
	inTx(t, pool, func(tx pgx.Tx) {
		read, err := admission.tickRead(context.Background(), tx, func() (*passJudgement, error) {
			return (&operation{Admission: admission}).finalJudgement(context.Background(), tx)
		})
		if err != nil {
			t.Fatalf("read the tick's rows: %v", err)
		}
		reading = read
	})
	return reading
}

func TestTheTickReadsEachHeldIssueAsTheStateDoes(t *testing.T) {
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

	putIssue(t, pool, record.Issue{Key: parked, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: parked, Tree: parked, Phase: phase.Admitted, Generation: 1,
		Status: "backlog", Rank: "A", HandedOver: true})
	seedLifecycle(t, pool, parked)
	putIssue(t, pool, member(parkedMember, parked, phase.Admitted, "todo"))
	seedSlotted(t, pool, gated, "B")
	putIssue(t, pool, member(gatedChild, gated, phase.Admitted, "todo"))
	approved := 1
	putIssue(t, pool, record.Issue{Key: triaged, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: triaged, Tree: triaged, Phase: phase.Done, Generation: 1,
		Status: "triage", Rank: "E", HandedOver: true})
	seedGate(t, pool, record.DesignGate{Issue: triaged, ArtifactID: "artifact-triaged", LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true})
	putIssue(t, pool, member(triagedMember, triaged, phase.Admitted, "todo"))
	seedWaiting(t, pool, blockedRoot, "D")
	seedMirror(t, pool, blockedRoot, "todo", blocker)
	seedMirror(t, pool, blocker, "in_progress")

	tick(t, pool, admission, "tick-held")
	assertControllerNotices(t, pool, nil)

	reading := tickReadingOf(t, pool, admission)
	wantBlocked := []record.BlockedIssue{{Issue: blockedRoot, BlockedBy: []string{blocker}}}
	wantHeld := []record.HeldIssue{
		{Issue: gatedChild, Reason: record.HeldDesignGate, HeldBy: []string{gated}},
		{Issue: parkedMember, Reason: record.HeldTreeParked, HeldBy: []string{parked}},
		{Issue: triagedMember, Reason: record.HeldUnclassified},
	}
	if !reflect.DeepEqual(reading.blocked, wantBlocked) || !reflect.DeepEqual(reading.held, wantHeld) {
		t.Fatalf("the tick read the blocked rows %#v and the held rows %#v, want %#v and %#v: one held row for each issue nothing starts",
			reading.blocked, reading.held, wantBlocked, wantHeld)
	}

	var held map[string]record.HeldReason
	inTx(t, pool, func(tx pgx.Tx) {
		state, err := projection.Project(context.Background(), projection.Inputs{
			Tx: tx, Store: record.NewStore(), Project: testProject,
			Steps: admission.engine.GatedSteps(), Now: fixedNow,
		})
		if err != nil {
			t.Fatalf("project the state: %v", err)
		}
		if !reflect.DeepEqual(state.Admission.Held, wantHeld) || !reflect.DeepEqual(state.Admission.Blocked, wantBlocked) {
			t.Fatalf("state held = %#v and blocked = %#v, want %#v and %#v",
				state.Admission.Held, state.Admission.Blocked, wantHeld, wantBlocked)
		}
		held = make(map[string]record.HeldReason, len(state.Admission.Held))
		for _, row := range state.Admission.Held {
			held[row.Issue] = row.Reason
		}
	})
	for _, row := range reading.held {
		if got := held[row.Issue]; got != row.Reason {
			t.Fatalf("the state holds %s for %q and the tick for %q: one issue reads one word wherever it is read", row.Issue, got, row.Reason)
		}
	}

	other := newAdmissionForProject(t, otherProject, 1, nil, log)
	registerControllerFor(t, pool, otherProject)
	seedSlottedForProject(t, pool, otherProject, otherRoot, "A")

	tick(t, pool, other, "tick-other")
	assertControllerNotices(t, pool, nil)

	if otherReading := tickReadingOf(t, pool, other); len(otherReading.held) != 0 || len(otherReading.blocked) != 0 {
		t.Fatalf("the tick of a project holding nothing read the held rows %#v and the blocked rows %#v, want none", otherReading.held, otherReading.blocked)
	}
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
=======
	inTx(t, pool, func(tx pgx.Tx) {
		state, err := projection.Project(context.Background(), projection.Inputs{
			Tx: tx, Store: record.NewStore(), Project: otherProject,
			Steps: other.engine.GatedSteps(), Now: fixedNow,
		})
		if err != nil {
			t.Fatalf("project the state: %v", err)
		}
		if len(state.Admission.Held) != 0 || len(state.Admission.Blocked) != 0 {
			t.Fatalf("other project's held = %#v and blocked = %#v, want neither", state.Admission.Held, state.Admission.Blocked)
		}
	})
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
}
