package store

import (
	"context"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func TaskWaitLaunches(ctx context.Context, pool *Pool, token claim.Token, generation uint64, session string) ([]SavedTaskLaunch, error) {
	return taskLaunchList(ctx, pool, `where l.claim_token = $1 and l.process_generation = $2 and l.session = $3
		and l.ended_at is null`, token, generation, session)
}

func TaskWaitLaunch(ctx context.Context, pool *Pool, issue, task, attempt string, number uint64) (SavedTaskLaunch, bool, error) {
	launches, err := taskLaunchList(ctx, pool, `where l.issue = $1 and l.task_key = $2 and l.attempt::text = $3
		and l.launch = $4`, issue, task, attempt, number)
	if err != nil || len(launches) == 0 {
		return SavedTaskLaunch{}, false, err
	}
	return launches[0], true, nil
}

func (l SavedTaskLaunch) TaskWaitProof() report.TaskWaitProof {
	return report.TaskWaitProof{Task: l.Task, Attempt: l.Attempt, Launch: l.Launch, Session: l.Session,
		TeamRun: l.TeamRun, BindingID: l.BindingID}
}
