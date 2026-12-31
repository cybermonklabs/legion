package admit

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

const rmOpenChild = "LEGION-310"

func TestAReadmittedMemberWithAnOpenChildComesBackWaitingOnIt(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		first func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	}{
		{name: "the design gate opens first", first: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			registerApprovedSpec(t, pool, admission, "root-gate")
		}},
		{name: "the promotion comes first", first: promoteRoot},
	} {
		for _, row := range []struct {
			name   string
			held   string
			stands phase.Phase
			role   claim.Role
		}{
			{name: "an open child holds the implementing member", held: rmImplementing, stands: phase.Implementing, role: claim.RoleImplementer},
			{name: "an open child holds the accepting member", held: rmAccepting, stands: phase.Accepting, role: claim.RoleArchitect},
		} {
			t.Run(run.name+"/"+row.name, func(t *testing.T) {
				pool := migratedPool(t)
				admission, _ := readmittedAdmission(t, 1)
				readmittedTree(t, pool, admission, false)
				if row.held != "" {
					seedMirrorChild(t, pool, rmOpenChild, "backlog", row.held)
				}

				run.first(t, pool, admission)

				member := issue(t, pool, row.held)
				if member.Phase != phase.AwaitingChildren || member.ChildrenWait == nil || member.ChildrenWait.Start != row.stands {
					t.Fatalf("the member %s with an open child = phase %s, wait %+v; want awaiting_children holding the start of %s",
						row.held, member.Phase, member.ChildrenWait, row.stands)
				}
				if len(member.ChildrenWait.Children) != 1 || member.ChildrenWait.Children[0] != rmOpenChild {
					t.Fatalf("the wait of %s names the children %v, want %s alone", row.held, member.ChildrenWait.Children, rmOpenChild)
				}
				noWorkerLaunch(t, pool, row.held, row.role)
				if got := memberStarts(t, pool, row.held); len(got) != 0 {
					t.Fatalf("the starts of the waiting %s = %+v, want none: no role of it comes back while its child is open", row.held, got)
				}
				if steps := stepStarts(t, pool, row.held); len(steps) != 0 {
					t.Fatalf("the step starts of the waiting %s = %+v, want none: its step starts again only with the return", row.held, steps)
				}
			})
		}
	}

	for _, row := range []struct {
		name          string
		fileWhileHeld bool
	}{
		{name: "a new child stops an owed start while catch-up holds the root", fileWhileHeld: true},
		{name: "a new child stops an owed start on the root's return"},
	} {
		t.Run(row.name, func(t *testing.T) {
			const newChild = "LEGION-311"
			pool := migratedPool(t)
			admission, _ := readmittedAdmission(t, 1)
			readmittedTree(t, pool, admission, false)
			admission.HoldForCatchUp(rmRoot)
			member := issue(t, pool, rmImplementing)
			member.Phase = phase.AwaitingChildren
			member.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: pwTask(rmImplementing, phase.Implementing),
				Reason: "an open child held implementing", Since: fixedNow, Children: []string{rmOpenChild}}
			member.ChildrenWaitedAt = &fixedNow
			putIssue(t, pool, member)
			seedMirrorChild(t, pool, rmOpenChild, "backlog", rmImplementing)
			registerApprovedSpec(t, pool, admission, "root-gate")

			moveChild(t, pool, admission, "child-done", rmOpenChild, rmImplementing, "done", 2)

			want := []memberStart{{role: claim.RoleImplementer, withTask: true, needsSlot: true}}
			if member, starts := issue(t, pool, rmImplementing), memberStarts(t, pool, rmImplementing); member.Phase != phase.Implementing || !reflect.DeepEqual(starts, want) || holdsSlot(t, pool, rmImplementing) {
				t.Fatalf("the member after its child closes = phase %s, starts %+v, slots %+v; want implementing with its start waiting for a slot",
					member.Phase, starts, slots(t, pool))
			}
			if !issue(t, pool, rmRoot).MembersOwed {
				t.Fatal("catch-up must still hold the root's member return")
			}
			if row.fileWhileHeld {
				moveChild(t, pool, admission, "new-child", newChild, rmImplementing, "backlog", 1)
				if member := issue(t, pool, rmImplementing); member.Phase != phase.AwaitingChildren {
					t.Fatalf("the member with a new child while its root is held = phase %s, want awaiting_children", member.Phase)
				}
				if !issue(t, pool, rmRoot).MembersOwed {
					t.Fatal("stopping the member must not bring back the root's members")
				}
			} else {
				seedMirrorChild(t, pool, newChild, "backlog", rmImplementing)
			}

			admission.ReleaseCatchUp(rmRoot)
			spPass(t, pool, admission)

			member = issue(t, pool, rmImplementing)
			if member.Phase != phase.AwaitingChildren || member.ChildrenWait == nil ||
				member.ChildrenWait.Start != phase.Implementing || !slices.Equal(member.ChildrenWait.Children, []string{newChild}) ||
				!strings.Contains(member.ChildrenWait.Reason, "its start of implementing was written and had not reached the implementer") {
				t.Fatalf("the member after releasing catch-up = phase %s, wait %+v; want awaiting_children on %s with its implementer's start held undelivered",
					member.Phase, member.ChildrenWait, newChild)
			}
			noWorkerLaunch(t, pool, rmImplementing, claim.RoleImplementer)
			if starts := memberStarts(t, pool, rmImplementing); len(starts) != 0 {
				t.Fatalf("the member after releasing catch-up has starts %+v, want no role brought back while it waits", starts)
			}
			if issue(t, pool, rmRoot).MembersOwed {
				t.Fatal("the root's return should have cleared its mark")
			}
		})
	}
}

