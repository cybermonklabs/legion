package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seedPredecessor writes the seed of a store cut before 20261225051501_retained_task_history, or before
// 20261226171259_admission_slot_reservations, in one transaction.
// Today's issue write reads the observed step role from retained_runs and retained_tasks, views that migration puts
// over step_starts and plan_tasks. Each release before it read the same rows from step_starts and plan_tasks, whose
// columns the views keep under the same names. So for the seed only, views of those names stand over the
// predecessor's own tables.
// Today's slot write skips a slot that a pending admission reservation holds. Each release before
// 20261226171259 had no reservations and wrote the slot without that check, so for the seed only an empty
// admission_slot_reservations stands in, which makes today's write the earlier one.
// Today's pull request write sets pull_requests.head_confirmed, which 20261225095322 adds, and reads
// plan_tasks.does_not_merge, which 20261224173145 adds; apart from those columns its insert is the one of
// legion-v34.1.0. Each migration adds its column with a default and no backfill, so for the seed only, stand-in
// columns with those defaults let today's write store the row the earlier release wrote. They stand before the
// views, so retained_tasks shows does_not_merge.
// The seed drops each stand-in before it commits: the migrations then create their own relations and columns.
func seedPredecessor(ctx context.Context, pool store.TxPool, write func(context.Context, pgx.Tx) error) error {
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var retained, reserving, confirming, optingOut bool
		if err := tx.QueryRow(ctx, `select to_regclass('retained_runs') is not null,
			to_regclass('admission_slot_reservations') is not null,
			exists (select from information_schema.columns
				where table_schema = current_schema() and table_name = 'pull_requests' and column_name = 'head_confirmed'),
			exists (select from information_schema.columns
				where table_schema = current_schema() and table_name = 'plan_tasks' and column_name = 'does_not_merge')`,
		).Scan(&retained, &reserving, &confirming, &optingOut); err != nil {
			return fmt.Errorf("read which of today's relations and columns the predecessor store holds: %w", err)
		}
		if !optingOut {
			if _, err := tx.Exec(ctx, `alter table plan_tasks add column does_not_merge boolean not null default false`); err != nil {
				return fmt.Errorf("stand in the merge opt-out column for the predecessor's reads of its tasks: %w", err)
			}
		}
		if !confirming {
			if _, err := tx.Exec(ctx, `alter table pull_requests add column head_confirmed boolean not null default false`); err != nil {
				return fmt.Errorf("stand in the confirmed-head column for the predecessor's pull request writes: %w", err)
			}
		}
		if !retained {
			if _, err := tx.Exec(ctx, `create view retained_runs as select * from step_starts;
				create view retained_tasks as select * from plan_tasks;
				create view retained_roles as select * from plan_steps;
				create view retained_phases as select * from phases`); err != nil {
				return fmt.Errorf("name the predecessor's runs, tasks, steps and phases as today's release reads them: %w", err)
			}
		}
		if !reserving {
			if _, err := tx.Exec(ctx, `create table admission_slot_reservations (issue text, tree text, slot_index integer)`); err != nil {
				return fmt.Errorf("stand in an empty admission reservation table for the predecessor's slot writes: %w", err)
			}
		}
		if err := write(ctx, tx); err != nil {
			return err
		}
		if !retained {
			if _, err := tx.Exec(ctx, `drop view retained_runs, retained_tasks, retained_roles, retained_phases`); err != nil {
				return fmt.Errorf("drop the predecessor's views before the migration creates its own: %w", err)
			}
		}
		if !reserving {
			if _, err := tx.Exec(ctx, `drop table admission_slot_reservations`); err != nil {
				return fmt.Errorf("drop the stand-in admission reservation table before the migration creates its own: %w", err)
			}
		}
		if !confirming {
			if _, err := tx.Exec(ctx, `alter table pull_requests drop column head_confirmed`); err != nil {
				return fmt.Errorf("drop the stand-in confirmed-head column before the migration adds its own: %w", err)
			}
		}
		if !optingOut {
			if _, err := tx.Exec(ctx, `alter table plan_tasks drop column does_not_merge`); err != nil {
				return fmt.Errorf("drop the stand-in merge opt-out column before the migration adds its own: %w", err)
			}
		}
		return nil
	})
}

