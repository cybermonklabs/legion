package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// Review history belongs to an agent on one task, not to a place that another agent can reuse.
// A different agent's earlier review is distinct from the entering agent's own earlier review. A
// new task b, which a version gives beside the stopped task a and which a then needs, since a holds
// implementation work and cannot leave the plan, inherits none of a's reviews.
func TestReviewHistoryFollowsTheAgentWithinItsTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		firstType   plan.Type
		secondTask  string
		secondSteps []string
		thirdSteps  []string
		wantOwn     string
		wantOther   string
	}{
		{
			name:      "a same-place swap names the earlier agent's review separately",
			firstType: plan.TypeReview, secondTask: "a",
			secondSteps: []string{"implementer", "critic:two"}, wantOther: stepCommitX,
		},
		{
			name:      "the first agent returns to the same place with its own history",
			firstType: plan.TypeReview, secondTask: "a",
			secondSteps: []string{"implementer", "critic:two"},
			thirdSteps:  []string{"implementer", "critic:one"}, wantOwn: stepCommitX,
		},
		{
			name:      "a reused place takes the entering agent's newer review at another place",
			firstType: plan.TypeReview, secondTask: "a",
			secondSteps: []string{"implementer", "tester", "critic:two"},
			thirdSteps:  []string{"implementer", "critic:two"}, wantOwn: stepCommitY,
		},
		{
			name:      "a new task inherits no review from another task",
			firstType: plan.TypeReview, secondTask: "b",
			secondSteps: []string{"implementer", "tester", "critic:one"},
		},
		{
			name:      "an implicit own claim receives a numbered agent's earlier review",
			firstType: plan.TypeTesting, secondTask: "a",
			secondSteps: []string{"implementer", "tester", "critic:two"},
			thirdSteps:  []string{"implementer", "tester", "tester", "critic:one"}, wantOther: stepCommitY,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			startReview := func(version int, task string, typ plan.Type, commit string, steps ...string) record.PhaseRow {
				t.Helper()
				given := ownersPlan(t, root.Key, root.Generation, version,
					givenTask(t, fmt.Sprintf("Build and review revision %d.", version), steps...))
				given.Plan.Tasks[0].ID = task
				if task != "a" {
					given.Plan.Tasks = append(given.Plan.Tasks, keyed(t, "a", "", []string{"implementer", "critic:one"}, task))
				}
				given.Plan.Roles = []plan.PlanRole{{Name: "critic", Type: typ, Prompt: "Review the change."}}
				mustTake(t, "the updated critic plan", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, version), given))
				if version == 1 {
					move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
				}
				reportsAtEntry(t, pool, engine, fmt.Sprintf("implement-%d", version), root.Key, root.Generation,
					claim.RoleImplementer, "", commit, 0)
				for i := 1; i < len(steps)-1; i++ {
					tester := roleEntryRowOf(t, pool, engine, root.Key, claim.RoleTester)
					token := tester.Claim
					if token == "" {
						token = claim.Token(treeRoleToken(t, root.Key, claim.RoleTester))
					}
					id := fmt.Sprintf("tester-%d-%d", version, i)
					mustTake(t, "tester pass", applyFacts(t, pool, engine)(id, intake.HandoffComplete{
						Generation: root.Generation, Issue: root.Key, Role: claim.RoleTester, Claim: token,
						Verdict: "pass", Commit: commit, Entry: tester.Entry, HandoffRecord: id, HandoffVersion: 1,
					}))
				}
				return roleEntryRowOf(t, pool, engine, root.Key, "critic")
			}
			first := startReview(1, "a", tc.firstType, stepCommitW, "implementer", "critic:one")
			reportsAtEntry(t, pool, engine, "first-review", root.Key, root.Generation, "critic", "fail", stepCommitX, first.Entry)
			mustTake(t, "stop before changing agents", applyFacts(t, pool, engine)("stop-first", ownersStop(t, root, "a")))
			latest := startReview(2, tc.secondTask, plan.TypeReview, stepCommitY, tc.secondSteps...)
			if tc.thirdSteps != nil {
				reportsAtEntry(t, pool, engine, "second-review", root.Key, root.Generation, "critic", "fail", stepCommitY, latest.Entry)
				mustTake(t, "stop before returning an agent", applyFacts(t, pool, engine)("stop-second", ownersStop(t, root, tc.secondTask)))
				latest = startReview(3, tc.secondTask, plan.TypeReview, stepCommitY, tc.thirdSteps...)
			}
			if latest.ReviewedHead != tc.wantOwn {
				t.Errorf("the entering agent's own reviewed head = %q, want %q: task %s, claim %q", latest.ReviewedHead, tc.wantOwn, latest.StepTask, latest.Claim)
			}
			for _, commit := range []string{stepCommitX, stepCommitY} {
				if got, want := strings.Contains(latest.EntryTask, reviewround.CommitSentence(commit)), commit == tc.wantOwn; got != want {
					t.Errorf("the entering agent's own review sentence for %s = %t, want %t: %s", commit, got, want, latest.EntryTask)
				}
			}
			if tc.wantOther != "" && !strings.HasSuffix(latest.EntryTask, reviewround.AnotherAgentsSentence(tc.wantOther)) {
				t.Errorf("the entering agent was not told the distinct earlier agent's review %s: %s", tc.wantOther, latest.EntryTask)
			}
			if tc.secondTask == "b" && strings.Contains(latest.EntryTask, reviewround.AnotherAgentsSentence(stepCommitX)) {
				t.Errorf("task b was given another task's earlier review: %s", latest.EntryTask)
			}
		})
	}
}

