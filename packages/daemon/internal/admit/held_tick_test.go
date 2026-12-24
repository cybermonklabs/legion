package admit

import (
	"context"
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

func TestAdmissionStateReportsHeldAndBlockedIssues(t *testing.T) {
	t.Parallel()
	const parked, parkedMember = "LEGION-PARKED", "LEGION-PARKED-MEMBER"
	const gated, gatedChild = "LEGION-GATED", "LEGION-GATED-CHILD"
	const triaged, triagedMember = "LEGION-TRIAGED", "LEGION-TRIAGED-MEMBER"
	const blockedRoot, blocker = "LEGION-BLOCKED", "LEGION-BLOCKER"
	const otherProject, otherRoot = "OPS", "OPS-1"

	pool := migratedPool(t)
	var lines strings.Builder
	log := slog.New(slog.NewTextHandler(&lines, nil))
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
	tick(t, pool, admission, "tick-held-again")
	if n := strings.Count(lines.String(), "no held word is true of"); n != 1 {
		t.Fatalf("logged %d unclassified issues over two ticks, want one:\n%s", n, lines.String())
	}
	if !strings.Contains(lines.String(), triagedMember) {
		t.Fatalf("the unclassified log did not name %s:\n%s", triagedMember, lines.String())
	}

	other := newAdmissionForProject(t, otherProject, 1, nil, log)
	registerControllerFor(t, pool, otherProject)
	seedSlottedForProject(t, pool, otherProject, otherRoot, "A")
	tick(t, pool, other, "tick-other")
	assertState(other, nil, nil)
	assertControllerNotices(t, pool, nil)
}
