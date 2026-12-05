package workflow

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An admitted root's architect is launched with the start admission queues, which carries its
// first task (workflow.ArchitectStartTask). Once its claim is ready, the daemon also tells it what
// its tree holds.
// Each launch's ready tells it again, as the TypeScript daemon sends the catch-up at every ready of
// an active root: a relaunch in the same generation may be an architect that died during its first
// turn, or a fresh agent whose workspace was lost, and neither was woken. A ready is one fact per
// launch, so the boot's replay of one already applied tells nothing more. A catch-up the launch
// before never had delivered is dropped, so the new agent is given one catch-up, the current one.
// The notice states each design-gate step the root must hold open, whether a person must approve
// it, and that nothing has registered it yet, so the architect knows what to register and
// whether to ask for approval.
func TestARootArchitectIsToldItsTreeAtEachLaunchsReady(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		policy config.DesignGate
	}{
		{"the design gate armed", config.DesignGateRootIssues},
		{"the design gate off", config.DesignGateOff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAdmittedTree(t, pool, 1)
			engine := testEngine(tc.policy, nil)
			// The reason is worded for a relaunch mid-tree as much as for the first launch: an
			// architect told to start over would edit its spec, and a new version closes its gate.
			// Nothing has registered the tree's gate, so the one step it must hold open is
			// unregistered, and the reason names it and says to register its document and request
			// the person's approval; a deployment on `off` gates that step for no person, so its
			// reason names nothing.
			gates, unregistered := "spec(gated=true,unregistered=true)",
				"; no document is registered for the spec step of LEGION-1: register the document of that step with register_gate and request the person's approval"
			if tc.policy == config.DesignGateOff {
				gates, unregistered = "spec(gated=false,unregistered=true)", ""
			}
			told := func(generation, launch int) string {
				return fmt.Sprintf("gen=%d launch=%d gates=%s issues=LEGION-1,LEGION-2 reason=the tree of LEGION-1 at generation %d as the daemon records it now; start or resume it as your role says%s",
					generation, launch, gates, generation, unregistered)
			}

			claimReady(t, pool, engine, "LEGION-1", claim.RoleArchitect, 1)
			if got, want := catchUps(t, pool), []string{told(1, 1)}; fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("after the root architect's first ready, catch-ups %v; want %v", got, want)
			}

			// The first launch dies before its catch-up is delivered; the relaunch's replaces it.
			first := catchUpRows(t, pool)
			claimReady(t, pool, engine, "LEGION-1", claim.RoleArchitect, 2)
			if got, want := catchUps(t, pool), []string{told(1, 2)}; fmt.Sprint(got) != fmt.Sprint(want) || fmt.Sprint(catchUpRows(t, pool)) == fmt.Sprint(first) {
				t.Fatalf("after a relaunch in the same generation, catch-ups %v in rows %v (before, %v); want the relaunch's own, alone", got, catchUpRows(t, pool), first)
			}

			claimReady(t, pool, engine, "LEGION-1", claim.RoleArchitect, 2)
			if got := catchUps(t, pool); len(got) != 1 {
				t.Fatalf("after the boot's replay of that ready, catch-ups %v; want still the one", got)
			}

			// That catch-up is delivered, and the tree opens a new run.
			if _, err := pool.Exec(t.Context(), "delete from outbox"); err != nil {
				t.Fatalf("deliver the queued notices: %v", err)
			}
			seedAdmittedTree(t, pool, 2)
			claimReady(t, pool, engine, "LEGION-1", claim.RoleArchitect, 3)
			if got, want := catchUps(t, pool), []string{told(2, 3)}; fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("after the new run's ready, catch-ups %v; want %v", got, want)
			}
		})
	}
}

