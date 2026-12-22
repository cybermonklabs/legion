package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// leaveJudged is one claim whose issue's leave a test of LeaveKeeps judges, in the state a rig of
// this package built for it: the rig's pool and engine, the project token and the key of the claim's
// issue, and the claim, stored so that a leave that does not spare it reaches it.
type leaveJudged struct {
	pool    *pgxpool.Pool
	engine  *Engine
	project string
	issue   string
	token   claim.Token
}

// A move of an issue to backlog or icebox, a person's or the controller's, keeps a claim exactly
// where LeaveKeeps says it does. Each row builds one kind of claim the way the workflow leaves it,
// asks LeaveKeeps, and then applies each move as dispatchIssue takes it and reads whether the move
// queued a suspend of the claim: a kept claim gets none and every other claim gets one. So a
// change of what a move spares that LeaveKeeps does not share fails the row of that kind.
//
// Kept: an open retro's agent, after a close and beside the merge; every claim of a lingering
// root, which leaves no second time; the checking worker of a root in verifying, whose first leave
// spares the worker of each open check of a member that does not run again; every role of a tree
// the operator runs; a done child's checking worker while its check is open, since a park of a
// merged child keeps a check that still runs; and a done child's checking worker whose check waits
// for its base to merge, since its issue closed with no proof that its work merged, so every move
// but a person's backlog keeps it closed, and that backlog confirms that the work never merged.
// Not kept: a phase worker, a child's or a root's architect, a done child's checking worker once
// the project's production check is off, and the worker of an earlier run's check that the move
// closes.
func TestLeaveKeepsWhatAMoveToBacklogOrIceboxSpares(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		build func(t *testing.T) leaveJudged
		kept  bool
		// personsBacklogStops marks a kept claim of an issue closed with no proof in its record that
		// its work merged, which a person's backlog takes out of the workflow, confirming that the
		// work never merged, and so stops.
		personsBacklogStops bool
	}{
		{name: "an open retro's agent after a close", build: retroAgentAfterClose, kept: true},
		{name: "an open retro's agent beside the merge", build: retroAgentBesideMerge, kept: true},
		{name: "an open retro's agent beside the merge of a root", build: rootsRetroAgentBesideMerge, kept: true},
		{name: "a lingering root's checking worker", build: lingeringRootsCheckWorker, kept: true},
		{name: "a lingering root's architect", build: lingeringRootsArchitect, kept: true},
		{name: "the checking worker of a root in verifying before its leave", build: verifyingRootsCheckWorker, kept: true},
		{name: "a role of a tree the operator runs", build: operatorTreesArchitect, kept: true},
		{name: "a done child's checking worker whose check is open", build: doneChildsOpenCheckWorker, kept: true},
		{name: "a done child's checking worker whose check waits for its base", build: doneChildsWaitingCheckWorker, kept: true, personsBacklogStops: true},
		{name: "a child's phase worker", build: childsPhaseWorker, kept: false},
		{name: "a root's phase worker", build: rootsPhaseWorker, kept: false},
		{name: "a child's architect", build: childsArchitect, kept: false},
		{name: "a root's architect", build: rootsArchitect, kept: false},
		{name: "a done child's checking worker once the production check is off", build: doneChildsCheckWorkerWithTheCheckOff, kept: false},
		{name: "the checking worker of an earlier run's open check beside a merge of the new run's set", build: earlierCheckWorkerBesideALinkedMerge, kept: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, move := range statusMoves {
				t.Run(move.name, func(t *testing.T) {
					t.Parallel()
					judged := tc.build(t)
					var kept bool
					seedRecord(t, judged.pool, func(tx pgx.Tx) (err error) {
						kept, err = judged.engine.LeaveKeeps(t.Context(), tx, judged.token)
						return err
					})
					if kept != tc.kept {
						t.Fatalf("LeaveKeeps(%s) = %t, want %t", judged.token, kept, tc.kept)
					}
					mark := lastOutboxID(t, judged.pool)
					mustSpend(t, move.name, applyFacts(t, judged.pool, judged.engine)("leave-keeps-move", move.event(t, judged.pool, judged.issue)))
					want := !tc.kept || move.personsBacklog() && tc.personsBacklogStops
					if stopped := reachedSince(t, judged.pool, judged.project, judged.issue, mark, "suspend", judged.token); stopped != want {
						t.Fatalf("%s of %s suspended %s: %t, want %t; LeaveKeeps answered %t", move.name, judged.issue, judged.token, stopped, want, kept)
					}
				})
			}
		})
	}
}

