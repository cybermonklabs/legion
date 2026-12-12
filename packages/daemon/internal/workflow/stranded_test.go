package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// strandedStore is the issue record, the admission slots, the phases rows and the queued
// supervise rows Stranded reads; every claim's stored row is the one its role run reads back.
type strandedStore struct {
	record.Store
	issues        []record.Issue
	slots         []record.Slot
	entries       map[record.PhaseRole]record.PhaseEntry
	queued        map[claim.Token][]record.QueuedSupervise
	claims        map[claim.Token]supervise.Claim
	phases        map[string][]record.PhaseRow
	roleRunCalls  int
	roleRunsCalls int
	phasesCalls   int
}

// Issues is the fixture's issues as the store reads them: each has no plan rows, so one that names
// no running steps reads the one step of its phase (record.RunningOf), at the phase and the hold
// the test left it with.
func (s *strandedStore) Issues(context.Context, pgx.Tx) ([]record.Issue, error) {
	issues := make([]record.Issue, len(s.issues))
	for i, issue := range s.issues {
		if issue.Running == nil {
			issue.Running = record.RunningOf(issue, false, nil)
		}
		issues[i] = issue
	}
	return issues, nil
}

// StoppedStep is the store's answer for the fixture's issues, none of which a stop of its task
// holds: no step a stop ended.
func (s *strandedStore) StoppedStep(context.Context, pgx.Tx, record.Issue) (record.RunningStep, bool, error) {
	return record.RunningStep{}, false, nil
}

// PhaseEntries is the fixture's phases rows; a fixture that gives none has issues with no plan
// rows, whose worker of each role is the role's own claim.
func (s *strandedStore) PhaseEntries(context.Context, pgx.Tx, []string) (map[record.PhaseRole]record.PhaseEntry, error) {
	return s.entries, nil
}

func (s *strandedStore) Slots(context.Context, pgx.Tx) ([]record.Slot, error) { return s.slots, nil }

// Phases is the phases rows the fixture gave issue, none where it gave none, and counts the read.
func (s *strandedStore) Phases(_ context.Context, _ pgx.Tx, issue string) ([]record.PhaseRow, error) {
	s.phasesCalls++
	return s.phases[issue], nil
}

// Plan is the store's answer for the fixture's issues, none of which has plan rows: no plan, so the
// tester's row a report reads is its row now (strandedTestedHead).
func (s *strandedStore) Plan(context.Context, pgx.Tx, string, uint64) (*record.StoredPlan, error) {
	return nil, nil
}

// TreeLifecycles reports a lifecycle open under the workflow for each tree the fixture gave a
// slot: a slot now counts one issue at work, and it is the lifecycle that says a tree runs
// (record.TreeLive), so the fixture's slots stand for the trees this store has open.
func (s *strandedStore) TreeLifecycles(_ context.Context, _ pgx.Tx, _ string, trees []string) (map[string]treelifecycle.Lifecycle, error) {
	open := make(map[string]treelifecycle.Lifecycle, len(trees))
	for _, slot := range s.slots {
		if slices.Contains(trees, slot.Issue) {
			open[slot.Issue] = treelifecycle.Lifecycle{Tree: slot.Issue, Authority: treelifecycle.AuthorityWorkflow}
		}
	}
	return open, nil
}

// Gates and OwedStarts answer nothing: Stranded reads the live trees of the line facts and no
// other part of them.
func (s *strandedStore) Gates(context.Context, pgx.Tx, []string) (map[string]map[record.DesignStep]record.DesignGate, error) {
	return map[string]map[record.DesignStep]record.DesignGate{}, nil
}

func (s *strandedStore) OwedStarts(context.Context, pgx.Tx, string) ([]record.OwedStart, error) {
	return nil, nil
}

// slotsOf is one admission slot for each of keys.
func slotsOf(keys ...string) []record.Slot {
	slots := make([]record.Slot, len(keys))
	for i, key := range keys {
		slots[i] = record.Slot{Issue: key, Index: i}
	}
	return slots
}

