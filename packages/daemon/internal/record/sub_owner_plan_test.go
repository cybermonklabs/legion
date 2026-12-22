package record

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The ordinary task still round-trips when the writer or a carry drops the
// group/part metadata; reading the group and the part detects that loss.
func TestSubOwnerPlanRowsRoundTripAndCarry(t *testing.T) {
	t.Parallel()
	ctx, records, st := context.Background(), NewStore(), migratedStore(t)
	issue := issueFixture("LEGION-515")
	gen := issue.Generation
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		tasks := []PlanTask{{Task: "g", Owner: "builder"}, {Task: "p", PartOf: "g"}}
		write := func(n int) {
			for i := range tasks {
				tasks[i].Issue, tasks[i].Generation, tasks[i].PlanVersion, tasks[i].State = issue.Key, gen, n, TaskWaiting
			}
			v := PlanVersion{Issue: issue.Key, Generation: gen, Version: n, Source: PlanSourceOwner,
				ArtifactID: planAuthor, GivenBy: planOwner, GivenAt: planGivenAt, PartsOnly: n == 2}
			putPlan(t, tx, v, tasks, nil)
		}
		write(1)
		first, err := records.Plan(ctx, tx, issue.Key, gen)
		must(t, err)
		if merging := first.MergingTasks(); !slices.Equal(merging, []string{"g"}) {
			t.Errorf("the unbound version merges %q; want g", merging)
		}
		tasks[0].Owner = "lead"
		write(2)
		must(t, records.CarryPlan(ctx, tx, issue.Key, gen, gen+1, false))
		must(t, records.CarryPlan(ctx, tx, issue.Key, gen, gen+2, true))
		for _, g := range []uint64{gen, gen + 1, gen + 2} {
			stored, err := records.Plan(ctx, tx, issue.Key, g)
			must(t, err)
			if stored == nil || stored.Version.Version != 2 || len(stored.Tasks) != 2 {
				t.Fatalf("generation %d = %+v, want the complete version 2", g, stored)
			}
			if got := stored.Sinks(); !slices.Equal(got, []string{"g"}) {
				t.Errorf("generation %d sinks = %v, want only g", g, got)
			}
			if got := stored.MergingTasks(); len(got) != 0 {
				t.Errorf("generation %d implicitly merges %q; parts-only plan must merge through its parent", g, got)
			}
			if got, held := SinksHold(issue, stored); held {
				t.Errorf("generation %d held for the parts-only plan: %v", g, got)
			}
			if !stored.PartsOnly || stored.Tasks[0].Owner != "lead" || stored.Tasks[1].PartOf != "g" {
				t.Errorf("generation %d reads parts-only %t, owner %q, part_of %q; want true, lead and g",
					g, stored.PartsOnly, stored.Tasks[0].Owner, stored.Tasks[1].PartOf)
			}
		}
		plans, err := records.PlansOf(ctx, tx, []string{issue.Key})
		must(t, err)
		if got := plans[issue.Key]; got == nil || !got.PartsOnly || len(got.Tasks) != 2 || got.Tasks[0].Owner != "lead" || got.Tasks[1].PartOf != "g" {
			t.Errorf("batched plan read lost its ownership or merge context: %+v", got)
		}
	})
}

// Another issue's sub-owner must not keep the version for this issue. The
// previous owner check rejects both givers instead of keeping the local giver.
func TestAGiverOnTheIssuesSubOwnerClaimKeepsItsPlan(t *testing.T) {
	t.Parallel()
	ctx, records, st := context.Background(), NewStore(), migratedStore(t)
	issue := issueFixture("LEGION-515")
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		for _, tc := range []struct {
			giver claim.Token
			ours  bool
		}{
			{"legion-legion-legion-516-sub-owner-2", false},
			{"legion-other-legion-515-sub-owner-2", false},
			{"legion-legion-legion-515-sub-owner-2", true},
		} {
			v := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Source: PlanSourceOwner, GivenBy: tc.giver}
			ours, err := GivenByOwner(ctx, records, tx, v, issue)
			must(t, err)
			earlier, err := GivenByEarlierOwners(ctx, records, tx, v, issue)
			must(t, err)
			if ours != tc.ours || earlier == tc.ours {
				t.Errorf("giver %s: current owner %t, earlier owner %t; want current owner %t", tc.giver, ours, earlier, tc.ours)
			}
		}
	})
}