const (
	crRoot      = "LEGION-400"
	crMember    = "LEGION-401"
	crOpenChild = "LEGION-402"
)

func noWorkerLaunch(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) {
	t.Helper()
	for _, start := range startsOf(t, pool, key) {
		if start.role == role {
			t.Fatalf("the waiting %s has a start of its %s queued (%+v), want none: no worker is launched while its child is open", key, role, start)
		}
	}
	if retired := spRetired(t, pool, key); len(retired) != 0 {
		t.Fatalf("the waiting %s has task retirements %+v, want none: no worker of this generation took the phase", key, retired)
	}
	if ended := pwPayloads[record.PhaseEnded](t, pool, key); len(ended) != 0 {
		t.Fatalf("the waiting %s has phase-ended messages %+v, want none: no worker of this generation took the phase", key, ended)
	}
}

func stepStarts(t *testing.T, pool *pgxpool.Pool, key string) []record.StepRecord {
	t.Helper()
	return slices.DeleteFunc(stepWrites(t, pool, key), func(w record.StepRecord) bool { return w.EndedAt != nil })
}

func TestAPromotedCarriedRootStartsItsPhaseWhileAMemberUnderItWaitsOnItsChild(t *testing.T) {
	t.Parallel()
	for _, gate := range []struct {
		name string
		open bool
	}{
		{name: "the design gate opens first", open: true},
		{name: "the promotion finds no gate open", open: false},
	} {
		for _, row := range []struct {
			name  string
			child bool
		}{
			{name: "an open child holds the member", child: true},
			{name: "the control: no open child", child: false},
		} {
			t.Run(gate.name+"/"+row.name, func(t *testing.T) {
				pool := migratedPool(t)
				admission := pwAdmission(t, 2)
				carriedRoot(t, pool, crRoot, phase.Implementing, "A")
				takeSlot(t, pool, crRoot)
				midPhaseChild(t, pool, crRoot, crMember, phase.Implementing, "in_progress")
				if gate.open {
					seedGate(t, pool, record.DesignGate{Issue: crRoot, ArtifactID: "artifact-400", LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
				}
				if row.child {
					seedMirrorChild(t, pool, crMember, "in_progress", crRoot)
					seedMirrorChild(t, pool, crOpenChild, "backlog", crMember)
				}

				spPassBeforeRank(t, pool, admission)
				ask := rankAsk(t, admission)
				answer := buildTestRank(t, pool, admission, ask, record.PriorityFirst)
				applyTestRank(t, pool, admission, intake.RankDecisionRead{Ask: ask, Answer: &answer})

				root := issue(t, pool, crRoot)
				if root.Phase != phase.Implementing || root.ChildrenWait != nil || root.HandedOverFrom != "" || !treeOpen(t, pool, crRoot) {
					t.Fatalf("the promoted root = phase %s, held start %+v, handed over from %q, tree open %t; want implementing in a tree of its own, nothing held",
						root.Phase, root.ChildrenWait, root.HandedOverFrom, treeOpen(t, pool, crRoot))
				}

				member := issue(t, pool, crMember)
				if row.child {
					if member.Phase != phase.AwaitingChildren || member.ChildrenWait == nil || member.ChildrenWait.Start != phase.Implementing {
						t.Fatalf("the member %s with an open child = phase %s, wait %+v; want awaiting_children holding the start of implementing",
							crMember, member.Phase, member.ChildrenWait)
					}
					noWorkerLaunch(t, pool, crMember, claim.RoleImplementer)
				}
				if ended := pwPayloads[record.PhaseEnded](t, pool, crRoot); len(ended) != 0 {
					t.Fatalf("phase-ended messages to the root at its promotion = %+v, want none", ended)
				}
			})
		}
	}
}

func earlierReleasePromotes(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	takeSlot(t, pool, rmRoot)
	root := issue(t, pool, rmRoot)
	root.Status, root.DispatchStatus = "in_progress", "in_progress"
	if err := store.TransactScoped(context.Background(), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx = admission.OpenFact(ctx)
		if _, err := tx.Exec(ctx, `update issues set status = 'in_progress', dispatch_status = 'in_progress' where key = $1`, rmRoot); err != nil {
			return err
		}
		issues, _, _, err := admission.reread(ctx, tx)
		if err != nil {
			return err
		}
		if err := admission.startMidPhaseMembers(ctx, tx, root, issues, nil, false, fixedNow); err != nil {
			return err
		}
		if err := admission.rereadStrandedChildren(ctx, tx, root, issues); err != nil {
			return err
		}
		return admission.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("run the earlier release's promotion of %s: %v", rmRoot, err)
	}
}

const (
	coRoot      = "LEGION-500"
	coOrphan    = "LEGION-501"
	coOpenChild = "LEGION-502"
)

func TestACarriedOrphansEarlierWorkerIsStoppedWhenItLeavesItsTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, nil)
	until := fixedNow.Add(-time.Minute)
	parent := coRoot
	putIssue(t, pool, record.Issue{Key: coRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: coRoot, Tree: coRoot, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "A", LastDispatchSeq: 1, LingerUntil: &until})
	seedGate(t, pool, record.DesignGate{Issue: coRoot, ArtifactID: "artifact-500", LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
	putIssue(t, pool, record.Issue{Key: coOrphan, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: coOrphan, Tree: coRoot, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "B", LastDispatchSeq: 1})
	worker := putWorkerClaim(t, pool, coRoot, coOrphan, claim.RoleImplementer, 1, supervise.StateWorking)
	markGivenEntry(t, pool, worker, 1)
	spSeedPhase(t, pool, record.PhaseRow{Issue: coOrphan, Role: claim.RoleImplementer, Claim: worker})
	seedEntryRun(t, pool, coOrphan, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: pwTask(coOrphan, phase.Implementing)}, fixedNow.Add(-time.Hour))
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutHandover(ctx, tx, record.Handover{Issue: coOrphan, Tree: coRoot, Generation: 1}); err != nil {
			t.Fatalf("hand %s over from %s: %v", coOrphan, coRoot, err)
		}
	})
	seedMirrorChild(t, pool, coOrphan, "todo", coRoot)
	seedMirrorChild(t, pool, coOpenChild, "backlog", coOrphan)
	if earlier := entryRun(t, pool, coOrphan, claim.RoleImplementer); earlier.Mark != record.RunOpen || earlier.Ref.Generation() != 1 ||
		earlier.Entry.Entry != 1 || earlier.Claim != worker {
		t.Fatalf("the implementer's run before the hand-over = %+v, want generation 1's open run of entry 1 on %s", earlier, worker)
	}

	apply(t, pool, admission, "handover", intake.DispatchIssue{Key: coOrphan, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: coOrphan, Parent: coRoot, Rank: "B", HandedOver: true, DaemonActor: true, StatusChanged: true}, admission.engine)
	spPass(t, pool, admission)

	orphan := issue(t, pool, coOrphan)
	if orphan.Tree != coOrphan || orphan.Generation != 2 || orphan.Phase != phase.AwaitingChildren || orphan.ChildrenWait == nil ||
		orphan.ChildrenWait.Start != phase.Implementing ||
		!strings.Contains(orphan.ChildrenWait.Reason, "the admission pass stopped the implementer's implementing phase") {
		t.Fatalf("the handed-over %s = tree %s, generation %d, phase %s, wait %+v; want its own tree at generation 2, in awaiting_children holding implementing after the admission pass stopped it",
			coOrphan, orphan.Tree, orphan.Generation, orphan.Phase, orphan.ChildrenWait)
	}
	var run string
	if err := pool.QueryRow(ctx, `select run from retained_runs where issue = $1 and generation = 1 and role = $2 and entry = 1 and claim = $3`,
		coOrphan, string(claim.RoleImplementer), string(worker)).Scan(&run); err != nil || run != string(record.RunEnded) {
		t.Fatalf("generation 1's run of entry 1 on %s = %q (%v), want it ended once its issue runs at generation 2", worker, run, err)
	}
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	requests := pwPayloads[record.SuperviseRequest](t, pool, coOrphan)
	var stops []record.SuperviseRequest
	for _, request := range requests {
		token, err := record.ClaimOrOwn(project, coOrphan, request.Role, request.Claim)
		if err != nil {
			t.Fatal(err)
		}
		if request.Op != "start" && request.Role == claim.RoleImplementer && token == worker {
			stops = append(stops, request)
		}
	}
	left := record.SuperviseRequest{Op: "end_session", Tree: coRoot, Role: claim.RoleImplementer, Generation: 1, Reason: coOrphan + " left tree " + coRoot}
	if !slices.ContainsFunc(stops, func(stop record.SuperviseRequest) bool { return reflect.DeepEqual(stop, left) }) {
		t.Fatalf("the requests that stop the implementer %s, which took implementing at generation 1, = %+v; want the end of its session in the tree %s it left, %+v",
			worker, stops, coRoot, left)
	}
}
