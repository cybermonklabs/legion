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

// roleTakenMargin is how long past config.ClaimFirstTurnBound a session that stands ready is given
// to hold its role: the plugin arms the bound once the daemon has answered its ready, and its
// claim of the name then has to reach the Envoy listener.
const roleTakenMargin = 15 * time.Second

// releaseStoppedClaims holds claims this process's boot found stopped by a project release whose
// sessions do not hold their roles yet. The boot starts such a claim again through an outbox start
// (workflow's startReleaseStopped), which the wake pacing lets out in its turn (workflow's booted).
// A started claim then reads as any claim coming up does. This set distinguishes it from a claim
// no release stopped, so a delivery waits for its session to hold its role (comingBack). Before
// that start, bootStartComing decides whether the boot starts the claim at all.
//
// Every boot builds the set again from the store (readReleaseStoppedClaims), so a claim an earlier
// boot started is in it after a restart for as long as its session has not held its role. A claim
// leaves the set once its session holds its role: it reports working
// (workflowRuntime.claimDurableState), or it has stood ready or idle for
// config.ClaimFirstTurnBound and roleTakenMargin (comingBack). It leaves it too once it fails, or
// once another end queues it again without the release's mark. A nil set holds no claim: an
// outbox or a runtime a test built by hand reads every claim as one no release stopped.
type releaseStoppedClaims struct {
	mu     sync.Mutex
	tokens map[claim.Token]struct{}
}

// readReleaseStoppedClaims builds the set at the boot from claims, the boot's read of the store,
// and the newest project release of project the store holds (store.Store.ReadProjectRelease),
// which the boot has ended by then (store.EndProjectReleasesAtBoot). A release whose result
// cannot be read is logged, and the claims stored with the release's mark are in the set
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
			log.Warn("legion daemon: the boot could not read which claims the newest project release stopped; it reads only the claims still stored with its mark",
				"release", release.ID, "error", err)
		}
		for _, line := range view.Result.Claims {
			stopSet[line.Token] = true
		}
	}
	return newReleaseStoppedClaims(claims, stopSet, release.EndedAt), nil
}

// newReleaseStoppedClaims is the set over claims, the boot's read of the store. A claim is in it
// when:
//
//   - it is stored stopped by a project release (supervise.Claim.ProjectReleased: queued over the
//     session it kept, with the release's mark), whose start is still to run;
//   - or it is in stopSet, the claims the newest release stopped (api.ReleasedClaim), and reads
//     started with no turn begun since that release ended at endedAt (Claim.LastTurnStart): a
//     claim an earlier boot started after the release, whose session this boot finds still coming
//     up or standing ready (supervise.StartedWithoutTurn).
func newReleaseStoppedClaims(claims []supervise.Claim, stopSet map[claim.Token]bool, endedAt time.Time) *releaseStoppedClaims {
	stopped := &releaseStoppedClaims{tokens: map[claim.Token]struct{}{}}
	for _, c := range claims {
		if c.ProjectReleased() || stopSet[c.Token] && supervise.StartedWithoutTurn(c.State) && !c.LastTurnStart.After(endedAt) {
			stopped.tokens[c.Token] = struct{}{}
		}
	}
	return stopped
}

