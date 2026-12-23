package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// releaseStoppedClaims holds claims the boot found stopped by a project release. For claims
// the boot brings back, notices wait until Envoy names the claim's own session as the live holder.
// A claim leaves the set when that holder is observed or when the claim fails, retires or is
// suspended by another source. A nil set holds no claims.
type releaseStoppedClaims struct {
	mu     sync.Mutex
	tokens map[claim.Token]struct{}
}

func readReleaseStoppedClaims(ctx context.Context, st *store.Store, project string, claims []supervise.Claim, log *slog.Logger) (*releaseStoppedClaims, error) {
	release, found, err := st.ReadProjectRelease(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("read the newest project release of %s: %w", project, err)
	}
	stopSet := map[claim.Token]bool{}
	if found {
		view, err := api.ProjectReleaseResponseOf(release)
		if err != nil {
			log.Warn("legion daemon: the boot could not read which claims the newest project release stopped; it reads only the claims still stored suspended by it",
				"release", release.ID, "error", err)
		}
		for _, line := range view.Result.Claims {
			// The result also lists intended stops that did not happen. An unknown outcome
			// must keep the gate: a later boot can find such a claim already started.
			if line.Ended == "" || line.Ended == api.ReleasedClaimEnd(supervise.SuspendedByProjectRelease) {
				stopSet[line.Token] = true
			}
		}
	}
	return newReleaseStoppedClaims(claims, stopSet), nil
}

// Rebuild the set even for a claim an earlier boot already started: neither a ready nor a turn
// records whether the session took the role before the daemon restarted.
func newReleaseStoppedClaims(claims []supervise.Claim, stopSet map[claim.Token]bool) *releaseStoppedClaims {
	stopped := &releaseStoppedClaims{tokens: map[claim.Token]struct{}{}}
	for _, c := range claims {
		if c.ProjectReleased() || stopSet[c.Token] && (supervise.IsStarting(c.State) || supervise.SaidReady(c.State)) {
			stopped.tokens[c.Token] = struct{}{}
		}
	}
	return stopped
}

// contains releases the set's lock before any caller reads the listener. The boot fills the
// set once; later calls only remove claims.
func (s *releaseStoppedClaims) contains(token claim.Token) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, stopped := s.tokens[token]
	return stopped
}

// releaseComingBack waits for a release-stopped claim that has started, without making a new
// start. A ready or running agent does not prove ownership: its claim of the Envoy role may
// still be in flight. A claim still stopped by the release is handled by bootStartComing.
func (r *outbox) releaseComingBack(ctx context.Context, held supervise.ClaimView) (bool, error) {
	if held.ProjectReleased() || !r.releaseStopped.contains(held.Token) {
		return false, nil
	}
	if supervise.IsStarting(held.State) {
		return true, nil
	}
	if supervise.SaidReady(held.State) {
		if held.Session == "" {
			return true, nil
		}
		if r.notices == nil {
			return false, fmt.Errorf("read the release-stopped role %s: no Envoy publisher", held.Token)
		}
		holder, state, err := r.notices.RoleHolder(ctx, string(held.Token))
		if err != nil {
			return false, fmt.Errorf("read the Envoy holder of release-stopped role %s: %w", held.Token, err)
		}
		if holder != held.Session || state != notify.StateLive {
			return true, nil
		}
	}
	r.releaseStopped.settled(held.Token)
	return false, nil
}

// settled removes a claim whose release start no longer holds deliveries.
func (s *releaseStoppedClaims) settled(token claim.Token) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, token)
}

func (r *outbox) awaitsBootStart(ctx context.Context, held supervise.ClaimView, detail string) error {
	waits, err := r.bootStartComing(ctx, held)
	if err != nil || !waits {
		return err
	}
	if err := r.launchParked(held, detail); err != nil {
		return err
	}
	return bootStartWait(detail, held)
}

// gives a claim the project release stopped (awaitsBootStart, claimWake.bootStart). Two claims
// wait:
//
//	(releaseComingBack): while wake pacing parks the launch (launchParked), while it comes up,
//	and while the listener names no matching live holder. After the park, the row retries on
//	its own backoff.
func (r *outbox) bootStartComing(ctx context.Context, held supervise.ClaimView) (bool, error) {
	if waits, err := r.releaseComingBack(ctx, held); waits || err != nil {
		return waits, err
	}
	if !held.ProjectReleased() {
		return false, nil
	}
	issue, err := r.issue(ctx, held.Issue)
	if err != nil {
		return false, err
	}
	if !record.InWorkflow(issue) {
		return r.bootStartsOutOfWorkflow(ctx, issue, held.Token, held.Role)
	}
	runs, err := r.inRunningTree(ctx, issue)
	if err != nil || !runs {
		return false, err
	}
	left, err := r.leftToTaskRestart(ctx, issue, held.Role)
	return err == nil && !left, err
}

func (r *outbox) inRunningTree(ctx context.Context, issue record.Issue) (bool, error) {
	if !record.InWorkflow(issue) {
		return false, nil
	}
	var runs bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		root, err := r.records.Issue(ctx, tx, issue.Tree)
		if err != nil || root == nil {
			return err
		}
		runs, err = record.TreeRunning(ctx, r.records, tx, *root, r.gatedSteps)
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the tree of %s runs: %w", issue.Key, err)
	}
	return runs, nil
}

func (r *outbox) leftToTaskRestart(ctx context.Context, issue record.Issue, role claim.Role) (bool, error) {
	if !record.HeldFor(issue, record.HoldTaskStopped) {
		return false, nil
	}
	var left bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		left, err = workflow.LeftToTaskRestart(ctx, r.records, tx, issue, role)
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the next boot leaves the %s of %s to its stopped task's restart: %w", role, issue.Key, err)
	}
	return left, nil
}

func (r *outbox) bootStartsOutOfWorkflow(ctx context.Context, issue record.Issue, token claim.Token, role claim.Role) (bool, error) {
	var starts bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		start, err := workflow.OutOfWorkflowStartOf(ctx, r.records, tx, issue, token, role, r.now())
		starts = start.Starts()
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the next boot starts the %s of %s: %w", role, issue.Key, err)
	}
	return starts, nil
}

// bootStartWait leaves the row pending on its normal retry backoff.
func bootStartWait(detail string, held supervise.ClaimView) error {
	return wait.Errorf("%s waits for %s's %s to hold its role again after the start the daemon's boot gives a claim the project release stopped",
		detail, held.Issue, held.Role)
}
