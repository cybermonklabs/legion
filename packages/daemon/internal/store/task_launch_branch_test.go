package store

import (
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
	seedTaskCustodyIssue(t, st)
	worker := tmuxClaim("legion-LEGION-209-implementer")
	// The claim is written with the columns of this schema: PutClaim also writes the columns that later migrations add.
	if _, err := st.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, 0, 0, 0, 0)`,
		worker.Token, worker.Project, worker.Tree, worker.Issue, worker.Role, worker.Generation, worker.Session, worker.SessionFile, worker.State); err != nil {
		t.Fatal(err)
	}
	start := func(task string, session bool) SavedTaskLaunch {
		t.Helper()
		take, err := st.ReserveTaskTake(ctx, worker.Issue, task, 1)
		if err != nil {
			t.Fatal(err)
		}
		attempt := uuid.NewString()
		if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
			t.Fatal(err)
		}
		saved := SavedTaskLaunch{
			TaskLaunch:      claim.TaskLaunch{Issue: worker.Issue, Task: task, Attempt: attempt, Launch: 1},
			TaskLaunchProof: claim.TaskLaunchProof{TeamRun: take.TeamRun},
			Claim:           worker.Token,
		}
		if err := st.Pool().QueryRow(ctx, `insert into task_agent_launches
			(issue, task_key, team_run, attempt, launch, claim_token)
			values ($1, $2, $3, $4, 1, $5) returning binding_id::text`,
			saved.Issue, saved.Task, saved.TeamRun, saved.Attempt, saved.Claim).Scan(&saved.BindingID); err != nil {
			t.Fatal(err)
		}
		if session {
			if err := st.RecordTaskSession(ctx, saved, worker.Session); err != nil {
				t.Fatal(err)
			}
		}
		return saved
	}
	ran, unstarted := start("ran", true), start("unstarted", false)
	if applied := migrateThrough(t, st, taskLaunchBranchVersion); applied != 1 {
		t.Fatalf("the migration up applied %d migrations, want one", applied)
	}
	after := start("after", false)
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
	if err := st.RecordTaskLaunchBranch(ctx, after, "legion/LEGION-209.after"); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskLaunchBranch(ctx, after, "legion/LEGION-209.renamed"); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskSession(ctx, after, worker.Session); err != nil {
		t.Fatal(err)
	}
	if got := read(after); got.Branch == nil || *got.Branch != "legion/LEGION-209.after" || got.RanBefore {
		t.Errorf("after two records and its session the launch reads %+v, want the first branch legion/LEGION-209.after", got)
	}
	if err := st.RecordTaskLaunchBranch(ctx, ran, "legion/LEGION-209.ran"); err != nil {
		t.Fatal(err)
	}
	if got := read(ran); got.Branch != nil || !got.RanBefore {
		t.Errorf("the launch that ran before the upgrade reads %+v after a record, want no branch and the mark kept", got)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	upgraded, err := st.ReadTaskLaunch(ctx, ran.TaskLaunch, ran.TeamRun)
	if err != nil || upgraded.BindingID != ran.BindingID || upgraded.PreparedPod != nil {
		t.Fatalf("read the pre-upgrade launch after migration: got %+v, error %v, want binding %s without a prepared pod",
			upgraded, err, ran.BindingID)
	}
}
