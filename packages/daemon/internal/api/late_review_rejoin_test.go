package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestALateReviewWhoseStepJoinsItsTaskAgainTellsTheReportTheStepCarried(t *testing.T) {
	t.Parallel()
	const key = "LEGION-211"
	for _, tc := range []struct {
		name                string
		passedAgain, merged bool
	}{
		{name: "a passed again: the step joins c again", passedAgain: true},
		{name: "control: a not passed again, c keeps waiting", passedAgain: false},
		{name: "c's own pull request merged, a passed again: c starts its step again", passedAgain: true, merged: true},
		{name: "c's own pull request merged, a not passed again: c keeps waiting", passedAgain: false, merged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, work, reviewer, req := rejoinedReviewFixture(t)
			lateReviewOfReturnedInput(t, h, key, tc.passedAgain)
			if tc.merged {
				mergeAttesterPullRequest(t, h, key)
			}
			takePreCutoverReview(t, work, reviewer, req)
			if keys := completionKeys(t, h, key); len(keys) != 1 {
				t.Fatalf("the reviewer's completion keys = %v, want the one completion", keys)
			}

			told := capPrompts(t, h, key)
			if len(told) != 1 || told[0].Claim != "legion-legion-legion-211-implementer-a" || told[0].Role != claim.RoleImplementer {
				t.Fatalf("the prompts queued = %+v, want one, to a's implementer", told)
			}
			for _, mark := range []string{req.Report, "fix a", attesterJoinedHead, "A failed; B passed"} {
				if !strings.Contains(told[0].Body, mark) {
					t.Errorf("a's implementer is told %q, want %q in it unchanged", told[0].Body, mark)
				}
			}
			if strings.Count(told[0].Body, reviewer.session) < 2 {
				t.Errorf("a's implementer is told %q, want the reviewer's session %q in it twice", told[0].Body, reviewer.session)
			}

			c, row := lateReviewedTask(t, h, key)
			if row.CompletedAt.IsZero() || c.State != record.TaskRunning || c.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
				t.Fatalf("c = %+v with its reviewer's row %+v, want c running at its step and the row completed", c, row)
			}
			switch {
			case tc.passedAgain:
				if c.StepWait != record.StepWaitNone || c.JoinAttempt != 2 ||
					!maps.Equal(c.JoinedInputs, map[string]string{"a": "source-a2", "b": "source-b"}) ||
					row.HandoffRecord != "" || row.HandoffCommit != "" || row.Decision != nil {
					t.Fatalf("c = %+v with its reviewer's row %+v, want c joined again at attempt 2 on a's new head, with the row cleared to its completion", c, row)
				}
				_, start := queuedStart(t, h, key, claim.RoleReviewer)
				token, err := start.ClaimOf(testProject, key)
				if err != nil || token != reviewer.token || start.PlanTask != "c" || start.Generation != 1 ||
					start.Phase != phase.Reviewing || start.Entry != 2 {
					t.Fatalf("the rejoined review's queued start = %+v, claim %s (%v), want c's review entry 2 of run 1 for %s",
						start, token, err, reviewer.token)
				}
				served, found, err := h.store.ReadClaim(t.Context(), reviewer.token)
				if err != nil || !found || served.ServingRun() != start.Generation || served.ServingEntry(claim.RoleReviewer) != 1 {
					t.Fatalf("the reviewer after the rejoin serves %+v (found %t, error %v), want run 1 entry 1 until it takes the new start", served, found, err)
				}
			case !tc.passedAgain && (c.StepWait != record.StepWaitAttestation || c.JoinAttempt != 1 || row.HandoffRecord != "handoff-LEGION-211-review-v1" ||
				row.HandoffCommit != attesterJoinedHead || row.Decision == nil || row.Decision.State != "changes_requested"):
				t.Fatalf("c = %+v with its reviewer's row %+v, want c waiting for attestation at attempt 1 and the row holding the report", c, row)
			}

			req.GrantID = reviewer.grant(t)
			retry := h.complete(req)
			if tc.passedAgain {
				refusedSaying(t, retry, http.StatusConflict, "ATTESTATION_WAITING",
					"this step started again after it took this completion; the completion its earlier run sent stands; this call recorded nothing")
				after, reported := lateReviewedTask(t, h, key)
				if !reported.CompletedAt.Equal(row.CompletedAt) || reported.HandoffRecord != "" ||
					reported.HandoffCommit != "" || reported.Decision != nil || after.JoinAttempt != c.JoinAttempt ||
					!maps.Equal(after.JoinedInputs, c.JoinedInputs) {
					t.Fatalf("the retry left c = %+v and its reviewer's row %+v, want the original completion and queued rejoin unchanged", after, reported)
				}
			} else {
				refused(t, retry, http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
			}
			if keys := completionKeys(t, h, key); len(keys) != 1 {
				t.Fatalf("the completion keys after the retry = %v, want the first alone", keys)
			}
			if again := capPrompts(t, h, key); len(again) != 1 {
				t.Fatalf("the prompts after the retry = %+v, want the first alone", again)
			}
		})
	}
}