// A root a hand-over carried in at this generation (record.Issue.CarriedGeneration) is said to be
// handed over in its architect's catch-up, whatever the phase, so the architect resumes rather than
// decomposing the tree anew; it is said to be carried as well when its old root's gate came with it
// (record.Issue.CarriedGate), so the architect registers no spec. Its reason names no unregistered
// step either way: its prompt says which steps it registers. The same root at a later generation
// (closed and reopened) is a root like any other, and its reason names the step it has registered
// no document for.
func TestACatchUpMarksAHandedOverRootInEveryPhase(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Planning, phase.Reviewing, phase.Accepting} {
		for _, gateCarried := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, gate carried %t", at, gateCarried), func(t *testing.T) {
				pool := migratedPool(t)
				root := record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: at, Generation: 2, Status: "in_progress", Rank: "U",
					CarriedGeneration: 2, CarriedGate: gateCarried}
				seedIssue(t, pool, root)
				engine := testEngine(config.DesignGateRootIssues, nil)
				claimReady(t, pool, engine, root.Key, claim.RoleArchitect, 1)
				if got := lastCatchUp(t, pool); !got.HandedOver || got.Carried != gateCarried {
					t.Fatalf("handed-over root in %s: catch-up says handed over %t, carried %t; want true, %t", at, got.HandedOver, got.Carried, gateCarried)
				}
				if got := catchUps(t, pool); len(got) != 1 || strings.Contains(got[0], "no document is registered") {
					t.Fatalf("handed-over root in %s: catch-ups %v, want one that names no unregistered step", at, got)
				}
				if _, err := pool.Exec(t.Context(), "delete from outbox"); err != nil {
					t.Fatal(err)
				}
				// The root closed and reopened: its re-admission's clear of the whole tree raises the
				// tree's run with its generation (record.Postgres.ClearTreeGeneration).
				root.Generation = 3
				seedIssue(t, pool, root)
				if _, err := pool.Exec(t.Context(), `update issues set tree_generation = generation where key = $1`, root.Key); err != nil {
					t.Fatal(err)
				}
				claimReady(t, pool, engine, root.Key, claim.RoleArchitect, 2)
				if got := lastCatchUp(t, pool); got.HandedOver || got.Carried {
					t.Fatalf("the root's later generation in %s: catch-up still says handed over %t, carried %t", at, got.HandedOver, got.Carried)
				}
				if got := catchUps(t, pool); len(got) != 1 || !strings.Contains(got[0], "no document is registered for the spec step of LEGION-1") {
					t.Fatalf("the root's later generation in %s: catch-ups %v, want one that names its unregistered spec step", at, got)
				}
			})
		}
	}
}

// A decision kept while nobody in a running tree could hear it (its architect's claim had ended)
// reaches the architect's next launch, a `legion claims retry` relaunch among them, in that
// launch's catch-up: a catch-up that was never delivered leaves the decision kept, so the relaunch
// whose ready drops it names it again, and only the forget of what a delivered catch-up named (the
// outbox's notice) leaves nothing for the launch after.
func TestARelaunchedArchitectsCatchUpNamesTheDecisionsKeptForIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	seedAdmittedTree(t, pool, 1)
	engine := testEngine(config.DesignGateRootIssues, nil)
	at := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return record.NewStore().AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: "LEGION-1", Ref: "dispatch://LEGION-1/spec",
			Decision: record.DecisionDesignApproved, Actor: "user:alice", At: at})
	}); err != nil {
		t.Fatalf("keep a decision: %v", err)
	}
	want := "While nobody in LEGION-1's tree could hear it, a person decided on the tree: dispatch://LEGION-1/spec (design-approved by user:alice). Read each before you continue."
	claimReady(t, pool, engine, "LEGION-1", claim.RoleArchitect, 1)
	first := lastCatchUp(t, pool)
	if first.Decided != want {
		t.Fatalf("the relaunch's catch-up names %q, want %q", first.Decided, want)
	}
	if first.Kept == nil || len(first.Kept.Decisions) != 1 || first.Kept.Decisions[0].Ref != "dispatch://LEGION-1/spec" ||
		!first.Kept.Decisions[0].At.Equal(at) {
		t.Fatalf("the catch-up's kept record %#v, want the decision it named, at %s", first.Kept, at)
	}
	claimReady(t, pool, engine, "LEGION-1", claim.RoleArchitect, 2)
	if got := lastCatchUp(t, pool); got.Decided != want || len(catchUps(t, pool)) != 1 {
		t.Fatalf("after a relaunch dropped that catch-up undelivered, catch-ups %v naming %q; want one naming %q", catchUps(t, pool), got.Decided, want)
	}
	// The delivery of a catch-up forgets exactly what it named and its row claims, and nothing else
	// does.
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var row int64
		if err := tx.QueryRow(ctx, "select id from outbox where kind = 'notice' and payload->>'kind' = 'catch-up' order by id desc limit 1").Scan(&row); err != nil {
			return err
		}
		members, err := record.KeptMembers(ctx, tx, record.NewStore(), "LEGION-1")
		if err != nil {
			return err
		}
		return record.NewStore().ForgetKeptDecisionsOf(ctx, tx, "LEGION-1", members, *lastCatchUp(t, pool).Kept, row)
	}); err != nil {
		t.Fatalf("forget what the delivered catch-up named: %v", err)
	}
	claimReady(t, pool, engine, "LEGION-1", claim.RoleArchitect, 3)
	if got := lastCatchUp(t, pool); got.Decided != "" || got.Kept != nil {
		t.Fatalf("the launch after a delivered catch-up is told %q (kept %#v), want nothing", got.Decided, got.Kept)
	}
}

