package record

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// storedReaderRun obtains its identity from the store, then supplies a pure reader's run snapshot.
// This follows openRun's fixture convention while allowing a task other than t.
func storedReaderRun(t *testing.T, tx pgx.Tx, issue string, place StepPlace, role claim.Role, token claim.Token, entry int64) Run {
	t.Helper()
	run := start(t, tx, issue, place, token, planGivenAt)
	end(t, tx, run.Ref)
	run.Role, run.Entry.Entry = role, entry
	return run
}

// noPhaseRows holds no report or open run. Before a start, the assigned step name is its holder.
type noPhaseRows struct{ Store }

func (noPhaseRows) Phases(context.Context, pgx.Tx, string) ([]PhaseRow, error) {
	return nil, nil
}

func (noPhaseRows) OpenRuns(context.Context, pgx.Tx, []string) ([]Run, error) {
	return nil, nil
}

// A phase worker holds a member's phase, and only a phase worker does (PhaseHolder): admitted,
// which Issue.RunWorkerAt reads as the architect's phase, has no phase holder, since a
// member there has not started its work and its first phase's start carries its news; accepting,
// which the owning architect holds, is named through NewsClaims.HolderOf and not here; a phase no
// role works names none. A member in reviewing names its reviewer's claim, the worker of its role
// where the issue's phases rows name no step's agent. Each member is read as the store reads an
// issue whose run has no plan rows, with the one running step of the task default at its phase
// (IssueStanding), which is how every member reaches PhaseHolder (NewsClaims.Member).
func TestOnlyAPhaseWorkerHoldsAMembersPhase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		phase phase.Phase
		role  claim.Role
	}{
		{phase.Admitted, ""},
		{phase.Accepting, ""},
		{phase.AwaitingPerson, ""},
		{phase.Reviewing, claim.RoleReviewer},
		{phase.Merging, claim.RoleMerger},
	} {
		member := IssueStanding("LEGION-801", pods.StepStanding{Phase: tc.phase})
		claims := &NewsClaims{project: "legion"}
		holder, held, err := PhaseHolder(t.Context(), nil, claims, noPhaseRows{}, member, claim.Agent(lineRole(tc.phase)))
		if err != nil {
			t.Fatalf("the holder of a member in %s: %v", tc.phase, err)
		}
		if held != (tc.role != "") || held && holder.Role != tc.role {
			t.Fatalf("the holder of a member in %s = %+v (held %t), want role %q", tc.phase, holder, held, tc.role)
		}
		if held {
			if want, _ := claim.NewToken("legion", "LEGION-801", tc.role); holder.Token != want {
				t.Fatalf("the holder of a member in %s is %s, want %s", tc.phase, holder.Token, want)
			}
		}
	}
}

// runReadsByIssue counts the open-run reads shared by all holders of one member.
type runReadsByIssue struct {
	Store
	reads map[string]int
}

func (s *runReadsByIssue) OpenRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]Run, error) {
	for _, issue := range issues {
		s.reads[issue]++
	}
	return s.Store.OpenRuns(ctx, tx, issues)
}

func TestPhaseHoldersOfTwoAgentsReadTheirMembersPhasesRowsOnce(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	const issue = "LEGION-801"
	implementer, err := claim.NewToken("legion", issue, claim.RoleImplementer)
	must(t, err)
	reviewer, err := claim.NewToken("legion", issue, claim.RoleReviewer)
	must(t, err)
	member := Issue{Key: issue, Project: "LEGION", Running: []RunningStep{
		{Task: "a", Place: TaskPlace{Kind: PlaceStep, Position: 1}, Agent: "first", RunsAsAgent: "first", Role: claim.RoleTester},
		{Task: "b", Place: TaskPlace{Kind: PlaceStep, Position: 1}, Agent: "second", RunsAsAgent: "second", Role: claim.RoleReviewer},
	}}
	records := &runReadsByIssue{Store: phaseRowsStore{rows: []PhaseRow{
		{Issue: issue, Role: claim.RoleTester, Claim: implementer, StepTask: "a", StepPlace: 1, Entry: 2},
		{Issue: issue, Role: claim.RoleReviewer, Claim: reviewer, StepTask: "b", StepPlace: 1, Entry: 3},
	}, runs: []Run{
		storedReaderRun(t, tx, issue, StepPlace{Task: "a", Kind: PlaceStep, Place: 1}, claim.RoleTester, implementer, 2),
		storedReaderRun(t, tx, issue, StepPlace{Task: "b", Kind: PlaceStep, Place: 1}, claim.RoleReviewer, reviewer, 3),
	}}, reads: map[string]int{}}
	claims := NewNewsClaims(member, nil)
	for _, want := range []struct {
		agent claim.Agent
		token claim.Token
	}{{"implementer", implementer}, {"reviewer", reviewer}} {
		holder, held, err := PhaseHolder(t.Context(), nil, claims, records, member, want.agent)
		if err != nil {
			t.Fatal(err)
		}
		if !held || holder.Token != want.token {
			t.Fatalf("holder of %s = %+v (held %t), want claim %s", want.agent, holder, held, want.token)
		}
	}
	if want := map[string]int{issue: 1}; !reflect.DeepEqual(records.reads, want) {
		t.Fatalf("the reads of each issue's open runs = %v, want %v: once for both agents", records.reads, want)
	}
}