// statusMove is a move of an issue out of the workflow to a status that is not done: a person's in
// Dispatch, or the controller's set_status, whose own write's event names the daemon as its actor
// (intake.OwnStatusWrite).
type statusMove struct {
	name       string
	status     string
	controller bool
}

var statusMoves = []statusMove{
	{name: "a person's backlog", status: "backlog"},
	{name: "a person's icebox", status: "icebox"},
	{name: "the controller's backlog", status: "backlog", controller: true},
}

func (m statusMove) personsBacklog() bool { return m.status == "backlog" && !m.controller }

// event is the Dispatch event of m on key, as the record holds key now, at the next sequence.
func (m statusMove) event(t *testing.T, pool *pgxpool.Pool, key string) intake.DispatchIssue {
	t.Helper()
	issue := storedIssue(t, pool, key)
	if m.controller {
		return intake.OwnStatusWrite(dispatch.Issue{Key: key, LastSeq: issue.LastDispatchSeq + 1, Status: m.status, Title: issue.Title, Parent: issue.Parent,
			Rank: issue.Rank, HandedOver: issue.HandedOver, ResolvedRepo: issue.Repo}, claim.RoleController, "")
	}
	event := intake.DispatchIssue{Key: key, ResolvedRepo: issue.Repo, Seq: issue.LastDispatchSeq + 1, Type: "issue.updated", Status: m.status,
		Title: issue.Title, Rank: issue.Rank, HandedOver: issue.HandedOver, PersonActor: "a-person"}
	if issue.Parent != nil {
		event.Parent = *issue.Parent
	}
	return event
}

// observedDone records that Dispatch shows key done at sequence seq, as admission does after the
// engine (admit's recordObservation), which the rigs' admission stub leaves out: a later move of key
// then finds it closed, as in the daemon.
func observedDone(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, seq int64) {
	t.Helper()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v", key, err)
		}
		issue.Status, issue.DispatchStatus, issue.LastDispatchSeq = record.DoneStatus, record.DoneStatus, max(issue.LastDispatchSeq, seq)
		return engine.WriteIssue(ctx, tx, *issue)
	}); err != nil {
		t.Fatalf("record that Dispatch shows %s done: %v", key, err)
	}
}

// A claim whose token names no issue's agent, the controller's, is no claim of an issue's leave, and
// LeaveKeeps refuses it rather than answer for it.
func TestLeaveKeepsRefusesATokenOfNoIssuesAgent(t *testing.T) {
	t.Parallel()
	engine := testEngine(config.DesignGateRootIssues, nil)
	if kept, err := engine.LeaveKeeps(t.Context(), nil, claim.ControllerToken("legion")); err == nil || kept {
		t.Fatalf("LeaveKeeps of the controller's token = %t, %v; want false and an error", kept, err)
	}
}

// A move of an issue the record does not hold leaves the workflow nowhere, so no leave stops a claim
// of it: LeaveKeeps keeps it.
func TestLeaveKeepsAClaimOfAnIssueTheRecordDoesNotHold(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	token := claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleImplementer))
	var kept bool
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		kept, err = engine.LeaveKeeps(t.Context(), tx, token)
		return err
	})
	if !kept {
		t.Fatalf("LeaveKeeps(%s) of an issue the record does not hold = false, want true", token)
	}
}

// reachedSince says whether a supervise row of op queued on issue after mark reaches token, read as
// the executor reads the claim a row stands for (record.SuperviseRequest.ClaimOf) in project.
func reachedSince(t *testing.T, pool *pgxpool.Pool, project, issue string, mark int64, op record.SuperviseOp, token claim.Token) bool {
	t.Helper()
	for _, row := range supervisesSince(t, pool, issue, mark) {
		if row.Op != op {
			continue
		}
		got, err := row.ClaimOf(project, issue)
		if err != nil {
			t.Fatalf("the claim of %s's %s row %+v: %v", issue, op, row, err)
		}
		if got == token {
			return true
		}
	}
	return false
}

