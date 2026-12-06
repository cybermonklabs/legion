package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// owedHoldersStore is a Store whose Phases answers rows for every issue and whose RoleRuns answers
// run for every claim it is asked of, so ReadOwedHolders reads a member the caller hands over
// whole (NewsFacts) with no database. Every other method is the embedded store's, nil here: a
// reader that calls one fails the test.
type owedHoldersStore struct {
	Store
	rows []PhaseRow
	run  RoleRun
}

func (s owedHoldersStore) Phases(context.Context, pgx.Tx, string) ([]PhaseRow, error) {
	return s.rows, nil
}

func (s owedHoldersStore) RoleRuns(_ context.Context, _ pgx.Tx, keys []RoleRunKey) (map[claim.Token]RoleRun, error) {
	runs := make(map[claim.Token]RoleRun, len(keys))
	for _, key := range keys {
		runs[key.Token()] = s.run
	}
	return runs, nil
}

// The news-only start of a member's agent names the plan task of the step its holder works, read
// from that step's own phases row, beside that step's phase (ReadOwedHolders: OwedHolder.PlanTask,
// NewsHolder.Phase), so the start holds where that step runs (Issue.HoldsStart, PhaseHolds); and it
// is queued against its role's highest entry, the entry the role's one claim was given, so that
// claim takes the news (RecordedClaimTakesNews). In a plan of two tasks, task a runs its
// implementer's step while task b's retro, started after it, raised the role's latest row. The
// agents carry the names NameAgents gives (a role's first agent the role's name, the next none),
// so both steps run on the implementer's one claim, which was given b's retro's entry; the agent
// named implementer works a's step. In a run with no plan rows the holder's step has no row of its
// own, its role keeping one row of no step, so the start names no plan task and is judged on the
// issue's standing (PhaseHoldsNamingNoTask).
//
// The fault it catches is ReadOwedHolders reading the plan task from the role's latest row, the row
// with the highest entry (latestRowOf, b's retro's row), under which the start of a plan of two tasks
// names task b at a's implementing and HoldsStart drops it, though no hold holds anything.
func TestTheNewsStartOfAHolderNamesTheTaskOfItsOwnStep(t *testing.T) {
	t.Parallel()
	steps := NameAgents(nil, []PlanStep{{Task: "a", Position: 1, Role: "implementer"}, {Task: "b", Position: 1, Role: "implementer"}}, nil)
	if steps[0].Agent != "implementer" || steps[1].Agent != "" {
		t.Fatalf("NameAgents named the implementer's steps of a and b %q and %q, want implementer and none", steps[0].Agent, steps[1].Agent)
	}
	member := func(planned bool, rows ...pods.RunningRow) Issue {
		issue := Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Phase: phase.Implementing, Generation: 3}
		issue.Running = RunningOf(issue, planned, rows)
		return issue
	}
	for _, tc := range []struct {
		name   string
		member Issue
		rows   []PhaseRow
		entry  int64
		task   string
	}{
		{name: "a plan of two tasks: a's implementer's step beside b's later retro",
			member: member(true,
				pods.RunningRow{Task: "a", Kind: PlaceStep, Position: 1, Role: "implementer", At: 1, Agent: string(steps[0].Agent)},
				pods.RunningRow{Task: "b", Kind: PlaceRetro, Role: "implementer", At: 1, Agent: string(steps[1].Agent)}),
			rows: []PhaseRow{
				{Role: claim.RoleImplementer, StepTask: "b", StepPlace: 1, Entry: 1},
				{Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, Entry: 2},
				{Role: claim.RoleImplementer, StepTask: "b", StepPlace: 0, Entry: 3},
			},
			entry: 3, task: "a"},
		{name: "a run with no plan rows",
			member: member(false),
			rows:   []PhaseRow{{Role: claim.RoleImplementer, Entry: 4}},
			entry:  4, task: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			records := owedHoldersStore{rows: tc.rows, run: RoleRun{Claim: &RoleClaim{State: supervise.StateIdle, GivenEntry: tc.entry}}}
			key := ToldKey{Issue: tc.member.Key, Audience: AudienceHolder, Agent: claim.Agent(claim.RoleImplementer)}
			holders, err := ReadOwedHolders(context.Background(), nil, records, NewNewsClaims(tc.member, &NewsFacts{Members: []Issue{tc.member}}), []ToldKey{key})
			if err != nil {
				t.Fatalf("ReadOwedHolders: %v", err)
			}
			holder, held := holders[key]
			if !held || holder.Role != claim.RoleImplementer || holder.Phase != phase.Implementing {
				t.Fatalf("the holder of the implementer agent's news = %+v (held %t), want the implementer's claim at implementing", holder, held)
			}
			if holder.PlanTask.String() != tc.task || holder.Entry != tc.entry {
				t.Errorf("the holder's start names plan task %q at entry %d, want plan task %q, its own step's, at entry %d, its role's highest",
					holder.PlanTask, holder.Entry, tc.task, tc.entry)
			}
			if !RecordedClaimTakesNews(holder.Run.Claim, holder.Entry) {
				t.Errorf("the implementer's claim, given entry %d, takes no news-only start at entry %d", tc.entry, holder.Entry)
			}
			// The start settleNews queues for the holder, as the outbox's fence and the supervisor's
			// judge read it.
			start := SuperviseRequest{Op: "start", Tree: tc.member.Tree, Role: holder.Role, Generation: tc.member.Generation, News: true,
				Phase: holder.Phase, PlanTask: holder.PlanTask.String()}
			if !tc.member.HoldsStart(start) {
				t.Errorf("HoldsStart of the news start of %s for plan task %q = false, want true: no hold holds the holder's step", start.Phase, start.PlanTask)
			}
			if task, named := TaskOf(start.PlanTask); named && !PhaseHolds(&tc.member, start.Phase, task, start.Generation) {
				t.Errorf("PhaseHolds of the news start of %s for task %s on run %d = false, want true", start.Phase, task, start.Generation)
			}
		})
	}
}
