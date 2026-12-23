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

// readReleaseStoppedClaims builds the set at the boot from claims, the boot's read of the store,
// and the newest project release of project the store holds (store.Store.ReadProjectRelease),
// which the boot has ended by then (store.EndProjectReleasesAtBoot). A release whose result
// cannot be read is logged, and the claims stored suspended by a release are in the set
// whatever that result says (newReleaseStoppedClaims).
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

// awaitsBootStart is the wait a delivery for held's claim makes for the start the daemon's boot
// gives a claim the project release stopped (workflow's booted), which the wake pacing lets out
// in its turn, and for that start's session to hold the claim's role; nil when the delivery waits
// for neither. Nothing here wakes such a claim: that start is its one start. The delivery waits
// for it on its own row's retry rather than publishing to a role nobody holds yet. That publish
// would end a role message undelivered, and a kept role message (a phase-ended message, a hook
// prompt or the review round cap's prompt) would be kept by a listener that keeps such a publish
// for one hour, which can end before the claim's session holds the role, or, refused by a listener
// that keeps nothing for it, would end at the row's own hour, which does not run while this wait
// stands (publishKeptToRole, wakeComing).
// Which claims wait is bootStartComing's decision.
//
// A role message reads only this call (roleMessage), so the park of a claim coming back is read
// here as well. Every other delivery reads the same decision through its claim's one read
// (claimWakeOf) and waits on the park first (deliveryWake). A claim whose session holds its role
// again waits for nothing and is published to. A claim that failed or retired, or that anything
// but the release suspended, does not wait either and is delivered as a claim no release stopped
// is, so no row waits for a start that does not come.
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

// bootStartComing is whether a delivery for held's claim waits for the start the daemon's boot
// gives a claim the project release stopped (awaitsBootStart, claimWake.bootStart). Two claims
// wait:
//
//   - one that still reads stopped by the release (supervise.Claim.ProjectReleased), where the
//     boot starts it: its issue stands in the workflow under a tree that runs (inRunningTree) and
//     the boot does not leave the claim to its stopped task's restart (leftToTaskRestart), or its
//     issue has left the workflow and the boot starts that claim (bootStartsOutOfWorkflow). A
//     claim of a tree that waits in the line or lingers is left to the promotion or the
//     re-admission that starts it, and no delivery waits on that, nor on a stopped task's restart;
//   - one a boot found stopped by the release, from its start until its session holds its role
//     (releaseComingBack): while wake pacing parks the launch (launchParked), while it comes up,
//     and while the listener names no matching live holder. After the park, the row retries on
//     its own backoff.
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

// inRunningTree checks whether issue is in the workflow and its tree runs, as the boot requires
// (workflow's startReleaseStopped). Both releaseStoppedInRun and bootStartComing use this read.
// A queued or lingering tree does not run. Neither does a tree with no recorded root.
// The root, lifecycle and design gate are read in one read-only transaction (record.TreeRunning).
// An issue out of the workflow needs no read.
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

// leftToTaskRestart is whether the daemon's next boot leaves the claim of role on issue, an issue
// in the workflow, to the restart of its stopped task: the workflow's one rule of that
// (workflow.LeftToTaskRestart, which the boot's start and bootLeaves read too), read in a
// transaction of its own, for the wait of a delivery for such a claim (bootStartComing). The rule
// reads nothing of an issue no stop of its task holds, so no transaction is opened for one.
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

// bootStartsOutOfWorkflow is whether the daemon's next boot starts token's claim of role on issue,
// an issue the workflow has taken out, once the project release stopped it: the workflow's one rule
// of that (workflow.OutOfWorkflowStartOf, which the boot's start and bootLeaves read too), read in
// a transaction of its own at the outbox's clock, for the wait of a delivery for such a claim
// (bootStartComing).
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