// On a plan of two tasks whose implementer steps run under two agents that differ (impl-a and
// impl-b), while the implementer's phases row now names a's impl-a, PhaseHolder answers impl-b's
// claim for impl-b's step (RunOfStep) and impl-a's claim for impl-a's step, never the role's first run.
//
// The fault it catches is PhaseHolder selecting one run per role. Its control is replacing
// RunOfStep(runs, member.Key, step) with the role's first open run among runs, so impl-b's
// lookup sees a's impl-a run; newsAgent then rejects it and no holder is found for impl-b.
func TestPhaseHolderAnswersEachTasksStepsAgentClaim(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	const issue = "LEGION-802"
	implA, err := claim.AgentToken("legion", issue, "impl-a")
	must(t, err)
	implB, err := claim.AgentToken("legion", issue, "impl-b")
	must(t, err)
	member := Issue{
		Key: issue, Project: "LEGION", Phase: phase.Implementing, Generation: 1,
		Running: []RunningStep{
			{Task: "a", Place: TaskPlace{Kind: PlaceStep, Position: 1}, Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "impl-a", RunsAsAgent: "impl-a"},
			{Task: "b", Place: TaskPlace{Kind: PlaceStep, Position: 1}, Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "impl-b", RunsAsAgent: "impl-b"},
		},
	}
	phases := phaseRowsStore{rows: []PhaseRow{
		{Issue: issue, Role: claim.RoleImplementer, Claim: implA, StepTask: "a", StepPlace: 1, Entry: 2},
	}, runs: []Run{
		storedReaderRun(t, tx, issue, StepPlace{Task: "a", Kind: PlaceStep, Place: 1}, claim.RoleImplementer, implA, 2),
		storedReaderRun(t, tx, issue, StepPlace{Task: "b", Kind: PlaceStep, Place: 1}, claim.RoleImplementer, implB, 1),
	}}
	claims := NewNewsClaims(member, nil)
	for _, want := range []struct {
		agent claim.Agent
		token claim.Token
	}{{"impl-a", implA}, {"impl-b", implB}} {
		holder, held, err := PhaseHolder(t.Context(), nil, claims, phases, member, want.agent)
		if err != nil {
			t.Fatalf("PhaseHolder(%s): %v", want.agent, err)
		}
		if !held || holder.Role != claim.RoleImplementer || holder.Token != want.token {
			t.Fatalf("PhaseHolder(%s) = %+v (held %t), want role %s token %s", want.agent, holder, held, claim.RoleImplementer, want.token)
		}
	}
}

