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
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const roleTakenMargin = 15 * time.Second

type releaseStoppedClaims struct {
	mu          sync.Mutex
	tokens      map[claim.Token]struct{}
	deliveryNow func(claim.Token) time.Time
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
			stopSet[line.Token] = true
		}
	}
	return newReleaseStoppedClaims(claims, stopSet, release.EndedAt), nil
}

func newReleaseStoppedClaims(claims []supervise.Claim, stopSet map[claim.Token]bool, endedAt time.Time) *releaseStoppedClaims {
	stopped := &releaseStoppedClaims{tokens: map[claim.Token]struct{}{}}
	for _, c := range claims {
		if c.ProjectReleased() || stopSet[c.Token] && supervise.StartedWithoutTurn(c.State) && !c.LastTurnStart.After(endedAt) {
			stopped.tokens[c.Token] = struct{}{}
		}
	}
	return stopped
}

func (s *releaseStoppedClaims) comingBack(held supervise.ClaimView, now func() time.Time) (until time.Time, waits bool) {
	if s == nil {
		return time.Time{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, stopped := s.tokens[held.Token]; !stopped || held.ProjectReleased() {
		return time.Time{}, false
	}
	switch held.State {
	case supervise.StateReady, supervise.StateIdle:
		until := held.LastReady.Add(config.ClaimFirstTurnBound + roleTakenMargin)
		var at time.Time
		if s.deliveryNow != nil {
			at = s.deliveryNow(held.Token)
		} else {
			at = now()
		}
		if at.Before(until) {
			return until, true
		}
	default:
		if supervise.StartedWithoutTurn(held.State) {
			return time.Time{}, true
		}
	}
	delete(s.tokens, held.Token)
	return time.Time{}, false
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
	until, waits, err := r.bootStartComing(ctx, held)
	if err != nil || !waits {
		return err
	}
	if err := r.launchParked(held, detail); err != nil {
		return err
	}
	return bootStartWait(detail, held, until)
}

func (r *outbox) bootStartComing(ctx context.Context, held supervise.ClaimView) (until time.Time, waits bool, err error) {
	if until, waits := r.releaseStopped.comingBack(held, r.now); waits {
		return until, true, nil
	}
	if !held.ProjectReleased() {
		return time.Time{}, false, nil
	}
	err = store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		waits, err = r.bootStartsIn(ctx, tx, held)
		return err
	})
	return time.Time{}, waits, err
}

func (r *outbox) bootStartsIn(ctx context.Context, tx pgx.Tx, held supervise.ClaimView) (bool, error) {
	issue, err := r.records.Issue(ctx, tx, held.Issue)
	if err != nil {
		return false, fmt.Errorf("read workflow issue %s: %w", held.Issue, err)
	}
	if issue == nil {
		return false, fmt.Errorf("workflow issue %s is not recorded", held.Issue)
	}
	if !record.InWorkflow(*issue) {
		start, err := workflow.OutOfWorkflowStartOf(ctx, r.records, tx, *issue, held.Token, held.Role, r.now())
		if err != nil {
			return false, fmt.Errorf("read whether the next boot starts the %s of %s: %w", held.Role, issue.Key, err)
		}
		return start.Starts(), nil
	}
	runs, err := r.treeRunsIn(ctx, tx, *issue)
	if err != nil || !runs {
		return false, err
	}
	if !record.HeldFor(*issue, record.HoldTaskStopped) {
		return true, nil
	}
	left, err := workflow.LeftToTaskRestart(ctx, r.records, tx, *issue, held.Role)
	if err != nil {
		return false, fmt.Errorf("read whether the next boot leaves the %s of %s to its stopped task's restart: %w", held.Role, issue.Key, err)
	}
	return !left, nil
}

func (r *outbox) inRunningTree(ctx context.Context, issue record.Issue) (bool, error) {
	if !record.InWorkflow(issue) {
		return false, nil
	}
	var runs bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		runs, err = r.treeRunsIn(ctx, tx, issue)
		return err
	}); err != nil {
		return false, err
	}
	return runs, nil
}

func (r *outbox) treeRunsIn(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	root, err := r.records.Issue(ctx, tx, issue.Tree)
	runs := false
	if err == nil && root != nil {
		runs, err = record.TreeRunning(ctx, r.records, tx, *root, r.gatedSteps)
	}
	if err != nil {
		return false, fmt.Errorf("read whether the tree of %s runs: %w", issue.Key, err)
	}
	return runs, nil
}

func bootStartWait(detail string, held supervise.ClaimView, until time.Time) error {
	text := fmt.Sprintf("%s waits for %s's %s to hold its role again after the start the daemon's boot gives a claim the project release stopped",
		detail, held.Issue, held.Role)
	if until.IsZero() {
		return wait.New(text)
	}
	return wait.Until(until, text+", which its session takes by "+until.UTC().Format(time.RFC3339))
}
