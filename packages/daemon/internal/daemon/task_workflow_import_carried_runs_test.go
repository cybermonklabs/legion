package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type carriedRunRow struct {
	generation uint64
	place      int
	starts     int64
	state      string
}

// The release before kept no mark of a carry, so the import reads it from the rows: a run of an
// earlier generation stands for a step of the imported generation only where its task stood
// running a step at the run's place or past it in the run's generation, runs a step past that place
// now, and no later generation ran that place. Where all three hold, as after a carry at the review,
// the import takes the run and its pass, and the review attests it. Each other case breaks one of
// the three and keeps the rest, and the import holds no attempt of the run: a task that had gone
// back before the run's place, a task that stands at the place and not past it, and a generation
// that was not carried and ran the place again with a run of its own before it went past it.
func TestTaskWorkflowImportTakesAnEarlierGenerationsRunOnlyWhereItsIssueCarriedIt(t *testing.T) {
	t.Parallel()
	const (
		issue    = "TRCA4417-1"
		importID = "6d1f0b5e-8c2a-4f37-9b41-3e7a2c9d0f16"
		head     = "5555555555555555555555555555555555555555"
	)
	roles := []string{"implementer", "tester", "reviewer"}
	types := []string{"implementation", "testing", "review"}
	id := func(row carriedRunRow) string {
		return workflow.StepID(issue, row.generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: row.place}, row.starts)
	}
	token := func(place int) string { return "legion-trca4417-trca4417-1-" + roles[place-1] }
	session := func(place int) string { return "ses_" + roles[place-1] + "_trca4417-1" }
	at := func(row carriedRunRow, hour int) string {
		return fmt.Sprintf("2026-12-%02dT%02d:00:00Z", 19+row.generation, 6+2*row.place+hour)
	}
	for _, tc := range []struct {
		name       string
		stood, now int
		rows       []carriedRunRow
		earlier    carriedRunRow
		taken      bool
	}{
		{name: "carried at its review", stood: 3, now: 3,
			rows:    []carriedRunRow{{1, 1, 1, "ended"}, {1, 2, 1, "ended"}, {2, 3, 1, "open"}},
			earlier: carriedRunRow{1, 1, 1, "ended"}, taken: true},
		{name: "the task stood before the run's place in the run's generation", stood: 1, now: 3,
			rows:    []carriedRunRow{{2, 1, 2, "ended"}, {1, 2, 1, "ended"}, {2, 3, 1, "open"}},
			earlier: carriedRunRow{1, 2, 1, "ended"}},
		{name: "the task stands at the run's place, not past it", stood: 3, now: 2,
			rows:    []carriedRunRow{{2, 1, 2, "ended"}, {1, 2, 1, "ended"}},
			earlier: carriedRunRow{1, 2, 1, "ended"}},
		{name: "a generation that was not carried ran the place again and went past it", stood: 3, now: 2,
			rows:    []carriedRunRow{{1, 1, 1, "ended"}, {2, 1, 2, "ended"}, {2, 2, 1, "open"}},
			earlier: carriedRunRow{1, 1, 1, "ended"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var runs, phases, claims []string
			latest := map[int]carriedRunRow{}
			for _, row := range tc.rows {
				ended, result := "", ""
				if row.state == "ended" {
					ended, result = fmt.Sprintf(`,"ended_at":%q`, at(row, 1)), `,"result":"passed"`
				}
				runs = append(runs, fmt.Sprintf(`{"task":"a","kind":"step","place":%d,"starts":%d,"entry":%d,"generation":%d,"run":%q,
					"claim":%q,"role":%q,"started_at":%q,"record":{"id":%q,"type":%q,"session":%q%s%s}}`,
					row.place, row.starts, row.starts, row.generation, row.state, token(row.place), roles[row.place-1], at(row, 0), id(row),
					types[row.place-1], session(row.place), result, ended))
				latest[row.place] = row
			}
			for place := 1; place <= len(roles); place++ {
				row, found := latest[place]
				if !found {
					continue
				}
				if row.state == "open" {
					phases = append(phases, fmt.Sprintf(`{"role":%q,"claim":%q,"entry":%d,"step_task":"a","step_place":%d,"entry_raised_at":%q}`,
						roles[place-1], token(place), row.starts, place, at(row, 0)))
					claims = append(claims, fmt.Sprintf(`{"token":%q,"role":%q,"session":%q,"generation":1,"state":"launching",
						"serving_generation":%d,"served_entry":%d}`, token(place), roles[place-1], session(place), row.generation, row.starts))
					continue
				}
				commit := ""
				if place == 1 {
					commit = head
				}
				phases = append(phases, fmt.Sprintf(`{"role":%q,"claim":%q,"entry":%d,"step_task":"a","step_place":%d,"completed_at":%q,
					"handoff_commit":%q,"handoff_session":%q,"verdict":"pass"}`, roles[place-1], token(place), row.starts, place, at(row, 1), commit,
					session(place)))
			}
			stage := store.TaskWorkflowImportStage{ID: importID, Generation: 2, Tasks: json.RawMessage(`[
				{"id":"a","role":"implementer","type":"implementation","generation":2,"legacy_task":"a","legacy_place":1},
				{"id":"converted-test","role":"tester","type":"testing","generation":2,"legacy_task":"a","legacy_place":2,
				 "needs":["a"],"attests":["a"]},
				{"id":"converted-review","role":"reviewer","type":"review","generation":2,"legacy_task":"a","legacy_place":3,
				 "needs":["converted-test"],"attests":["a"]}
			]`), Legacy: json.RawMessage(fmt.Sprintf(`{
				"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":%d,"step_wait":"","plan_version":1},
					{"task":"a","generation":2,"state":"running","running_kind":"step","position":%d,"step_wait":"","plan_version":1}],
				"phases":[%s],
				"claims":[%s],
				"runs":[%s]
			}`, tc.stood, tc.now, strings.Join(phases, ","), strings.Join(claims, ","), strings.Join(runs, ",")))}
			source, err := decodeTaskImportSource(issue, stage)
			if err != nil {
				t.Fatal(err)
			}
			imported, err := convertTaskWorkflow(issue, stage, importID, source, nil)
			if err != nil {
				t.Fatalf("convert the import: %v", err)
			}
			earlier := id(tc.earlier)
			attempt := findImportAttempt(imported.Attempts, earlier)
			if !tc.taken {
				if attempt != nil {
					t.Fatalf("the import of %s at generation 2 holds the attempt %+v of the run %s of generation 1 at step %d, want none: %s; "+
						"the task stood at step %d in generation 1 and runs step %d in generation 2", issue, *attempt, earlier, tc.earlier.place,
						tc.name, tc.stood, tc.now)
				}
				return
			}
			if attempt == nil || attempt.Report == nil || attempt.Decision != "pass" || attempt.Report.Facts.Commit != head {
				t.Fatalf("the run %s of generation 1 at step %d is the attempt %+v in the import of %s at generation 2, want its pass at %s: "+
					"the issue carried it; the attempts are %s", earlier, tc.earlier.place, attempt, issue, head, describeAttempts(imported.Attempts))
			}
			review := findImportAttempt(imported.Attempts, id(carriedRunRow{2, 3, 1, "open"}))
			if review == nil || !review.Current || !slices.ContainsFunc(review.Inputs, func(in dispatch.WorkflowInput) bool {
				return in.Attempt == earlier && in.Attests
			}) {
				t.Fatalf("the review of %s is %+v, want the current attempt that attests the carried pass %s", issue, review, earlier)
			}
		})
	}
}