// openCheckWorker is the claim the newest open production check of issue runs its looks on
// (checkWorker), failing the test where issue has no open check.
func openCheckWorker(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) claim.Token {
	t.Helper()
	var worker claim.Token
	seedRecord(t, pool, func(tx pgx.Tx) error {
		issue, err := engine.store.Issue(t.Context(), tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v", key, err)
		}
		check, err := engine.store.NewestOpenProductionCheck(t.Context(), tx, key)
		if err != nil || check == nil {
			return fmt.Errorf("read %s's open check: %+v, %v", key, check, err)
		}
		worker, err = checkWorker(t.Context(), engine.store, tx, *issue, *check)
		return err
	})
	return worker
}

// legionRoleClaim stores the claim of role on key in the root's tree, working, serving run
// generation (seedRunClaim), and answers its token.
func legionRoleClaim(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, generation uint64) claim.Token {
	t.Helper()
	seedRunClaim(t, pool, key, role, generation, "working", "", "ses-"+string(role)+"-"+key)
	return claim.Token(treeRoleToken(t, key, role))
}

// retroAgentAfterClose is the agent of the retro after the close of the child: a person's
// done on the child in testing owes its run's retro, which opens after the close on the implementer.
func retroAgentAfterClose(t *testing.T) leaveJudged {
	t.Helper()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	r.runTo(t, "LEGION-209", phase.Testing)
	r.person(t, "LEGION-209", "done")
	issueStandsIn(t, r.pool, "LEGION-209", phase.Done)
	observedDone(t, r.pool, r.engine, "LEGION-209", r.seq)
	agent := legionRoleClaim(t, r.pool, "LEGION-209", claim.RoleImplementer, 3)
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || !row.open() || claim.Token(row.agent) != agent {
		t.Fatalf("premise: LEGION-209's run_retros row after its close = %+v (found %t), want its retro open on %s", row, found, agent)
	}
	return leaveJudged{pool: r.pool, engine: r.engine, project: "legion", issue: "LEGION-209", token: agent}
}

// retroAgentBesideMerge is the agent of the retro beside the merge of the child: the pass
// of its run's last step moves it into merging and opens the retro on the implementer.
func retroAgentBesideMerge(t *testing.T) leaveJudged {
	t.Helper()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	r.runTo(t, "LEGION-209", phase.Merging)
	agent := legionRoleClaim(t, r.pool, "LEGION-209", claim.RoleImplementer, 3)
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || !row.open() || claim.Token(row.agent) != agent {
		t.Fatalf("premise: LEGION-209's run_retros row in merging = %+v (found %t), want its retro open on %s", row, found, agent)
	}
	return leaveJudged{pool: r.pool, engine: r.engine, project: "legion", issue: "LEGION-209", token: agent}
}

// rootsRetroAgentBesideMerge is the agent of the retro beside the merge of the root: the
// pass of its run's last step moves it into merging and opens the retro on the implementer, while
// its tree does not linger.
func rootsRetroAgentBesideMerge(t *testing.T) leaveJudged {
	t.Helper()
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	r.runTo(t, "LEGION-208", phase.Merging)
	agent := legionRoleClaim(t, r.pool, "LEGION-208", claim.RoleImplementer, 1)
	if row, found := runRetroOf(t, r.pool, "LEGION-208", 1); !found || !row.open() || claim.Token(row.agent) != agent {
		t.Fatalf("premise: LEGION-208's run_retros row in merging = %+v (found %t), want its retro open on %s", row, found, agent)
	}
	if root := issueRecord(t, r.pool, "LEGION-208"); root.Lingers() {
		t.Fatalf("premise: the root in merging = %+v, want its tree not lingering", root)
	}
	return leaveJudged{pool: r.pool, engine: r.engine, project: "legion", issue: "LEGION-208", token: agent}
}