// The first free name goes to the new task, not to a renamed old task. A
// stand-in run using the first name also exposes the old role-only token rule.
func TestSubOwnerStandInsKeepDistinctClaimsAcrossVersions(t *testing.T) {
	t.Parallel()
	const issue, project = "LEGION-515", "legion"
	const role = "sub-owner"
	base := []PlanStep{{Task: "g", Position: 1, Role: role}, {Task: "h", Position: 1, Role: role}}
	stored := NameAgents(nil, nil, nil, base)
	for _, step := range NameAgents(stored, nil, nil, append(base, PlanStep{Task: "a", Position: 1, Role: role})) {
		want := map[string]claim.Agent{"g": "sub-owner", "h": "sub-owner-2", "a": "sub-owner-3"}[step.Task]
		got, err := StepRunClaim(project, issue, PlaceRole(PlaceStep, step), step, true)
		if step.Agent != want || err != nil || got != claim.Token("legion-legion-legion-515-"+string(want)) {
			t.Errorf("task %s named %q, claim %q, %v; want slot %q and its claim", step.Task, step.Agent, got, err, want)
		}
	}
}

// Using only the issue's architect token gives all three acceptance steps to
// one agent; a plain task controls that the architect route still works.
func TestAcceptanceRunsOnTheTasksOwnerClaim(t *testing.T) {
	t.Parallel()
	ctx, records, st := context.Background(), NewStore(), migratedStore(t)
	issue := issueFixture("LEGION-515")
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		var tasks []PlanTask
		var steps []PlanStep
		for _, task := range []PlanTask{{Task: "g", Owner: "builder"}, {Task: "p", PartOf: "g"}, {Task: "ordinary"}} {
			task.Issue, task.Generation, task.PlanVersion, task.State = issue.Key, issue.Generation, 1, TaskWaiting
			tasks = append(tasks, task)
			step := PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task.Task, Position: 1}
			if task.Task == "g" {
				standIn := step
				standIn.Role = "sub-owner"
				steps = append(steps, standIn)
				step.Position++
			}
			step.Role, step.AgentKey = "acceptance", "owner"
			steps = append(steps, step)
		}
		v := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, Source: PlanSourceOwner,
			ArtifactID: planAuthor, GivenBy: planOwner, GivenAt: planGivenAt}
		putPlan(t, tx, v, tasks, NameAgents(nil, nil, nil, steps))
		stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
		must(t, err)
		for _, tc := range []struct {
			task string
			role claim.Role
		}{{"g", claim.RoleSubOwner}, {"p", claim.RoleSubOwner}, {"ordinary", claim.RoleArchitect}} {
			want := claim.Token("legion-legion-legion-515-" + string(tc.role))
			got, err := TaskOwnerClaim(issue.Project, issue, stored, tc.task)
			if err != nil || got != want {
				t.Errorf("owner of %s = %q, %v; want %q", tc.task, got, err, want)
			}
			line := stored.Steps[tc.task]
			acceptance := line[len(line)-1]
			role := PlaceRole(PlaceStep, acceptance)
			actual, err := StepRunClaim(issue.Project, issue.Key, role, acceptance, true)
			if role != tc.role || actual != want || err != nil {
				t.Errorf("%s's acceptance runs as %q on %q, %v; want %q on %q", tc.task, role, actual, err, tc.role, want)
			}
		}
	})
}

// An acceptance-only task with no work must not merge. Adding a part or a
// bound child supplies work without inventing an implementation step.
func TestSubOwnerWorkMergesButAnAcceptanceOnlyTaskDoesNot(t *testing.T) {
	t.Parallel()
	acceptance := PlanStep{Role: "acceptance", AgentKey: "owner"}
	p := StoredPlan{Tasks: []PlanTask{{Task: "group"}}, Steps: map[string][]PlanStep{"group": {acceptance}}}
	if ids := p.MergingTasks(); len(ids) != 0 || p.MergesTask("group") {
		t.Errorf("an acceptance alone merges as %q", ids)
	}
	p.Tasks[0].Owner = "builder"
	p.Steps["group"] = []PlanStep{{Role: "sub-owner"}, acceptance}
	p.Tasks = append(p.Tasks, PlanTask{Task: "part", PartOf: "group"})
	if ids := p.MergingTasks(); !slices.Equal(ids, []string{"group"}) || !p.MergesTask("group") || p.MergesTask("part") {
		t.Errorf("the group with a part merges as %q; want group only", ids)
	}
	p.Tasks = p.Tasks[:1]
	p.Steps["group"] = []PlanStep{acceptance}
	p.SubWorkflowInputs = map[string]map[string]string{"group": nil}
	if ids := p.MergingTasks(); !slices.Equal(ids, []string{"group"}) || !p.MergesTask("group") {
		t.Errorf("the bound child supplies no merge work: %q", ids)
	}
}
