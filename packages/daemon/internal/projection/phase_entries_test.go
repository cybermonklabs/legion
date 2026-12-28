package projection

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func TestProjectShowsThePhaseEntryAndTheEntryTheRoleWasGiven(t *testing.T) {
	const project = "LEGION"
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
		{Token: realToken("LEGION-30", claim.RoleTester), Issue: "LEGION-30", Role: claim.RoleTester, State: supervise.StateQueued,
			Session: "ses_tester_30", GivenEntry: 2},
		{Token: realToken("LEGION-40", claim.RoleReviewer), Issue: "LEGION-40", Role: claim.RoleReviewer, State: supervise.StateQueued,
			Session: "ses_reviewer_40", GivenEntry: 1},
		{Token: realToken("LEGION-60", claim.RoleImplementer), Issue: "LEGION-60", Role: claim.RoleImplementer, State: supervise.StateQueued,
			Session: "ses_implementer_60", GivenEntry: 5},
		{Token: realToken("LEGION-70", "checker"), Issue: "LEGION-70", Role: "checker", State: supervise.StateIdle,
			Session: "ses_checker_70", GivenEntry: 1},
	}

	got, err := Project(context.Background(), Inputs{Store: store, Project: project, Claims: claims, Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	for key, want := range map[string]api.Issue{
		"LEGION-20": {PhaseEntry: 4, GivenEntry: 4},
		"LEGION-30": {PhaseEntry: 3, GivenEntry: 2},
		"LEGION-40": {PhaseEntry: 2, GivenEntry: 1},
		"LEGION-50": {PhaseEntry: 1, GivenEntry: 0},
		"LEGION-60": {PhaseEntry: 0, GivenEntry: 0},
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

func runningStep(issue record.Issue, task string, place int, role claim.Role) record.Issue {
	issue.Running = []record.RunningStep{{Task: task, Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}, Role: role, Phase: issue.Phase}}
	return issue
}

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
		architect("LEGION-70", 1, taken, nil),
		architect("LEGION-80", 1, supervise.EntryHandshake{Entry: 1, Generation: 2, QueuedAt: queued},
			&supervise.Delivery{ID: "d-80", Entry: 1, Generation: 2, QueuedAt: queued}),
		architect("LEGION-90", 1, taken, &supervise.Delivery{ID: "d-90", Generation: 2, QueuedAt: confirmed}),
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

func sameInstant(got, want *time.Time) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return got.Equal(*want)
}

func TestARootCarriesItsArchitectHandshakeOfThisRunInEveryPhase(t *testing.T) {
	const project = "LEGION"
	architectQueued, architectConfirmed := projectedAt.Add(-40*time.Minute), projectedAt.Add(-39*time.Minute)
	plannerQueued, plannerConfirmed := projectedAt.Add(-10*time.Minute), projectedAt.Add(-9*time.Minute)
	implementerQueued, implementerConfirmed := projectedAt.Add(-5*time.Minute), projectedAt.Add(-4*time.Minute)
	issue := func(key, tree string, p phase.Phase, generation uint64) record.Issue {
		return record.Issue{Key: key, Project: project, Tree: tree, Phase: p, Generation: generation, Status: "in_progress",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Rank: key}
	}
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
		runs: storedRuns(t,
			startedRun{key: "LEGION-72", generation: 2, task: "a", line: []claim.Role{claim.RolePlanner, claim.RoleImplementer}, place: 1,
				token: realToken("LEGION-72", claim.RolePlanner), entry: 1},
			startedRun{key: "LEGION-74", generation: 2, task: "a", line: []claim.Role{claim.RolePlanner, claim.RoleImplementer}, place: 1,
				token: realToken("LEGION-74", claim.RolePlanner), entry: 1},
			startedRun{key: "LEGION-90", generation: 2, task: "a", line: []claim.Role{claim.RolePlanner, claim.RoleImplementer}, place: 2,
				token: realToken("LEGION-90", claim.RoleImplementer), entry: 2, ended: true},
			startedRun{key: "LEGION-100", generation: 2, task: "a", line: []claim.Role{claim.RolePlanner, claim.RoleImplementer}, place: 2,
				token: realToken("LEGION-100", claim.RoleImplementer), entry: 2},
			startedRun{key: "LEGION-110", generation: 2, task: "a", line: []claim.Role{claim.RolePlanner, claim.RoleImplementer}, place: 2,
				token: realToken("LEGION-110", claim.RoleImplementer), entry: 1},
		),
	}
	got, err := Project(context.Background(), Inputs{Store: store, Project: project, Claims: []supervise.Claim{
		held("LEGION-70", claim.RoleArchitect, 1, architects(1, 2)),
		held("LEGION-71", claim.RoleArchitect, 2, architects(2, 2)),
		held("LEGION-72", claim.RoleArchitect, 1, architects(1, 2)),
		held("LEGION-72", claim.RolePlanner, 1, planners),
		held("LEGION-73", claim.RoleArchitect, 1, architects(1, 2)),
		held("LEGION-74", claim.RoleArchitect, 1, supervise.EntryHandshake{}),
		held("LEGION-74", claim.RolePlanner, 1, planners),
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

func realToken(key string, role claim.Role) claim.Token {
	token, err := claim.NewToken("legion", key, role)
	if err != nil {
		panic(err)
	}
	return token
}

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
		selected.entries, err = records.ProjectionEntryRuns(ctx, tx, keys)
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

func stepType(role claim.Role) plan.Type {
	if def, builtin := record.BuiltinDeployment.Roles[string(role)]; builtin {
		return def.Type
	}
	return plan.TypeReview
}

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
		{Token: realToken("LEGION-20", claim.RoleTester), Issue: "LEGION-20", Role: claim.RoleTester, State: supervise.StateQueued,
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