// An acceptance step that runs is held by the architect that owns its member (NewsClaims.HolderOf),
// and a held one by no claim, as a held step of a phase worker is (PhaseHolder): the acceptance of
// a held issue with no plan rows, whose one step RunningOf does not mark held, and the acceptance of
// a task held by its own task while another task of the plan runs.
//
// The fault it catches is acceptingStepOf reading every step at accepting (Issue.RunningAt), held
// steps among them, so the owning architect was named the holder of a held acceptance. Its
// controls drop one half of acceptingStepOf's hold check each: the held issue's case fails without
// member.Hold, the held task's case without step.Held.
func TestOnlyARunningAcceptanceStepIsHeldByTheOwningArchitect(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-805", "LEGION-806"
	parent := root
	owner, err := claim.NewToken("legion", child, claim.RoleArchitect)
	must(t, err)
	acceptance := func(held bool) RunningStep {
		return RunningStep{Task: "a", Place: TaskPlace{Kind: PlaceStep, Position: 3}, Role: claim.RoleArchitect, Phase: phase.Accepting, Held: held}
	}
	implementing := RunningStep{Task: "b", Place: TaskPlace{Kind: PlaceStep, Position: 1}, Role: claim.RoleImplementer, Phase: phase.Implementing,
		Agent: "implementer-2", RunsAsAgent: "implementer-2"}
	unplanned := func(stands PhaseCopy) Issue {
		return Issue{Phase: stands.Phase, Hold: stands.Hold, Running: RunningOf(stands, false, nil)}
	}
	for _, tc := range []struct {
		name   string
		member Issue
		held   bool
	}{
		{"the acceptance of an issue with no plan rows", unplanned(PhaseCopy{Phase: phase.Accepting}), true},
		{"the acceptance of a held issue with no plan rows",
			unplanned(PhaseCopy{Phase: phase.Held, Hold: &Hold{From: phase.Accepting, Reason: HoldEscalated}}), false},
		{"task a's acceptance beside task b's implementer",
			Issue{Phase: phase.Implementing, Running: []RunningStep{acceptance(false), implementing}}, true},
		{"task a's acceptance held by its task beside task b's implementer",
			Issue{Phase: phase.Implementing, Running: []RunningStep{acceptance(true), implementing}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			member := tc.member
			member.Key, member.Project, member.Tree, member.Parent = child, "LEGION", root, &parent
			steps := member.RunningAt(phase.Accepting)
			if len(steps) != 1 || steps[0].Role != claim.RoleArchitect {
				t.Fatalf("the steps of %s at accepting = %+v, want the owner's acceptance alone: the case's premise", child, steps)
			}
			top := Issue{Key: root, Project: "LEGION", Tree: root, Phase: phase.AwaitingChildren}
			claims := NewNewsClaims(top, &NewsFacts{Members: []Issue{top, member}}).WithOwnerRuns(
				func(context.Context, pgx.Tx, string, map[string]Issue) (func(claim.Token) bool, error) {
					return func(claim.Token) bool { return true }, nil
				})
			holder, held, err := claims.HolderOf(t.Context(), nil, noPhaseRows{}, member, steps[0].RunsAsAgent)
			if err != nil {
				t.Fatalf("the holder of %s's acceptance: %v", child, err)
			}
			if !tc.held {
				if held {
					t.Fatalf("the holder of %s's held acceptance = %s at %s, want none: a held step is held by no claim", child, holder.Token, holder.Phase)
				}
				return
			}
			if !held || holder.Token != owner || holder.Issue.Key != child || holder.Role != claim.RoleArchitect ||
				holder.Phase != phase.Accepting || holder.Task != steps[0].Task {
				t.Fatalf("the holder of %s's acceptance = %s of %s at %s on task %q (held %t), want %s at accepting on task %q",
					child, holder.Token, holder.Issue.Key, holder.Phase, holder.Task, held, owner, steps[0].Task)
			}
		})
	}
}

// owedHoldersStore is the Store ReadOwedHolders reads of one tree whose one issue is member: its
// issues (TreeIssues), its phases rows (Phases) and no queued start or claim of any holder
// (RoleRuns).
type owedHoldersStore struct {
	phaseRowsStore
	member Issue
	rows   []PhaseRow
}

func (s owedHoldersStore) TreeIssues(context.Context, pgx.Tx, string) ([]Issue, error) {
	return []Issue{s.member}, nil
}

func (s owedHoldersStore) Phases(context.Context, pgx.Tx, string) ([]PhaseRow, error) {
	return s.rows, nil
}

func (owedHoldersStore) RoleRuns(context.Context, pgx.Tx, []RoleRunKey) (map[claim.Token]RoleRun, error) {
	return map[claim.Token]RoleRun{}, nil
}

