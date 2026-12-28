package daemon

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A worker owed news of the approved design gets a news-only start. Under task synchronization a
// worker's claim that the task path holds no launch of is a session an earlier release left: a start
// of it would serve a step the task workflow does not stand at, and the outbox refuses it. So the news
// queues no start of that claim and logs why; the told row stays owed for the claim's next start. A
// claim the task path holds, and every claim without task synchronization, still gets its start.
func TestUnderTaskSynchronizationNewsQueuesNoStartOfAWorkerTheTaskPathHoldsNoLaunchOf(t *testing.T) {
	t.Parallel()
	worked := fmt.Sprintf("%s/%s@%s", reconcileChild, claim.RoleImplementer, phase.Implementing)
	for _, tc := range []struct {
		name               string
		synchronized, held bool
		starts             []string
		owned              int
	}{
		{name: "without task synchronization", starts: []string{worked}},
		{name: "under task synchronization, a claim the task path holds", synchronized: true, held: true, starts: []string{worked}},
		{name: "under task synchronization, a claim of an earlier release", synchronized: true, starts: []string{}, owned: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNewsReconcileRig(t)
			r.member(reconcileChild, reconcileRoot, phase.Implementing)
			r.told(reconcileRoot, record.AudienceHolder, 4)
			r.told(reconcileChild, record.AudienceHolder, 4)
			r.told(reconcileRoot, record.AudienceArchitect, 4)
			r.owesOpening(reconcileChild, record.AudienceHolder)
			r.holder(reconcileRoot, claim.RoleReviewer, supervise.StateIdle, 1)
			worker := r.holder(reconcileChild, claim.RoleImplementer, supervise.StateIdle, 1)
			r.holder(reconcileRoot, claim.RoleArchitect, supervise.StateWorking, 0)
			r.client.answer = func(pair record.VersionPair) (dispatch.ArtifactChanges, error) {
				return dispatch.ArtifactChanges{ArtifactID: pair.ArtifactID, From: pair.From, To: pair.To, DecisionOnly: true}, nil
			}
			logs, log := watchedLog()
			r.runner.log = log
			if tc.synchronized {
				engine := workflow.New(r.records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
				engine.UseTaskSynchronize()
				r.runner.engine = engine
			}
			if tc.held {
				r.inTx(func(tx pgx.Tx) error {
					_, err := tx.Exec(r.ctx, `with custody as (insert into task_issue_custody (issue) values ($1) returning team_run)
						insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run)
						select $1, 'converted-a', gen_random_uuid(), 1, $2, team_run from custody`, reconcileChild, string(worker))
					return err
				})
			}

			if err := r.reconcile(0); err != nil {
				t.Fatalf("settle the tree's news: %v", err)
			}

			if got := startsTo(r.newsStarts()); !slices.Equal(got, tc.starts) {
				t.Fatalf("the news queued the news-only starts %q, want %q", got, tc.starts)
			}
			lines := releaseLogLines(logs, newsTaskOwnedLine)
			if len(lines) != tc.owned {
				t.Fatalf("the news logged %q as starts of workers the task workflow owns, want %d", lines, tc.owned)
			}
			for _, line := range lines {
				if !strings.Contains(line, "claim="+string(worker)) || !strings.Contains(line, newsTaskOwnedReason) {
					t.Fatalf("the news logged %q, want it to name the claim %s and the reason %q", line, worker, newsTaskOwnedReason)
				}
			}
			if owed := r.toldOf(reconcileChild, record.AudienceHolder); tc.owned > 0 && !owed.OpeningOwed {
				t.Fatalf("the told row of %s's holder is %+v after the news queued no start, want its opening still owed", reconcileChild, owed)
			}
		})
	}
}
