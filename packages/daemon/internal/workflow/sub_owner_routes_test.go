package workflow

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Reading the held line as authored falsely changes the inline group and the bound reference
// whenever a different task changes. The control changes a part and checks it remains visible.
func TestHeldSubOwnerPlanComparesTheDocumentNotItsSyntheticSteps(t *testing.T) {
	t.Parallel()
	previous := plan.Plan{ArtifactID: "plan", Version: 1, Tasks: []plan.Task{
		{ID: "group", Owner: "architect", Steps: []plan.Step{{Role: "acceptance", Key: "owner"}}},
		{ID: "part", PartOf: "group", Steps: []plan.Step{{Role: "tester"}}},
		{ID: "reference", IssueRef: "dispatch://LEGION-12"},
	}}
	stored := &record.StoredPlan{
		Version: record.PlanVersion{ArtifactID: previous.ArtifactID, Version: previous.Version, Source: record.PlanSourceOwner},
		Tasks:   []record.PlanTask{{Task: "group", Owner: "architect"}, {Task: "part", PartOf: "group"}, {Task: "reference", Owner: "architect"}},
		Steps: map[string][]record.PlanStep{
			"group": {{Role: "sub-owner"}, {Role: "acceptance", AgentKey: "owner"}},
			"part":  {{Role: "tester"}},
		},
	}
	next := previous
	next.Version++
	next.Tasks = slices.Clone(previous.Tasks)
	next.Tasks[1].Text = "Changed part."
	_, diff := plan.CompareTasks(heldPlan(stored, intake.HeldPlanOf(previous)), next, nil)
	if !slices.Equal(diff.Changed, []string{"part"}) {
		t.Errorf("changed tasks = %v; want only the edited part", diff.Changed)
	}
}

// Publishing only steps and needs loses the identity of the group and its parts.
// The unrelated ordinary task must still omit owner and part_of.
func TestThePublishedPlanIdentifiesItsInlineGroupAndPart(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-12", Generation: 1}
	stored := &record.StoredPlan{Tasks: []record.PlanTask{
		{Task: "group", Owner: "architect"},
		{Task: "ordinary"},
		{Task: "part", PartOf: "group"},
	}}
	node := planNode(issue, []Walk{{Task: "group"}, {Task: "ordinary"}, {Task: "part"}}, stored)
	for i, want := range []string{`"owner":"architect"`, "", `"part_of":"group"`} {
		encoded, err := json.Marshal(node.Tasks[i])
		if err != nil {
			t.Fatal(err)
		}
		got := string(encoded)
		if want == "" {
			if strings.Contains(got, `"owner"`) || strings.Contains(got, `"part_of"`) {
				t.Errorf("ordinary task carries ownership metadata: %s", got)
			}
		} else if !strings.Contains(got, want) {
			t.Errorf("published task = %s; want %s", got, want)
		}
	}
}

// The issue architect must not take the inline group's acceptance or retro.
// A task with no delegated owner on the same issue must still use the architect.
func TestDelegatedAcceptanceAndRetroUseTheTaskOwner(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot("admitted", "todo")
	issue := rig.issue(waitRoot)
	stored := &record.StoredPlan{
		Tasks: []record.PlanTask{
			{Task: "group", Owner: "architect", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 3}},
			{Task: "ordinary", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		},
		Steps: map[string][]record.PlanStep{
			"group": {{Role: "sub-owner", Agent: "sub-owner-2", Position: 1},
				{Role: "implementer", Type: "implementation", Position: 2},
				{Role: "acceptance", AgentKey: "owner", OwnerAgent: "sub-owner-2", Position: 3}},
			"ordinary": {{Role: "acceptance", AgentKey: "owner", Position: 1}},
		},
	}
	delegated, _ := scopeOn(issue, stored, "group")
	ordinary, _ := scopeOn(issue, stored, "ordinary")
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		for _, tc := range []struct {
			scope TaskScope
			at    phase.Phase
			want  string
		}{
			{ordinary, phase.Accepting, "-architect"},
			{delegated, phase.Accepting, "-sub-owner-2"},
			{delegated, phase.Retro, "-sub-owner-2"},
		} {
			got, err := rig.engine.startAgent(t.Context(), tx, tc.scope, tc.at)
			if err != nil || !strings.HasSuffix(string(got), tc.want) {
				t.Errorf("%s at %s is owned by %s, %v; want claim ending in %s", tc.scope.walk.Task, tc.at, got, err, tc.want)
			}
		}
		return nil
	})
}
