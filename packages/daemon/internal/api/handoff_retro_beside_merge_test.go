package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func runRetroRow(t *testing.T, h *harness, key string, run uint64) record.RunRetro {
	t.Helper()
	var row *record.RunRetro
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, err = record.NewStore().RunRetro(ctx, tx, key, run)
		return err
	}); err != nil {
		t.Fatalf("read the record of %s run %d: %v", key, run, err)
	}
	if row == nil {
		t.Fatalf("the record holds no row of %s run %d", key, run)
	}
	return *row
}

func newRetroBesideMergeClaim(t *testing.T, h *harness) (liveClaim, uint64) {
	t.Helper()
	implementer, run := seedRetroBesideMergeClaim(t, h)
	implementer.worksRetro(t, run)
	return implementer, run
}

func seedRetroBesideMergeClaim(t *testing.T, h *harness) (liveClaim, uint64) {
	t.Helper()
	const key = "LEGION-208"
	seedTaskPlan(t, h, key, taskStanding{task: "a"})
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("stand the task of %s at its merge: %v", key, err)
	}
	seedIssueAt(t, h, key, phase.Merging)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	run := seedRetroAfterClose(t, h, key, implementer.token, 0)
	if retro := runRetroRow(t, h, key, run); !retro.Open() || !retro.RetroBesideMerge {
		t.Fatalf("the record of %s run %d = %+v, want the retro open on a run of the retro beside the merge: this case proves nothing", key, run, retro)
	}
	return implementer, run
}