// comingBack is whether a delivery for held's claim waits for its session to hold its role: the
// claim is in the set and started, and its session does not hold the role yet. One coming up
// waits with no moment named (until is zero). One that stands ready or idle waits until
// config.ClaimFirstTurnBound and roleTakenMargin after its ready (Claim.LastReady), read on now:
// its session takes the role at its first turn, which the claim reports as working, or at that
// bound (supervise.SaidReady), so from that moment the claim leaves the set and waits no longer. A
// claim still stored stopped by the project release has had no start yet: it keeps its place and
// waits on no reading of this set (bootStartComing reads it). Any other claim — working, failed,
// or queued again by another end — leaves the set, so a later start of it is a start like any
// other.
//
// A queued claim is coming up in one case alone: the boot released the launch the previous daemon
// left unfinished, and its relaunch of that launch is still owed (relaunchOwed,
// supervise.Machine.BootRelaunchOwed). Every other queued claim of the set has had its session
// ended again since its start — a stop, a close, or the daemon's own end, each of which clears the
// release's mark (supervise's ended) — and no start of the boot is coming for it.
//
// A claim whose process ended while it stood ready, before any reading of the set found that ready
// past the bound, keeps its place, and a delivery for it waits for its next ready: neither the set
// nor the claim's record says how long that ready stood. now is read only for a claim that stands
// ready or idle.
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
		if until := held.LastReady.Add(config.ClaimFirstTurnBound + roleTakenMargin); now().Before(until) {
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

// bootRelaunchOwed is whether held's claim is queued by the boot's release of the launch the
// previous daemon left unfinished, with the boot's relaunch of it still owed
// (supervise.Machine.BootRelaunchOwed): the one queued claim comingBack reads as coming up. A
// claim in any other state, or one this daemon does not supervise, answers false.
func (r *outbox) bootRelaunchOwed(held supervise.ClaimView) bool {
	if held.State != supervise.StateQueued || r.supervisor == nil {
		return false
	}
	machine, found := r.supervisor.supervisedMachine(held.Token)
	return found && machine.BootRelaunchOwed()
}

// settled takes token's claim out of the set: its session holds its role, or the claim failed,
// and either way no delivery waits for the boot's start of it any longer.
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
// stands (publishKeptToRole, keptRoleMessageEnded).
// Which claims wait is bootStartComing's decision.
//
// A role message reads only this call (roleMessage), so the park of a claim coming back is read
// here as well. Every other delivery reads the same decision through its claim's one read
// (deliveryLaunchOf) and waits on the park first. A claim whose session holds its role
// again waits for nothing and is published to. A claim that failed, or that another end queued
// again without the release's mark, does not wait either and is delivered as a claim no release
// stopped is, so no row waits for a start that does not come.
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

// bootStartComing is whether a delivery for held's claim waits for the start the daemon's boot
// gives a claim the project release stopped (awaitsBootStart, claimLaunch.bootStart), and until, the
// moment a claim that stands ready holds its role by, zero for none. Two claims wait:
//
//   - one that still reads stopped by the release (supervise.Claim.ProjectReleased), where the
//     boot starts it: its issue stands in the workflow under a tree that runs (inRunningTree) and
//     the boot does not leave the claim to its stopped task's restart (leftToTaskRestart), or its
//     issue has left the workflow and the boot starts that claim (bootStartsOutOfWorkflow). A
//     claim of a tree that waits in the line or lingers is left to the promotion or the
//     re-admission that starts it, and no delivery waits on that, nor on a stopped task's restart;
//   - one a boot found stopped by the release, from its start until its session holds its role
//     (releaseStoppedClaims.comingBack): while the wake pacing holds that start, when the row
//     runs again at the start's turn or parkedWakeBound on, whichever comes first, as every
//     delivery for a parked launch does (parkedWait); while it comes up; and while it stands
//     ready or idle inside the first-turn bound, when the row runs again at the bound's end
//     (wait.Until).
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
	left, err := r.leftToTaskRestart(ctx, issue, held.Role)
	return time.Time{}, err == nil && !left, err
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

// bootStartWait is the wait of a delivery, which detail names, for held's claim to hold its role
// again after the start the daemon's boot gives a claim the project release stopped
// (bootStartComing). A claim that stands ready names until, the moment its session holds the role
// by, and the row runs again then; a zero until leaves the row to its backoff.
func bootStartWait(detail string, held supervise.ClaimView, until time.Time) error {
	text := fmt.Sprintf("%s waits for %s's %s to hold its role again after the start the daemon's boot gives a claim the project release stopped",
		detail, held.Issue, held.Role)
	if until.IsZero() {
		return wait.New(text)
	}
	return wait.Until(until, text+", which its session takes by "+until.UTC().Format(time.RFC3339))
}