// A gate holder whose record stores another issue's tree — an issue first recorded under a parent
// that has since left Legion's work, so it holds its own gate on the Dispatch chain — is told what
// a person decided on it while nobody could hear it, at its architect's ready and at its
// architect's start alike: each composes the decisions over the gate holder's own key
// (ParkedDecisionTask) and claims them over that same key (EnqueueNaming), never over the tree its
// record stores (R15 and R18 of dispatch://INFRA-3320). The start keeps the stored tree in its
// payload (decision 13 of dispatch://INFRA-4730).
//
// Negative control, run when this was written: with EnqueueNaming claiming over the stored tree,
// the claim names a decision none of that tree's members holds, and the ready's transaction fails.
func TestAGateHolderStoredUnderAnotherTreeIsToldWhatWasKeptForIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	const oldRoot, holder, ref = "LEGION-700", "LEGION-701", "dispatch://LEGION-701/ask/ask-1"
	parent := oldRoot
	seedIssue(t, pool, record.Issue{Key: oldRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: oldRoot,
		Project: "LEGION", Title: "Old root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "T"})
	gateHolder := record.Issue{Key: holder, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: oldRoot,
		Parent: &parent, Project: "LEGION", Title: "Gate holder", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"}
	seedIssue(t, pool, gateHolder)
	engine := testEngine(config.DesignGateRootIssues, nil)
	at := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		chains, err := record.ReadChains(ctx, tx, record.NewStore(), "LEGION", []string{holder})
		if err != nil {
			return err
		}
		if !chains.HoldsOwnGate(holder) || chains.GateRoot(holder) != holder {
			t.Fatalf("%s holds its own gate %t, gate root %q; want it its own gate root: this case proves nothing", holder,
				chains.HoldsOwnGate(holder), chains.GateRoot(holder))
		}
		return record.NewStore().AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: holder, Ref: ref,
			Decision: record.DecisionAskAnswered, Actor: "user:alice", At: at})
	})
	told := fmt.Sprintf("While nobody in %s's tree could hear it, a person decided on the tree: %s (%s by user:alice). Read each before you continue.",
		holder, ref, record.DecisionAskAnswered)

	claimReady(t, pool, engine, holder, claim.RoleArchitect, 1)
	if got := lastCatchUp(t, pool); got.Decided != told || got.Kept == nil || len(got.Kept.Decisions) != 1 || got.Kept.Decisions[0].Ref != ref {
		t.Fatalf("the ready's catch-up names %q (kept %#v), want %q", got.Decided, got.Kept, told)
	}

	// The catch-up's delivery ended undelivered, which leaves the decision unclaimed for the start.
	if _, err := pool.Exec(ctx, "delete from outbox"); err != nil {
		t.Fatalf("end the queued catch-up: %v", err)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error { return engine.StartArchitect(ctx, tx, gateHolder) })
	start := architectStartOf(t, pool, holder)
	if start.Tree != oldRoot || start.Kept == nil || len(start.Kept.Decisions) != 1 || start.Kept.Decisions[0].Ref != ref ||
		!strings.Contains(start.Task, told) {
		t.Fatalf("the architect's start = tree %q, kept %#v, task %q; want the stored tree %s and the task naming %q", start.Tree, start.Kept,
			start.Task, oldRoot, told)
	}
}