func TestLegacyReviewHistoryKeepsItsExplicitOwnerAndEntry(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleReviewer, "critic"} {
		t.Run(string(role), func(t *testing.T) {
			pool := migratedPool(t)
			issue := stepRoot(t, pool, phase.Admitted)
			var defined map[string]plan.Type
			if role == "critic" {
				defined = map[string]plan.Type{"critic": plan.TypeReview}
			}
			seedStepsPlanDefining(t, pool, issue.Key, issue.Generation, defined, "implementer", string(role))
			entering := wakeTokenOf(t, issue.Key, role)
			owner := entering + "-2"
			started := seedRunAt(t, pool, issue.Key, issue.Generation,
				record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}, owner,
				record.RunEntry{Entry: 3, Task: "Review."}, stepClock, true)
			reviewed := seedLegacyReviewEnd(t, pool, started, stepCommitX, "old-session")
			before := record.PhaseRow{Issue: issue.Key, Role: role, StepTask: "a", StepPlace: 2,
				Claim: entering, Entry: 9, ReviewedHead: stepCommitX}
			if role == claim.RoleReviewer {
				before.Decision = &record.ReviewDecision{State: "approved", Head: stepCommitX,
					Body: reviewBodyOfEntry("Approved.", "old-session", stepCommitX, 3)}
			}
			cases := []struct {
				name      string
				change    func(*record.Run)
				credited  bool
				wantError bool
			}{
				{name: "complete historical review", credited: true},
				{name: "missing session", change: func(run *record.Run) { run.Kept.Session = nil }},
				{name: "empty session", change: func(run *record.Run) { run.Kept.Session = new("") }},
				{name: "different recorded session", credited: role == "critic",
					change: func(run *record.Run) { run.Kept.Session = new("another-session") }},
				{name: "start-only record", change: func(run *record.Run) { run.Kept = started.Kept }},
				{name: "end commit only", change: func(run *record.Run) { run.Kept = record.StepRecord{} }},
				{name: "missing result", change: func(run *record.Run) { run.Kept.Result = nil }},
				{name: "stopped result", change: func(run *record.Run) { run.Kept.Result = new(string(ResultStopped)) }},
				{name: "invalid result", change: func(run *record.Run) { run.Kept.Result = new("aborted") }},
				{name: "testing type", change: func(run *record.Run) { run.Kept.Type = string(plan.TypeTesting) }},
				{name: "another task", change: func(run *record.Run) { run.Kept.Task = "b" }},
				{name: "another role", change: func(run *record.Run) { run.Kept.Role = "tester" }},
				{name: "another recorded claim", change: func(run *record.Run) { run.Kept.Agent = string(entering) }},
				{name: "invalid claim", wantError: true, change: func(run *record.Run) {
					run.Claim, run.Kept.Agent = "critic", "critic"
				}},
				{name: "another head", change: func(run *record.Run) { run.Kept.EndCommit = new(stepCommitY) }},
				{name: "zero entry", change: func(run *record.Run) { run.Entry.Entry = 0 }},
				{name: "no entry task", change: func(run *record.Run) { run.Entry.Task = "" }},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					candidate := reviewed
					if tc.change != nil {
						tc.change(&candidate)
					}
					row, err := reviewHistoryRow(t.Context(), nil, nil, issue, "a", before, []record.Run{candidate})
					if (err != nil) != tc.wantError {
						t.Fatalf("the historical record returned %v, want error %t", err, tc.wantError)
					}
					if tc.wantError {
						return
					}
					if tc.credited {
						if got := row.Reviews[owner]; got != (record.ReviewRead{Head: stepCommitX, Entry: 3}) ||
							len(row.Reviews) != 1 || row.ReviewedHead != stepCommitX {
							t.Fatalf("the historical owner or original entry was lost: %+v", row)
						}
					} else if len(row.Reviews) != 0 || row.ReviewedHead != "" {
						t.Fatalf("an incomplete or mismatched historical record acquired an owner: %+v", row)
					}
					if row.Claim != entering || row.Entry != 9 || row.Decision != before.Decision || len(before.Reviews) != 0 {
						t.Fatalf("resolving history changed phase metadata or the input snapshot: %+v", row)
					}
				})
			}
		})
	}
}

