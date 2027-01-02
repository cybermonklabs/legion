//go:build testhooks

package apitest

import (
	"cmp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TaskRun is a run that an attempt of a task holds. TaskKey is the key of the task, and the task's
// name follows from it. Team is the project whose agents run it, and the issue's own where it is "".
// TeamIssue is the issue of that team where the team took the task from another issue.
type TaskRun struct {
	ID, Issue, TaskKey, Role, Type string
	Plan                           string
	PlanVersion                    int
	Team, TeamIssue                string
	Started                        time.Time
	Starts                         []TaskRunStart
	Report                         *TaskRunReport
}

// TaskRunStart is one start of a run. A start without a session is one that no agent has taken up.
// Type is the type of its role where that is not the type of the run's.
type TaskRunStart struct {
	Session, Agent, Type string
	Place                report.Placement
	Ended                *time.Time
	Retired              bool
}

// TaskRunReport is the report that a run ended with, by its start Launch, and the time at which
// Dispatch accepted it, zero where no event tells of it.
type TaskRunReport struct {
	Launch      int
	Decision    report.TaskDecision
	Commit      string
	PullRequest *report.ResultPullRequest
	Accepted    time.Time
}

// SeedTaskRun stores run past the routes, at the times it names, and answers its id.
func SeedTaskRun(t *testing.T, database *store.Store, run TaskRun) string {
	t.Helper()
	id, team := cmp.Or(run.ID, uuid.NewString()), cmp.Or(run.Team, run.Issue[:strings.LastIndexByte(run.Issue, '-')])
	task := strings.TrimPrefix(run.TaskKey, "default/")
	definition := map[string]any{"id": task, "role": run.Role, "type": run.Type, "needs": []string{}}
	if run.TeamIssue != "" {
		definition["team_issue"] = run.TeamIssue
	}
	types := map[int]string{}
	for i, start := range run.Starts {
		if start.Type != "" {
			types[i+1] = start.Type
		}
	}
	if len(types) > 0 {
		definition["launch_role_types"] = types
	}
	SeedExec(t, database, "the attempt of "+run.TaskKey, `
		with slot as (
			insert into workflow_task_slots (issue_key, task_key, task_id, attempt) values ($1, $3, $4, $2::uuid)
			on conflict (issue_key, task_key) do update set attempt = excluded.attempt
		)
		insert into workflow_task_attempts
			(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		values ($1, $2::uuid, $3, $4, gen_random_uuid(), $5, $6, $7, $8, $9)`,
		run.Issue, id, run.TaskKey, task, team, run.Plan, run.PlanVersion, definition, run.Started)
	for i, start := range run.Starts {
		SeedExec(t, database, "a start of "+run.TaskKey, `
			insert into workflow_run_launches
				(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, agent_key, placement, ended_at, retired)
			values ($1, $2::uuid, $3, $2, 'task', 0, $3, $4, gen_random_uuid(), $5, $6, $7, $8)`,
			run.Issue, id, i+1, start.Session, start.Agent, start.Place, start.Ended, start.Retired)
	}
	if run.Report == nil {
		return id
	}
	receipt := uuid.NewString()
	SeedExec(t, database, "the report of "+run.TaskKey, `
		insert into workflow_run_reports
			(id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision, result_pull_request)
		values ($1::uuid, $2, $3::uuid, $4, 'The work.', $5, $6, '{}', $5, $7)`,
		receipt, run.Issue, id, run.Report.Launch, string(run.Report.Decision), run.Report.Commit, run.Report.PullRequest)
	if run.Report.Accepted.IsZero() {
		return id
	}
	SeedExec(t, database, "the event of that report", `
		with bumped as (
			update issues set last_seq = last_seq + 1 where key = $1 returning key, last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select key, last_seq, $2, '{"kind":"system","id":"test"}', jsonb_build_object('receipt', $3::text, 'run', $4::text), false, $5 from bumped`,
		run.Issue, report.Event, receipt, id, run.Report.Accepted)
	return id
}