// lingeringRootsCheckWorker is the tester of the root, a person's close of which, after
// its merge, lingers its tree with the root's check open on that tester (rootCheckRig).
func lingeringRootsCheckWorker(t *testing.T) leaveJudged {
	t.Helper()
	rig := rootCheckRig(t)
	lingering(t, rig.pool, "LEGION-208")
	observedDone(t, rig.pool, rig.engine, "LEGION-208", 2)
	tester := legionRoleClaim(t, rig.pool, "LEGION-208", claim.RoleTester, 7)
	if worker := openCheckWorker(t, rig.pool, rig.engine, "LEGION-208"); worker != tester {
		t.Fatalf("premise: the open check of the lingering root runs on %s, want its tester %s", worker, tester)
	}
	return leaveJudged{pool: rig.pool, engine: rig.engine, project: "legion", issue: "LEGION-208", token: tester}
}

// lingeringRootsArchitect is the architect of the root whose tree lingers after a
// person's close (rootCheckRig): a role neither a retro nor a check keeps.
func lingeringRootsArchitect(t *testing.T) leaveJudged {
	t.Helper()
	rig := rootCheckRig(t)
	lingering(t, rig.pool, "LEGION-208")
	observedDone(t, rig.pool, rig.engine, "LEGION-208", 2)
	architect := legionRoleClaim(t, rig.pool, "LEGION-208", claim.RoleArchitect, 7)
	return leaveJudged{pool: rig.pool, engine: rig.engine, project: "legion", issue: "LEGION-208", token: architect}
}

// verifyingRootsCheckWorker is the tester of the root, whose merge in merging stood it in
// verifying, where its production check is open on that tester.
func verifyingRootsCheckWorker(t *testing.T) leaveJudged {
	t.Helper()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.stands(waitRoot, phase.Verifying, "testing")
	rig.seedCheck(waitRoot, waitGeneration, waitRootMerge, "")
	tester := legionRoleClaim(t, rig.pool, waitRoot, claim.RoleTester, waitGeneration)
	if worker := openCheckWorker(t, rig.pool, rig.engine, waitRoot); worker != tester {
		t.Fatalf("premise: the open check of the root in verifying runs on %s, want its tester %s", worker, tester)
	}
	return leaveJudged{pool: rig.pool, engine: rig.engine, project: "legion", issue: waitRoot, token: tester}
}

// operatorTreesArchitect is the architect of the root, waiting for its slot, under whose
// key the operator runs a tree: the operator's tree shares the root's tokens.
func operatorTreesArchitect(t *testing.T) leaveJudged {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedOperatorTree(t, pool, root.Tree)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	architect := legionRoleClaim(t, pool, root.Key, claim.RoleArchitect, root.Generation)
	return leaveJudged{pool: pool, engine: engine, project: "legion", issue: root.Key, token: architect}
}

// doneChildsOpenCheckWorker is the tester of the child, which a person closed after its
// merge, with its production check open on that tester (childCheckRig).
func doneChildsOpenCheckWorker(t *testing.T) leaveJudged {
	t.Helper()
	rig := childCheckRig(t)
	return doneChildsCheckWorker(t, rig, rig.engine)
}

// doneChildsCheckWorkerWithTheCheckOff is the tester of the done child of
// childCheckRig, its check open on that tester, under a daemon rebuilt with the project's
// production check off: the check keeps the role it opened with for the rest of its looks
// (TestACheckOpenedUnderTheTesterKeepsItWhenTheSettingGoesOff), and a park of the child spares no
// checking worker (parkCheckWorker).
func doneChildsCheckWorkerWithTheCheckOff(t *testing.T) leaveJudged {
	t.Helper()
	rig := childCheckRig(t)
	off := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour,
		ProductionCheckBound: checkBound, Clock: rig.clock.Now}, nil, testCore)
	return doneChildsCheckWorker(t, rig, off)
}