func TestLegacyReviewHistoryWithoutHistoricalProvenanceIsUncredited(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := stepRoot(t, pool, phase.Admitted)
	seedStepsPlanDefining(t, pool, issue.Key, issue.Generation, map[string]plan.Type{"critic": plan.TypeReview},
		"implementer", "critic")
	run := seedRunAt(t, pool, issue.Key, issue.Generation,
		record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}, wakeTokenOf(t, issue.Key, "critic"),
		record.RunEntry{Entry: 9, Task: "Already stored work."}, stepClock, true)
	for _, owner := range []claim.Token{"", run.Claim} {
		before := record.PhaseRow{Issue: issue.Key, Role: "critic", StepTask: "a", StepPlace: 2,
			Claim: owner, Entry: 9, ReviewedHead: stepCommitX}
		row, err := reviewHistoryRow(t.Context(), nil, nil, issue, "a", before, []record.Run{run})
		if err != nil {
			t.Fatal(err)
		}
		if len(row.Reviews) != 0 || row.ReviewedHead != "" || reviewRunRow(row, run).ReviewedHead != "" {
			t.Fatalf("a newer current run attributed the retained head: %+v", row)
		}
		recorded := before
		if err := recordReview(t.Context(), nil, nil, issue, &recorded, run, stepCommitY); err != nil {
			t.Fatal(err)
		}
		if got := recorded.Reviews[run.Claim]; len(recorded.Reviews) != 1 ||
			got.Head != stepCommitY || got.Entry != 9 || recorded.ReviewedHead != stepCommitY ||
			recorded.Claim != before.Claim || recorded.Entry != before.Entry || run.Entry.Task != "Already stored work." {
			t.Fatalf("the valid review lost its run or fabricated legacy history: %+v, run %+v", recorded, run)
		}
	}
	stopped := run
	stopped.Mark, stopped.EndCommit = record.RunEnded, stepCommitX
	if row, err := reviewHistoryRow(t.Context(), nil, nil, issue, "a",
		record.PhaseRow{Issue: issue.Key, Role: "critic", StepTask: "a", StepPlace: 2, ReviewedHead: stepCommitX},
		[]record.Run{stopped}); err != nil || row.ReviewedHead != "" || len(row.Reviews) != 0 {
		t.Fatalf("a stop's end commit was treated as a review: %+v, %v", row, err)
	}
	t.Run("a plan review still enters and completes", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		give := func(version int) {
			given := ownersPlan(t, root.Key, root.Generation, version,
				givenTask(t, fmt.Sprintf("Build and review revision %d.", version), "implementer", "critic"))
			given.Plan.Roles = []plan.PlanRole{{Name: "critic", Type: plan.TypeReview, Prompt: "Review the change."}}
			mustTake(t, "the critic plan", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, version), given))
		}
		give(1)
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		reportsAtEntry(t, pool, engine, "implement-first", root.Key, root.Generation, claim.RoleImplementer, "", stepCommitW, 0)
		first := roleEntryOf(t, pool, engine, root.Key, "critic")
		if _, err := pool.Exec(t.Context(), `update phases set reviewed_head = $2, reviewed_heads = '{}'::jsonb,
			claim = $3, entry = $4 where issue = $1 and role = 'critic'`,
			root.Key, stepCommitX, first.Claim, first.Entry.Entry); err != nil {
			t.Fatal(err)
		}
		seedRecord(t, pool, func(tx pgx.Tx) error {
			start := record.SuperviseRequest{Role: "critic", Claim: first.Claim, PlanTask: "a", Task: "Review again."}
			work, err := RoundTask(t.Context(), tx, engine.store, root.Key, &start)
			if err != nil {
				return err
			}
			if strings.Contains(work, reviewround.CommitLabel) || strings.Contains(work, reviewround.AnotherAgentsSentence(stepCommitX)) {
				t.Fatalf("the retained head supplied a review range: %s", work)
			}
			return nil
		})
		if stored := roleEntryOf(t, pool, engine, root.Key, "critic"); stored.Entry.Task != first.Entry.Task {
			t.Fatalf("composing new work rewrote the in-flight task: %q, want %q", stored.Entry.Task, first.Entry.Task)
		}
		mustTake(t, "stop before a new entry", applyFacts(t, pool, engine)("stop-unknown", ownersStop(t, root, "a")))
		give(2)
		assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
		reportsAtEntry(t, pool, engine, "implement-second", root.Key, root.Generation, claim.RoleImplementer, "", stepCommitY, 0)
		next := roleEntryRowOf(t, pool, engine, root.Key, "critic")
		if next.Entry <= first.Entry.Entry || len(next.Reviews) != 0 || next.ReviewedHead != stepCommitX ||
			strings.Contains(next.EntryTask, reviewround.CommitLabel) || strings.Contains(next.EntryTask, reviewround.AnotherAgentsSentence(stepCommitX)) {
			t.Fatalf("the new entry lost the retained scalar or credited an unprovable range: %+v", next)
		}
		reportsAtEntry(t, pool, engine, "review-new-head", root.Key, root.Generation, "critic", "fail", stepCommitY, next.Entry)
		completed := rowNowOf(t, pool, root.Key, "critic")
		if completed.CompletedAt.IsZero() || completed.Verdict != "fail" || completed.HandoffCommit != stepCommitY ||
			len(completed.Reviews) != 1 || completed.Reviews[next.Claim] != (record.ReviewRead{Head: stepCommitY, Entry: next.Entry}) {
			t.Fatalf("the completion failed to commit its own explicit history: %+v", completed)
		}
	})
	t.Run("a builtin review still completes and decides", func(t *testing.T) {
		pool, engine, apply := reviewRoundOne(t)
		first := reviewerEntry(t, pool)
		if _, err := pool.Exec(t.Context(), `update phases set reviewed_head = $2, reviewed_heads = '{}'::jsonb,
			claim = $3, entry = $4 where issue = $1 and role = 'reviewer'`,
			"LEGION-208", stepCommitX, first.Claim, first.Entry.Entry); err != nil {
			t.Fatal(err)
		}
		seedRecord(t, pool, func(tx pgx.Tx) error {
			start := record.SuperviseRequest{Role: claim.RoleReviewer, Claim: first.Claim, Task: "Review again."}
			work, err := RoundTask(t.Context(), tx, engine.store, "LEGION-208", &start)
			if err != nil {
				return err
			}
			if !strings.HasSuffix(work, reviewround.Sentences("", first.Entry.Entry)) {
				t.Fatalf("the builtin reviewer inherited an unknown legacy head: %s", work)
			}
			return nil
		})
		completion := reviewerCompletesAt(headOne)
		completion.Claim, completion.Entry = first.Claim, first.Entry.Entry
		mustTake(t, "the recorded review handoff", apply("complete-unknown", completion))
		completed := reviewerRow(t, pool)
		if completed.CompletedAt.IsZero() || completed.HandoffRecord != "review-1" || completed.HandoffVersion != 1 ||
			len(completed.Reviews) != 0 || completed.ReviewedHead != stepCommitX {
			t.Fatalf("the completion lost the uncredited legacy row or invented history: %+v", completed)
		}
		mustTake(t, "a valid deciding review", apply("decide-unknown", reviewAt(t, pool, 1, "changes_requested", headOne, reviewTestedAt)))
		reviewed := reviewerRow(t, pool)
		if reviewed.Decision == nil || reviewed.Decision.State != "changes_requested" || reviewed.Decision.Head != headOne ||
			len(reviewed.Reviews) != 1 || reviewed.Reviews[first.Claim] != (record.ReviewRead{Head: headOne, Entry: first.Entry.Entry}) ||
			reviewed.ReviewedHead != headOne || reviewed.CompletedAt != completed.CompletedAt {
			t.Fatalf("the valid review lost its decision, completion or original entry: %+v", reviewed)
		}
		if kept := reviewerEntry(t, pool); kept.Entry.Task != first.Entry.Task {
			t.Fatalf("the review rewrote the in-flight task: %q, want %q", kept.Entry.Task, first.Entry.Task)
		}
	})
}

