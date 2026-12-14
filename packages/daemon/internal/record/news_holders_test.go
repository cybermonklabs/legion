package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// countedPlanReads is a Store of one issue's phases rows (rows) and plan (stored) that counts each
// read of the plan (reads). It answers those two reads alone.
type countedPlanReads struct {
	Store
	rows   []PhaseRow
	stored *StoredPlan
	reads  int
}

// Phases answers the issue's phases rows, whatever issue is asked.
func (s *countedPlanReads) Phases(context.Context, pgx.Tx, string) ([]PhaseRow, error) {
	return s.rows, nil
}

// Plan counts the read and answers the issue's plan, whatever issue and generation are asked.
func (s *countedPlanReads) Plan(context.Context, pgx.Tx, string, uint64) (*StoredPlan, error) {
	s.reads++
	return s.stored, nil
}

// A step whose own row stands reads no plan, whatever its role: the holder of its news
// (PhaseHolder) and the row of its start (StepRowOfClaim) take its claim and its entry from that
// row, at the step's own place (RunningStep.At), as the read of the running steps gives it
// (RunningOf). Here that is the checker's step 2 of `implementer checker`, a role the deployment
// defines, which runs as step, so phase.RoleFor names no role of its phase; and the reviewer's
// step 3 of `implementer tester reviewer`, joined to the tester's, which stands at the tester's
// place 2 in testing. Each row names a claim of its own that overrides the plan's, and each reader
// takes it. The control: where the checker's own row does not stand, its holder is the claim of
// its plan step, which the plan is read once for.
//
// The fault it catches is a plan read for every step whose role is not the role of its phase (its
// control: stepWorker as it stood before RunningStep.At, which read the plan whenever the step's
// role was not phase.RoleFor of its phase, and so for every step of a role the deployment defines
// and every later step of a join).
func TestAStepWhoseOwnRowStandsReadsNoPlan(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	token := func(agent claim.Agent) claim.Token {
		t.Helper()
		token, err := claim.AgentToken(project, key, agent)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	planOf := func(steps ...PlanStep) *StoredPlan {
		for i := range steps {
			steps[i].Issue, steps[i].Generation, steps[i].Task, steps[i].Position = key, 1, "a", i+1
		}
		return &StoredPlan{Steps: map[string][]PlanStep{"a": steps}}
	}
	memberAt := func(p phase.Phase, rows ...pods.RunningRow) Issue {
		issue := Issue{Key: key, Project: "LEGION", Phase: p, Generation: 1}
		issue.Running = RunningOf(issue, true, rows)
		return issue
	}

	checkerPlan := planOf(PlanStep{Role: "implementer", Agent: "implementer"}, PlanStep{Role: "checker", Agent: "checker-2"})
	if agent := checkerPlan.Steps["a"][1].RunsAsAgent(); agent != "checker-2" {
		t.Fatalf("the checker's plan step runs as %s, want checker-2, a claim apart from the role's own: the case's premise", agent)
	}
	checking := memberAt(phase.Step, pods.RunningRow{Task: "a", Kind: PlaceStep, Position: 2, Role: "checker", Agent: "checker-2", At: 2, Lead: "checker"})
	joinedPlan := planOf(PlanStep{Role: "implementer", Agent: "implementer"}, PlanStep{Role: "tester", Agent: "tester"},
		PlanStep{Role: "reviewer", Agent: "reviewer", Together: true})
	joined := memberAt(phase.Testing,
		pods.RunningRow{Task: "a", Kind: PlaceStep, Position: 2, Role: "tester", Agent: "tester", At: 2, Lead: "tester"},
		pods.RunningRow{Task: "a", Kind: PlaceStep, Position: 2, Role: "reviewer", Agent: "reviewer", At: 3, Lead: "tester"})
	if len(joined.Running) != 2 || joined.Running[1].Place.Position != 2 || joined.Running[1].At.Position != 3 || joined.Running[1].Phase != phase.Testing {
		t.Fatalf("the join reads the running steps %+v, want the reviewer's at the tester's place 2 in testing and at its own place 3: the case's premise",
			joined.Running)
	}
	ownChecker, ownReviewer := token("checker-7"), token("reviewer-7")

	for _, tc := range []struct {
		name   string
		member Issue
		stored *StoredPlan
		rows   []PhaseRow
		agent  claim.Agent
		role   claim.Role
		token  claim.Token
		entry  int64
		reads  int
	}{
		{name: "a step of a role the deployment defines whose own row stands", member: checking, stored: checkerPlan,
			rows:  []PhaseRow{{Issue: key, Role: "checker", StepTask: "a", StepPlace: 2, Claim: ownChecker, Entry: 4}},
			agent: "checker-2", role: "checker", token: ownChecker, entry: 4},
		{name: "a later step of a join whose own row stands", member: joined, stored: joinedPlan,
			rows: []PhaseRow{
				{Issue: key, Role: claim.RoleTester, StepTask: "a", StepPlace: 2, Claim: token("tester"), Entry: 2},
				{Issue: key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 3, Claim: ownReviewer, Entry: 3},
			},
			agent: "reviewer", role: claim.RoleReviewer, token: ownReviewer, entry: 3},
		{name: "the control: a step of a role the deployment defines whose own row does not stand", member: checking, stored: checkerPlan,
			rows:  []PhaseRow{{Issue: key, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, Claim: token("implementer"), Entry: 1}},
			agent: "checker-2", role: "checker", token: token("checker-2"), reads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			holders := &countedPlanReads{rows: tc.rows, stored: tc.stored}
			holder, held, err := PhaseHolder(t.Context(), nil, NewNewsClaims(tc.member, nil), holders, tc.member, tc.agent)
			if err != nil || !held || holder.Role != tc.role || holder.Token != tc.token || holder.entry != tc.entry || holder.planTask != "a" {
				t.Fatalf("the holder of %s = %+v (held %t, %v), want claim %s at entry %d of task a", tc.agent, holder, held, err, tc.token, tc.entry)
			}
			if holders.reads != tc.reads {
				t.Fatalf("the holder of %s read the plan %d times, want %d", tc.agent, holders.reads, tc.reads)
			}
			starts := &countedPlanReads{rows: tc.rows, stored: tc.stored}
			row, err := StepRowOfClaim(t.Context(), nil, starts, project, tc.member, tc.role, "a", tc.token)
			if err != nil || row.Entry != tc.entry {
				t.Fatalf("the start of %s on claim %s reads entry %d (%v), want %d", tc.role, tc.token, row.Entry, err, tc.entry)
			}
			if starts.reads != tc.reads {
				t.Fatalf("the start of %s on claim %s read the plan %d times, want %d", tc.role, tc.token, starts.reads, tc.reads)
			}
		})
	}
}