// INFRA-3136 R2 at the moment a catch-up is composed: a decision kept for a running tree is named
// only while it is still the person's word (classify.ReviewSuperseded), asked of the gate as it
// stands. Nothing clears this tree's gate, so the catch-up itself is what asks. A changes request
// the person's approval came after is dropped, and its row deleted. A changes request made after
// that approval is named. Dispatch's order decides: the sequences when both marks carry one, even
// where the two times say the other thing, and a kept approval that is the gate's own approval
// stands.
func TestACatchUpNamesAKeptDecisionOnlyWhileNoLaterApprovalSupersededIt(t *testing.T) {
	t.Parallel()
	approvedAt := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	approved := record.EventMark{Seq: 10, At: approvedAt}
	for _, tc := range []struct {
		name     string
		decision record.DecisionKind
		mark     record.EventMark
		named    bool
	}{
		{"a changes request the approval came after", record.DecisionDesignChangesRequested,
			record.EventMark{Seq: 8, At: approvedAt.Add(-time.Hour)}, false},
		{"a changes request made after the approval", record.DecisionDesignChangesRequested,
			record.EventMark{Seq: 12, At: approvedAt.Add(time.Hour)}, true},
		{"a changes request Dispatch's sequence puts before the approval its time is after", record.DecisionDesignChangesRequested,
			record.EventMark{Seq: 8, At: approvedAt.Add(time.Hour)}, false},
		{"the kept approval the gate holds", record.DecisionDesignApproved, approved, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := migratedPool(t)
			seedAdmittedTree(t, pool, 1)
			engine := testEngine(config.DesignGateRootIssues, nil)
			records := record.NewStore()
			version := 3
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				if err := records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: "artifact-1",
					LatestVersion: version, ApprovedVersion: &version, ApprovedMark: approved, EverOpened: true}); err != nil {
					return err
				}
				return records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: "LEGION-1", Ref: "dispatch://LEGION-1/spec",
					Decision: tc.decision, Actor: "user:alice", At: tc.mark.At, Seq: tc.mark.Seq})
			}); err != nil {
				t.Fatalf("keep the person's decision beside the gate's approval: %v", err)
			}
			claimReady(t, pool, engine, "LEGION-1", claim.RoleArchitect, 1)
			got := lastCatchUp(t, pool)
			var kept []record.ParkedDecision
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				var err error
				kept, err = records.ParkedDecisionsOf(ctx, tx, []string{"LEGION-1"})
				return err
			}); err != nil {
				t.Fatalf("read what is kept: %v", err)
			}
			if !tc.named {
				if got.Decided != "" || got.Kept != nil {
					t.Fatalf("the catch-up names %q (kept %#v): the person's approval at %#v came after the decision at %#v", got.Decided, got.Kept, approved, tc.mark)
				}
				if len(kept) != 0 {
					t.Fatalf("kept %#v after the catch-up dropped it: a decision a later approval superseded is deleted, not asked again", kept)
				}
				return
			}
			want := fmt.Sprintf("While nobody in LEGION-1's tree could hear it, a person decided on the tree: dispatch://LEGION-1/spec (%s by user:alice). Read each before you continue.", tc.decision)
			if got.Decided != want {
				t.Fatalf("the catch-up names %q, want %q", got.Decided, want)
			}
			if got.Kept == nil || len(got.Kept.Decisions) != 1 || got.Kept.Decisions[0].Seq != tc.mark.Seq {
				t.Fatalf("the catch-up's kept record %#v, want the decision with Dispatch's sequence %d", got.Kept, tc.mark.Seq)
			}
			if len(kept) != 1 || kept[0].Seq != tc.mark.Seq || !kept[0].At.Equal(tc.mark.At) {
				t.Fatalf("kept %#v, want the decision at Dispatch's mark %#v, claimed by the catch-up", kept, tc.mark)
			}
		})
	}
}

func lastCatchUp(t *testing.T, pool *pgxpool.Pool) record.CatchUp {
	t.Helper()
	var got *record.CatchUp
	for _, payload := range noticeRows(t, pool) {
		if notice, ok := payload.(record.Notice); ok && notice.Kind == "catch-up" {
			got = notice.CatchUp
		}
	}
	if got == nil {
		t.Fatal("no catch-up queued")
	}
	return *got
}