// On a plan of two tasks whose implementer steps both run, a's under the implementer's own claim
// and b's under implementer-2, the second agent of the role, b's entry came last, so the
// implementer's latest entry is b's. Each holder of an agent's news is read with its own stored run
// (ReadOwedHolders): the implementer's entry 1 and plan task a, implementer-2's entry 2 and plan
// task b. The plan task is the one the news-only start of that holder names, whose branch the start
// carries (the daemon's design_changes, the workflow's nameStartBranch), and the entry is the one
// the holder's claim is weighed against (RecordedClaimTakesNews, the daemon's holderTold).
//
// The fault it catches is a holder read from another claim's run of the role. The control is
// ReadOwedHolders dropping run.Claim == holder.Token from its entry selection while keeping the
// role and highest-entry checks: the implementer's holder then reads entry 2 and plan task b,
// so a's agent's news start names b's task and branch.
func TestEachOwedHolderReadsItsOwnStepsRowWhereClaimsGoByTask(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	const issue = "LEGION-803"
	own, err := claim.NewToken("legion", issue, claim.RoleImplementer)
	must(t, err)
	second, err := claim.AgentToken("legion", issue, "implementer-2")
	must(t, err)
	member := Issue{
		Key: issue, Project: "LEGION", Tree: issue, Phase: phase.Implementing, Generation: 1,
		Running: []RunningStep{
			{Task: "a", Place: TaskPlace{Kind: PlaceStep, Position: 1}, Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "implementer", RunsAsAgent: "implementer"},
			{Task: "b", Place: TaskPlace{Kind: PlaceStep, Position: 1}, Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "implementer-2", RunsAsAgent: "implementer-2"},
		},
	}
	records := owedHoldersStore{phaseRowsStore: phaseRowsStore{runs: []Run{
		storedReaderRun(t, tx, issue, StepPlace{Task: "a", Kind: PlaceStep, Place: 1}, claim.RoleImplementer, own, 1),
		storedReaderRun(t, tx, issue, StepPlace{Task: "b", Kind: PlaceStep, Place: 1}, claim.RoleImplementer, second, 2),
	}}, member: member, rows: []PhaseRow{
		{Issue: issue, Role: claim.RoleImplementer, Claim: own, StepTask: "a", StepPlace: 1, Entry: 1},
		{Issue: issue, Role: claim.RoleImplementer, Claim: second, StepTask: "b", StepPlace: 1, Entry: 2},
	}}
	keys := []ToldKey{{Issue: issue, Audience: AudienceHolder, Agent: "implementer"}, {Issue: issue, Audience: AudienceHolder, Agent: "implementer-2"}}
	holders, err := ReadOwedHolders(t.Context(), nil, records, NewNewsClaims(member, nil), keys)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []struct {
		token claim.Token
		entry int64
		task  string
	}{{own, 1, "a"}, {second, 2, "b"}} {
		holder, held := holders[keys[i]]
		if !held || holder.Token != want.token || holder.Entry != want.entry || holder.PlanTask != want.task {
			t.Errorf("the holder of %s = claim %s on entry %d of plan task %q (held %t), want claim %s on entry %d of plan task %q, its own step's row",
				keys[i].Agent, holder.Token, holder.Entry, holder.PlanTask, held, want.token, want.entry, want.task)
		}
	}
}

// Without plan rows, the holder's claim, entry and task still come from its stored run, beside an
// older report matching RunningOf's synthetic default step. The control is ReadOwedHolders
// taking the entry and task from StepRowOf(rows, holder.Role, "default", 2) instead of the holder's
// selected run: it returns the old entry 1 and task default instead of entry 7 and task a.
func TestAnOwedHolderKeepsTheRecordedWorkerAndEntryWithoutPlanRows(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	const issue = "LEGION-804"
	own, err := claim.NewToken("legion", issue, claim.RoleImplementer)
	must(t, err)
	second, err := claim.AgentToken("legion", issue, "implementer-2")
	must(t, err)
	member := Issue{Key: issue, Project: "LEGION", Tree: issue, Generation: 1, Phase: phase.Implementing,
		Running: []RunningStep{{Task: "a", Place: TaskPlace{Kind: PlaceStep, Position: 1}, Role: claim.RoleImplementer,
			Phase: phase.Implementing, Agent: "implementer-2", RunsAsAgent: "implementer-2"}}}
	records := owedHoldersStore{phaseRowsStore: phaseRowsStore{runs: []Run{
		storedReaderRun(t, tx, issue, StepPlace{Task: "a", Kind: PlaceStep, Place: 1}, claim.RoleImplementer, second, 7),
	}}, member: member, rows: []PhaseRow{
		{Issue: issue, Role: claim.RoleImplementer, Claim: own, StepTask: "default", StepPlace: 2, Entry: 1},
		{Issue: issue, Role: claim.RoleImplementer, Claim: second, StepTask: "a", StepPlace: 1, Entry: 7},
	}}
	key := ToldKey{Issue: issue, Audience: AudienceHolder, Agent: "implementer-2"}
	holders, err := ReadOwedHolders(t.Context(), nil, records, NewNewsClaims(member, nil), []ToldKey{key})
	if err != nil {
		t.Fatal(err)
	}
	holder, held := holders[key]
	if !held || holder.Token != second || holder.Entry != 7 || holder.PlanTask != "a" {
		t.Fatalf("the unplanned holder = claim %s on entry %d of plan task %q (held %t), want recorded claim %s on entry 7 of task a",
			holder.Token, holder.Entry, holder.PlanTask, held, second)
	}
}
