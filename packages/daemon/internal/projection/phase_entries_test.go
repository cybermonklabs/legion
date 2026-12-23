package projection

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// Each issue carries the entry the role of its current phase stands on and the entry that role
// was given, in every shape the claim of that role can be in: a live claim level with its entry,
// a claim the daemon suspended behind it, a retired claim behind it, and a role the daemon holds
// no claim row of at all, which was given nothing. The entry is the one the start of that role's
// open run raised (record.Run.Entry), which a phase worker's phases row holds none of, so the
// store holds that run beside the rows (storedRuns). The given number is the claim's and not the
// phases row's: the tester's row names a token of an earlier run, and the number served is the one
// held by the claim of that open run (record.Issue.RunAt), here the role's own claim, which the
// start names; that is the claim the admission pass weighs (admit's resumeSlottedWorkers).
//
// The run of a role the issue has moved past is read by nothing: the implementing issue's planner stands on
// an entry of its own, whose run the move ended, and the issue's view carries its implementer's.
// At step the two numbers are the role's of the issue's running step, which the plan names and
// no phase does: the checker of the issue at step.
func TestProjectShowsThePhaseEntryAndTheEntryTheRoleWasGiven(t *testing.T) {
	const project = "LEGION"
	// Each issue stands at generation 1, the generation admission records an issue at, and so does
	// each run (step_starts_generation_check refuses a run of generation 0).
	issue := func(key string, p phase.Phase, status string) record.Issue {
		return record.Issue{Key: key, Project: project, Tree: key, Phase: p, Generation: 1, Status: status,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: key}
	}
	atStep := issue("LEGION-70", phase.Step, "in_progress")
	atStep.Running = []record.RunningStep{{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Role: "checker",
		Phase: phase.Step, Agent: "checker", RunsAsAgent: "checker"}}
	store := projectionStore{
		issues: []record.Issue{
			runningStep(issue("LEGION-20", phase.Implementing, "in_progress"), "a", 2, claim.RoleImplementer),
			runningStep(issue("LEGION-30", phase.Testing, "testing"), "a", 2, claim.RoleTester),
			runningStep(issue("LEGION-40", phase.Reviewing, "needs_review"), "a", 2, claim.RoleReviewer),
			runningStep(issue("LEGION-50", phase.Planning, "in_progress"), "a", 1, claim.RolePlanner),
			issue("LEGION-60", phase.Held, "in_progress"),
			atStep,
		},
		phases: map[string][]record.PhaseRow{
			"LEGION-20": {
				{Issue: "LEGION-20", Role: claim.RolePlanner, Claim: realToken("LEGION-20", claim.RolePlanner)},
				{Issue: "LEGION-20", Role: claim.RoleImplementer, Claim: realToken("LEGION-20", claim.RoleImplementer)},
			},
			// The token of a claim an earlier run retired, which this tester's own claim has
			// replaced: the given number below is read from the claim and not from this token.
			"LEGION-30": {{Issue: "LEGION-30", Role: claim.RoleTester, Claim: "legion-30-tester-gone"}},
			"LEGION-40": {{Issue: "LEGION-40", Role: claim.RoleReviewer, Claim: realToken("LEGION-40", claim.RoleReviewer)}},
			"LEGION-50": {{Issue: "LEGION-50", Role: claim.RolePlanner}},
			"LEGION-60": {{Issue: "LEGION-60", Role: claim.RoleImplementer, Claim: realToken("LEGION-60", claim.RoleImplementer)}},
			"LEGION-70": {{Issue: "LEGION-70", Role: "checker", Claim: realToken("LEGION-70", "checker")}},
		},
		runs: storedRuns(t,
			startedRun{key: "LEGION-20", generation: 1, task: "a", line: []claim.Role{claim.RolePlanner, claim.RoleImplementer}, place: 1,
				token: realToken("LEGION-20", claim.RolePlanner), entry: 1, ended: true},
			startedRun{key: "LEGION-20", generation: 1, task: "a", line: []claim.Role{claim.RolePlanner, claim.RoleImplementer}, place: 2,
				token: realToken("LEGION-20", claim.RoleImplementer), entry: 4},
			startedRun{key: "LEGION-30", generation: 1, task: "a", line: []claim.Role{claim.RoleImplementer, claim.RoleTester}, place: 2,
				token: realToken("LEGION-30", claim.RoleTester), entry: 3},
			startedRun{key: "LEGION-40", generation: 1, task: "a", line: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, place: 2,
				token: realToken("LEGION-40", claim.RoleReviewer), entry: 2},
			startedRun{key: "LEGION-50", generation: 1, task: "a", line: []claim.Role{claim.RolePlanner, claim.RoleImplementer}, place: 1,
				token: realToken("LEGION-50", claim.RolePlanner), entry: 1},
			// A hold keeps the run of the step it holds open.
			startedRun{key: "LEGION-60", generation: 1, task: "a", line: []claim.Role{claim.RolePlanner, claim.RoleImplementer}, place: 2,
				token: realToken("LEGION-60", claim.RoleImplementer), entry: 5},
			startedRun{key: "LEGION-70", generation: 1, task: "a", line: []claim.Role{"checker"}, place: 1, token: realToken("LEGION-70", "checker"),
				entry: 2},
		),
	}
	claims := []supervise.Claim{
		{Token: realToken("LEGION-20", claim.RolePlanner), Issue: "LEGION-20", Role: claim.RolePlanner, State: supervise.StateIdle,
			Session: "ses_planner_20", GivenEntry: 1},
		{Token: realToken("LEGION-20", claim.RoleImplementer), Issue: "LEGION-20", Role: claim.RoleImplementer, State: supervise.StateWorking,
			Session: "ses_implementer_20", GivenEntry: 4},
		{Token: realToken("LEGION-30", claim.RoleTester), Issue: "LEGION-30", Role: claim.RoleTester, State: supervise.StateSuspended,
			Session: "ses_tester_30", GivenEntry: 2},
		{Token: realToken("LEGION-40", claim.RoleReviewer), Issue: "LEGION-40", Role: claim.RoleReviewer, State: supervise.StateRetired,
			Session: "ses_reviewer_40", GivenEntry: 1},
		{Token: realToken("LEGION-60", claim.RoleImplementer), Issue: "LEGION-60", Role: claim.RoleImplementer, State: supervise.StateSuspended,
			Session: "ses_implementer_60", GivenEntry: 5},
		{Token: realToken("LEGION-70", "checker"), Issue: "LEGION-70", Role: "checker", State: supervise.StateIdle,
			Session: "ses_checker_70", GivenEntry: 1},
	}

	got, err := Project(context.Background(), Inputs{Store: store, Project: project, Claims: claims, Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	for key, want := range map[string]api.Issue{
		// A live claim holding the work its row names, and a claim the daemon suspended behind
		// its entry, which the admission pass sends that entry's work to.
		"LEGION-20": {PhaseEntry: 4, GivenEntry: 4},
		"LEGION-30": {PhaseEntry: 3, GivenEntry: 2},
		// A retired claim keeps what it was given, and a role with no claim row at all was given
		// nothing, which is the zero the wire leaves out.
		"LEGION-40": {PhaseEntry: 2, GivenEntry: 1},
		"LEGION-50": {PhaseEntry: 1, GivenEntry: 0},
		// No role works held (record.Issue.RunWorkerAt names none), so neither number is
		// written, however far behind the claim of its last phase stands.
		"LEGION-60": {PhaseEntry: 0, GivenEntry: 0},
		// At step the role is the running step's, a role the issue's plan defines.
		"LEGION-70": {PhaseEntry: 2, GivenEntry: 1},
	} {
		view, known := got.Issues[key]
		if !known {
			t.Fatalf("%s is in no issue of the projected state; this test proves nothing", key)
		}
		if view.PhaseEntry != want.PhaseEntry || view.GivenEntry != want.GivenEntry {
			t.Errorf("%s is projected with entry %d given %d, want entry %d given %d",
				key, view.PhaseEntry, view.GivenEntry, want.PhaseEntry, want.GivenEntry)
		}
	}
}

// runningStep is issue running the step at place of task, which role works, at the issue's phase:
// the running step the store's read of the issue gives where its task stands there
// (record.RunningOf), whose role and open run the projection reads the issue's numbers from.
func runningStep(issue record.Issue, task string, place int, role claim.Role) record.Issue {
	issue.Running = []record.RunningStep{{Task: task, Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}, Role: role, Phase: issue.Phase}}
	return issue
}

// A root carries the two numbers as a child does: the architect works admitted, the phase a root's
// own architect works before any step runs (record.Issue.RunWorkerAt), so the entry its
// architect's row stands on and the entry its claim was queued are the root's. Beside them the
// view carries the handshake: the time the task of the last entry the claim was queued was first
// queued and the time a turn of its worker first confirmed it (api.Issue.EntryQueuedAt and
// EntryConfirmedAt), read from the claim's own record of it (supervise.Claim.Handshake) and not
// from the task it holds, so the two times outlast the turn that confirmed the task.
//
// A root whose claim has recorded no handshake carries neither time, which is what a root of the
// release before this one reads as: its migration gives the claim the entry and no handshake. A
// task of no entry the claim holds — a wake, a resume, an operator's own — is no part of the
// handshake and hides none of it.
func TestProjectShowsARootsArchitectHandshake(t *testing.T) {
	const project = "LEGION"
	queued := projectedAt.Add(-12 * time.Minute)
	confirmed := projectedAt.Add(-11 * time.Minute)
	root := func(key string) record.Issue {
		return record.Issue{Key: key, Project: project, Tree: key, Phase: phase.Admitted, Generation: 2,
			Status: "in_progress", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: key}
	}
	architectRow := func(key string, entry int64) record.PhaseRow {
		return record.PhaseRow{Issue: key, Role: claim.RoleArchitect, Claim: realToken(key, claim.RoleArchitect),
			Entry: entry, EntryTask: "Claim " + key + " and write its spec.", EntryRaisedAt: queued}
	}
	store := projectionStore{
		issues: []record.Issue{root("LEGION-70"), root("LEGION-80"), root("LEGION-90"), root("LEGION-100")},
		phases: map[string][]record.PhaseRow{
			"LEGION-70":  {architectRow("LEGION-70", 1)},
			"LEGION-80":  {architectRow("LEGION-80", 1)},
			"LEGION-90":  {architectRow("LEGION-90", 2)},
			"LEGION-100": {architectRow("LEGION-100", 1)},
		},
	}
	architect := func(key string, given int64, handshake supervise.EntryHandshake, pending *supervise.Delivery) supervise.Claim {
		return supervise.Claim{Token: realToken(key, claim.RoleArchitect), Issue: key, Tree: key, Role: claim.RoleArchitect,
			State: supervise.StateIdle, Session: "ses_architect_" + key, GivenEntry: given, Handshake: handshake, Pending: pending}
	}
	taken := supervise.EntryHandshake{Entry: 1, Generation: 2, QueuedAt: queued, ConfirmedAt: confirmed}
	claims := []supervise.Claim{
		// The task of entry 1, queued and confirmed by a turn of its worker, which ended and
		// retired the task: the claim holds nothing and its handshake stands.
		architect("LEGION-70", 1, taken, nil),
		// The same task, which no turn has confirmed: the root whose architect took nothing.
		architect("LEGION-80", 1, supervise.EntryHandshake{Entry: 1, Generation: 2, QueuedAt: queued},
			&supervise.Delivery{ID: "d-80", Entry: 1, Generation: 2, QueuedAt: queued}),
		// A wake's task, which carries no entry and leaves the given number and the handshake of
		// entry 1 where they stand, while the row has moved to entry 2.
		architect("LEGION-90", 1, taken, &supervise.Delivery{ID: "d-90", Generation: 2, QueuedAt: confirmed}),
		// A claim whose migration gave it the entry and recorded no handshake, which a root of the
		// release before this one is.
		architect("LEGION-100", 1, supervise.EntryHandshake{}, nil),
	}

	got, err := Project(context.Background(), Inputs{Store: store, Project: project, Claims: claims, Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	for key, want := range map[string]api.Issue{
		"LEGION-70":  {PhaseEntry: 1, GivenEntry: 1, EntryQueuedAt: &queued, EntryConfirmedAt: &confirmed},
		"LEGION-80":  {PhaseEntry: 1, GivenEntry: 1, EntryQueuedAt: &queued},
		"LEGION-90":  {PhaseEntry: 2, GivenEntry: 1, EntryQueuedAt: &queued, EntryConfirmedAt: &confirmed},
		"LEGION-100": {PhaseEntry: 1, GivenEntry: 1},
	} {
		view, known := got.Issues[key]
		if !known {
			t.Fatalf("%s is in no issue of the projected state; this test proves nothing", key)
		}
		if view.PhaseEntry != want.PhaseEntry || view.GivenEntry != want.GivenEntry {
			t.Errorf("%s is projected with entry %d given %d, want entry %d given %d: the architect is the role that works admitted",
				key, view.PhaseEntry, view.GivenEntry, want.PhaseEntry, want.GivenEntry)
		}
		if !sameInstant(view.EntryQueuedAt, want.EntryQueuedAt) || !sameInstant(view.EntryConfirmedAt, want.EntryConfirmedAt) {
			t.Errorf("%s is projected with its entry queued %v and confirmed %v, want %v and %v",
				key, view.EntryQueuedAt, view.EntryConfirmedAt, want.EntryQueuedAt, want.EntryConfirmedAt)
		}
	}
}

// sameInstant is whether two of the view's times are the same moment, nil counting as the absent
// key the wire leaves out.
func sameInstant(got, want *time.Time) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return got.Equal(*want)
}

// A tree's own root carries its architect's handshake of its current run in every phase it stands
// in, and the entry numbers of the role of that phase beside it (dispatch://INFRA-2614, k5 of the
// Verification document at version 10). A real architect registers its design gate in its first
// turn, so its root waits on a person and then stands in a phase a phase role works: the two
// times are still the architect's handshake there, read as the architect's and never as that
// role's, while the two numbers are that role's and are absent in awaiting_person, a phase no role
// works. The architect's handshake of an earlier run reads as absent, which is a re-admitted root
// whose new architect entry is not queued yet, and so does a root whose architect recorded no
// handshake, whatever its phase role recorded.
//
// An issue that is not a tree's root carries the handshake of the role of its current phase, as it
// carries that role's numbers, and in a phase no role works — done and held — neither the numbers
// nor the times, whichever role's row and claim it holds and however far behind that claim
// stands: no row of it is read, the sweep passes it over and a difference written for it would
// stand for ever.
func TestARootCarriesItsArchitectHandshakeOfThisRunInEveryPhase(t *testing.T) {
	const project = "LEGION"
	architectQueued, architectConfirmed := projectedAt.Add(-40*time.Minute), projectedAt.Add(-39*time.Minute)
	plannerQueued, plannerConfirmed := projectedAt.Add(-10*time.Minute), projectedAt.Add(-9*time.Minute)
	implementerQueued, implementerConfirmed := projectedAt.Add(-5*time.Minute), projectedAt.Add(-4*time.Minute)
	issue := func(key, tree string, p phase.Phase, generation uint64) record.Issue {
		return record.Issue{Key: key, Project: project, Tree: tree, Phase: p, Generation: generation, Status: "in_progress",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: key}
	}
	// architect is the architect's row of key on entry, which holds its entry (record.ArchitectRow);
	// worker is a phase worker's row of key, which holds none: a worker's entry is its run's.
	architect := func(key string, entry int64) record.PhaseRow {
		return record.PhaseRow{Issue: key, Role: claim.RoleArchitect, Claim: realToken(key, claim.RoleArchitect),
			Entry: entry, EntryTask: "Carry the work of " + key + " on.", EntryRaisedAt: projectedAt}
	}
	worker := func(key string, role claim.Role) record.PhaseRow {
		return record.PhaseRow{Issue: key, Role: role, Claim: realToken(key, role)}
	}
	held := func(key string, role claim.Role, given int64, handshake supervise.EntryHandshake) supervise.Claim {
		return supervise.Claim{Token: realToken(key, role), Issue: key, Role: role,
			State: supervise.StateIdle, Session: "ses_" + key + "_" + string(role), GivenEntry: given, Handshake: handshake}
	}
	architects := func(entry int64, generation uint64) supervise.EntryHandshake {
		return supervise.EntryHandshake{Entry: entry, Generation: generation, QueuedAt: architectQueued, ConfirmedAt: architectConfirmed}
	}
	planners := supervise.EntryHandshake{Entry: 1, Generation: 2, QueuedAt: plannerQueued, ConfirmedAt: plannerConfirmed}
	implementers := supervise.EntryHandshake{Entry: 1, Generation: 2, QueuedAt: implementerQueued, ConfirmedAt: implementerConfirmed}

	store := projectionStore{
		issues: []record.Issue{
			issue("LEGION-70", "LEGION-70", phase.AwaitingPerson, 2),
			runningStep(issue("LEGION-71", "LEGION-71", phase.Accepting, 2), "a", 3, claim.RoleArchitect),
			runningStep(issue("LEGION-72", "LEGION-72", phase.Planning, 2), "a", 1, claim.RolePlanner),
			issue("LEGION-73", "LEGION-73", phase.Admitted, 3),
			runningStep(issue("LEGION-74", "LEGION-74", phase.Planning, 2), "a", 1, claim.RolePlanner),
			issue("LEGION-90", "LEGION-72", phase.Done, 2),
			issue("LEGION-100", "LEGION-72", phase.Held, 2),
			runningStep(issue("LEGION-110", "LEGION-72", phase.Implementing, 2), "a", 2, claim.RoleImplementer),
		},
		phases: map[string][]record.PhaseRow{
			"LEGION-70":  {architect("LEGION-70", 1)},
			"LEGION-71":  {architect("LEGION-71", 2)},
			"LEGION-72":  {architect("LEGION-72", 1), worker("LEGION-72", claim.RolePlanner)},
			"LEGION-73":  {architect("LEGION-73", 2)},
			"LEGION-74":  {architect("LEGION-74", 1), worker("LEGION-74", claim.RolePlanner)},
			"LEGION-90":  {worker("LEGION-90", claim.RoleImplementer)},
			"LEGION-100": {worker("LEGION-100", claim.RoleImplementer)},
			"LEGION-110": {worker("LEGION-110", claim.RoleImplementer)},
		},
		// The run of each phase role's step, whose start raised its role's entry: open, but for
		// the done child's, which its move ended. The architect has none whose start raised its
		// entry, which stays on its row alone: it runs no step at admitted, and the start of its
		// acceptance raises none.
		runs: storedRuns(t,
			startedRun{key: "LEGION-72", generation: 2, task: "a", line: []claim.Role{claim.RolePlanner, claim.RoleImplementer}, place: 1,
				token: realToken("LEGION-72", claim.RolePlanner), entry: 1},
			startedRun{key: "LEGION-74", generation: 2, task: "a", line: []claim.Role{claim.RolePlanner, claim.RoleImplementer}, place: 1,
				token: realToken("LEGION-74", claim.RolePlanner), entry: 1},
			startedRun{key: "LEGION-90", generation: 2, task: "a", line: []claim.Role{claim.RolePlanner, claim.RoleImplementer}, place: 2,
				token: realToken("LEGION-90", claim.RoleImplementer), entry: 2, ended: true},
			// A hold keeps the run of the step it holds open.
			startedRun{key: "LEGION-100", generation: 2, task: "a", line: []claim.Role{claim.RolePlanner, claim.RoleImplementer}, place: 2,
				token: realToken("LEGION-100", claim.RoleImplementer), entry: 2},
			startedRun{key: "LEGION-110", generation: 2, task: "a", line: []claim.Role{claim.RolePlanner, claim.RoleImplementer}, place: 2,
				token: realToken("LEGION-110", claim.RoleImplementer), entry: 1},
		),
	}
	got, err := Project(context.Background(), Inputs{Store: store, Project: project, Claims: []supervise.Claim{
		// The root waiting on a person after its architect's first turn registered its gate.
		held("LEGION-70", claim.RoleArchitect, 1, architects(1, 2)),
		// The root its architect accepts, whose numbers are the architect's too.
		held("LEGION-71", claim.RoleArchitect, 2, architects(2, 2)),
		// The root its planner works: the planner's numbers and its own handshake, beside the
		// architect's handshake.
		held("LEGION-72", claim.RoleArchitect, 1, architects(1, 2)),
		held("LEGION-72", claim.RolePlanner, 1, planners),
		// The root re-admitted at run 3, whose architect's entry 2 is raised and not queued yet:
		// the handshake it holds is of run 2.
		held("LEGION-73", claim.RoleArchitect, 1, architects(1, 2)),
		// The root whose architect claim recorded no handshake, the release before this one's,
		// while its planner recorded one.
		held("LEGION-74", claim.RoleArchitect, 1, supervise.EntryHandshake{}),
		held("LEGION-74", claim.RolePlanner, 1, planners),
		// The children: two in a phase no role works, each behind its row, and one its
		// implementer works.
		held("LEGION-90", claim.RoleImplementer, 1, implementers),
		held("LEGION-100", claim.RoleImplementer, 1, implementers),
		held("LEGION-110", claim.RoleImplementer, 1, implementers),
	}, Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	for key, want := range map[string]api.Issue{
		"LEGION-70":  {EntryQueuedAt: &architectQueued, EntryConfirmedAt: &architectConfirmed},
		"LEGION-71":  {PhaseEntry: 2, GivenEntry: 2, EntryQueuedAt: &architectQueued, EntryConfirmedAt: &architectConfirmed},
		"LEGION-72":  {PhaseEntry: 1, GivenEntry: 1, EntryQueuedAt: &architectQueued, EntryConfirmedAt: &architectConfirmed},
		"LEGION-73":  {PhaseEntry: 2, GivenEntry: 1},
		"LEGION-74":  {PhaseEntry: 1, GivenEntry: 1},
		"LEGION-90":  {},
		"LEGION-100": {},
		"LEGION-110": {PhaseEntry: 1, GivenEntry: 1, EntryQueuedAt: &implementerQueued, EntryConfirmedAt: &implementerConfirmed},
	} {
		view, known := got.Issues[key]
		if !known {
			t.Fatalf("%s is in no issue of the projected state; this test proves nothing", key)
		}
		if view.PhaseEntry != want.PhaseEntry || view.GivenEntry != want.GivenEntry {
			t.Errorf("%s at %s is projected with entry %d given %d, want entry %d given %d: the numbers are the role's that works that phase (record.Issue.RunningAt)",
				key, view.Phase, view.PhaseEntry, view.GivenEntry, want.PhaseEntry, want.GivenEntry)
		}
		if !sameInstant(view.EntryQueuedAt, want.EntryQueuedAt) || !sameInstant(view.EntryConfirmedAt, want.EntryConfirmedAt) {
			t.Errorf("%s at %s at run %d is projected with its entry queued %v and confirmed %v, want %v and %v",
				key, view.Phase, view.Generation, view.EntryQueuedAt, view.EntryConfirmedAt, want.EntryQueuedAt, want.EntryConfirmedAt)
		}
	}
}

// realToken is the token of the claim of role on issue key of the project LEGION, as the record
// spells it (claim.NewToken): an issue's view reads its entries off the claim of the worker on its
// role's step, the role's own token where it works no open run, so a fixture's claim must carry
// the token that rule gives.
func realToken(key string, role claim.Role) claim.Token {
	token, err := claim.NewToken("legion", key, role)
	if err != nil {
		panic(err)
	}
	return token
}

// startedRun is one run of a step a test's store holds (storedRuns): the run the start of the step
// at place, from 1, of task leaves (record.Store.StartRun), task being the one task of the plan of
// the issue key at generation, whose steps are the roles of line in order. The run names token,
// the claim its start names, and entry, the phase entry that start raised on it (record.RunEntry,
// workflow's enter), which a phase worker's phases row holds none of. It is open, or ended where
// ended is set, as a later move of its issue ended it (record.Store.EndRun) before the state is
// read.
type startedRun struct {
	key        string
	generation uint64
	task       string
	line       []claim.Role
	place      int
	token      claim.Token
	entry      int64
	ended      bool
}

// storedRuns is the runs of started as a store reads them once each is started in turn, and ended
// where it is ended, each issue's plan given with its first run, of that run's line, and every run
// started an hour before projectedAt, on a clone of the package's migrated template
// (testpg.CloneStore): a run is built only by a read of the store, so the fake store of these
// tests is handed the real store's open-run and entry-run reads, including their order.
func storedRuns(t *testing.T, started ...startedRun) storedRunSet {
	t.Helper()
	ctx := context.Background()
	st := testpg.CloneStore(t, "legion_projection_stored_runs")
	at := projectedAt.Add(-time.Hour)
	records := record.NewStore()
	keys := make([]string, 0, len(started))
	var runs []record.Run
	var selected storedRunSet
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, run := range started {
			if !slices.Contains(keys, run.key) {
				keys = append(keys, run.key)
				v := record.PlanVersion{Issue: run.key, Generation: run.generation, Version: 1, ArtifactID: "plan-artifact",
					Source: record.PlanSourceOwner, GivenBy: run.token, GivenAt: at}
				var tasks []record.PlanTask
				var steps []record.PlanStep
				for _, planned := range started {
					if planned.key != run.key || slices.ContainsFunc(tasks, func(task record.PlanTask) bool { return task.Task == planned.task }) {
						continue
					}
					tasks = append(tasks, record.PlanTask{Issue: run.key, Generation: run.generation, Task: planned.task, PlanVersion: 1,
						BlockText: "Build the widget.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: planned.place}})
					for i, role := range planned.line {
						steps = append(steps, record.PlanStep{Issue: run.key, Generation: run.generation, Task: planned.task, Position: i + 1,
							Role: string(role), Type: stepType(role)})
					}
				}
				if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
					return err
				}
			}
			taskID, err := recordtest.TaskOf(ctx, tx, records, run.key, run.generation, run.task)
			if err != nil {
				return err
			}
			place := record.TaskPlace{Kind: record.PlaceStep, Position: run.place}
			begun, err := records.StartRun(ctx, tx, taskID, place, record.RunStart{Claim: run.token,
				StartedAt: at, Entry: record.RunEntry{Entry: run.entry},
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: run.task, Step: place.Position, Kind: place.Kind, Agent: string(run.token),
						Generation: run.generation, StartedAt: &at}
				}})
			if err != nil {
				return err
			}
			if run.ended {
				ended, _, err := records.EndRun(ctx, tx, begun.Ref, "")
				if err != nil {
					return err
				}
				runs = append(runs, ended)
			}
		}
		var err error
		selected.open, err = records.OpenRuns(ctx, tx, keys)
		if err != nil {
			return err
		}
		runs = append(runs, selected.open...)
		selected.entries, err = records.EntryRuns(ctx, tx, keys)
		return err
	}); err != nil {
		t.Fatalf("start the runs %+v: %v", started, err)
	}
	if len(runs) != len(started) {
		t.Fatalf("the runs = %+v, want one for each of %+v", runs, started)
	}
	for _, want := range started {
		role := want.line[want.place-1]
		if !slices.ContainsFunc(runs, func(run record.Run) bool {
			return run.Ref.Issue() == want.key && run.Role == role && run.Ref.Position() == want.place && run.Claim == want.token &&
				run.Entry.Entry == want.entry && (run.Mark == record.RunEnded) == want.ended
		}) {
			t.Fatalf("the runs = %+v, want %s's %s run of step %d under %s at entry %d, ended %t", runs, want.key, role, want.place, want.token,
				want.entry, want.ended)
		}
	}
	return selected
}

// stepType is the type of role's work as a plan step names it (record.PlanStep.Type): a role of
// Legion's own its built-in type (record.BuiltinDeployment), and review for a role outside
// Legion's, which the issue's plan or its repository's .legion/roles defines, such as a checker.
func stepType(role claim.Role) plan.Type {
	if def, builtin := record.BuiltinDeployment.Roles[string(role)]; builtin {
		return def.Type
	}
	return plan.TypeReview
}

// Two claims hold the tester's role of a child at testing: the agent of a key, whose claim the
// open run of the tester's step names, the run whose start raised the entry the view shows, and
// the tester's own claim of an earlier version of the plan, listed after it. The entry given and
// the handshake the view shows are the step's worker's, whichever claim of the role comes last.
func TestAnIssueShowsTheEntryItsStepsWorkerWasGiven(t *testing.T) {
	const project = "LEGION"
	queued, confirmed := projectedAt.Add(-6*time.Minute), projectedAt.Add(-5*time.Minute)
	keyed, err := claim.AgentToken("legion", "LEGION-20", "implementer")
	if err != nil {
		t.Fatal(err)
	}
	store := projectionStore{
		issues: []record.Issue{
			{Key: "LEGION-10", Project: project, Tree: "LEGION-10", Phase: phase.Testing, Generation: 1,
				Status: "testing", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: "a"},
			runningStep(record.Issue{Key: "LEGION-20", Project: project, Tree: "LEGION-10", Phase: phase.Testing, Generation: 1,
				Status: "testing", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: "b"}, "task-2", 2, claim.RoleTester),
		},
		phases: map[string][]record.PhaseRow{
			"LEGION-20": {{Issue: "LEGION-20", Role: claim.RoleTester, Claim: keyed, StepTask: "task-2", StepPlace: 2}},
		},
		runs: storedRuns(t, startedRun{key: "LEGION-20", generation: 1, task: "task-2",
			line: []claim.Role{claim.RoleImplementer, claim.RoleTester}, place: 2, token: keyed, entry: 5}),
	}
	claims := []supervise.Claim{
		{Token: keyed, Issue: "LEGION-20", Role: claim.RoleTester, State: supervise.StateWorking, Session: "ses_keyed",
			GivenEntry: 5, Handshake: supervise.EntryHandshake{Entry: 5, Generation: 1, QueuedAt: queued, ConfirmedAt: confirmed}},
		{Token: realToken("LEGION-20", claim.RoleTester), Issue: "LEGION-20", Role: claim.RoleTester, State: supervise.StateSuspended,
			Session: "ses_tester", GivenEntry: 2},
	}
	got, err := Project(context.Background(), Inputs{Store: store, Project: project, Claims: claims, Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	view := got.Issues["LEGION-20"]
	if view.PhaseEntry != 5 || view.GivenEntry != 5 {
		t.Fatalf("LEGION-20 is projected with entry %d given %d, want entry 5 given 5: the step's worker was given 5, the role's own claim 2",
			view.PhaseEntry, view.GivenEntry)
	}
	if !sameInstant(view.EntryQueuedAt, &queued) || !sameInstant(view.EntryConfirmedAt, &confirmed) {
		t.Fatalf("LEGION-20 is projected with its entry queued %v and confirmed %v, want the step's worker's %v and %v",
			view.EntryQueuedAt, view.EntryConfirmedAt, queued, confirmed)
	}
}

// On a plan of two tasks whose implementer steps run under two agents that differ (impl-a and
// impl-b), while the implementer's phases row now names a's impl-a and task b is the running step
// at implementing (task a having moved to testing), Project reads the given entry and handshake
// off task b's agent impl-b (record.Issue.RunAt over the issue's open runs), never a's ended run.
//
// The fault it catches is reading the role's latest report instead of its open run. The control is
// Project's workerEntry selecting the Claim of the highest-entry row of the requested role in
// rows instead of record.Issue.RunAt: the child shows impl-a's given entry 2 and handshake instead of impl-b's 5.
func TestProjectReadsEachTasksStepsAgent(t *testing.T) {
	const project = "LEGION"
	oldQueued, oldConfirmed := projectedAt.Add(-20*time.Minute), projectedAt.Add(-19*time.Minute)
	queued, confirmed := projectedAt.Add(-6*time.Minute), projectedAt.Add(-5*time.Minute)
	implA, err := claim.AgentToken("legion", "LEGION-20", "impl-a")
	if err != nil {
		t.Fatal(err)
	}
	implB, err := claim.AgentToken("legion", "LEGION-20", "impl-b")
	if err != nil {
		t.Fatal(err)
	}
	store := projectionStore{
		issues: []record.Issue{
			{Key: "LEGION-10", Project: project, Tree: "LEGION-10", Phase: phase.Implementing, Generation: 1,
				Status: "in_progress", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: "a"},
			{Key: "LEGION-20", Project: project, Tree: "LEGION-10", Phase: phase.Implementing, Generation: 1,
				Status: "in_progress", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: "b",
				Running: []record.RunningStep{
					{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, Role: claim.RoleTester, Phase: phase.Testing, Agent: "test-a", RunsAsAgent: "test-a"},
					{Task: "b", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "impl-b", RunsAsAgent: "impl-b"},
				}},
		},
		phases: map[string][]record.PhaseRow{
			"LEGION-20": {
				{Issue: "LEGION-20", Role: claim.RoleImplementer, Claim: implB, StepTask: "b", StepPlace: 1, Entry: 4},
				{Issue: "LEGION-20", Role: claim.RoleImplementer, Claim: implA, StepTask: "a", StepPlace: 1, Entry: 5},
			},
		},
		runs: storedRuns(t,
			startedRun{key: "LEGION-20", generation: 1, task: "a", line: []claim.Role{claim.RoleImplementer, claim.RoleTester},
				place: 1, token: implA, entry: 5, ended: true},
			startedRun{key: "LEGION-20", generation: 1, task: "b", line: []claim.Role{claim.RoleImplementer},
				place: 1, token: implB, entry: 4}),
	}
	claims := []supervise.Claim{
		{Token: implA, Issue: "LEGION-20", Role: claim.RoleImplementer, State: supervise.StateIdle, Session: "ses_a",
			GivenEntry: 2, Handshake: supervise.EntryHandshake{Entry: 2, Generation: 1, QueuedAt: oldQueued, ConfirmedAt: oldConfirmed}},
		{Token: implB, Issue: "LEGION-20", Role: claim.RoleImplementer, State: supervise.StateWorking, Session: "ses_b",
			GivenEntry: 5, Handshake: supervise.EntryHandshake{Entry: 5, Generation: 1, QueuedAt: queued, ConfirmedAt: confirmed}},
	}
	got, err := Project(context.Background(), Inputs{Store: store, Project: project, Claims: claims, Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	view := got.Issues["LEGION-20"]
	if view.GivenEntry != 5 {
		t.Fatalf("LEGION-20 GivenEntry = %d, want task b's agent's 5 (not task a's 2)", view.GivenEntry)
	}
	if !sameInstant(view.EntryQueuedAt, &queued) || !sameInstant(view.EntryConfirmedAt, &confirmed) {
		t.Fatalf("LEGION-20 handshake = (%v, %v), want task b's agent's (%v, %v)",
			view.EntryQueuedAt, view.EntryConfirmedAt, queued, confirmed)
	}
}

// On a plan of two tasks whose implementer steps both run, a's under the implementer's own claim
// and b's under implementer-2, the second agent of the role, b's entry came last, so the
// implementer's row now is b's (entry 2). The issue's view carries the entry and the given entry of
// its first running step, a's: the entry of a's stored run (record.Issue.RunAt), 1, which admission
// weighs a's claim against (admit's owedOf), beside a's claim's given 1, level.
//
// The fault it catches is another task's higher entry shown beside the selected agent's given
// entry. The control is Project replacing record.Issue.RunAt with RoleEntryRun when selecting PhaseEntry,
// leaving workerEntry unchanged: the child shows entry 2 given 1, a's claim behind on b's entry.
func TestProjectReadsTheEntryOfTheStepsOwnRowWhereClaimsGoByTask(t *testing.T) {
	const project = "LEGION"
	second, err := claim.AgentToken("legion", "LEGION-20", "implementer-2")
	if err != nil {
		t.Fatal(err)
	}
	own := realToken("LEGION-20", claim.RoleImplementer)
	store := projectionStore{
		issues: []record.Issue{
			{Key: "LEGION-10", Project: project, Tree: "LEGION-10", Phase: phase.Implementing, Generation: 1,
				Status: "in_progress", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: "a"},
			{Key: "LEGION-20", Project: project, Tree: "LEGION-10", Phase: phase.Implementing, Generation: 1,
				Status: "in_progress", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: "b",
				Running: []record.RunningStep{
					{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "implementer", RunsAsAgent: "implementer"},
					{Task: "b", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "implementer-2", RunsAsAgent: "implementer-2"},
				}},
		},
		phases: map[string][]record.PhaseRow{
			"LEGION-20": {
				{Issue: "LEGION-20", Role: claim.RoleImplementer, Claim: own, StepTask: "a", StepPlace: 1, Entry: 1},
				{Issue: "LEGION-20", Role: claim.RoleImplementer, Claim: second, StepTask: "b", StepPlace: 1, Entry: 2},
			},
		},
		runs: storedRuns(t,
			startedRun{key: "LEGION-20", generation: 1, task: "a", line: []claim.Role{claim.RoleImplementer},
				place: 1, token: own, entry: 1},
			startedRun{key: "LEGION-20", generation: 1, task: "b", line: []claim.Role{claim.RoleImplementer},
				place: 1, token: second, entry: 2}),
	}
	claims := []supervise.Claim{
		{Token: own, Issue: "LEGION-20", Role: claim.RoleImplementer, State: supervise.StateWorking, Session: "ses_a", GivenEntry: 1},
		{Token: second, Issue: "LEGION-20", Role: claim.RoleImplementer, State: supervise.StateWorking, Session: "ses_b", GivenEntry: 2},
	}
	got, err := Project(context.Background(), Inputs{Store: store, Project: project, Claims: claims, Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	if view := got.Issues["LEGION-20"]; view.PhaseEntry != 1 || view.GivenEntry != 1 {
		t.Fatalf("LEGION-20 is projected with entry %d given %d, want entry 1 given 1: task a's step row and a's claim", view.PhaseEntry, view.GivenEntry)
	}
}

// Each task of a plan whose steps run at once carries its own phase entry, the entry its given
// claim was given and their role (api.TaskView.PhaseEntry, GivenEntry and PhaseEntryRole), as
// admission weighs each open step's run against that run's own claim (admit's phaseWorkersOf).
// The child's tasks a and b both stand at implementing under impl-a and impl-b, a level at entry 3
// and b behind at entry 6 given 4; d stands at reviewing, a phase that is not the issue's, level at
// entry 2; c is held and carries none. The issue's own two numbers are a's, the first open step at
// its phase, which a caller before the contract reads, and name no role: the role is each task's.
//
// The fault it catches is an issue's one-task reading served as the only one: b's and d's entries
// read by nobody, the issue's role naming a's implementer as the issue's, or a held task named
// behind for an entry the daemon sends it no work of.
func TestEachTaskCarriesItsOwnPhaseEntry(t *testing.T) {
	const project = "LEGION"
	token := func(agent claim.Agent) claim.Token {
		token, err := claim.AgentToken("legion", "LEGION-20", agent)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	implA, implB, implC, reviewD := token("impl-a"), token("impl-b"), token("impl-c"), token("review-d")
	first := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	second := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
	steps := map[string]record.RunningStep{
		"a": {Task: "a", Place: first, Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "impl-a", RunsAsAgent: "impl-a"},
		"b": {Task: "b", Place: first, Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "impl-b", RunsAsAgent: "impl-b"},
		"c": {Task: "c", Place: first, Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "impl-c", RunsAsAgent: "impl-c", Held: true},
		"d": {Task: "d", Place: second, Role: claim.RoleReviewer, Phase: phase.Reviewing, Agent: "review-d", RunsAsAgent: "review-d"},
	}
	member := record.Issue{Key: "LEGION-20", Project: project, Tree: "LEGION-10", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: "b",
		Running: []record.RunningStep{steps["a"], steps["b"], steps["c"], steps["d"]}}
	planned := func(id string, state record.TaskState, place record.TaskPlace) record.PlanTask {
		return record.PlanTask{Issue: member.Key, Generation: 1, Task: id, PlanVersion: 1, State: state, Place: place}
	}
	store := projectionStore{
		issues: []record.Issue{
			{Key: "LEGION-10", Project: project, Tree: "LEGION-10", Phase: phase.Implementing, Generation: 1,
				Status: "in_progress", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: "a"},
			member,
		},
		planTasks: []record.PlanTask{
			planned("a", record.TaskRunning, first), planned("b", record.TaskRunning, first),
			planned("c", record.TaskHeld, first), planned("d", record.TaskRunning, second),
		},
		taskActs: map[string]map[string]record.RunningStep{member.Key: steps},
		runs: storedRuns(t,
			startedRun{key: member.Key, generation: 1, task: "a", line: []claim.Role{claim.RoleImplementer}, place: 1, token: implA, entry: 3},
			startedRun{key: member.Key, generation: 1, task: "b", line: []claim.Role{claim.RoleImplementer}, place: 1, token: implB, entry: 6},
			startedRun{key: member.Key, generation: 1, task: "d", line: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, place: 2,
				token: reviewD, entry: 2}),
	}
	claims := []supervise.Claim{
		{Token: implA, Issue: member.Key, Role: claim.RoleImplementer, State: supervise.StateIdle, Session: "ses_a", GivenEntry: 3},
		{Token: implB, Issue: member.Key, Role: claim.RoleImplementer, State: supervise.StateWorking, Session: "ses_b", GivenEntry: 4},
		{Token: implC, Issue: member.Key, Role: claim.RoleImplementer, State: supervise.StateIdle, Session: "ses_c", GivenEntry: 1},
		{Token: reviewD, Issue: member.Key, Role: claim.RoleReviewer, State: supervise.StateIdle, Session: "ses_d", GivenEntry: 2},
	}
	got, err := Project(context.Background(), Inputs{Store: store, Project: project, Claims: claims, Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	type entries struct {
		entry, given int64
		role         claim.Role
	}
	view := got.Issues[member.Key]
	served := map[string]entries{}
	for _, task := range view.Tasks {
		served[task.ID] = entries{task.PhaseEntry, task.GivenEntry, task.PhaseEntryRole}
	}
	want := map[string]entries{
		"a": {3, 3, claim.RoleImplementer},
		"b": {6, 4, claim.RoleImplementer},
		"c": {},
		"d": {2, 2, claim.RoleReviewer},
	}
	if !reflect.DeepEqual(served, want) {
		t.Fatalf("%s's tasks carry the entries %+v, want %+v", member.Key, served, want)
	}
	if issue := (entries{view.PhaseEntry, view.GivenEntry, view.PhaseEntryRole}); issue != (entries{entry: 3, given: 3}) {
		t.Fatalf("%s carries the entries %+v of its own, want a's 3 and 3 with no role: each task names its role", member.Key, issue)
	}
}

// A planned default task at place 2 keeps its own worker and entry 1, the run of its own step, though
// a numbered worker of the role raised a higher entry on another task. The given entry and handshake
// must follow the same selected run.
func TestProjectReadsAPlannedDefaultStepsOwnRun(t *testing.T) {
	const project = "LEGION"
	own := realToken("LEGION-20", claim.RoleImplementer)
	second, err := claim.AgentToken("legion", "LEGION-20", "implementer-2")
	if err != nil {
		t.Fatal(err)
	}
	oldQueued, oldConfirmed := projectedAt.Add(-20*time.Minute), projectedAt.Add(-19*time.Minute)
	queued, confirmed := projectedAt.Add(-6*time.Minute), projectedAt.Add(-5*time.Minute)
	claims := []supervise.Claim{
		{Token: own, Issue: "LEGION-20", Role: claim.RoleImplementer, State: supervise.StateIdle, Session: "ses_own",
			GivenEntry: 1, Handshake: supervise.EntryHandshake{Entry: 1, Generation: 1, QueuedAt: oldQueued, ConfirmedAt: oldConfirmed}},
		{Token: second, Issue: "LEGION-20", Role: claim.RoleImplementer, State: supervise.StateWorking, Session: "ses_second",
			GivenEntry: 7, Handshake: supervise.EntryHandshake{Entry: 7, Generation: 1, QueuedAt: queued, ConfirmedAt: confirmed}},
	}
	for _, tc := range []struct {
		name              string
		planned           bool
		entry             int64
		queued, confirmed time.Time
	}{
		{"planned default task", true, 1, oldQueued, oldConfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			member := record.Issue{Key: "LEGION-20", Project: project, Tree: "LEGION-10", Phase: phase.Implementing, Generation: 1,
				Status: "in_progress", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: "b"}
			member.Running = record.RunningOf(record.PhaseCopy{Phase: member.Phase, Hold: member.Hold}, tc.planned, []pods.RunningRow{{
				Task: "default", Kind: record.PlaceStep, Position: 2, Role: "implementer", Agent: "implementer", At: 2,
			}})
			store := projectionStore{
				issues: []record.Issue{
					{Key: "LEGION-10", Project: project, Tree: "LEGION-10", Phase: phase.Implementing, Generation: 1,
						Status: "in_progress", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: "a"},
					member,
				},
				phases: map[string][]record.PhaseRow{
					member.Key: {
						{Issue: member.Key, Role: claim.RoleImplementer, Claim: own, StepTask: "default", StepPlace: 2, Entry: 1},
						{Issue: member.Key, Role: claim.RoleImplementer, Claim: second, StepTask: "a", StepPlace: 1, Entry: 7},
					},
				},
			}
			task, place, line, token := "a", 1, []claim.Role{claim.RoleImplementer}, second
			if tc.planned {
				task, place, line, token = "default", 2, []claim.Role{claim.RolePlanner, claim.RoleImplementer}, own
			}
			store.runs = storedRuns(t, startedRun{key: member.Key, generation: member.Generation, task: task, line: line,
				place: place, token: token, entry: tc.entry})
			got, err := Project(context.Background(), Inputs{Store: store, Project: project, Claims: claims, Now: projectedAt})
			if err != nil {
				t.Fatalf("Project: %v", err)
			}
			view := got.Issues[member.Key]
			if view.PhaseEntry != tc.entry || view.GivenEntry != tc.entry {
				t.Fatalf("LEGION-20 is projected with entry %d given %d, want entry %d given %d",
					view.PhaseEntry, view.GivenEntry, tc.entry, tc.entry)
			}
			if !sameInstant(view.EntryQueuedAt, &tc.queued) || !sameInstant(view.EntryConfirmedAt, &tc.confirmed) {
				t.Fatalf("LEGION-20 handshake = (%v, %v), want (%v, %v)",
					view.EntryQueuedAt, view.EntryConfirmedAt, tc.queued, tc.confirmed)
			}
		})
	}
}

// A wait names the plan's agent even when that agent's step runs on a different claim. The control
// is taskView matching RunningStep.RunsAsAgent instead of Agent for its waitsFor lookup:
// it selects the unrelated step whose claim has that name.
func TestATasksAgentWaitFindsThePlanIdentityNotTheClaim(t *testing.T) {
	t.Parallel()
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	task := record.PlanTask{Task: "waiting", State: record.TaskRunning, Place: place, StepWait: record.StepWaitAgent}
	act := record.RunningStep{Task: task.Task, Place: place, Role: claim.RoleImplementer,
		Phase: phase.Implementing, Agent: "k", RunsAsAgent: "implementer"}
	issue := record.Issue{Key: "LEGION-20", Running: []record.RunningStep{
		{Task: "unrelated", Place: place, Agent: "other", RunsAsAgent: "k"},
		{Task: "working", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, Agent: "k", RunsAsAgent: "implementer"},
	}}
	view := taskView(&issue, &task, act, nil, nil, nil, nil, "")
	if view.WaitsFor == nil || *view.WaitsFor != (api.AgentStepView{Agent: "k", Task: "working", Position: 2}) {
		t.Fatalf("waitsFor = %+v, want plan agent k working task working at step 2, not the unrelated claim k", view.WaitsFor)
	}
}
