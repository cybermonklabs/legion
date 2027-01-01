package store

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestTheOpenRetrosOfAnIssueAreThoseWhoseLaunchHasNotEnded(t *testing.T) {
	t.Parallel()
	const issue, other = "LEGION-209", "LEGION-210"
	st, ctx := migratedStore(t), t.Context()
	execAll(t, st, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-209', 'LEGION', 'LEGION-209', 'Closed', 'done', 1, 'done', 'A', 1),
		('LEGION-210', 'LEGION', 'LEGION-210', 'Another', 'done', 1, 'done', 'B', 1)`)
	launch := func(team, issue, task string, agent claim.Agent, ends ...bool) claim.Token {
		t.Helper()
		worker, err := claim.AgentToken("legion", team, agent)
		if err != nil {
			t.Fatal(err)
		}
		take, err := st.ReserveTaskTake(ctx, team, task, 1)
		if err == nil && team != issue {
			take, err = st.ReserveOutsideTaskTake(ctx, team, take.TeamRun, issue, task, 1, `{}`)
		}
		if err != nil {
			t.Fatal(err)
		}
		attempt := uuid.NewString()
		if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
			t.Fatal(err)
		}
		for i, end := range ends {
			if _, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: issue, Task: task, Attempt: attempt, Launch: uint64(i) + 1}, take.TeamRun, worker); err != nil {
				t.Fatal(err)
			}
			if !end {
				continue
			}
			if _, err := st.Pool().Exec(ctx, `update task_agent_launches set ended_at = now() where attempt = $1::uuid and launch = $2`, attempt, i+1); err != nil {
				t.Fatal(err)
			}
		}
		return worker
	}
	first := launch(issue, issue, claim.RetroTaskPrefix+"1/default/build", "task-a1", false)
	again := launch(issue, issue, claim.RetroTaskPrefix+"1/default/check", "task-b2", true, false)
	launch(issue, issue, claim.RetroTaskPrefix+"1/default/ended", "task-c3", true)
	launch(issue, issue, "build", "implementer", false)
	launch(other, other, claim.RetroTaskPrefix+"1/default/build", "task-d4", false)
	launch(other, issue, claim.RetroTaskPrefix+"1/default/outside", "task-e5", false)
	if got, err := st.OpenRetroClaims(ctx, issue); err != nil || !slices.Equal(got, []claim.Token{first, again}) {
		t.Fatalf("the open retros of %s = %v, %v; want %v", issue, got, err, []claim.Token{first, again})
	}
}