func (s *strandedStore) RoleRun(_ context.Context, _ pgx.Tx, token claim.Token, _ record.Issue, _ claim.Role) (record.RoleRun, error) {
	s.roleRunCalls++
	return s.roleRun(token), nil
}

func (s *strandedStore) RoleRuns(_ context.Context, _ pgx.Tx, keys []record.RoleRunKey) (map[claim.Token]record.RoleRun, error) {
	s.roleRunsCalls++
	runs := make(map[claim.Token]record.RoleRun, len(keys))
	for _, key := range keys {
		runs[key.Token()] = s.roleRun(key.Token())
	}
	return runs, nil
}

func (s *strandedStore) roleRun(token claim.Token) record.RoleRun {
	run := record.RoleRun{Queued: s.queued[token]}
	if c, ok := s.claims[token]; ok {
		run.Claim = &record.RoleClaim{State: c.State, Tree: c.Tree, LastStartRow: c.LastStartRow}
	}
	return run
}

func strandedClaim(t *testing.T, tree, issue string, role claim.Role, state supervise.ClaimState) supervise.Claim {
	t.Helper()
	token, err := claim.NewToken("legion", issue, role)
	if err != nil {
		t.Fatal(err)
	}
	return supervise.Claim{Token: token, Project: "legion", Tree: tree, Issue: issue, Role: role, Generation: 1, State: state}
}

func strandedIssue(key, tree string, p phase.Phase) record.Issue {
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: tree, Project: "LEGION", Phase: p, Generation: 2, Status: "in_progress"}
	if key != tree {
		issue.Parent = &tree
	}
	return issue
}

// strandedNow is the moment every Stranded test judges a released claim's wake at. It is far
// past the rule's bound, so a test that hands Stranded no resume records sees the same answer it
// saw before R6.
var strandedNow = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

// INFRA-945 R6: a released claim is the one claim Stranded judges on its pod's wakes. Nothing
// woke it, so it waits for a delivery as a released pod is meant to and is not stranded; a wake
// that ran out of StrandedReleaseWake with no turn of the woken role is the pod that never came
// back, and nothing else will take that wake again.
func TestStrandedNamesAReleasedClaimOnlyWhenItsWakeNeverBroughtThePodBack(t *testing.T) {
	t.Parallel()
	issues := []record.Issue{
		strandedIssue("LEGION-1", "LEGION-1", phase.Implementing),
		strandedIssue("LEGION-2", "LEGION-2", phase.Testing),
		strandedIssue("LEGION-3", "LEGION-3", phase.Reviewing),
		strandedIssue("LEGION-4", "LEGION-4", phase.Planning),
		strandedIssue("LEGION-5", "LEGION-5", phase.Merging),
	}
	released := func(tree, issue string, role claim.Role) supervise.Claim {
		c := strandedClaim(t, tree, issue, role, supervise.StateSuspended)
		c.SuspendedBy = supervise.SuspendedByReleased
		return c
	}
	never := released("LEGION-1", "LEGION-1", claim.RoleImplementer)
	fresh := released("LEGION-2", "LEGION-2", claim.RoleTester)
	stuck := released("LEGION-3", "LEGION-3", claim.RoleReviewer)
	marked := released("LEGION-4", "LEGION-4", claim.RolePlanner)
	back := released("LEGION-5", "LEGION-5", claim.RoleMerger)
	// A released architect is held to the same one fact: its tree's admission would start it, but
	// the wake its pod was taken for is the thing that did not land.
	architect := released("LEGION-3", "LEGION-3", claim.RoleArchitect)
	claims := []supervise.Claim{never, fresh, stuck, marked, back, architect}
	stored := map[claim.Token]supervise.Claim{}
	for _, c := range claims {
		stored[c.Token] = c
	}
	s := &strandedStore{issues: issues, claims: stored,
		slots: slotsOf("LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4", "LEGION-5")}

	resumes := []ReleasedWake{
		// Woken a minute ago: the replacement pod is still being built.
		{Issue: "LEGION-2", Role: string(claim.RoleTester), ClockAt: strandedNow.Add(-time.Minute)},
		// Woken well past the bound with no turn, for both roles of LEGION-3's pod.
		{Issue: "LEGION-3", Role: string(claim.RoleReviewer), ClockAt: strandedNow.Add(-30 * time.Minute)},
		{Issue: "LEGION-3", Role: string(claim.RoleArchitect), ClockAt: strandedNow.Add(-30 * time.Minute)},
		// The same fact already recorded by the stuck pass, whatever the wake's age reads as now.
		{Issue: "LEGION-4", Role: string(claim.RolePlanner), ClockAt: strandedNow, Stuck: true},
	}

	got, err := Stranded(context.Background(), nil, s, "LEGION", nil, claims, resumes, strandedNow)
	if err != nil {
		t.Fatalf("Stranded: %v", err)
	}
	want := []supervise.Claim{architect, stuck, marked}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("stranded = %v, want %v", names(got), names(want))
	}

	// A wake exactly at the bound has not run out of it.
	atTheBound := []ReleasedWake{{Issue: "LEGION-1", Role: string(claim.RoleImplementer),
		ClockAt: strandedNow.Add(-StrandedReleaseWake)}}
	got, err = Stranded(context.Background(), nil, s, "LEGION", nil, []supervise.Claim{never}, atTheBound, strandedNow)
	if err != nil {
		t.Fatalf("Stranded at the bound: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("stranded at the bound = %v, want none", names(got))
	}
}