// putV34Plan writes a plan version with the SQL of record.PutPlan at legion-v34.1.0, the release whose schema
// bootFixtureLastMigration cuts. Today's PutPlan writes plan_tasks.does_not_merge (20261224173145) and the
// retained task history (20261225051501), which that schema has not.
func putV34Plan(ctx context.Context, tx pgx.Tx, v record.PlanVersion, tasks []record.PlanTask, steps []record.PlanStep) error {
	describe := fmt.Sprintf("put version %d of the plan of %s at generation %d as legion-v34.1.0", v.Version, v.Issue, v.Generation)
	added := v.Added
	if added == nil {
		added = []string{}
	}
	if _, err := tx.Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at, added)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`,
		v.Issue, int64(v.Generation), v.Version, v.Source, v.ArtifactID, string(v.GivenBy), v.GivenAt, added); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	for _, task := range tasks {
		if task.Issue != v.Issue || task.Generation != v.Generation || task.BlockID != "" {
			return fmt.Errorf("%s: task %s is of %s at generation %d with block %q; the seed writes no block", describe,
				task.Task, task.Issue, task.Generation, task.BlockID)
		}
		moves := []byte("{}")
		if len(task.Counts.BackwardMoves) > 0 {
			encoded, err := json.Marshal(task.Counts.BackwardMoves)
			if err != nil {
				return fmt.Errorf("%s: task %s: %w", describe, task.Task, err)
			}
			moves = encoded
		}
		needs := task.Needs
		if needs == nil {
			needs = []string{}
		}
		if _, err := tx.Exec(ctx, `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, merges,
			steps_by_default, state, stopped_reason, running_kind, position, pass, backward_moves, block_id)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
			v.Issue, int64(v.Generation), task.Task, task.PlanVersion, task.BlockText, needs, task.Merges,
			task.StepsByDefault, task.State, task.StoppedReason, task.Place.Kind, task.Place.Position,
			task.Counts.Pass, moves, task.BlockID); err != nil {
			return fmt.Errorf("%s: task %s: %w", describe, task.Task, err)
		}
	}
	for _, step := range steps {
		if _, err := tx.Exec(ctx, `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent, together)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			v.Issue, int64(v.Generation), step.Task, step.Position, step.Role, step.Type, step.AgentKey, string(step.Agent), step.Together); err != nil {
			return fmt.Errorf("%s: step %d of task %s: %w", describe, step.Position, step.Task, err)
		}
		if name := step.AgentName(); step.AgentKey != "" && name != "" {
			if _, err := tx.Exec(ctx, `insert into plan_key_names (issue, name, agent_key, generation) values ($1, $2, $3, $4)
				on conflict (issue, name) do update set agent_key = excluded.agent_key,
				generation = greatest(plan_key_names.generation, excluded.generation)`, v.Issue, string(name), step.AgentKey, int64(v.Generation)); err != nil {
				return fmt.Errorf("%s: the name %s of key %s: %w", describe, name, step.AgentKey, err)
			}
		}
	}
	return nil
}

func putLegacyPlan(ctx context.Context, tx pgx.Tx, version record.PlanVersion, tasks []record.PlanTask, steps []record.PlanStep) error {
	if _, err := tx.Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, $2, $3, $4, $5, $6, $7)`, version.Issue, int64(version.Generation), version.Version, version.Source,
		version.ArtifactID, string(version.GivenBy), version.GivenAt); err != nil {
		return fmt.Errorf("seed the legacy plan of %s: %w", version.Issue, err)
	}
	for _, task := range tasks {
		if _, err := tx.Exec(ctx, `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs,
			steps_by_default, state, running_kind, position, branch)
			values ($1, $2, $3, $4, $5, coalesce($6::text[], '{}'), $7, $8, $9, $10, $11)`, task.Issue, int64(task.Generation),
			task.Task, task.PlanVersion, task.BlockText, task.Needs, task.StepsByDefault, task.State, task.Place.Kind, task.Place.Position,
			task.Branch); err != nil {
			return fmt.Errorf("seed legacy task %s of %s: %w", task.Task, task.Issue, err)
		}
		if task.Branch != "" {
			if _, err := tx.Exec(ctx, `insert into plan_branches (issue, generation, branch, one_task) values ($1, $2, $3, $4)`,
				task.Issue, int64(task.Generation), task.Branch, len(tasks) == 1); err != nil {
				return fmt.Errorf("seed branch %s of %s: %w", task.Branch, task.Issue, err)
			}
		}
	}
	for _, step := range steps {
		if _, err := tx.Exec(ctx, `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent, together)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, step.Issue, int64(step.Generation), step.Task, step.Position,
			step.Role, step.Type, step.AgentKey, string(step.Agent), step.Together); err != nil {
			return fmt.Errorf("seed legacy step %d of task %s of %s: %w", step.Position, step.Task, step.Issue, err)
		}
		if name := step.AgentName(); step.AgentKey != "" && name != "" {
			if _, err := tx.Exec(ctx, `insert into plan_key_names (issue, name, agent_key, generation) values ($1, $2, $3, $4)
				on conflict (issue, name) do update set agent_key = excluded.agent_key,
				generation = greatest(plan_key_names.generation, excluded.generation)`,
				step.Issue, string(name), step.AgentKey, int64(step.Generation)); err != nil {
				return fmt.Errorf("seed legacy agent %s of %s: %w", name, step.Issue, err)
			}
		}
	}
	return nil
}

func putLegacyOpenPullRequest(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
	_, err := tx.Exec(ctx, `insert into pull_requests (issue, repo, number, branch, base, head_sha, head_updated_at,
		failing, check_runs, generation, snapshot, state, checked_head, mergeability, merge_state, state_read_at,
		review_seen, review_seen_at, review_applied, review_applied_at, direct_review, fix_attempts, blocked_attempts, head_counted)
		values ($1,$2,$3,$4,$5,$6,$7,coalesce($8::jsonb,'[]'),coalesce($9::jsonb,'null'),$10,'','open',$11,$12,$13,$14,
		$15,$16,$17,$18,$19,0,0,'')`, pr.Issue, pr.Repo, pr.Number, pr.Branch, pr.Base, pr.HeadSHA, pr.HeadUpdatedAt,
		pr.Failing, pr.CheckRuns, pr.Generation, pr.CheckedHead, pr.Mergeability, pr.MergeState, pr.StateReadAt,
		pr.ReviewSeen.ID, pr.ReviewSeen.SubmittedAt, pr.ReviewApplied.ID, pr.ReviewApplied.SubmittedAt, pr.DirectReview)
	return err
}

type legacyStepRun struct {
	Step        record.PlanStep
	Kind        string
	Claim       claim.Token
	Starts      int64
	Entry       record.RunEntry
	StartedAt   time.Time
	Mark        record.StepRun
	PullRequest *record.RunPullRequest
	StartCommit string
	EndCommit   string
}

func putLegacyStepRun(ctx context.Context, tx pgx.Tx, version record.PlanVersion, branch string, run legacyStepRun) error {
	kind, position := run.Kind, run.Step.Position
	switch kind {
	case "":
		kind = record.PlaceStep
	case record.PlaceRetro, record.PlaceMerge:
		position = 0
	}
	step := record.StepPlace{Task: run.Step.Task, Kind: kind, Place: position}
	role := record.PlaceRole(kind, run.Step)
	keptRole := run.Step.Role
	if kind != record.PlaceStep {
		keptRole = string(role)
	}
	kept := record.StepRecord{ID: workflow.StepID(version.Issue, version.Generation, step, run.Starts), Task: step.Task,
		Step: step.Place, Kind: kind, Role: keptRole, Type: string(run.Step.Type), Agent: string(run.Claim),
		Generation: version.Generation, StartedAt: &run.StartedAt}
	if run.StartCommit != "" {
		kept.StartCommit = &run.StartCommit
	}
	var repo *string
	var number *int
	if pr := run.PullRequest; pr != nil {
		repo, number = &pr.Repo, &pr.Number
	}
	entry := run.Entry
	if _, err := tx.Exec(ctx, `insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at,
		run, record, entry, entry_task, given_task, entry_from, entry_moved_back, plan_artifact, plan_version, branch, role,
		pr_repo, pr_number, start_commit, end_commit, given_pull_known, given_pull_repo, given_pull_number)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19,
			$20, $21, $22, $23, $24, $25, $26)`, version.Issue, int64(version.Generation), step.Task, kind, position,
		run.Starts, string(run.Claim), run.StartedAt, run.Mark, kept, entry.Entry, entry.Task, entry.Given, string(entry.From),
		entry.MovedBack, version.ArtifactID, version.Version, branch, role,
		repo, number, run.StartCommit, run.EndCommit, entry.GivenPull.Known, entry.GivenPull.Repo, entry.GivenPull.Number); err != nil {
		return fmt.Errorf("seed %s's predecessor run of task %s at %s %d, start %d: %w",
			version.Issue, step.Task, kind, position, run.Starts, err)
	}
	return nil
}

func seedLegacyBootIssue(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	switch issue.Phase {
	case phase.Admitted:
		issue.OwnState = record.IssueAdmitted
		return records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase})
	case phase.Done:
		issue.OwnState = record.IssueDone
		return records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase})
	}
	steps := record.NameAgents(nil, nil, nil, record.TodaysSteps)
	for i := range steps {
		steps[i].Issue, steps[i].Generation = issue.Key, issue.Generation
	}
	line := record.Line(steps, true)
	place, ok := record.PlaceOn(line, issue.Phase)
	if !ok {
		return fmt.Errorf("seed %s: the legacy default plan has no place for %s", issue.Key, issue.Phase)
	}
	version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Source: record.PlanSourceDefault,
		GivenAt: time.Now().UTC().Truncate(time.Microsecond)}
	task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: planmodel.DefaultTask, BlockText: "The project's default steps.",
		StepsByDefault: true, State: record.TaskRunning, Place: place, Branch: claim.IssueBranch(issue.Key)}
	if err := putLegacyPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
		return err
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	for i, at := range line {
		p, _ := record.PlaceOn(line, at)
		step, _ := record.StepAt(steps, p)
		step.Task = task.Task
		role := record.PlaceRole(p.Kind, step)
		token, err := claim.NewToken(project, issue.Key, role)
		if err != nil {
			return err
		}
		started := version.GivenAt.Add(-time.Duration(len(line)-i) * time.Minute)
		mark := record.RunEnded
		if p == place {
			mark = record.RunOpen
		}
		if err := putLegacyStepRun(ctx, tx, version, task.Branch, legacyStepRun{
			Step: step, Kind: p.Kind, Claim: token, Starts: 1, StartedAt: started, Mark: mark,
		}); err != nil {
			return err
		}
		if p == place {
			break
		}
	}
	return records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase})
}