// doneChildsCheckWorker is the tester of childCheckRig's done child for engine, as the
// record holds it once admission took the person's done: closed, with its merge in hand, and its
// check open on that tester.
func doneChildsCheckWorker(t *testing.T, rig checkRig, engine *Engine) leaveJudged {
	t.Helper()
	issueStandsIn(t, rig.pool, "LEGION-209", phase.Done)
	observedDone(t, rig.pool, engine, "LEGION-209", 2)
	if class := mergeHistoryClass(t, rig.pool, "LEGION-209"); class != record.MergeHistoryAnswered {
		t.Fatalf("premise: the merge history of the done child = %s, want %s: it merged #43", class, record.MergeHistoryAnswered)
	}
	tester := legionRoleClaim(t, rig.pool, "LEGION-209", claim.RoleTester, 7)
	if worker := openCheckWorker(t, rig.pool, engine, "LEGION-209"); worker != tester {
		t.Fatalf("premise: the open check of the done child runs on %s, want its tester %s", worker, tester)
	}
	return leaveJudged{pool: rig.pool, engine: engine, project: "legion", issue: "LEGION-209", token: tester}
}

// mergeHistoryClass is what key's record shows of its merge (record.Store.MergeHistoryOf).
func mergeHistoryClass(t *testing.T, pool *pgxpool.Pool, key string) record.MergeHistoryClass {
	t.Helper()
	var history record.MergeHistoryRow
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		history, err = record.NewStore().MergeHistoryOf(t.Context(), tx, key)
		return err
	})
	return history.Class
}

// earlierCheckWorkerBesideALinkedMerge is the tester of the child, whose run 3 started
// with the check of its run 2 still open on that tester, as a re-entry keeps it, and whose linked
// acme/deploy#6990 GitHub merged during run 3: a merge of the issue's set, beside a check of no merge
// of this run, which the leave closes as not run before it judges what it spares
// (closeCheckOfARunThatLeft).
func earlierCheckWorkerBesideALinkedMerge(t *testing.T) leaveJudged {
	t.Helper()
	const child = "LEGION-209"
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, child, "LEGION-208", phase.Admitted, 0)
	firstStep(t, r.pool, r.engine, child)
	opened := retroOpened.Add(-24 * time.Hour)
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		return record.NewStore().PutProductionCheck(t.Context(), tx, record.ProductionCheck{Issue: child, Project: "LEGION", Tree: "LEGION-208",
			Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43", OpenedAt: opened, BoundAt: opened.Add(48 * time.Hour), Role: claim.RoleTester,
			Looks: 1, LookOpen: true, Generation: 2, OpenedGeneration: 2})
	})
	r.seq++
	mustSpend(t, "the link of "+linkedPR, r.apply("linked-6990", linkEvent(t, r.pool, child, "LEGION-208", r.seq, deployLink)))
	merge := retroOpened.Add(time.Hour)
	r.at(time.Hour + time.Minute)
	mustSpend(t, "the read of "+linkedPR+", merged", r.apply("read-6990", mergedDeployRead(child, merge, merge.Add(time.Minute))))
	if pr := storedPullRequest(t, r.pool, deployLink.Repo, deployLink.Number); pr == nil || pr.State != record.PullRequestMerged || !pr.Linked {
		t.Fatalf("premise: after its read %s is %+v, want it merged and linked", linkedPR, pr)
	}
	tester := legionRoleClaim(t, r.pool, child, claim.RoleTester, 2)
	if check := productionCheck(t, r.pool, child); check == nil || !check.Open() || record.CheckGeneration(*check) != 2 {
		t.Fatalf("premise: %s's check in its run 3 = %+v, want its run 2's check open", child, check)
	}
	if worker := openCheckWorker(t, r.pool, r.engine, child); worker != tester {
		t.Fatalf("premise: the open check of run 2 runs on %s, want the tester %s", worker, tester)
	}
	return leaveJudged{pool: r.pool, engine: r.engine, project: "legion", issue: child, token: tester}
}

// childsPhaseWorker is the implementer of the child, whose run stands in implementing.
func childsPhaseWorker(t *testing.T) leaveJudged {
	t.Helper()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	r.runTo(t, "LEGION-209", phase.Implementing)
	implementer := legionRoleClaim(t, r.pool, "LEGION-209", claim.RoleImplementer, 3)
	return leaveJudged{pool: r.pool, engine: r.engine, project: "legion", issue: "LEGION-209", token: implementer}
}

