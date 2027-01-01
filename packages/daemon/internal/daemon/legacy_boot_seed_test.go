package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	planmodel "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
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
	Session     string
	Model       string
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
	if run.Session != "" {
		kept.Session, kept.Model = &run.Session, &run.Model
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
