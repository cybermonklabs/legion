package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A merge-queue notice held through a project pause wakes the merger under that pause,
// not under an earlier release that had already stopped the merger.
func TestAHeldMergeQueueNoticeWakesARoleReleasedBeforeThePauseWithThatPause(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) { cfg.Gates.Design = config.DesignGateOff.Steps() })
	issue := r.issue(1)
	head := "c0de000000000000000000000000000000000001"
	r.seed(r.root(issue, phase.Merging), r.running(issue, claim.RoleArchitect, supervise.StateIdle),
		r.released(issue, claim.RoleMerger))
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(r.ctx, tx, record.PullRequest{Issue: issue, Repo: liveRepo, Number: 42,
			Branch: "legion/" + issue, Base: "main", HeadSHA: head, HeadUpdatedAt: r.clock.Now().Add(-time.Hour).UTC(),
			State: record.PullRequestOpen})
	}); err != nil {
		t.Fatalf("record the pull request of %s: %v", issue, err)
	}
	if _, err := r.pool.Exec(r.ctx, `insert into pod_releases (project, issue, generation, roles, at)
		values ($1, $2, 1, 'merger', $3)`, r.project, issue, r.clock.Now().UTC().Add(-2*time.Hour)); err != nil {
		t.Fatalf("record a release of %s's pod: %v", issue, err)
	}
	r.boot()

	pause := r.pauseProject()
	r.awaitState(r.token(issue, claim.RoleArchitect), supervise.StateSuspended, "the pause stops the idle architect")
	if got := r.count(`select count(*) from project_pause_stops where claim = $1`, string(r.token(issue, claim.RoleMerger))); got != 0 {
		t.Fatalf("the pause recorded %d stops of the already released merger, want none", got)
	}
	notice := r.enqueue(issue, record.MergeQueueRemoval{Number: 42, Head: head})
	r.resumeProject()
	if got := r.heldByPause(notice); got != pause.ID {
		t.Fatalf("the resume marked the held notice with pause %d, want %d", got, pause.ID)
	}
	testwait.Eventually(t, "the held notice to wake the merger", func() bool {
		return r.count(`select count(*) from pod_resumes where issue = $1 and role = 'merger' and kind = $2`, issue, pods.WakeDelivery) == 1
	})
	var held *int64
	var release int64
	if err := r.pool.QueryRow(r.ctx, `select pause_id, release_id from pod_resumes where issue = $1 and role = 'merger' and kind = $2`,
		issue, pods.WakeDelivery).Scan(&held, &release); err != nil {
		t.Fatalf("read the notice's wake: %v", err)
	}
	if held == nil || *held != pause.ID || release != 0 {
		t.Fatalf("the held notice's wake is marked with pause %v and release %d, want pause %d and no release", held, release, pause.ID)
	}
}