func TestLegacyReviewHistoryRecoversItsImmutableRunRole(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	owner := wakeTokenOf(t, root.Key, claim.RoleReviewer) + "-2"
	place := record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}
	reviewed := seedRunAt(t, pool, root.Key, root.Generation, place, owner,
		record.RunEntry{Entry: 4, Task: "Review."}, stepClock, true)
	reviewed = seedLegacyReviewEnd(t, pool, reviewed, stepCommitX, "old-session")
	if _, err := pool.Exec(t.Context(), "update plan_steps set role = 'tester', type = 'testing' where issue = $1 and generation = $2 and task = 'a' and position = 2",
		root.Key, int64(root.Generation)); err != nil {
		t.Fatal(err)
	}
	seedRunAt(t, pool, root.Key, root.Generation, place, wakeTokenOf(t, root.Key, claim.RoleTester),
		record.RunEntry{Entry: 8, Task: "Test."}, stepClock.Add(time.Minute), false)
	before := record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2,
		Entry: 8, ReviewedHead: stepCommitX,
		Decision: &record.ReviewDecision{State: "changes_requested", Head: stepCommitX,
			Body: reviewBodyOfEntry("Changes needed.", "old-session", stepCommitX, 4)}}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		runs, err := records.Runs(t.Context(), tx, []string{root.Key})
		if err != nil {
			return err
		}
		row, err := reviewHistoryRow(t.Context(), tx, records, root, "a", before, runs)
		if err != nil {
			return err
		}
		if got := row.Reviews[reviewed.Claim]; got.Head != stepCommitX || got.Entry != reviewed.Entry.Entry || len(row.Reviews) != 1 {
			t.Fatalf("the legacy review was filed as %+v, want the reviewer run %+v", row.Reviews, reviewed)
		}
		return nil
	})
}