func TestAnImportedRetroStagesOneRatingFromItsOriginalProcess(t *testing.T) {
	t.Parallel()
	h, _, facts := newEntryHarness(t)
	worker, generation := newRetroBesideMergeClaim(t, h)
	ref := seedRetroStepRun(t, h, worker, generation, "a", false)
	attempt := workflow.StepID(worker.issue, generation, ref.Place(), ref.Starts())
	process := h.stored(worker.token)
	place := fmt.Sprintf("%s%d/default/a", claim.RetroTaskPrefix, generation)
	pool := h.store.Pool()
	var sealed string
	if err := pool.QueryRow(t.Context(), `insert into task_workflow_imports
		(issue, project, import_id, generation, tasks, legacy, payload, imported_at)
		values ($1, 'LEGION', 'd48b654d-7244-464e-94f5-9ae3ca096d7f', $2, '[]',
			jsonb_build_object(
				'claims', (select jsonb_agg(to_jsonb(c)) from claims c where c.token = $3),
				'runs', (select jsonb_agg(to_jsonb(s)) from step_starts s where s.issue = $1 and s.kind = 'retro')),
			jsonb_build_object('attempts', jsonb_build_array(jsonb_build_object(
				'id', $4::text, 'task', $7::text, 'current', true, 'launches', jsonb_build_array(
					jsonb_build_object('number', $5::bigint, 'session', $6::text, 'agent_key', $3::text))))),
			now()) returning payload::text`, worker.issue, generation, worker.token, attempt, process.Generation, worker.session, place).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	req := retroReportBy(worker.grant(t))
	completion(t, h.complete(req))
	completion(t, h.complete(req))
	changed := req
	changed.PlanReason = new("A different reason cannot replace the original receipt.")
	refused(t, h.complete(changed), http.StatusConflict, retryChangedCode)
	staged := stagedHandoffs(t, h, worker.issue)
	if len(staged) != 1 || staged[0].Attempt != attempt || staged[0].Launch != process.Generation || staged[0].Session != worker.session ||
		staged[0].Facts.Rating == nil || *staged[0].Facts.Rating != retroRating ||
		staged[0].Facts.RatingReason == nil || *staged[0].Facts.RatingReason != retroReason {
		t.Fatalf("the original worker's exact rating was not staged once: %+v", staged)
	}
	for _, fact := range facts.recorded() {
		if _, ok := fact.(intake.RetroReport); ok {
			t.Fatal("the retained rating also reached the positional writer")
		}
	}
	if _, err := pool.Exec(t.Context(), `update claims set generation = generation + 1 where token = $1`, worker.token); err != nil {
		t.Fatal(err)
	}
	refused(t, h.complete(req), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")
	var after string
	if err := pool.QueryRow(t.Context(), `select payload::text from task_workflow_imports where issue = $1`, worker.issue).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != sealed {
		t.Fatal("a report rewrote the sealed import")
	}
}

func TestASealedRetrospectiveKeepsTheOriginalReportBeforeLaunchAdoption(t *testing.T) {
	t.Parallel()
	h, _, facts := newEntryHarness(t)
	worker, generation := newRetroBesideMergeClaim(t, h)
	ref := seedRetroStepRun(t, h, worker, generation, "a", false)
	attempt := workflow.StepID(worker.issue, generation, ref.Place(), ref.Starts())
	pool := h.store.Pool()
	team, err := store.ReserveImportedTaskTeam(t.Context(), pool, worker.issue)
	if err != nil {
		t.Fatal(err)
	}
	const importID = "d48b654d-7244-464e-94f5-9ae3ca096d7f"
	var confirmed bool
	if err := pool.QueryRow(t.Context(), `select exists (select from pending_task_deliveries
		where claim_token = $1 and retro_run = $2 and confirmed_at is not null and task_launch is null)`, worker.token, generation).Scan(&confirmed); err != nil || !confirmed {
		t.Fatalf("the positional delivery did not leave a confirmed retrospective to adopt: confirmed %t, %v", confirmed, err)
	}
	var sealed string
	if err := pool.QueryRow(t.Context(), `insert into task_workflow_imports
		(issue, project, import_id, generation, tasks, legacy, payload, imported_at)
		values ($1, 'LEGION', $2::uuid, $3, '[]',
			jsonb_build_object(
				'claims', (select jsonb_agg(to_jsonb(c)) from claims c where c.token = $4),
				'runs', (select jsonb_agg(to_jsonb(s)) from step_starts s where s.issue = $1 and s.kind = 'retro'),
				'deliveries', (select jsonb_agg(to_jsonb(d)) from pending_task_deliveries d where d.claim_token = $4)),
			jsonb_build_object('attempts', jsonb_build_array(jsonb_build_object('id', $5::text,
				'task', $6::text, 'team_run', $7::text, 'current', true, 'legacy_task', 'a'))), now()) returning payload::text`,
		worker.issue, importID, generation, worker.token, attempt,
		"converted-"+uuid.NewSHA1(uuid.MustParse(importID), []byte("retro/a")).String(), team).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	originals, err := store.ReadSealedRetrospectives(t.Context(), pool, worker.issue)
	if err != nil || len(originals) != 1 {
		t.Fatalf("one original confirmed retrospective was not found: %d, %v", len(originals), err)
	}
	original := originals[0]
	if _, err := pool.Exec(t.Context(), `update claims set locator = jsonb_set(locator, '{incarnation}', to_jsonb('another-process'::text))
		where token = $1`, worker.token); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.AdoptSealedRetrospective(t.Context(), original); !errors.Is(err, store.ErrTaskCustodyChanged) {
		t.Fatalf("adopted another process of the original claim: %v", err)
	}
	if _, err := pool.Exec(t.Context(), `update claims set locator = $2::jsonb, stopped_start_row = greatest(last_start_row, 1)
		where token = $1`, worker.token, original.Worker.Locator); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.AdoptSealedRetrospective(t.Context(), original); !errors.Is(err, store.ErrTaskCustodyChanged) {
		t.Fatalf("adopted a stopped process: %v", err)
	}
	if _, err := pool.Exec(t.Context(), `update claims set stopped_start_row = 0 where token = $1`, worker.token); err != nil {
		t.Fatal(err)
	}
	req := retroReportBy(worker.grant(t))
	req.Commit = "a99e0000000000000000000000000000000000ff"
	completion(t, h.complete(req))
	adopted, err := h.store.AdoptSealedRetrospective(t.Context(), originals[0])
	process := h.stored(worker.token)
	if err != nil || !originals[0].MatchesLaunch(adopted) || adopted.Claim != worker.token || adopted.Session != worker.session ||
		adopted.ProcessGeneration != process.Generation || adopted.ProcessLocator == nil || process.Locator == nil ||
		adopted.ProcessLocator.Incarnation != process.Locator.Incarnation {
		t.Fatalf("adoption did not keep the original process and session: %+v, %v", adopted, err)
	}
	completion(t, h.complete(req))
	changed := req
	changed.PlanReason = new("A different rating reason was not the original report.")
	refused(t, h.complete(changed), http.StatusConflict, retryChangedCode)
	staged := stagedHandoffs(t, h, worker.issue)
	if len(staged) != 1 || staged[0].Attempt != attempt || staged[0].Launch != 1 || staged[0].Session != worker.session ||
		staged[0].Facts.Rating == nil || *staged[0].Facts.Rating != retroRating || len(facts.recorded()) != 0 {
		t.Fatalf("the original report did not survive the adoption race exactly once: %+v, facts %+v", staged, facts.recorded())
	}
	var after string
	if err := pool.QueryRow(t.Context(), `select payload::text from task_workflow_imports where issue = $1`, worker.issue).Scan(&after); err != nil || after != sealed {
		t.Fatalf("adoption changed the sealed import: %v", err)
	}
}

func TestTheReportOfARetroBesideTheMergeIsTaken(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	const handoffID = "00000000-0000-0000-0000-000000000001"
	const pluginCommit = "a99e0000000000000000000000000000000000ff"
	for _, tc := range []struct {
		name    string
		held    bool
		merged  bool
		commit  string
		handoff bool
	}{
		{name: "the rating and no commit"},
		{name: "the rating and the commit a plugin of the release before sends", commit: pluginCommit},
		{name: "held from merging as an earlier release held a failed merger: the rating and no commit", held: true},
		{name: "held from merging as an earlier release held a failed merger: the rating, the commit and a report, refused",
			held: true, commit: pluginCommit, handoff: true},
		{name: "in verifying after its merge: the rating and no commit", merged: true},
		{name: "in verifying after its merge: the rating and the commit a plugin of the release before sends", merged: true, commit: pluginCommit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, engine, facts := newEntryHarness(t)
			implementer, run := newRetroBesideMergeClaim(t, h)
			ref := seedRetroStepRun(t, h, implementer, run, "a", false)
			stands := phase.Merging
			if tc.held {
				heldByFailure(t, h, key, phase.Merging)
				if issue := readIssue(t, h, key); issue == nil || issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.From != phase.Merging {
					t.Fatalf("%s after the seeded hold stands %+v, want held from merging", key, issue)
				}
				stands = phase.Held
			}
			if tc.merged {
				recordPullRequest(t, h, record.PullRequestOpen)
				takeTheMerge(t, h, engine, key, "a", 42, retroStepStartedAt.Add(30*time.Minute))
				assertIssuePhase(t, h, phase.Verifying)
				if retro := runRetroRow(t, h, key, run); !retro.Open() {
					t.Fatalf("the record of %s run %d after its merge = %+v, want the retro beside the merge still open: this case proves nothing", key, run, retro)
				}
				stands = phase.Verifying
			}

			req := retroReportBy(implementer.grant(t))
			req.Commit = tc.commit
			if tc.handoff {
				req.Report = handoffID
				refused(t, h.complete(req), http.StatusBadRequest, "HANDOFF_REPORT_UNEXPECTED")
				if got := facts.recorded(); len(got) != 0 {
					t.Fatalf("facts = %#v, want none: the refused report applies nothing", got)
				}
				if retro := runRetroRow(t, h, key, run); retro.EndedAt != nil {
					t.Fatalf("the record of %s run %d after the refused report = %+v, want the retro still open", key, run, retro)
				}
				return
			}
			completion(t, h.complete(req))
			want := ratedReport(key, implementer.token, run)
			want.Task = "a"
			if got := facts.recorded(); !oneRetroReport(got, want) {
				t.Fatalf("facts = %#v, want the one report %#v", got, want)
			}
			if retro := runRetroRow(t, h, key, run); retro.EndedAt == nil || retro.Outcome != record.RetroOutcomePassed || retro.EndedBy != record.RetroEndReport {
				t.Fatalf("the record of %s run %d after the report = %+v, want the retro ended passed by its report", key, run, retro)
			}
			assertRatedRetroStep(t, h, implementer, ref)
			assertIssuePhase(t, h, stands)
			if row := phaseRowOf(t, h, key, claim.RoleImplementer); row != nil && (row.Completed() || row.HandoffCommit != "" || row.HandoffRecord != "") {
				t.Fatalf("the implementer's row after the report = %+v, want no completion, no commit and no handoff record: the report moves nothing", *row)
			}
			if tc.commit != "" {
				var recorded int
				if err := h.store.Pool().QueryRow(context.Background(), "select count(*) from outbox where issue = $1 and position($2 in payload::text) > 0",
					key, tc.commit).Scan(&recorded); err != nil {
					t.Fatalf("read the outbox of %s: %v", key, err)
				}
				if recorded != 0 {
					t.Fatalf("%d outbox rows of %s carry the report's commit %s, want none: it is recorded nowhere", recorded, key, tc.commit)
				}
			}
		})
	}

	t.Run("a retro beside the merge stopped by the merger's return", func(t *testing.T) {
		h, _, facts := newEntryHarness(t)
		implementer, run := newRetroBesideMergeClaim(t, h)
		if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			retroRun, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, run, "a"), record.TaskPlace{Kind: record.PlaceRetro},
				record.RunStart{Claim: implementer.token, StartedAt: retroStepStartedAt, Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: "a", Kind: record.PlaceRetro, Role: string(claim.RoleImplementer), Agent: string(implementer.token),
						Generation: run, StartedAt: &retroStepStartedAt}
				}})
			if err != nil {
				return err
			}
			if _, _, err := records.EndRun(ctx, tx, retroRun.Ref, ""); err != nil {
				return err
			}
			_, _, err = records.EndRetroAfterClose(ctx, tx, key, run, retroStepStartedAt.Add(time.Hour),
				record.RetroOutcomeStopped, record.RetroEndReturn)
			return err
		}); err != nil {
			t.Fatalf("end the retro beside the merge and its run by the merger's return: %v", err)
		}

		message := refused(t, h.complete(retroReportBy(implementer.grant(t))), http.StatusConflict, "RETRO_NOT_OPEN")
		if !strings.Contains(message, "stopped when the merger sent the work back") {
			t.Fatalf("the RETRO_NOT_OPEN refusal is %q, want it to name the merger's return stop", message)
		}
		if lines := h.serverLog.lines("api: a report of a retro that is not open is refused", "issue="+key, "task=a",
			fmt.Sprintf("run=%d", run), "ended_by=return"); len(lines) != 1 {
			t.Fatalf("the log lines of the refused late report = %q, want one naming %s, task a, run %d and its end by the return:\n%s",
				lines, key, run, h.serverLog.String())
		}
		if got := facts.recorded(); len(got) != 0 {
			t.Fatalf("facts = %#v, want none: the refusal is written before any fact is applied", got)
		}
		if retro := runRetroRow(t, h, key, run); retro.Open() || retro.Outcome != record.RetroOutcomeStopped || retro.EndedBy != record.RetroEndReturn {
			t.Fatalf("the record of %s run %d after the refusal = %+v, want it unchanged", key, run, retro)
		}
	})
}

