package projection

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func (projectionStore) GoalChecks(context.Context, pgx.Tx, string) (map[string]record.GoalCheck, error) {
	return nil, nil
}

type goalProjectionStore struct {
	projectionStore
	goals map[string]record.GoalCheck
	reads []string
}

func (s *goalProjectionStore) GoalChecks(_ context.Context, _ pgx.Tx, project string) (map[string]record.GoalCheck, error) {
	s.reads = append(s.reads, project)
	return s.goals, nil
}

func TestProjectShowsGoalsOnlyForCurrentRootsOfARunningProject(t *testing.T) {
	const root, child, nextChange, other = "LEGION-800", "LEGION-801", "LEGION-802", "LEGION-803"
	opened, next := projectedAt.Add(-15*time.Minute), projectedAt.Add(45*time.Minute)
	wantGoal := api.GoalView{OpenedAt: opened, NextCheckAt: next}
	for _, tc := range []struct {
		name   string
		paused bool
	}{
		{"running", false},
		{"paused", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newGeneration := lineIssue(nextChange, nextChange, "in_progress", phase.Implementing, "C")
			newGeneration.Generation++
			store := &goalProjectionStore{
				projectionStore: projectionStore{issues: []record.Issue{
					lineIssue(root, root, "in_progress", phase.Implementing, "A"),
					lineIssue(child, root, "in_progress", phase.Implementing, "B"),
					newGeneration,
					lineIssue(other, other, "in_progress", phase.Implementing, "D"),
				}},
				goals: map[string]record.GoalCheck{
					root:       {Issue: root, Generation: 1, OpenedAt: opened, DueAt: next},
					child:      {Issue: child, Generation: 1, OpenedAt: opened, DueAt: next},
					nextChange: {Issue: nextChange, Generation: 1, OpenedAt: opened, DueAt: next},
				},
			}
			state, err := Project(t.Context(), Inputs{Store: store, Project: "LEGION", Now: projectedAt, Paused: tc.paused})
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{root, child, nextChange, other} {
				issue, shown := state.Issues[key]
				if !shown {
					t.Fatalf("projected state lacks %s", key)
				}
				if (key == root || key == nextChange) && !tc.paused {
					if issue.Goal == nil || *issue.Goal != wantGoal {
						t.Errorf("%s goal = %+v, want %+v", key, issue.Goal, wantGoal)
					}
				} else if issue.Goal != nil {
					t.Errorf("%s goal = %+v, want none", key, issue.Goal)
				}
			}
			if !tc.paused && (len(store.reads) != 1 || store.reads[0] != "LEGION") {
				t.Errorf("goal reads = %v, want one read for LEGION", store.reads)
			}
			if tc.paused && len(store.reads) != 0 {
				t.Errorf("goal reads during pause = %v, want none", store.reads)
			}
		})
	}
}
