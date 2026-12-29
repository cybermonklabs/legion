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
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const roleTakenMargin = 15 * time.Second

type releaseStoppedClaims struct {
	mu                sync.Mutex
	tokens            map[claim.Token]struct{}
	deliveryNow       func(claim.Token) time.Time
	projectReleaseIDs []int64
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
			stopSet[line.Token] = true
		}
	}
	ids, err := st.EndedProjectReleaseIDs(ctx, project)
	if err != nil {
		return nil, err
	}
	stopped := newReleaseStoppedClaims(claims, stopSet, release.EndedAt)
	stopped.projectReleaseIDs = ids
	return stopped, nil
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

func (s *releaseStoppedClaims) comingBack(held supervise.ClaimView, relaunchOwed bool, now func() time.Time) (until time.Time, waits bool) {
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
	case supervise.StateQueued:
		if relaunchOwed {
			return time.Time{}, true
		}
	default:
		if supervise.StartedWithoutTurn(held.State) {
			return time.Time{}, true
		}
	}
	delete(s.tokens, held.Token)
	return time.Time{}, false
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
	until, waits, err := r.bootStartComing(ctx, held)
	if err != nil || !waits {
		return err
	}
	if turn, parked := parkedLaunch(held); parked {
		return r.parkedWait(turn, fmt.Sprintf("%s waits for its %s's launch, which the wake pacing holds until %s",
			detail, held.Role, turn.UTC().Format(time.RFC3339)))
	}
	return bootStartWait(detail, held, until)
}

func (r *outbox) bootStartComing(ctx context.Context, held supervise.ClaimView) (until time.Time, waits bool, err error) {
	if until, waits := r.releaseStopped.comingBack(held, r.bootRelaunchOwed(held), r.now); waits {
		return until, true, nil
	}
	if !held.ProjectReleased() {
		return time.Time{}, false, nil
	}
	issue, err := r.issue(ctx, held.Issue)
	if err != nil {
		return time.Time{}, false, err
	}
	if !record.InWorkflow(issue) {
		waits, err = r.bootStartsOutOfWorkflow(ctx, issue, held.Token, held.Role)
		return time.Time{}, waits, err
	}
	runs, err := r.inRunningTree(ctx, issue)
	if err != nil || !runs {
		return time.Time{}, false, err
	}
	if held.Role == claim.RoleArchitect && issue.Phase == phase.Held {
		var acceptanceHeld bool
		err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			acceptance, stopped, err := workflow.AcceptingReleaseOf(ctx, r.records, tx, issue, held.Token, supervise.AcceptingResume{})
			acceptanceHeld = stopped
			if err != nil || acceptance.Task == "" || held.StopHolds() || held.Over || held.Session == "" || held.Tree != issue.Tree {
				return err
			}
			run, err := r.records.RoleRun(ctx, tx, held.Token, issue, held.Role)
			waits = err == nil && run.Claim != nil && run.Claim.HoldsReleaseStoppedArchitect(issue.Tree, held.Session) && workflow.ActingStop(run, issue) == 0
			return err
		})
		if err != nil || acceptanceHeld {
			return time.Time{}, waits, err
		}
	}
	left, err := r.leftToTaskRestart(ctx, issue, held.Role)
	return time.Time{}, err == nil && !left, err
}

func (r *outbox) acceptingReleaseStartHolds(ctx context.Context, key string, token claim.Token, start record.SuperviseRequest) (bool, error) {
	return store.ReadOnly(ctx, r.pool, "read the queued architect's retained acceptance", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil || issue == nil || start.Tree != issue.Tree ||
			start.Generation != issue.GenerationOf("start", claim.RoleArchitect) {
			return false, err
		}
		holds, err := acceptingReleaseHolds(ctx, r.records, tx, *issue, token, start.AcceptingResume, r.gatedSteps)
		if err != nil || !holds {
			return false, err
		}
		claims, err := r.records.RoleClaims(ctx, tx, []claim.Token{token})
		return err == nil && claims[token].HoldsReleaseStoppedArchitect(issue.Tree, start.AcceptingResume.Session), err
	})
}

func acceptingReleaseHolds(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, token claim.Token,
	want supervise.AcceptingResume, gates []record.DesignStep) (bool, error) {
	if want.Session == "" || want.Task == "" || want.PlanGeneration == 0 || want.Position <= 0 {
		return false, nil
	}
	acceptance, _, err := workflow.AcceptingReleaseOf(ctx, records, tx, issue, token, want)
	if err != nil || acceptance != want {
		return false, err
	}
	return record.TreeRunning(ctx, records, tx, issue, gates)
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

func bootStartWait(detail string, held supervise.ClaimView, until time.Time) error {
	text := fmt.Sprintf("%s waits for %s's %s to hold its role again after the start the daemon's boot gives a claim the project release stopped",
		detail, held.Issue, held.Role)
	if until.IsZero() {
		return wait.New(text)
	}
	return wait.Until(until, text+", which its session takes by "+until.UTC().Format(time.RFC3339))
}