// An issue in accepting waits for the architect that owns it alone: no worker runs there, and the
// one phase-finished notice that moved it there reaches no architect whose claim has failed: it
// passes a child's failed architect for the one above, and ends undelivered when a root's has
// failed (the outbox's notice), so a retried architect was never told. Its catch-up is its only
// wake, and it names every issue in accepting whose acceptance is that architect's, whatever each
// is waiting for: the acceptance itself is refused while an issue beneath it is still in the
// workflow (signOff), and the catch-up is what tells the architect the issue is there to be
// decided. The catch-up names the issues the architect acts on: its own issue and the issues
// under it in Legion's work (R18 of dispatch://INFRA-3320), so a child done or on the backlog is
// not among them.
func TestACatchUpNamesEveryIssueWaitingForTheArchitectsAcceptance(t *testing.T) {
	t.Parallel()
	// Nothing registered the tree's gate, so the reason names its spec step before the issues
	// waiting in accepting.
	const base = "the tree of LEGION-1 at generation 1 as the daemon records it now; start or resume it as your role says" +
		"; no document is registered for the spec step of LEGION-1: register the document of that step with register_gate and request the person's approval"
	awaiting := func(keys string) string {
		return base + "; in accepting, waiting for your acceptance, which no worker gives: " + keys + " (read the evidence, then sign_off or request_backward_move)"
	}
	const both, rootAlone = "LEGION-1,LEGION-2", "LEGION-1"
	for _, tc := range []struct {
		name                    string
		root, child             phase.Phase
		rootStatus, childStatus string
		issues                  string
		want                    string
	}{
		{"the root accepting, its child done", phase.Accepting, phase.Done, "needs_review", "done", rootAlone, awaiting("LEGION-1")},
		{"the root accepting, its child parked in backlog", phase.Accepting, phase.Done, "needs_review", "backlog", rootAlone, awaiting("LEGION-1")},
		{"the root accepting, its child still implementing", phase.Accepting, phase.Implementing, "needs_review", "in_progress", both, awaiting("LEGION-1")},
		{"a child accepting while the root implements", phase.Implementing, phase.Accepting, "in_progress", "needs_review", both, awaiting("LEGION-2")},
		{"the root and its child both accepting", phase.Accepting, phase.Accepting, "needs_review", "needs_review", both, awaiting("LEGION-1, LEGION-2")},
		{"the root merging", phase.Merging, phase.Done, "retro", "done", rootAlone, base},
		{"nothing accepting", phase.Reviewing, phase.Testing, "needs_review", "testing", both, base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := seedAdmittedTree(t, pool, 1)
			root.Phase, root.Status = tc.root, tc.rootStatus
			seedIssue(t, pool, root)
			parent := root.Key
			seedIssue(t, pool, record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION", Title: "Child", Parent: &parent,
				Phase: tc.child, Generation: 1, Status: tc.childStatus, Rank: "V"})
			claimReady(t, pool, testEngine(config.DesignGateRootIssues, nil), root.Key, claim.RoleArchitect, 1)
			got := catchUps(t, pool)
			want := fmt.Sprintf("gen=1 launch=1 gates=spec(gated=true,unregistered=true) issues=%s reason=%s", tc.issues, tc.want)
			if len(got) != 1 || got[0] != want {
				t.Fatalf("catch-ups %v; want [%s]", got, want)
			}
		})
	}
}

// A Verification document its architect registered as criteria beside a deployment of spec alone
// holds the tree as the spec does, so the catch-up states it as a step of its own, after the
// spec and gated as the spec is. A root that registered none is told the spec alone, as before.
func TestACatchUpStatesARegisteredVerificationDocumentAsAGatedStep(t *testing.T) {
	t.Parallel()
	spec := record.CatchUpGate{Step: record.DesignStepSpec, Gated: true, Artifact: "artifact-1", Version: 4, Approved: 4, Open: true}
	for _, tc := range []struct {
		name     string
		criteria bool
		want     []record.CatchUpGate
	}{
		{name: "a criteria row registered", criteria: true, want: []record.CatchUpGate{spec,
			{Step: record.DesignStepCriteria, Gated: true, Artifact: "artifact-1-verification", Version: 2}}},
		{name: "no criteria row", want: []record.CatchUpGate{spec}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAdmittedTree(t, pool, 1)
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: "artifact-1",
				LatestVersion: 4, ApprovedVersion: new(4)})
			if tc.criteria {
				seedGate(t, pool, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepCriteria, ArtifactID: "artifact-1-verification",
					LatestVersion: 2})
			}
			claimReady(t, pool, testEngine(config.DesignGateRootIssues, nil), "LEGION-1", claim.RoleArchitect, 1)
			if got := lastCatchUp(t, pool).Gates; fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Fatalf("the catch-up states %#v, want %#v", got, tc.want)
			}
		})
	}
}