// Two claims of the tester's role on an issue at testing, both failed: the claim the tester's
// phases row names while it runs the plan's step, an agent that started as the implementer, and
// the tester's own claim. Only the step's worker is a worker a start of the phase brings back, so
// only it is stranded; the other works nothing.
func TestStrandedNamesTheStepsWorkerAndNotAnotherClaimOfItsRole(t *testing.T) {
	t.Parallel()
	issue := strandedIssue("LEGION-1", "LEGION-1", phase.Testing)
	keyedToken, err := claim.NewToken("legion", "LEGION-1", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	own := strandedClaim(t, "LEGION-1", "LEGION-1", claim.RoleTester, supervise.StateFailed)
	keyed := own
	keyed.Token = keyedToken
	s := &strandedStore{
		issues: []record.Issue{issue},
		slots:  slotsOf("LEGION-1"),
		entries: map[record.PhaseRole]record.PhaseEntry{
			{Issue: "LEGION-1", Role: claim.RoleTester}: {Entry: 1, Claim: keyedToken, StepTask: "task-1"},
		},
		claims: map[claim.Token]supervise.Claim{own.Token: own, keyed.Token: keyed},
	}
	got, err := Stranded(context.Background(), nil, s, "LEGION", nil, []supervise.Claim{own, keyed}, nil, strandedNow)
	if err != nil {
		t.Fatalf("Stranded: %v", err)
	}
	var tokens []claim.Token
	for _, c := range got {
		tokens = append(tokens, c.Token)
	}
	if !reflect.DeepEqual(tokens, []claim.Token{keyedToken}) {
		t.Fatalf("stranded = %v, want the step's worker %s alone", tokens, keyedToken)
	}
}

// Each claim nothing will wake is named, and every claim something will still wake, or that
// waits correctly, is not. A retired claim is read by the same questions as a failed one
// (INFRA-1480): it owns the phase its issue's worker works, or it is its running tree's
// architect, and no start that would relaunch it is queued. The start executor retries a retired
// claim, so a queued start of that phase takes it out of the report, and a tree that does not run
// strands nothing of its own.
func TestStrandedNamesTheClaimsNothingWillWake(t *testing.T) {
	t.Parallel()
	until := time.Now().Add(time.Hour)
	held := strandedIssue("LEGION-3", "LEGION-3", phase.Held)
	held.Hold = &record.Hold{From: phase.Reviewing}
	// The hold of a retired worker's issue: its reviewer retired, which held the issue from
	// reviewing, and workingPhase still gives that phase, the one whose start relaunches it.
	retiredHeld := strandedIssue("LEGION-14", "LEGION-14", phase.Held)
	retiredHeld.Hold = &record.Hold{From: phase.Reviewing}
	lingering := strandedIssue("LEGION-7", "LEGION-7", phase.Done)
	lingering.LingerUntil = &until
	// A lingering root re-admitted while every slot is taken: readmit has cleared its linger and
	// recorded a new generation waiting for a slot, and the architect the linger suspended stays
	// suspended with no start queued. Admission starts it once a slot frees; resumed now, it would
	// run outside the cap.
	waiting := strandedIssue("LEGION-10", "LEGION-10", phase.Admitted)
	waiting.Generation, waiting.Status, waiting.HandedOver = 3, "todo", true
	issues := []record.Issue{
		strandedIssue("LEGION-1", "LEGION-1", phase.Implementing),
		strandedIssue("LEGION-2", "LEGION-1", phase.Retro),
		held,
		strandedIssue("LEGION-4", "LEGION-4", phase.Testing),
		strandedIssue("LEGION-5", "LEGION-5", phase.Merging),
		strandedIssue("LEGION-6", "LEGION-6", phase.Planning),
		lingering,
		strandedIssue("LEGION-8", "LEGION-7", phase.Retro),
		strandedIssue("LEGION-9", "LEGION-404", phase.Planning),
		waiting,
		strandedIssue("LEGION-11", "LEGION-11", phase.Testing),
		strandedIssue("LEGION-12", "LEGION-1", phase.Accepting),
		strandedIssue("LEGION-13", "LEGION-13", phase.Testing),
		retiredHeld,
		strandedIssue("LEGION-15", "LEGION-15", phase.Implementing),
		strandedIssue("LEGION-16", "LEGION-7", phase.Retro),
		strandedIssue("LEGION-17", "LEGION-17", phase.Planning),
	}

	implementer := strandedClaim(t, "LEGION-1", "LEGION-1", claim.RoleImplementer, supervise.StateSuspended)
	retro := strandedClaim(t, "LEGION-1", "LEGION-2", claim.RoleImplementer, supervise.StateSuspended)
	failedReviewer := strandedClaim(t, "LEGION-3", "LEGION-3", claim.RoleReviewer, supervise.StateFailed)
	failedArchitect := strandedClaim(t, "LEGION-6", "LEGION-6", claim.RoleArchitect, supervise.StateFailed)
	// A notice to a suspended tree architect waits for it, and nothing in the daemon resumes it.
	suspendedArchitect := strandedClaim(t, "LEGION-1", "LEGION-1", claim.RoleArchitect, supervise.StateSuspended)
	// The failed tester's start for testing is queued, and its retry relaunches it.
	startQueued := strandedClaim(t, "LEGION-4", "LEGION-4", claim.RoleTester, supervise.StateFailed)
	startQueued.LastStartRow = 10
	// The architect the daemon suspended has its admission start queued, which names no phase and
	// resumes it by rule.
	architectStartQueued := strandedClaim(t, "LEGION-4", "LEGION-4", claim.RoleArchitect, supervise.StateSuspended)
	architectStartQueued.SuspendedBy = supervise.SuspendedByDaemon
	// The failed merger's start is queued, but a suspend written after it still acts and undoes it.
	startUndone := strandedClaim(t, "LEGION-5", "LEGION-5", claim.RoleMerger, supervise.StateFailed)
	startUndone.LastStartRow = 10
	// An operator's suspension holds until the operator resumes the claim: a start queued for it
	// waits (supervise's RuleHolds), so it wakes neither the architect nor the tester.
	operatorArchitect := strandedClaim(t, "LEGION-5", "LEGION-5", claim.RoleArchitect, supervise.StateSuspended)
	operatorArchitect.SuspendedBy = supervise.SuspendedByOperator
	operatorTester := strandedClaim(t, "LEGION-11", "LEGION-11", claim.RoleTester, supervise.StateSuspended)
	operatorTester.SuspendedBy = supervise.SuspendedByOperator
	// A retired worker of the phase its issue stands in: its session is kept and the start
	// executor would retry it, but no rule queues that start.
	retiredWorker := strandedClaim(t, "LEGION-13", "LEGION-13", claim.RoleTester, supervise.StateRetired)
	// A retired worker whose issue a hold took from its phase: workingPhase gives reviewing, so
	// the claim is named until its architect's retry_or_escalate queues that phase's start.
	retiredHeldWorker := strandedClaim(t, "LEGION-14", "LEGION-14", claim.RoleReviewer, supervise.StateRetired)
	// The retired implementer's start for implementing is queued, and that start retries it.
	retiredStartQueued := strandedClaim(t, "LEGION-15", "LEGION-15", claim.RoleImplementer, supervise.StateRetired)
	// A tree architect a close retired while its tree runs again: only its tree's admission
	// starts it, and no admission start is queued.
	retiredArchitect := strandedClaim(t, "LEGION-17", "LEGION-17", claim.RoleArchitect, supervise.StateRetired)
	claims := []supervise.Claim{
		failedArchitect,
		implementer,
		// A finished phase's worker is started again only when its phase comes.
		strandedClaim(t, "LEGION-1", "LEGION-1", claim.RolePlanner, supervise.StateSuspended),
		suspendedArchitect,
		// A failed sub-architect the operator started, and one on a child in accepting, where
		// phase.RoleFor gives the tree's architect, not the sub-architect.
		strandedClaim(t, "LEGION-1", "LEGION-2", claim.RoleArchitect, supervise.StateFailed),
		strandedClaim(t, "LEGION-1", "LEGION-12", claim.RoleArchitect, supervise.StateFailed),
		retro,
		failedReviewer,
		startQueued,
		architectStartQueued,
		startUndone,
		operatorArchitect,
		operatorTester,
		retiredWorker,
		retiredHeldWorker,
		retiredStartQueued,
		retiredArchitect,
		// A tree that lingers holds its members, and its re-admission starts them again.
		strandedClaim(t, "LEGION-7", "LEGION-7", claim.RoleArchitect, supervise.StateFailed),
		strandedClaim(t, "LEGION-7", "LEGION-8", claim.RoleImplementer, supervise.StateSuspended),
		// A retired member of that lingering tree: a tree that does not run strands nothing.
		strandedClaim(t, "LEGION-7", "LEGION-16", claim.RoleImplementer, supervise.StateRetired),
		// An issue whose tree root is not recorded, and an issue not recorded at all.
		strandedClaim(t, "LEGION-404", "LEGION-9", claim.RolePlanner, supervise.StateSuspended),
		strandedClaim(t, "S2-1", "S2-1", claim.RoleImplementer, supervise.StateSuspended),
		// A worker of its issue's phase that runs, or is launching, is not stranded.
		strandedClaim(t, "LEGION-6", "LEGION-6", claim.RolePlanner, supervise.StateIdle),
		// The architect of a root waiting for a slot.
		strandedClaim(t, "LEGION-10", "LEGION-10", claim.RoleArchitect, supervise.StateSuspended),
	}
	stored := map[claim.Token]supervise.Claim{}
	for _, c := range claims {
		stored[c.Token] = c
	}
	s := &strandedStore{
		issues: issues,
		slots: slotsOf("LEGION-1", "LEGION-3", "LEGION-4", "LEGION-5", "LEGION-6", "LEGION-11",
			"LEGION-13", "LEGION-14", "LEGION-15", "LEGION-17"),
		claims: stored,
		queued: map[claim.Token][]record.QueuedSupervise{
			startQueued.Token:          {{ID: 11, Request: record.SuperviseRequest{Op: "start", Tree: "LEGION-4", Role: claim.RoleTester, Generation: 2, Phase: phase.Testing}}},
			architectStartQueued.Token: {{ID: 13, Request: record.SuperviseRequest{Op: "start", Tree: "LEGION-4", Role: claim.RoleArchitect, Generation: 2}}},
			startUndone.Token: {
				{ID: 11, Request: record.SuperviseRequest{Op: "start", Tree: "LEGION-5", Role: claim.RoleMerger, Generation: 2, Phase: phase.Merging}},
				{ID: 12, Request: record.SuperviseRequest{Op: "suspend", Tree: "LEGION-5", Role: claim.RoleMerger, Generation: 2}},
			},
			operatorArchitect.Token:  {{ID: 14, Request: record.SuperviseRequest{Op: "start", Tree: "LEGION-5", Role: claim.RoleArchitect, Generation: 2}}},
			operatorTester.Token:     {{ID: 15, Request: record.SuperviseRequest{Op: "start", Tree: "LEGION-11", Role: claim.RoleTester, Generation: 2, Phase: phase.Testing}}},
			retiredStartQueued.Token: {{ID: 16, Request: record.SuperviseRequest{Op: "start", Tree: "LEGION-15", Role: claim.RoleImplementer, Generation: 2, Phase: phase.Implementing}}},
		},
	}

	got, err := Stranded(context.Background(), nil, s, "LEGION", nil, claims, nil, strandedNow)
	if err != nil {
		t.Fatalf("Stranded: %v", err)
	}

	want := []supervise.Claim{suspendedArchitect, implementer, operatorTester, retiredWorker, retiredHeldWorker,
		retiredArchitect, retro, failedReviewer, operatorArchitect, startUndone, failedArchitect}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("stranded = %v, want %v", names(got), names(want))
	}
}