func TestARetroHandoffForTaskBDoesNotReportTaskA(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, key, phase.Merging)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	generation := issueGeneration(t, h, key)
	records := record.NewStore()
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MarkRunStarted(ctx, tx, key, generation, key, retroStepStartedAt.Add(-time.Hour), true); err != nil {
			return err
		}
		for i, task := range []string{"a", "b"} {
			retro := record.TaskRetroKey{Issue: key, Generation: generation, Task: task}
			if err := records.OpenTaskRetro(ctx, tx, retro, key, retroStepStartedAt,
				retroStepStartedAt.Add(time.Minute), implementer.token, int64(i+1)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	implementer.worksTask(t, supervise.RequestDeliver{Task: retroTaskOf(key), PlanTask: "b",
		ID: "outbox:retro:b", Generation: generation, RetroRun: supervise.RetroRun(generation)})
	completion(t, h.complete(retroReportBy(implementer.grant(t))))
	want := ratedReport(key, implementer.token, generation)
	want.Task = "b"
	if got := facts.recorded(); !oneRetroReport(got, want) {
		t.Fatalf("retro handoff recorded %#v, want only the report of task b", got)
	}
}

func TestTheRefusalOfAnOlderRetroNamesItsTaskAfterTheNextGenerationRuns(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, _, facts := newEntryHarness(t)
	implementer, run := newRetroBesideMergeClaim(t, h)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		start := func(generation uint64) (record.Run, error) {
			return records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, generation, "a"), record.TaskPlace{Kind: record.PlaceRetro},
				record.RunStart{Claim: implementer.token, StartedAt: retroStepStartedAt, Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{Task: "a", Kind: record.PlaceRetro, Role: string(claim.RoleImplementer), Agent: string(implementer.token),
						Generation: ref.Generation(), StartedAt: &retroStepStartedAt}
				}})
		}
		old, err := start(run)
		if err != nil {
			return err
		}
		if _, _, err := records.EndRun(ctx, tx, old.Ref, ""); err != nil {
			return err
		}
		if _, _, err := records.EndRetroAfterClose(ctx, tx, key, run, retroStepStartedAt.Add(time.Hour),
			record.RetroOutcomeStopped, record.RetroEndReturn); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, run, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if err := records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.Implementing}); err != nil {
			return err
		}
		if err := records.CarryPlan(ctx, tx, key, run, run+1, true); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, run+1, "a"), record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning); err != nil {
			return err
		}
		_, err = start(run + 1)
		return err
	}); err != nil {
		t.Fatalf("end the old retro and start the next generation at the same place: %v", err)
	}
	refused(t, h.complete(retroReportBy(implementer.grant(t))), http.StatusConflict, "RETRO_NOT_OPEN")
	if lines := h.serverLog.lines("api: a report of a retro that is not open is refused", "issue="+key, "task=a",
		fmt.Sprintf("run=%d", run), "ended_by=return"); len(lines) != 1 {
		t.Fatalf("the log lines of the refused old report = %q, want one naming %s, task a and run %d:\n%s", lines, key, run, h.serverLog.String())
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none after the refusal", got)
	}
}