// The unfolded row reaches recordReview so its new report cannot supply the old head's owner.
func TestLegacyReviewHistoryDoesNotUseTheEnteringAgentsRun(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	owner := wakeTokenOf(t, root.Key, claim.RoleReviewer) + "-2"
	place := record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}
	old := seedRunAt(t, pool, root.Key, root.Generation, place, owner,
		record.RunEntry{Entry: 4, Task: "Review."}, stepClock, true)
	old = seedLegacyReviewEnd(t, pool, old, stepCommitX, "old-session")
	entering := seedRunAt(t, pool, root.Key, root.Generation, place, wakeTokenOf(t, root.Key, claim.RoleReviewer),
		record.RunEntry{Entry: 9, Task: "Review again."}, stepClock.Add(time.Minute), true)
	before := record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2,
		Entry: entering.Entry.Entry, Claim: entering.Claim, ReviewedHead: stepCommitX,
		Decision: &record.ReviewDecision{State: "changes_requested", Head: stepCommitX,
			Body: reviewBodyOfEntry("Changes needed.", "old-session", stepCommitX, 4)}}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		row, err := reviewHistoryRow(t.Context(), tx, record.NewStore(), root, "a", before, []record.Run{entering})
		if err != nil {
			return err
		}
		if got := row.Reviews[old.Claim]; got.Head != stepCommitX || got.Entry != old.Entry.Entry || len(row.Reviews) != 1 {
			t.Fatalf("the old review became %+v, want only the stored review run %+v", row.Reviews, old)
		}
		if _, exists := row.Reviews[entering.Claim]; exists {
			t.Fatalf("the entering worker inherited the legacy head: %+v", row.Reviews)
		}
		recorded := before
		if err := recordReview(t.Context(), tx, record.NewStore(), root, &recorded, entering, stepCommitY); err != nil {
			return err
		}
		row = recorded
		if got := row.Reviews[old.Claim]; got.Head != stepCommitX || got.Entry != old.Entry.Entry {
			t.Fatalf("the new review rewrote the legacy read: %+v", row.Reviews)
		}
		if got := row.Reviews[entering.Claim]; got.Head != stepCommitY || got.Entry != entering.Entry.Entry || row.ReviewedHead != stepCommitY {
			t.Fatalf("the new review lost its stored run's owner or entry: %+v", row)
		}
		if row.Entry != before.Entry || row.EntryTask != before.EntryTask || row.Claim != before.Claim {
			t.Fatalf("recording review history changed phase metadata: got %+v, before %+v", row, before)
		}
		return nil
	})
}