// A phase worker the daemon or its own exit suspended is not stranded: the daemon resumes it by rule,
// at boot (DaemonBooted) and at its phase's next start. One an operator suspended is: only the
// operator's resume runs it again, a start queued for it included. One whose suspension predates
// migration 0038 (unknown) is stranded while no start is queued for it, since the boot resumes no
// such claim; a start queued for it resumes it, as on main. A tree architect is stranded whoever
// suspended it, since no rule resumes an architect.
//
// A retired worker is stranded whatever its row's suspendedBy says (INFRA-1480): the rule that
// leaves out a worker the daemon or its own exit suspended reads the suspended state itself, and
// nothing resumes a retired claim. The one a release suspended and a close then retired keeps
// `suspendedBy: released` on its row, so the report both names it and names its move as the
// workflow start it needs, never as a pod still coming back from a wake.
func TestStrandedLeavesOutTheWorkersTheRuleResumes(t *testing.T) {
	t.Parallel()
	issues := []record.Issue{
		strandedIssue("LEGION-1", "LEGION-1", phase.Implementing),
		strandedIssue("LEGION-2", "LEGION-2", phase.Testing),
		strandedIssue("LEGION-3", "LEGION-3", phase.Reviewing),
		strandedIssue("LEGION-4", "LEGION-4", phase.Merging),
		strandedIssue("LEGION-5", "LEGION-5", phase.Testing),
		strandedIssue("LEGION-6", "LEGION-6", phase.Testing),
		strandedIssue("LEGION-7", "LEGION-7", phase.Merging),
	}
	by := func(c supervise.Claim, source supervise.SuspendSource) supervise.Claim {
		c.SuspendedBy = source
		return c
	}
	daemonWorker := by(strandedClaim(t, "LEGION-1", "LEGION-1", claim.RoleImplementer, supervise.StateSuspended), supervise.SuspendedByDaemon)
	operatorWorker := by(strandedClaim(t, "LEGION-2", "LEGION-2", claim.RoleTester, supervise.StateSuspended), supervise.SuspendedByOperator)
	unknownWorker := by(strandedClaim(t, "LEGION-3", "LEGION-3", claim.RoleReviewer, supervise.StateSuspended), supervise.SuspendedByUnknown)
	exitWorker := by(strandedClaim(t, "LEGION-4", "LEGION-4", claim.RoleMerger, supervise.StateSuspended), supervise.SuspendedByExit)
	daemonArchitect := by(strandedClaim(t, "LEGION-1", "LEGION-1", claim.RoleArchitect, supervise.StateSuspended), supervise.SuspendedByDaemon)
	unknownStarted := by(strandedClaim(t, "LEGION-5", "LEGION-5", claim.RoleTester, supervise.StateSuspended), supervise.SuspendedByUnknown)
	releasedThenRetired := by(strandedClaim(t, "LEGION-6", "LEGION-6", claim.RoleTester, supervise.StateRetired), supervise.SuspendedByReleased)
	daemonRetired := by(strandedClaim(t, "LEGION-7", "LEGION-7", claim.RoleMerger, supervise.StateRetired), supervise.SuspendedByDaemon)
	claims := []supervise.Claim{daemonWorker, operatorWorker, unknownWorker, exitWorker, daemonArchitect, unknownStarted,
		releasedThenRetired, daemonRetired}
	stored := map[claim.Token]supervise.Claim{}
	for _, c := range claims {
		stored[c.Token] = c
	}

	store := &strandedStore{issues: issues, slots: slotsOf("LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4", "LEGION-5", "LEGION-6", "LEGION-7"), claims: stored,
		queued: map[claim.Token][]record.QueuedSupervise{
			unknownStarted.Token: {{ID: 21, Request: record.SuperviseRequest{Op: "start", Tree: "LEGION-5", Role: claim.RoleTester, Generation: 2, Phase: phase.Testing}}},
		}}
	got, err := Stranded(context.Background(), nil, store, "LEGION", nil, claims, nil, strandedNow)
	if err != nil {
		t.Fatalf("Stranded: %v", err)
	}

	want := []supervise.Claim{daemonArchitect, operatorWorker, unknownWorker, releasedThenRetired, daemonRetired}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("stranded = %v, want %v", names(got), names(want))
	}

	// The move the state states for the released claim a close then retired: the operator claim
	// list still names it released, and the report must answer the workflow start that relaunches
	// it rather than the released claim's "the pod never came back".
	suspenders := api.SuspendersOfOperatorClaims([]api.OperatorClaim{{
		Token: releasedThenRetired.Token, Issue: releasedThenRetired.Issue, Role: releasedThenRetired.Role,
		State: string(releasedThenRetired.State), SuspendedBy: string(supervise.SuspendedByReleased),
	}})
	views := api.StrandedClaimsOf(got)
	index := slices.IndexFunc(views, func(v api.StrandedClaim) bool {
		return v.Issue == releasedThenRetired.Issue && v.Role == releasedThenRetired.Role
	})
	if index < 0 {
		t.Fatalf("the stranded claims %v name no entry for the released claim its close retired", views)
	}
	if move := views[index].Move(suspenders.Of(views[index])); move != api.StrandedWorkflowStart {
		t.Fatalf("the move of %+v, released and then retired, = %q, want %q and never %q",
			views[index], move, api.StrandedWorkflowStart, api.StrandedReleasedNoResume)
	}
}

