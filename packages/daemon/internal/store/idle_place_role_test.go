package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheIdleViewAndTheIssueReadOnePlaceRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		words string
		types []plan.Type
	}{
		{"implementer tester", []plan.Type{plan.TypeImplementation, plan.TypeTesting}},
		{"implementer:x reviewer implementer:y", []plan.Type{plan.TypeImplementation, plan.TypeReview, plan.TypeImplementation}},
		{"tester", []plan.Type{plan.TypeTesting}},
		{"implementer:owner reviewer", []plan.Type{plan.TypeImplementation, plan.TypeReview}},
		{"implementer reviewer implementer:owner", []plan.Type{plan.TypeImplementation, plan.TypeReview, plan.TypeImplementation}},
		{"coder checker", []plan.Type{plan.TypeImplementation, plan.TypeTesting}},
		{"implementer reviewer acceptance", []plan.Type{plan.TypeImplementation, plan.TypeReview, plan.TypeReview}},
	} {
		t.Run(tc.words, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			openRunningTree(t, st)
			records := record.NewStore()
			var issue *record.Issue
			var steps []record.PlanStep
			if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				issue, err = records.Issue(ctx, tx, rootIssue)
				if err != nil || issue == nil {
					return err
				}
				if err := records.DeletePlan(ctx, tx, rootIssue, issue.Generation); err != nil {
					return err
				}
				v := record.PlanVersion{Issue: rootIssue, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
					GivenBy: claim.Token("legion-legion-legion-208-architect"), GivenAt: time.Date(2026, 11, 17, 18, 0, 0, 0, time.UTC)}
				task := record.PlanTask{Issue: rootIssue, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
				for i, word := range strings.Fields(tc.words) {
					role, key, _ := strings.Cut(word, ":")
					steps = append(steps, record.PlanStep{Issue: rootIssue, Generation: issue.Generation, Task: "a", Position: i + 1, Role: role, AgentKey: key, Type: tc.types[i]})
				}
				steps = record.NameAgents(nil, nil, nil, steps)
				return records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps)
			}); err != nil || issue == nil {
				t.Fatalf("seed plan: %v, issue %+v", err, issue)
			}
			places := []record.TaskPlace{{Kind: record.PlaceRetro}}
			for i := range tc.types {
				places = append(places, record.ReportedPlace(i+1))
			}
			for _, place := range places {
				var read *record.Issue
				if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					id := storedTaskID(t, tx, records, rootIssue, issue.Generation, "a")
					if err := records.MoveTask(ctx, tx, id, place, record.TaskRunning); err != nil {
						return err
					}
					var err error
					read, err = records.Issue(ctx, tx, rootIssue)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				view := idleViewOf(t, st, rootIssue)
				viewed := record.IssueStanding(view.Issue, view.StepStanding).Running
				if read == nil || !view.Found || len(viewed) != 1 || !reflect.DeepEqual(viewed, read.Running) {
					t.Fatalf("%s at %+v: idle %+v, issue %+v", tc.words, place, viewed, read)
				}
				if want := record.PlaceRoleAt(steps, place); viewed[0].Role != want {
					t.Fatalf("%s at %+v reads %s, want %s", tc.words, place, viewed[0].Role, want)
				}
			}
		})
	}
}
