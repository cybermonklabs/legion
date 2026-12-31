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
	if claim.IsTreeArchitect(held.Role, issue.Key, issue.Tree) {
		comes, err := r.releasedArchitectStartComes(ctx, issue, held)
		return time.Time{}, comes, err
	}
	left, err := r.leftToTaskRestart(ctx, issue, held.Role)
	return time.Time{}, err == nil && !left, err
}

// releasedArchitectStartComes says whether a start comes for a root architect a project release stopped, in a tree
// that runs, by the decision the release's forecast makes (bootLeaves): releasedArchitectRouteTx, then
// releasedArchitectStarts. A start the forecast cannot tell is not waited for.
func (r *outbox) releasedArchitectStartComes(ctx context.Context, root record.Issue, held supervise.ClaimView) (bool, error) {
	c := &record.RoleClaim{State: held.State, Launch: held.Generation, Session: held.Session, LastStartRow: held.LastStartRow,
		StoppedStartRow: held.StoppedStartRow, ProjectReleaseStopped: held.ProjectReleaseStopped}
	owed := r.bootRelaunchOwed(held)
	var route releasedArchitectRoute
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		route, err = releasedArchitectRouteTx(ctx, tx, root, true, held.Token, c, owed)
		return err
	}); err != nil {
		return false, fmt.Errorf("read how a start comes for %s: %w", held.Token, err)
	}
	starts, _, err := r.releasedArchitectStarts(ctx, root, held.Token, c, route)
	return starts, err
}

// releasedArchitectRoute is the way a start can come for a root architect a project release stopped.
type releasedArchitectRoute int

const (
	// releasedArchitectLeft: no start comes.
	releasedArchitectLeft releasedArchitectRoute = iota
	// releasedArchitectRestart: the boot restarts it (workflow.BootRestartsReleasedArchitect), or the supervisor
	// relaunches it as the boot owes.
	releasedArchitectRestart
	// releasedArchitectRoster: native task custody holds the claim, so only the task roster can start it.
	releasedArchitectRoster
)

// releasedArchitectRouteTx reads the way a start can come for the root architect token of issue, with its claim as
// released and its tree's run as runs. Native task custody comes first: the boot does not restart a claim it holds,
// and the supervisor yields such a claim's launch to the roster (supervise.Machine.launchGated).
func releasedArchitectRouteTx(ctx context.Context, tx pgx.Tx, issue record.Issue, runs bool, token claim.Token,
	released *record.RoleClaim, relaunchOwed bool) (releasedArchitectRoute, error) {
	if !workflow.ReleasedArchitectMayStart(issue, runs, released) {
		return releasedArchitectLeft, nil
	}
	native, err := store.TaskClaimHeldTx(ctx, tx, token)
	switch {
	case err != nil:
		return releasedArchitectLeft, fmt.Errorf("read whether native task custody holds %s: %w", token, err)
	case native:
		return releasedArchitectRoster, nil
	case relaunchOwed || workflow.BootRestartsReleasedArchitect(issue, runs, released):
		return releasedArchitectRestart, nil
	}
	return releasedArchitectLeft, nil
}

// releasedArchitectStarts says whether the start route names comes for the claim token, as released: Dispatch must
// still hold the issue in the workflow, as the launch gate checks (checkArchitectProcessStart), and where the roster
// decides, its launch must run on the claim (nativeArchitectBootStarts). It reports why where only Dispatch or
// admission can tell.
func (r *outbox) releasedArchitectStarts(ctx context.Context, issue record.Issue, token claim.Token,
	released *record.RoleClaim, route releasedArchitectRoute) (bool, string, error) {
	if route == releasedArchitectLeft {
		return false, "", nil
	}
	active, err := releasedArchitectInWorkflow(ctx, r.dispatch, issue)
	if err != nil || !active {
		return false, "", err
	}
	if route == releasedArchitectRoster {
		return r.nativeArchitectBootStarts(ctx, issue, token, released)
	}
	return true, "", nil
}

func (r *outbox) fenceReleaseStart(ctx context.Context, id int64, issue record.Issue,
	payload record.SuperviseRequest, machine *supervise.Machine, found bool,
) (*supervise.ReleaseStart, bool, error) {
	generation := payload.ReleaseGeneration
	if generation == 0 && (!found || !payload.BareRootRestart(issue.Key)) {
		return nil, true, nil
	}
	if !found {
		r.log.Info("outbox release restart of a claim this daemon does not supervise; finished without acting",
			"row", id, "issue", issue.Key, "role", payload.Role, "release_generation", generation)
		return nil, false, nil
	}
	held := machine.Claim()
	if generation == 0 {
		generation = held.ReleaseGeneration()
	}
	start := &supervise.ReleaseStart{Generation: generation, Row: id}
	if !start.Holds(held) {
		if held.State == supervise.StateLaunching {
			if err := machine.SpawnAdmissionWait(); err != nil {
				return nil, false, err
			}
		}
		r.log.Info("outbox release restart no longer holds its stopped claim; finished without acting",
			"row", id, "issue", issue.Key, "claim", held.Token, "state", held.State, "generation", held.Generation,
			"release_generation", generation, "last_start_row", held.LastStartRow, "stopped_start_row", held.StoppedStartRow)
		return nil, false, nil
	}
	if generation != 0 {
		runs, err := r.inRunningTree(ctx, issue)
		if err != nil {
			return nil, false, err
		}
		if !runs {
			r.log.Info("outbox release restart of an architect whose tree no longer runs in the workflow; finished without acting",
				"row", id, "issue", issue.Key, "claim", held.Token, "release_generation", generation)
			return nil, false, nil
		}
	}
	return start, true, nil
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