func TestAnotherAgentsLegacyReviewUsesOnlyProvenHistoryOnItsTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlanDefining(t, pool, root.Key, root.Generation, map[string]plan.Type{"critic": plan.TypeReview},
		"implementer", "critic:one", "critic:two")
	owner := wakeTokenOf(t, root.Key, "critic")
	original := record.ReviewRead{Head: stepCommitX, Entry: 4}
	entering := seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 3}, owner+"-2",
		record.RunEntry{Entry: 9, Task: "Review again."}, stepClock.Add(time.Minute), true)
	rows := []record.PhaseRow{
		{Issue: root.Key, Role: "critic", StepTask: "a", StepPlace: 2, Entry: 9, ReviewedHead: stepCommitX},
		{Issue: root.Key, Role: "critic", StepTask: "a", StepPlace: 1, Entry: 20,
			Reviews: map[claim.Token]record.ReviewRead{owner: original}},
		{Issue: root.Key, Role: "critic", StepTask: "b", StepPlace: 2, Entry: 100, ReviewedHead: stepCommitY},
	}
	row := reviewRunRow(record.PhaseRow{Issue: root.Key, Role: "critic", StepTask: "a", StepPlace: 3}, entering)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		stored, err := records.Plan(t.Context(), tx, root.Key, root.Generation)
		if err != nil {
			return err
		}
		other, err := otherReviewForRound(t.Context(), tx, records, root, phase.Step, stored, rows, row)
		if err != nil {
			return err
		}
		if other != stepCommitX || row.ReviewedHead != "" {
			t.Fatalf("the new agent got own head %q and other head %q, want only task a's other head %s", row.ReviewedHead, other, stepCommitX)
		}
		if len(rows[0].Reviews) != 0 || rows[0].Claim != "" {
			t.Fatalf("the unknown earlier head acquired an owner: %+v", rows[0])
		}
		if got := rows[1].Reviews[owner]; got != original || len(rows[1].Reviews) != 1 {
			t.Fatalf("the earlier explicit review lost its original entry: %+v", rows[1])
		}
		if len(rows[2].Reviews) != 0 || rows[2].Claim != "" {
			t.Fatalf("reading task a assigned ownership to task b's snapshot: %+v", rows[2])
		}
		return nil
	})
}

type legacyReviewReadFailure struct {
	record.Store
	run   record.Run
	at    string
	cause error
}

func (s legacyReviewReadFailure) EntryRuns(context.Context, pgx.Tx, []string) ([]record.Run, error) {
	return nil, s.cause
}

