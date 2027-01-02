package api

import (
	"context"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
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
		{name: "c's own pull request merged, a passed again: the step joins c again", passedAgain: true, merged: true},
		{name: "c's own pull request merged, a not passed again: c keeps waiting", passedAgain: false, merged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var completeReport ReportCompleter
			h, facts, reviewer, req := attestationHandoffFixtureAdjusted(t, claim.RoleReviewer, false, func(o *Options) {
				engine := handoffEngineWithStepAgent(func(ctx context.Context, tx pgx.Tx, token claim.Token) workflow.StepAgent {
					held, err := store.ClaimTx(ctx, tx, token)
					if err != nil {
						return workflow.StepAgent{}
					}
					return workflow.StepAgent{Session: held.Session}
				})
				o.Completions = coreRunner(o.Pool, o.Record, engine)
				completeReport = NewReportCompleter(*o)
			})
			run := entryRunOf(t, h, key, claim.RoleReviewer)
			launch := giveLegacyHandoffLaunch(t, h, reviewer, run)
			lateReviewOfReturnedInput(t, h, key, tc.passedAgain)
			if tc.merged {
				mergeAttesterPullRequest(t, h, key)
			}
			req.FailedTasks = []string{"a"}
			receipt := report.Receipt{
				ID: "d94dd707-6f3f-4bdd-98cc-91ea894d789f", Issue: key, Run: launch.Run, Launch: launch.Launch,
				Session: reviewer.session, Status: report.Accepted, Facts: req.reportFacts(),
				HandoffID: "9da93a13-d094-4fa5-a264-522d310bc445", HandoffVersion: 1,
			}
			apply := func() {
				t.Helper()
				if status, reason, err := completeReport(t.Context(), launch, receipt); status != report.Applied || reason != "" || err != nil {
					t.Fatalf("apply the accepted review: %q, %q, %v; want applied", status, reason, err)
				}
				var count int
				var first string
				err := h.store.Pool().QueryRow(t.Context(), `select count(*), coalesce(min(event_id), '')
					from processed_events where source = 'api' and (event_id like 'run-report:%' or starts_with(event_id, $1))`,
					"handoff:"+key+":").Scan(&count, &first)
				if want := "run-report:" + receipt.ID; err != nil || count != 1 || first != want {
					t.Fatalf("processed report keys: %d, first %q, error %v; want %q alone", count, first, err, want)
				}
			}
			apply()
			if fact := lastCompletion(t, facts); fact.HandoffRecord != receipt.HandoffID || fact.Session != reviewer.session ||
				fact.Task != "c" || fact.Entry != run.Entry.Entry {
				t.Fatalf("the applied review lost its original handoff or run: %+v", fact)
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
			case !tc.passedAgain && (c.StepWait != record.StepWaitAttestation || c.JoinAttempt != 1 || row.HandoffRecord != receipt.HandoffID ||
				row.HandoffCommit != attesterJoinedHead || row.Decision == nil || row.Decision.State != "changes_requested"):
				t.Fatalf("c = %+v with its reviewer's row %+v, want c waiting for attestation at attempt 1 and the row holding the report", c, row)
			}

			factsBeforeReplay := len(facts.recorded())
			apply()
			if tc.passedAgain {
				after, reported := lateReviewedTask(t, h, key)
				if !reported.CompletedAt.Equal(row.CompletedAt) || reported.HandoffRecord != "" ||
					reported.HandoffCommit != "" || reported.Decision != nil || after.JoinAttempt != c.JoinAttempt ||
					!maps.Equal(after.JoinedInputs, c.JoinedInputs) {
					t.Fatalf("the retry left c = %+v and its reviewer's row %+v, want the original completion and queued rejoin unchanged", after, reported)
				}
			}
			if got := facts.recorded(); len(got) != factsBeforeReplay {
				t.Fatalf("replaying the review left %d facts, want %d", len(got), factsBeforeReplay)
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
	seedPullRequest(t, h, issue, attesterJoinedHead)
	lateReviewOfReturnedInput(t, h, issue, false)
	launch := seedImportedHandoffClaim(t, h, reviewer, claim.RoleReviewer, attempt)
	tag, err := h.store.Pool().Exec(t.Context(), `update task_workflow_imports
		set legacy = jsonb_set(jsonb_set(jsonb_set(legacy, '{runs,0,task}', '"c"'),
			'{runs,0,start_commit}', to_jsonb($2::text)), '{runs,0,branch}', to_jsonb($3::text)),
			tasks = '[{"id":"c","legacy_task":"c","legacy_place":1,"generation":1,"role":"reviewer"}]'
		where issue = $1`, issue, attesterJoinedHead, claim.IssueBranch(issue))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("bind the imported reviewer to task c: %s, %v", tag, err)
	}

	cleanupHead := strings.Repeat("e", 40)
	seedPullRequestAt(t, h, issue, cleanupHead, time.Now())
	if _, _, pull := handoffRecord(t, h, issue); pull == nil || pull.HeadSHA != cleanupHead {
		t.Fatalf("the pull request is %+v, want its cleanup head %s", pull, cleanupHead)
	}
	req.FailedTasks = []string{"a"}
	changed := req
	changed.GrantID, changed.Commit = reviewer.grant(t), cleanupHead
	refused(t, h.complete(changed), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")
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