func TestACompletionOfAStepWaitingForItsGateIsRefusedInTheWaitingWords(t *testing.T) {
	t.Parallel()
	const key = "LEGION-211"
	h, _, reviewer, req := attestationHandoffFixture(t, claim.RoleReviewer)
	lateReviewOfReturnedInput(t, h, key, false)
	req.Commit, req.FailedTasks, req.GrantID = "another-head", []string{"a"}, reviewer.grant(t)
	refusedSaying(t, h.complete(req), http.StatusConflict, "ATTESTATION_WAITING",
		"This step waits for its inputs or its gate. Nothing was recorded.")
	if keys := completionKeys(t, h, key); len(keys) != 0 {
		t.Fatalf("a refused completion spent the completion keys %v", keys)
	}
}

func TestAnImportedLateReviewKeepsItsOriginalHeadAndAttempt(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-211"
	const attempt = "d94dd707-6f3f-4bdd-98cc-91ea894d789f"
	h, _, reviewer, req := attestationHandoffFixture(t, claim.RoleReviewer)
	lateReviewOfReturnedInput(t, h, issue, false)
	launch := seedImportedHandoffClaim(t, h, reviewer, claim.RoleReviewer, attempt)
	tag, err := h.store.Pool().Exec(t.Context(), `update task_workflow_imports
		set legacy = jsonb_set(legacy, '{runs,0,task}', '"c"'),
			tasks = '[{"id":"c","legacy_task":"c","legacy_place":1,"generation":1,"role":"reviewer"}]'
		where issue = $1`, issue)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("bind the imported reviewer to task c: %s, %v", tag, err)
	}

	req.FailedTasks = []string{"a"}
	changed := req
	changed.GrantID, changed.Commit = reviewer.grant(t), strings.Repeat("e", 40)
	refused(t, h.complete(changed), http.StatusConflict, "ATTESTATION_WAITING")
	if staged := stagedHandoffs(t, h, issue); len(staged) != 0 {
		t.Fatalf("the changed head staged %+v, want no report", staged)
	}

	req.GrantID = reviewer.grant(t)
	completion(t, h.complete(req))
	staged := stagedHandoffs(t, h, issue)
	if len(staged) != 1 || staged[0].Attempt != attempt || staged[0].Launch != launch || staged[0].Session != reviewer.session ||
		staged[0].Facts.Commit != attesterJoinedHead || staged[0].Facts.Body != req.Report {
		t.Fatalf("the original review staged %+v, want %s at launch %d with the saved head and report", staged, attempt, launch)
	}
}

func rejoinedReviewFixture(t *testing.T) (*harness, completionWork, liveClaim, HandoffCompleteRequest) {
	t.Helper()
	var work completionWork
	h, _, reviewer, req := attestationHandoffFixtureForRun(t, claim.RoleReviewer, false, func(opts *Options) {
		work = reportWork(*opts)
	})
	req.FailedTasks = []string{"a"}
	return h, work, reviewer, req
}

