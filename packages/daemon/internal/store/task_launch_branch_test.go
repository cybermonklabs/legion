package store

import (
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/taskbranch"
)

const taskLaunchBranchVersion = 20261231044700

func TestALaunchFromBeforeTheUpgradeIsMarkedAndTheFirstRecordedBranchStands(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	ctx := t.Context()
	migrateThrough(t, st, taskLaunchBranchVersion-1)
	rows, err := os.ReadFile("testdata/legion-v43.2.0-task-launches.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, string(rows)); err != nil {
		t.Fatalf("load the rows legion-v43.2.0 wrote: %v", err)
	}
	released := func(task string) SavedTaskLaunch {
		t.Helper()
		var saved SavedTaskLaunch
		if err := st.Pool().QueryRow(ctx, `select issue, task_key, attempt::text, launch, team_run::text, binding_id::text, claim_token
			from task_agent_launches where task_key = $1`, task).
			Scan(&saved.Issue, &saved.Task, &saved.Attempt, &saved.Launch, &saved.TeamRun, &saved.BindingID, &saved.Claim); err != nil {
			t.Fatalf("read the launch of task %s that legion-v43.2.0 wrote: %v", task, err)
		}
		return saved
	}
	ran, unstarted := released("ran"), released("unstarted")
	if applied := migrateThrough(t, st, taskLaunchBranchVersion); applied != 1 {
		t.Fatalf("the migration up applied %d migrations, want one", applied)
	}
	worker := tmuxClaim("legion-LEGION-209-implementer")
	after := SavedTaskLaunch{
		TaskLaunch: claim.TaskLaunch{Issue: worker.Issue, Task: "after", Attempt: uuid.NewString(), Launch: 1},
		Claim:      worker.Token,
	}
	if err := st.Pool().QueryRow(ctx, `insert into task_take_requests
		(issue, task_key, team_run, readiness_revision, attempt, reserved_outbox_row)
		select issue, $2::text, team_run, 1, $3::uuid, nextval(pg_get_serial_sequence('outbox', 'id')::regclass)
		from task_issue_custody where issue = $1
		returning team_run::text`, after.Issue, after.Task, after.Attempt).Scan(&after.TeamRun); err != nil {
		t.Fatalf("seed the recorded take for %s: %v", after.Task, err)
	}
	if err := st.Pool().QueryRow(ctx, `insert into task_agent_launches
		(issue, task_key, team_run, attempt, launch, claim_token)
		values ($1, $2, $3, $4, 1, $5) returning binding_id::text`,
		after.Issue, after.Task, after.TeamRun, after.Attempt, after.Claim).Scan(&after.BindingID); err != nil {
		t.Fatal(err)
	}
	read := func(saved SavedTaskLaunch) taskbranch.Launch {
		t.Helper()
		got, err := st.TaskLaunchBranches(ctx, saved.Issue)
		if err != nil || len(got) != 3 {
			t.Fatalf("the launches of %s = %+v, %v, want three", saved.Issue, got, err)
		}
		for _, l := range got {
			if l.TaskKey == saved.Task && l.Attempt == saved.Attempt {
				return l
			}
		}
		t.Fatalf("the launches of %s = %+v, want one of task %s", saved.Issue, got, saved.Task)
		return taskbranch.Launch{}
	}
	for _, tc := range []struct {
		saved  SavedTaskLaunch
		before bool
	}{{ran, true}, {unstarted, false}, {after, false}} {
		if got := read(tc.saved); got.Branch != nil || got.RanBefore != tc.before {
			t.Errorf("task %s reads %+v, want no branch and ran before the upgrade = %t", tc.saved.Task, got, tc.before)
		}
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if held, err := st.RecordTaskLaunchBranch(ctx, after, "legion/LEGION-209.after"); err != nil || held != "legion/LEGION-209.after" {
		t.Fatalf("the first record answers %q, %v, want legion/LEGION-209.after", held, err)
	}
	if held, err := st.RecordTaskLaunchBranch(ctx, after, "legion/LEGION-209.renamed"); err != nil || held != "legion/LEGION-209.after" {
		t.Fatalf("the second record answers %q, %v, want the first branch legion/LEGION-209.after", held, err)
	}
	if err := st.RecordTaskSession(ctx, after, worker.Session); err != nil {
		t.Fatal(err)
	}
	if got := read(after); got.Branch == nil || *got.Branch != "legion/LEGION-209.after" || got.RanBefore {
		t.Errorf("after two records and its session the launch reads %+v, want the first branch legion/LEGION-209.after", got)
	}
	if held, err := st.TaskLaunchBranch(ctx, after); err != nil || held != "legion/LEGION-209.after" {
		t.Errorf("the launch's own read answers %q, %v, want legion/LEGION-209.after", held, err)
	}
	if held, err := st.RecordTaskLaunchBranch(ctx, ran, "legion/LEGION-209.ran"); err != nil || held != "" {
		t.Fatalf("the record of the launch that ran before the upgrade answers %q, %v, want no branch", held, err)
	}
	if got := read(ran); got.Branch != nil || !got.RanBefore {
		t.Errorf("the launch that ran before the upgrade reads %+v after a record, want no branch and the mark kept", got)
	}
	upgraded, err := st.ReadTaskLaunch(ctx, ran.TaskLaunch, ran.TeamRun)
	if err != nil || upgraded.BindingID != ran.BindingID || upgraded.PreparedPod != nil {
		t.Fatalf("read the pre-upgrade launch after migration: got %+v, error %v, want binding %s without a prepared pod",
			upgraded, err, ran.BindingID)
	}
}