// Only the architects of an issue in Legion's work are told their issues. A root that has left
// Legion's work is told nothing, nor is a phase worker on the root; a child's own architect is told
// the child and the issues under it, with no gate.
func TestOnlyALiveTreesArchitectsAreToldTheirIssues(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		root  func(*record.Issue)
		issue string
		role  claim.Role
		want  []string
	}{
		{"a tree moved to backlog", func(root *record.Issue) { root.Status = "backlog" }, "LEGION-1", claim.RoleArchitect, nil},
		{"a sub-architect", func(*record.Issue) {}, "LEGION-2", claim.RoleArchitect, []string{
			"gen=1 launch=1 gates= issues=LEGION-2 reason=the issues under LEGION-2, which you own, at generation 1 as the daemon records them now; start or resume your issue as your role says"}},
		{"a phase worker on the root", func(*record.Issue) {}, "LEGION-1", claim.RolePlanner, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := seedAdmittedTree(t, pool, 1)
			tc.root(&root)
			seedIssue(t, pool, root)
			claimReady(t, pool, testEngine(config.DesignGateRootIssues, nil), tc.issue, tc.role, 1)
			if got := catchUps(t, pool); fmt.Sprint(got) != fmt.Sprint(tc.want) || len(got) != len(tc.want) {
				t.Fatalf("catch-ups %v; want %v", got, tc.want)
			}
		})
	}
}

// seedAdmittedTree records a root as admission leaves it, in_progress at generation, with one
// child, and returns the root.
func seedAdmittedTree(t *testing.T, pool *pgxpool.Pool, generation uint64) record.Issue {
	t.Helper()
	root := record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: phase.Admitted,
		Generation: generation, Status: "in_progress", Rank: "U"}
	parent := root.Key
	seedIssue(t, pool, root)
	seedIssue(t, pool, record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION", Title: "Child", Parent: &parent,
		Phase: phase.Admitted, Generation: generation, Status: "todo", Rank: "V"})
	return root
}

// claimReady applies the supervision observation the workflow runtime sends when a claim is ready
// (workflowRuntime.applyTerminal), under the event id it uses: one per launch of the claim.
func claimReady(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue string, role claim.Role, launch int) {
	t.Helper()
	token, err := claim.NewToken("legion", issue, role)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	if _, err := intake.ApplyFact(context.Background(), pool, "supervise", fmt.Sprintf("supervise:%s:%d:ready", token, launch),
		intake.ClaimReady{Issue: issue, Role: role, Launch: uint64(launch)}, engine, admissionStub{}); err != nil {
		t.Fatalf("apply the ready of %s: %v", token, err)
	}
}

// catchUps is every catch-up notice the outbox holds, in order: the generation it names, the
// launch it was written for, the design-gate steps it states, the tree's issue keys it lists, and
// its reason.
func catchUps(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	got := []string{}
	for _, payload := range noticeRows(t, pool) {
		notice, ok := payload.(record.Notice)
		if !ok || notice.Kind != "catch-up" {
			continue
		}
		keys := []string{}
		for _, issue := range notice.CatchUp.Issues {
			keys = append(keys, issue.Key)
		}
		steps := []string{}
		for _, gate := range notice.CatchUp.Gates {
			steps = append(steps, fmt.Sprintf("%s(gated=%t,unregistered=%t)", gate.Step, gate.Gated, gate.Unregistered))
		}
		got = append(got, fmt.Sprintf("gen=%d launch=%d gates=%s issues=%s reason=%s", notice.CatchUp.Generation, notice.CatchUp.Launch, strings.Join(steps, ","), strings.Join(keys, ","), notice.Reason))
	}
	return got
}