func takePreCutoverReview(t *testing.T, work completionWork, reviewer liveClaim, req HandoffCompleteRequest) {
	t.Helper()
	var held supervise.Claim
	position, err := work.handoffPosition(t.Context(), reviewer.issue, claim.RoleReviewer, reviewer.token, nil, &held, false)
	if err != nil || position.issue == nil || position.task != "c" || held.ServingEntry(claim.RoleReviewer) != 1 {
		t.Fatalf("pre-cutover review position = %+v, %v, claim %+v", position, err, held)
	}
	key := fmt.Sprintf(`handoff:LEGION-211:%d:1:1:reviewer:reviewing:c:%d:1:%s::failedTasks:["a"]`, position.treeGeneration, position.pass, req.Commit)
	grant := credential.Grant{Issue: reviewer.issue, Claim: reviewer.token, Role: claim.RoleReviewer}
	fact := phaseReportFact(position, grant, req, claim.RoleReviewer, 1, 1, "", 0, time.Now().UTC())
	fact.HandoffRecord, fact.HandoffVersion, fact.Session = "handoff-LEGION-211-review-v1", 1, reviewer.session
	result, err := work.applyCompletion(t.Context(), key, fact)
	if err != nil || result.Refusal != nil || result.Duplicate {
		t.Fatalf("pre-cutover review %s = %+v, %v; want it applied", key, result, err)
	}
}

func lateReviewOfReturnedInput(t *testing.T, h *harness, key string, passedAgain bool) {
	t.Helper()
	records := record.NewStore()
	now := time.Now()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, StepTask: "c", StepPlace: 1,
			Decision: &record.ReviewDecision{State: "changes_requested", Head: attesterJoinedHead, Body: "fix a"}}); err != nil {
			return err
		}
		if err := records.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: 1, Task: "a", Attester: "c", Position: 1, Entry: 1,
			Attempt: 1, SourceHead: "source-a", ReadHead: attesterJoinedHead, Verdict: "fail"}); err != nil {
			return err
		}
		if _, err := records.AdvanceJoinAttempt(ctx, tx, key, 1, "c"); err != nil {
			return err
		}
		if err := records.SetStepWait(ctx, tx, key, 1, "c", record.StepWaitAttestation, &now); err != nil {
			return err
		}
		if passedAgain {
			return records.SetPassedHead(ctx, tx, key, 1, "a", "source-a2")
		}
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatal(err)
	}
}

func mergeAttesterPullRequest(t *testing.T, h *harness, key string) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, "c"))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update step_starts set branch = $2 where issue = $1 and task = 'c'`, key, branch); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 50,
			Branch: branch, Base: "main", HeadSHA: attesterJoinedHead, State: record.PullRequestMerged, Failing: []string{}})
	}); err != nil {
		t.Fatal(err)
	}
}

func capPrompts(t *testing.T, h *harness, key string) []record.CapPrompt {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), `select payload->>'claim', payload->>'role', payload->>'body' from outbox
		where issue = $1 and kind = $2 order by id`, key, string(record.OutboxKindCapPrompt))
	if err != nil {
		t.Fatalf("read the prompts of %s: %v", key, err)
	}
	prompts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.CapPrompt, error) {
		var p record.CapPrompt
		err := row.Scan(&p.Claim, &p.Role, &p.Body)
		return p, err
	})
	if err != nil {
		t.Fatalf("read the prompts of %s: %v", key, err)
	}
	return prompts
}

func lateReviewedTask(t *testing.T, h *harness, key string) (record.PlanTask, record.PhaseRow) {
	t.Helper()
	var c record.PlanTask
	var row record.PhaseRow
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		var ok bool
		if c, ok = stored.TaskOf("c"); !ok {
			t.Fatalf("the plan of %s holds no task c", key)
		}
		rows, err := records.Phases(ctx, tx, key)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.Role == claim.RoleReviewer && r.StepTask == "c" && r.StepPlace == 1 {
				row = r
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return c, row
}
