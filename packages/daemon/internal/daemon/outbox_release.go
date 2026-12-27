package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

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
			log.Warn("legion daemon: the boot could not read which claims the newest project release stopped; it reads only the claims still stored with its mark",
				"release", release.ID, "error", err)
		}
		for _, line := range view.Result.Claims {
			if line.Ended == "" || line.Ended == api.ReleasedClaimStopped {
				stopSet[line.Token] = true
			}
		}
	}
	return newReleaseStoppedClaims(claims, stopSet), nil
}

func newReleaseStoppedClaims(claims []supervise.Claim, stopSet map[claim.Token]bool) *releaseStoppedClaims {
	stopped := &releaseStoppedClaims{tokens: map[claim.Token]struct{}{}}
	for _, c := range claims {
		if c.ProjectReleased() || stopSet[c.Token] && (supervise.IsStarting(c.State) || supervise.SaidReady(c.State)) {
			stopped.tokens[c.Token] = struct{}{}
		}
	}
	return stopped
}

func (s *releaseStoppedClaims) contains(token claim.Token) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, stopped := s.tokens[token]
	return stopped
}

func (r *outbox) releaseComingBack(held supervise.ClaimView) bool {
	if held.ProjectReleased() || !r.releaseStopped.contains(held.Token) {
		return false
	}
	switch {
	case held.State == supervise.StateQueued:
		if r.bootRelaunchOwed(held) {
			return true
		}
	case supervise.IsStarting(held.State):
		return true
	}
	r.releaseStopped.settled(held.Token)
	return false
}

func (r *outbox) bootRelaunchOwed(held supervise.ClaimView) bool {
	if held.State != supervise.StateQueued || r.supervisor == nil {
		return false
	}
	machine, found := r.supervisor.supervisedMachine(held.Token)
	return found && machine.BootRelaunchOwed()
}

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
	if turn, parked := parkedLaunch(held); parked {
		return r.parkedWait(turn, fmt.Sprintf("%s waits for its %s's launch, which the wake pacing holds until %s",
			detail, held.Role, turn.UTC().Format(time.RFC3339)))
	}
	return bootStartWait(detail, held)
}

func (r *outbox) bootStartComing(ctx context.Context, held supervise.ClaimView) (bool, error) {
	if r.releaseComingBack(held) {
		return true, nil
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

func bootStartWait(detail string, held supervise.ClaimView) error {
	return wait.Errorf("%s waits for %s's %s to hold its role again after the start the daemon's boot gives a claim the project release stopped",
		detail, held.Issue, held.Role)
}