// catchUpRows is the outbox row id of every catch-up notice the outbox holds, in order.
func catchUpRows(t *testing.T, pool *pgxpool.Pool) []int64 {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select id from outbox where kind = 'notice' and payload->>'kind' = 'catch-up' order by id")
	if err != nil {
		t.Fatalf("read the catch-up rows: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("scan the catch-up rows: %v", err)
	}
	return ids
}

// The catch-up a start writes in place of a launch waits its turn in the daemon's wake pacing:
// the ready carries the mark only that start sets (intake.ClaimReady.Paced). The row is written
// held, with no due moment, and once it has committed the daemon's hook is told its id to join
// it to the pacing's queue (Config.HoldCatchUp). A launch's own ready holds no catch-up, and
// without pacing both kinds are due at once.
func TestAPacedReadysCatchUpIsWrittenHeldForTheWakePacing(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)
	held := record.CatchUpHeldAt
	for _, tc := range []struct {
		name    string
		paced   bool
		pacing  bool
		due     time.Time
		pacedAt time.Time
		holds   int
	}{
		{name: "a start's ready while the pacing is on", paced: true, pacing: true, due: held, pacedAt: held, holds: 1},
		{name: "a launch's ready while the pacing is on", pacing: true, due: now},
		{name: "a start's ready while the pacing is off", paced: true, due: now},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAdmittedTree(t, pool, 1)
			holds := 0
			var joined int64
			cfg := Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Repositories: testRepositories,
				Clock: func() time.Time { return now }}
			if tc.pacing {
				cfg.HoldCatchUp = func(id int64, issue string) {
					holds++
					joined = id
					var due time.Time
					if err := pool.QueryRow(t.Context(), `select next_at from outbox where id = $1 and issue = $2`, id, issue).Scan(&due); err != nil || !due.Equal(held) {
						t.Errorf("the hold hook saw row %d due at %s, error %v; want a committed held row", id, due, err)
					}
				}
			}
			engine := New(record.NewStore(), cfg, nil)
			token, err := claim.NewToken("legion", "LEGION-1", claim.RoleArchitect)
			if err != nil {
				t.Fatalf("claim token: %v", err)
			}
			if _, err := intake.ApplyFact(context.Background(), pool, "outbox", fmt.Sprintf("start-running:%s:1", token),
				intake.ClaimReady{Issue: "LEGION-1", Role: claim.RoleArchitect, Launch: 1, Paced: tc.paced}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the ready: %v", err)
			}

			var due time.Time
			var id int64
			// A catch-up no pacing holds carries no paced_at at all (omitzero).
			var marked *time.Time
			if err := pool.QueryRow(t.Context(), `select id, next_at, (payload->>'paced_at')::timestamptz from outbox
				where kind = 'notice' and payload->>'kind' = 'catch-up'`).Scan(&id, &due, &marked); err != nil {
				t.Fatalf("read the catch-up: %v", err)
			}
			var pacedAt time.Time
			if marked != nil {
				pacedAt = marked.UTC()
			}
			if !due.UTC().Equal(tc.due) || !pacedAt.Equal(tc.pacedAt) || holds != tc.holds {
				t.Fatalf("the catch-up is due at %s with paced_at %s, after %d holds; want %s, %s, %d",
					due.UTC(), pacedAt, holds, tc.due, tc.pacedAt, tc.holds)
			}
			if tc.holds != 0 && id != joined {
				t.Fatalf("the hold was told row %d, want catch-up %d", joined, id)
			}
		})
	}
}