// rootsPhaseWorker is the implementer of the root, whose run stands in implementing.
func rootsPhaseWorker(t *testing.T) leaveJudged {
	t.Helper()
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	r.runTo(t, "LEGION-208", phase.Implementing)
	implementer := legionRoleClaim(t, r.pool, "LEGION-208", claim.RoleImplementer, 1)
	return leaveJudged{pool: r.pool, engine: r.engine, project: "legion", issue: "LEGION-208", token: implementer}
}

// childsArchitect is the architect of the child, whose run stands in implementing.
func childsArchitect(t *testing.T) leaveJudged {
	t.Helper()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	r.runTo(t, "LEGION-209", phase.Implementing)
	architect := legionRoleClaim(t, r.pool, "LEGION-209", claim.RoleArchitect, 3)
	return leaveJudged{pool: r.pool, engine: r.engine, project: "legion", issue: "LEGION-209", token: architect}
}

// rootsArchitect is the architect of the root, whose run stands in implementing.
func rootsArchitect(t *testing.T) leaveJudged {
	t.Helper()
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	r.runTo(t, "LEGION-208", phase.Implementing)
	architect := legionRoleClaim(t, r.pool, "LEGION-208", claim.RoleArchitect, 1)
	return leaveJudged{pool: r.pool, engine: r.engine, project: "legion", issue: "LEGION-208", token: architect}
}

// doneChildsWaitingCheckWorker is the tester of the child ACME-1, whose pull request merged into its
// root's branch legion/ACME-0 (mergedIntoTheRootsBranch) and which its architect then closed: the
// close records the wait of its production check for that branch's own merge, opens no check, and
// spares the tester, the claim the check will run on. Its record holds no proof that its work
// merged, since a merge into another issue's branch is no merge of the issue.
func doneChildsWaitingCheckWorker(t *testing.T) leaveJudged {
	t.Helper()
	const root, child = "ACME-0", "ACME-1"
	pool, _ := mergedIntoTheRootsBranch(t)
	// The merge into another issue's branch records the same with or without a production check; the
	// role decides what the close does.
	engine := New(record.NewStore(), Config{Project: "ACME", Steps: config.DesignGateRootIssues.Steps(),
		ProductionCheckRole: claim.RoleTester, ProductionCheckBound: checkBound}, nil, testCore)
	mark := lastOutboxID(t, pool)
	if result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "stacked", "child-done", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.closed", Status: record.DoneStatus, Title: "child", Parent: root, Rank: "B", ActorSession: "session-" + root}, engine, admissionStub{}); err != nil || result.Refusal != nil {
		t.Fatalf("the architect's done on %s = %+v, %v; want it taken", child, result.Refusal, err)
	}
	issueStandsIn(t, pool, child, phase.Done)
	observedDone(t, pool, engine, child, 2)
	if class := mergeHistoryClass(t, pool, child); class != record.MergeHistoryPartial {
		t.Fatalf("premise: the merge history of %s = %s, want %s", child, class, record.MergeHistoryPartial)
	}
	assertStackedWait(t, pool, child, "legion/ACME-0", time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC))
	if check := productionCheck(t, pool, child); check != nil {
		t.Fatalf("premise: %s's check after its close = %+v, want none until its base merges", child, check)
	}
	tester := stackedClaim(t, child, claim.RoleTester)
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'acme', $2, $3, 'tester', 1, 'ses-tester-ACME-1', '', 'working', 0, 0, 0, 0)`, string(tester), root, child); err != nil {
		t.Fatalf("seed the tester of %s: %v", child, err)
	}
	for _, op := range []record.SuperviseOp{"issue_close", "suspend"} {
		if reachedSince(t, pool, "acme", child, mark, op, tester) {
			t.Fatalf("premise: the close of %s queued a %s of its tester %s, want the tester spared for the check that waits", child, op, tester)
		}
	}
	return leaveJudged{pool: pool, engine: engine, project: "acme", issue: child, token: tester}
}
