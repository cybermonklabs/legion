package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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

func seedLegacyBootIssue(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	switch issue.Phase {
	case phase.Admitted, phase.Done:
		_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
		return err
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
		role := record.PlaceRole(p.Kind, step)
		token, err := claim.NewToken(project, issue.Key, role)
		if err != nil {
			return err
		}
		started := version.GivenAt.Add(-time.Duration(len(line)-i) * time.Minute)
		kept := record.StepRecord{ID: uuid.NewString(), Task: task.Task, Step: p.Position, Kind: p.Kind, Role: string(role),
			Type: string(step.Type), Agent: string(token), Generation: issue.Generation, StartedAt: &started}
		if p.Kind == record.PlaceStep {
			kept.Role = step.Role
		}
		run := record.RunEnded
		if p == place {
			run = record.RunOpen
		}
		if _, err := tx.Exec(ctx, `insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at,
			run, record, entry, branch, role)
			values ($1, $2, $3, $4, $5, 1, $6, $7, $8, $9, 0, $10, $11)`, issue.Key, int64(issue.Generation), task.Task,
			p.Kind, p.Position, string(token), started, run, kept, task.Branch, role); err != nil {
			return fmt.Errorf("seed legacy %s run of %s: %w", at, issue.Key, err)
		}
		if p == place {
			break
		}
	}
	return records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: issue.Phase})
}