// TreeCatchUp is the record half of the catch-up QueueCatchUp queues, with the notice's reason,
// and a pure read of the record: the outbox composes it again where it delivers the row, inside
// its read-only read of the tree (the daemon's readNoticeTree), so the architect reads the tree
// as the record holds it then. Read at once after the queueing, in a read-only transaction, it is
// the queued tree and reason exactly; the launch and the kept decisions are the queueing's alone.
func TestTreeCatchUpIsTheQueuedCatchUpsTreeReadWithoutAWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	root := seedAdmittedTree(t, pool, 1)
	parent := root.Key
	seedIssue(t, pool, record.Issue{Key: "LEGION-3", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION", Title: "Waiting", Parent: &parent,
		Phase: phase.Accepting, Generation: 1, Status: "in_progress", Rank: "W"})
	claimReady(t, pool, testEngine(config.DesignGateRootIssues, nil), root.Key, claim.RoleArchitect, 1)
	var queued record.Notice
	for _, payload := range noticeRows(t, pool) {
		if notice, ok := payload.(record.Notice); ok && notice.Kind == "catch-up" {
			queued = notice
		}
	}
	if queued.CatchUp == nil {
		t.Fatal("the ready queued no catch-up")
	}

	var state record.CatchUpTree
	var reason string
	if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		state, reason, err = TreeCatchUp(ctx, tx, record.NewStore(), config.DesignGateRootIssues.Steps(), root)
		return err
	}); err != nil {
		t.Fatalf("compose the tree in a read-only transaction: %v", err)
	}
	want := queued.CatchUp.CatchUpTree
	if !reflect.DeepEqual(state, want) || reason != queued.Reason {
		t.Fatalf("TreeCatchUp = %+v, %q; want the queued catch-up's tree %+v, %q", state, reason, want, queued.Reason)
	}
	if !strings.Contains(reason, "waiting for your acceptance, which no worker gives: LEGION-3") {
		t.Fatalf("the reason %q does not name LEGION-3, which waits in accepting", reason)
	}
}

// A tester whose claim becomes ready holding only the task of a production check look that no
// longer holds (record.LookHolds) holds no work of its phase: the claim's send drops that task
// (supervise's look fence), so the worker would be sent nothing. So it is queued its phase's
// resume task, as a claim holding nothing is (readyWorkerTask, heldLookEnded); the role run reads
// the task's look and look id with the task (record.RoleClaim). One case is enough: the issue of
// a ready phase worker is in the workflow, and record.LookHolds reads that before the look's end,
// so whether the look ended changes nothing. The look here stays open with the task's own look id,
// so the issue's new run is the one reason the task no longer holds.
func TestAReadyTesterHoldingAnEndedLooksTaskIsSentItsPhaseTask(t *testing.T) {
	t.Parallel()
	opened := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	const lookID = "LOOKIDREADYTESTER000000001"
	pool := migratedPool(t)
	issue := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 2, Status: "testing", Rank: "U", HandedOver: true}
	seedIssue(t, pool, issue)
	seedSlot(t, pool, record.Slot{Issue: issue.Key, Index: 0})
	putProductionCheck(t, pool, record.ProductionCheck{
		Issue: issue.Key, Project: "LEGION", Tree: issue.Tree, Repo: "acme/widgets", Number: 42, MergeSHA: "merge-42",
		Role: claim.RoleTester, OpenedAt: opened, BoundAt: opened.Add(48 * time.Hour),
		Looks: 1, LookOpen: true, LookWakeAt: &opened, LastWakeKind: wakeMerge, LastWakeDetail: "merge-42", LastWakeAt: &opened,
		LookID: lookID, LookIDLook: 1, LookIDOpenedAt: opened, OpenedGeneration: 1,
	})
	token := seedPhaseWorker(t, pool, issue.Key, claim.RoleTester, "")
	if _, err := pool.Exec(t.Context(), `insert into pending_task_deliveries (claim_token, delivery_id, task, generation, check_look,
		check_opened_at, look_id, queued_at) values ($1, 'outbox:57', $2, 1, 1, $3, $4, now())`,
		string(token), "Production check of LEGION-209: look 1.", opened, lookID); err != nil {
		t.Fatalf("seed the tester's task of look 1: %v", err)
	}

	engine := testEngine(config.DesignGateRootIssues, nil)
	if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "supervise:tester:2:ready",
		intake.ClaimReady{Issue: issue.Key, Role: claim.RoleTester, Launch: 2}, engine, admissionStub{}); err != nil {
		t.Fatalf("apply the ready: %v", err)
	}

	starts := superviseRowsOf(t, pool, issue.Key, "start")
	if len(starts) != 1 || !starts[0].ResumeTask || starts[0].Phase != phase.Testing || starts[0].Task != phaseResumeTask(t, pool, engine, issue.Key) {
		t.Fatalf("the starts after the ready = %+v, want the phase's resume task alone: the task of a look that no longer holds is no work", starts)
	}
}