func (s legacyReviewReadFailure) LastRunOfRole(context.Context, pgx.Tx, string, uint64, string, claim.Role) (record.Run, bool, error) {
	if s.at == "role" {
		return record.Run{}, false, s.cause
	}
	return record.Run{}, false, nil
}

func (s legacyReviewReadFailure) LatestRun(context.Context, pgx.Tx, string, record.StepPlace) (record.Run, bool, error) {
	if s.at == "place" {
		return record.Run{}, false, s.cause
	}
	return s.run, true, nil
}

func (s legacyReviewReadFailure) RunOfNotice(context.Context, pgx.Tx, string, record.NoticeStep) (record.Run, bool, error) {
	return record.Run{}, false, s.cause
}

func TestLegacyReviewHistoryKeepsInvalidIdentitiesAndReadFailuresDistinct(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	run := seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
		wakeTokenOf(t, root.Key, claim.RoleReviewer), record.RunEntry{Entry: 9, Task: "Review again."}, stepClock, true)
	before := record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2, ReviewedHead: stepCommitX,
		Decision: &record.ReviewDecision{State: "approved", Head: stepCommitX,
			Body: reviewBodyOfEntry("Approved.", "historical-session", stepCommitX, 3)}}
	for _, at := range []string{"role", "place", "earlier run"} {
		cause := errors.New("stored provenance unavailable")
		records := legacyReviewReadFailure{run: run, at: at, cause: cause}
		if _, err := reviewHistoryRow(t.Context(), nil, records, root, "a", before, nil); !errors.Is(err, cause) {
			t.Fatalf("%s lookup = %v, want its store error", at, err)
		}
	}
	cause := errors.New("entry provenance unavailable")
	if err := reviewHistoryRows(t.Context(), nil, legacyReviewReadFailure{cause: cause}, root, "a",
		claim.RoleReviewer, []record.PhaseRow{before}, nil); !errors.Is(err, cause) {
		t.Fatalf("the entry lookup = %v, want its store error", err)
	}
	for _, owner := range []claim.Token{"reviewer", "legion-other-legion-208-reviewer", "legion-legion-legion-209-reviewer"} {
		row := before
		row.Claim = owner
		if _, err := reviewHistoryRow(t.Context(), nil, nil, root, "a", row, []record.Run{run}); err == nil {
			t.Fatalf("the invalid explicit phase identity %q was treated as missing provenance", owner)
		}
		matching := legacyReviewEndRecord(run, stepCommitX, "historical-session")
		matching.Claim = owner
		matching.Entry.Entry = 3
		matching.Kept.Agent = string(owner)
		if _, err := reviewHistoryRow(t.Context(), nil, nil, root, "a", before, []record.Run{matching}); err == nil {
			t.Fatalf("the invalid explicit historical identity %q was accepted", owner)
		}
	}
}

func legacyReviewEndRecord(run record.Run, head, session string) record.Run {
	issue := record.Issue{Key: run.Ref.Issue(), Generation: run.Ref.Generation()}
	run.Kept = stepWrite(issue, nil, run.Ref.Place(), stepRole(run.Role), plan.TypeReview, string(run.Claim), run.Ref.Starts())
	run.Kept.StartedAt, run.Kept.EndedAt = new(run.StartedAt), new(run.StartedAt.Add(time.Second))
	run.Kept.EndCommit, run.Kept.Session, run.Kept.Result = new(head), new(session), new(string(ResultFailed))
	run.Mark, run.EndCommit = record.RunEnded, head
	return run
}

func seedLegacyReviewEnd(t *testing.T, pool *pgxpool.Pool, run record.Run, head, session string) record.Run {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if run.Mark == record.RunOpen {
			ended, _, err := record.NewStore().EndRun(t.Context(), tx, run.Ref, head)
			if err != nil {
				return err
			}
			run = ended
		}
		run = legacyReviewEndRecord(run, head, session)
		body, err := json.Marshal(run.Kept)
		if err != nil {
			return err
		}
		_, err = tx.Exec(t.Context(), `update step_starts set record = $7
			where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5 and starts = $6`,
			run.Ref.Issue(), int64(run.Ref.Generation()), run.Ref.Task().String(), run.Ref.Kind(), run.Ref.Position(), run.Ref.Starts(), body)
		return err
	})
	return run
}