// A tester whose completion named the head it tested, while its issue waits in testing for the
// check states there, is owed nothing until its phase comes again: its failure held nothing
// (claimFailed), and the retry the report would offer clears the completion the states decide on.
// So the report leaves it out, failed, retired or suspended by the operator alike. A tester that
// still owes its phase is named as before, and these are the controls: one with no completion, one
// whose completion named no head and so must complete again, and one whose issue a hold took from
// testing, which its retry brings back. The tester's row is read only for a tester in testing that
// the queued starts leave stranded, never for another role or a held issue.
func TestStrandedLeavesOutATesterWhoseCompletionTheStatesDecide(t *testing.T) {
	t.Parallel()
	heldFromTesting := strandedIssue("LEGION-4", "LEGION-4", phase.Held)
	heldFromTesting.Hold = &record.Hold{From: phase.Testing}
	issues := []record.Issue{
		strandedIssue("LEGION-1", "LEGION-1", phase.Testing),
		strandedIssue("LEGION-2", "LEGION-2", phase.Testing),
		strandedIssue("LEGION-3", "LEGION-3", phase.Testing),
		heldFromTesting,
		strandedIssue("LEGION-5", "LEGION-5", phase.Testing),
		strandedIssue("LEGION-6", "LEGION-6", phase.Testing),
		strandedIssue("LEGION-7", "LEGION-7", phase.Implementing),
	}
	decided := strandedClaim(t, "LEGION-1", "LEGION-1", claim.RoleTester, supervise.StateFailed)
	unfinished := strandedClaim(t, "LEGION-2", "LEGION-2", claim.RoleTester, supervise.StateFailed)
	noHead := strandedClaim(t, "LEGION-3", "LEGION-3", claim.RoleTester, supervise.StateFailed)
	held := strandedClaim(t, "LEGION-4", "LEGION-4", claim.RoleTester, supervise.StateFailed)
	retired := strandedClaim(t, "LEGION-5", "LEGION-5", claim.RoleTester, supervise.StateRetired)
	operator := strandedClaim(t, "LEGION-6", "LEGION-6", claim.RoleTester, supervise.StateSuspended)
	operator.SuspendedBy = supervise.SuspendedByOperator
	implementer := strandedClaim(t, "LEGION-7", "LEGION-7", claim.RoleImplementer, supervise.StateFailed)
	claims := []supervise.Claim{decided, unfinished, noHead, held, retired, operator, implementer}
	stored := map[claim.Token]supervise.Claim{}
	for _, c := range claims {
		stored[c.Token] = c
	}
	// completedAt is issue's tester row once its completion named headOne, the head it tested.
	completedAt := func(issue string) []record.PhaseRow {
		return []record.PhaseRow{{Issue: issue, Role: claim.RoleTester, HandoffCommit: headOne, HandoffRecord: "test-1", HandoffVersion: 1, StatesSerial: new(int64(4))}}
	}
	s := &strandedStore{issues: issues, claims: stored,
		slots: slotsOf("LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4", "LEGION-5", "LEGION-6", "LEGION-7"),
		phases: map[string][]record.PhaseRow{
			"LEGION-1": completedAt("LEGION-1"),
			"LEGION-3": {{Issue: "LEGION-3", Role: claim.RoleTester, HandoffRecord: "test-1", HandoffVersion: 1, StatesSerial: new(int64(4))}},
			"LEGION-4": completedAt("LEGION-4"),
			"LEGION-5": completedAt("LEGION-5"),
			"LEGION-6": completedAt("LEGION-6"),
		}}

	got, err := Stranded(context.Background(), nil, s, "LEGION", nil, claims, nil, strandedNow)
	if err != nil {
		t.Fatalf("Stranded: %v", err)
	}
	if want := []supervise.Claim{unfinished, noHead, held, implementer}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stranded = %v, want %v", names(got), names(want))
	}
	if s.phasesCalls != 5 {
		t.Fatalf("Stranded read phases rows %d times, want 5: once for each tester in testing the queued starts leave stranded", s.phasesCalls)
	}
}

