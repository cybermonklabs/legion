package workflowcore_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// completionsOf is each row of rows that holds a completion, a handoff Commit or a handoff Record,
// and, of those, each whose Completed is not above 0.
func completionsOf(rows []workflow.Row) (held, uncompleted []workflow.Row) {
	for _, row := range rows {
		if row.Commit == "" && row.Record == "" {
			continue
		}
		held = append(held, row)
		if row.Completed <= 0 {
			uncompleted = append(uncompleted, row)
		}
	}
	return held, uncompleted
}

// Every row the loader keeps that holds a completion is completed. The core writes a row's handoff
// commit, its handoff record and its completion time together (Core.saveRows, clockOf), and the
// loader reads that time back as the row's Completed (rowAt, TimeOf). The planner's completion
// goes through the route's handler inside its fact (intake.ApplyFact, Completion), so the core
// writes the row itself, and the state a new adapter loads holds that row, with no row whose
// completion has a Completed of 0.
//
// The check can fail: a row that holds a handoff commit or a handoff record beside the column's
// zero completion time, the default migration 0026 gave the rows it found, loads with Completed 0,
// and the same check reports each such row and not the planner's.
func TestEveryLoadedRowWithACompletionIsCompleted(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	fact := intake.HandoffComplete{Issue: issueKey, Role: claim.RolePlanner, Claim: claim.Token(report.Claim), Task: report.Task,
		Generation: 7, Serving: 7, Entry: report.Entry, Commit: report.Commit, Summary: report.Summary, HandoffRecord: report.Record,
		HandoffVersion: int(report.Version), Report: report.Body, Session: report.Session, Received: epoch}
	result, err := intake.ApplyFact(t.Context(), r.facts, "api", report.Key, fact, workflowcore.Completion(r.runner(), report.Key))
	if err != nil {
		t.Fatal(err)
	}
	if result.Refusal != nil {
		t.Fatalf("the planner's completion was refused: %+v", *result.Refusal)
	}
	if n := r.count(`select count(*) from phases where issue = $1 and role = 'planner' and handoff_commit = 'c1' and handoff_record = 'rec-plan'`,
		issueKey); n != 1 {
		t.Fatalf("planner rows holding the completion's commit and record = %d, want the one the core wrote", n)
	}
	loaded := r.load(workflow.Event{}).Rows
	held, uncompleted := completionsOf(loaded)
	if !slices.ContainsFunc(held, func(row workflow.Row) bool {
		return row.Role == string(claim.RolePlanner) && row.Commit == "c1" && row.Record == "rec-plan"
	}) {
		t.Fatalf("the loaded rows holding a completion are %+v of %+v, want the planner's among them: the check read no row the core wrote", held, loaded)
	}
	if len(uncompleted) != 0 {
		t.Fatalf("loaded rows holding a completion with Completed not above 0: %+v", uncompleted)
	}

	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleTester, Claim: "legion-legion-legion-208-tester",
			StepTask: "default", StepPlace: 3, HandoffCommit: "c0"}); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer",
			StepTask: "default", StepPlace: 4, HandoffRecord: "rec-review-0"})
	})
	if n := r.count(`select count(*) from phases where issue = $1 and role in ('tester', 'reviewer') and completed_at = '0001-01-01 00:00:00+00'`,
		issueKey); n != 2 {
		t.Fatalf("tester and reviewer rows at the zero completion time = %d, want the 2 written", n)
	}
	loaded = r.load(workflow.Event{}).Rows
	_, uncompleted = completionsOf(loaded)
	var found []string
	for _, row := range uncompleted {
		found = append(found, fmt.Sprintf("%s/%d/%s", row.Task, row.Place, row.Role))
	}
	if want := []string{"default/3/tester", "default/4/reviewer"}; !slices.Equal(found, want) {
		t.Fatalf("the check reports %v of the loaded rows %+v, want %v: the tester's commit and the reviewer's record, each without a time", found, loaded, want)
	}
}