func names(claims []supervise.Claim) []string {
	out := make([]string, len(claims))
	for i, c := range claims {
		out[i] = c.Issue + " " + string(c.Role) + " " + string(c.State)
	}
	return out
}

// A large fleet has hundreds of suspended claims after an operator action. Stranded reads their
// queued starts in bounded batches rather than issuing one outbox and one claims query per role.
func TestStrandedReadsRoleRunsInBatches(t *testing.T) {
	t.Parallel()
	const claimsCount = 401
	store := &strandedStore{claims: map[claim.Token]supervise.Claim{}}
	claims := make([]supervise.Claim, 0, claimsCount)
	for i := range claimsCount {
		issue := fmt.Sprintf("LEGION-%d", i+1)
		store.issues = append(store.issues, strandedIssue(issue, issue, phase.Planning))
		store.slots = append(store.slots, record.Slot{Issue: issue, Index: i})
		current := strandedClaim(t, issue, issue, claim.RolePlanner, supervise.StateSuspended)
		store.claims[current.Token] = current
		claims = append(claims, current)
	}

	got, err := Stranded(context.Background(), nil, store, "LEGION", nil, claims, nil, strandedNow)
	if err != nil {
		t.Fatalf("Stranded: %v", err)
	}
	if len(got) != claimsCount {
		t.Fatalf("stranded claims = %d, want %d", len(got), claimsCount)
	}
	if store.roleRunCalls != 0 || store.roleRunsCalls != 3 {
		t.Fatalf("role-run reads = %d single and %d batches, want 0 single and 3 bounded batches", store.roleRunCalls, store.roleRunsCalls)
	}
}
