//go:build linux

package executor

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// A consumed launch right keeps its incarnation's evidence owed until it is closed, so a stop can
// never complete on a right that is still open. This executor closes each right it took as soon
// as the launch has an answer: handed off against the child the reaper made, aborted with the
// reaper's proof that no clone was made, or closed as a failed exec with the reaper's kept reading
// that the clone's own call leaf held nothing once the clone was reaped. A close the log or the
// reaper cannot take yet is kept, and tried again before this executor reports on a stop.

// closeTimeout bounds one close. A close runs after the launch it closes, whatever became of the
// caller's context, so it needs a bound of its own.
const closeTimeout = 10 * time.Second

// closeRetryBudget bounds all the kept closes a stop tries again before it reads the stop,
// together. The driver gives EndProcesses DefaultExecutorCallTimeout (10 s) in all, and the
// drain after the closes needs the rest of it: closes tried one after another on closeTimeout
// each could spend the whole request before the stop was read. A close not taken within the
// budget is kept for the next try.
const closeRetryBudget = 4 * time.Second

// ticketClose is one launch right this executor took and has still to close.
type ticketClose struct {
	session  uuid.UUID
	gen      *generation
	attempt  uuid.UUID
	launcher uuid.UUID
	// what names the launch. It is the handoff's detail, so it is the same on every try, and a
	// try the log took whose answer was lost is taken again rather than refused.
	what string
	// child is the process the reaper answered the launch with.
	child *reaper.Child
	// refused is the reaper's refusal of the launch, when it answered with one raised before any
	// clone, or a failure of this executor's own before the reaper was asked to launch.
	refused error
}

// ticketCloses is every close this executor still owes, by session.
type ticketCloses struct {
	mu      sync.Mutex
	pending map[uuid.UUID][]ticketClose
	trying  map[*generation]int
}

func (t *ticketCloses) keep(c ticketClose) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pending == nil {
		t.pending = map[uuid.UUID][]ticketClose{}
	}
	t.pending[c.session] = append(t.pending[c.session], c)
}

func (t *ticketCloses) take(session uuid.UUID) []ticketClose {
	t.mu.Lock()
	defer t.mu.Unlock()
	owed := t.pending[session]
	delete(t.pending, session)
	for _, c := range owed {
		t.beginLocked(c)
	}
	return owed
}

// owes reports whether any close is kept for the session.
func (t *ticketCloses) owes(session uuid.UUID) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.pending[session]) > 0
}

// takeAttempt takes the one kept close of an attempt, so no other caller tries it while the
// caller holds it. The caller keeps it again when it cannot close it, and then calls done.
func (t *ticketCloses) takeAttempt(session, attempt uuid.UUID) (ticketClose, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	owed := t.pending[session]
	for i, c := range owed {
		if c.attempt == attempt {
			owed = append(owed[:i:i], owed[i+1:]...)
			if len(owed) == 0 {
				delete(t.pending, session)
			} else {
				t.pending[session] = owed
			}
			t.beginLocked(c)
			return c, true
		}
	}
	return ticketClose{}, false
}

func (t *ticketCloses) begin(c ticketClose) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.beginLocked(c)
}

func (t *ticketCloses) beginLocked(c ticketClose) {
	if c.gen == nil {
		return
	}
	if t.trying == nil {
		t.trying = map[*generation]int{}
	}
	t.trying[c.gen]++
}

func (t *ticketCloses) done(c ticketClose) {
	if c.gen == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.trying[c.gen]--
	if t.trying[c.gen] <= 0 {
		delete(t.trying, c.gen)
	}
}

func (t *ticketCloses) holds(session uuid.UUID, gen *generation) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.trying[gen] > 0 {
		return true
	}
	for _, c := range t.pending[session] {
		if c.gen == gen {
			return true
		}
	}
	return false
}

// closeLaunch closes one launch right now, and keeps the close to try again when the log or the
// reaper cannot take it yet.
func (e *Executor) closeLaunch(ctx context.Context, c ticketClose) {
	e.closes.begin(c)
	defer e.closes.done(c)
	if err := e.tryClose(ctx, c); err != nil {
		e.closeFailed(c, err)
	}
}

// closeFailed keeps a close that may succeed later. A right the log says it has no open ticket
// for is closed already, or was never this executor's to close, and trying again cannot change it.
func (e *Executor) closeFailed(c ticketClose, err error) {
	if errors.Is(err, sessionlog.ErrNoTicket) {
		e.cfg.Logf("executor: the log holds no open right for %s (attempt %s): %v", c.what, c.attempt, err)
		return
	}
	e.cfg.Logf("executor: close the launch right of %s (attempt %s), kept to close again: %v", c.what, c.attempt, err)
	e.closes.keep(c)
}

// retryCloses tries again every close this executor still owes for the session. Each close also
// settles the evidence it was holding back, when that evidence is already written.
//
// A right the log no longer holds open was closed by evidence of its own: an authenticated empty
// that answered its generation's drain challenge, or a fence of this incarnation, discharges it
// in the transaction that writes that evidence. Its close is dropped without asking the reaper,
// whose generation may be retired by then. When the log cannot be read, every close is tried.
//
// The tries run under the caller's context, not detached from it, and share one budget: at most
// closeRetryBudget, and at most half of what the caller's deadline leaves. A close not taken in
// that time, and every close after it, is kept for the next try.
func (e *Executor) retryCloses(ctx context.Context, session uuid.UUID) {
	budget := closeRetryBudget
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)/2)
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	e.settleCloses(ctx, session, true)
}

// pruneCloses drops, without trying them, the kept closes whose rights the log no longer holds
// open. EndProcesses runs it after its evidence, which may have discharged them.
func (e *Executor) pruneCloses(ctx context.Context, session uuid.UUID) {
	e.settleCloses(ctx, session, false)
}

func (e *Executor) settleCloses(ctx context.Context, session uuid.UUID, try bool) {
	owed := e.closes.take(session)
	if len(owed) == 0 {
		return
	}
	settled := 0
	defer func() {
		for _, c := range owed[settled:] {
			e.closes.keep(c)
			e.closes.done(c)
		}
	}()
	held, known := e.openRights(ctx, session)
	for _, c := range owed {
		switch {
		case known && !held[c.attempt]:
			e.cfg.Logf("executor: the log no longer holds the right of %s (attempt %s) open, so its close is dropped", c.what, c.attempt)
		case !try:
			e.closes.keep(c)
		case ctx.Err() != nil:
			// The budget is spent, or the caller gave up: the close is kept, not waited on.
			e.closes.keep(c)
		default:
			if err := e.closeWithin(ctx, c); err != nil {
				e.closeFailed(c, err)
			}
		}
		e.closes.done(c)
		settled++
	}
}

// openRights is the set of this incarnation's rights the log still holds open in the session.
// known is false when the log could not be read, and nothing can then be dropped on its word.
func (e *Executor) openRights(ctx context.Context, session uuid.UUID) (map[uuid.UUID]bool, bool) {
	bound := e.incarnationID()
	incarnation, err := uuid.Parse(bound)
	if err != nil {
		e.cfg.Logf("executor: read this incarnation %q: %v", bound, err)
		return nil, false
	}
	open, err := e.cfg.Log.OpenLaunchTickets(ctx, session, e.cfg.ID, incarnation)
	if err != nil {
		e.cfg.Logf("executor: read the open launch rights of %s: %v", incarnation, err)
		return nil, false
	}
	held := make(map[uuid.UUID]bool, len(open))
	for _, t := range open {
		held[t.AttemptID] = true
	}
	return held, true
}

// tryClose closes one right against what became of its launch, whatever became of the caller's
// context: a close made once the launch has an answer must outlive the Run that asked for it. It
// is still bounded by closeTimeout.
func (e *Executor) tryClose(ctx context.Context, c ticketClose) error {
	return e.closeWithin(context.WithoutCancel(ctx), c)
}

// closeWithin closes one right against what became of its launch, and gives up when ctx ends,
// and in any case after closeTimeout. When the launch itself did not say, the reaper's own record
// does: it is kept before every clone, so it never reads a launch that cloned as one that did
// not, and a failed exec is closed only on its leaf's kept reading. The reaper's calls take no
// context; each is bounded by the client's own deadline, and ctx is checked before each one.
func (e *Executor) closeWithin(ctx context.Context, c ticketClose) error {
	ctx, cancel := context.WithTimeout(ctx, closeTimeout)
	defer cancel()
	reporter, err := e.credential()
	if err != nil {
		return err
	}
	if c.child != nil {
		return e.cfg.Log.HandoffLaunchTicket(ctx, c.session, reporter, c.attempt, c.launcher, c.what, forkerOf(*c.child))
	}
	if c.gen == nil || c.gen.launcher == nil {
		// A close rebuilt from the log's row after this executor gave up the generation has no
		// reaper to ask. Nothing that reaper recorded can be read, so the right stays open.
		return fmt.Errorf("executor: no reaper of the generation of %s (attempt %s) is held here, so the launch cannot be closed against its record", c.what, c.attempt)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.refused != nil && !errors.Is(c.refused, reaper.ErrStarted) {
		proof, err := noForkProof(c.gen.launcher, c.attempt, c.what+" was refused before any clone: "+c.refused.Error())
		if err != nil {
			return err
		}
		return e.cfg.Log.AbortLaunchTicket(ctx, c.session, reporter, c.attempt, c.launcher, proof)
	}
	at, err := attemptIn(c.gen.launcher, c.attempt)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if leaf, proved := emptyLeafOf(at); proved {
		return e.cfg.Log.ExecFailedLaunchTicket(ctx, c.session, reporter, c.attempt, c.launcher,
			execFailedDetail(c.what, at), leaf)
	}
	switch {
	case at.State == reaper.StateStarted && at.Child.PID > 0:
		return e.cfg.Log.HandoffLaunchTicket(ctx, c.session, reporter, c.attempt, c.launcher, c.what, forkerOf(at.Child))
	case at.State == reaper.StateStarted || at.State == reaper.StateFailed || at.Cloned:
		// A clone was made and the reaper names no child for it, and no empty reading of the
		// clone's call leaf either: a standalone reaper makes no leaf, and a leaf that still
		// held a process, or could not be read, proves nothing. Go's Start gives no pid for a
		// clone whose exec failed, and no identity is invented for it. The right stays open, and
		// the incarnation keeps owing, until evidence that nothing of the clone runs closes it.
		return fmt.Errorf("executor: attempt %s cloned (%s, exec error %q) and the reaper names no child to hand the right off to, nor an empty leaf", c.attempt, at.State, at.ExecError)
	default:
		if err := ctx.Err(); err != nil {
			return err
		}
		proof, err := noForkProof(c.gen.launcher, c.attempt, c.what+" was never cloned by the reaper")
		if err != nil {
			return err
		}
		return e.cfg.Log.AbortLaunchTicket(ctx, c.session, reporter, c.attempt, c.launcher, proof)
	}
}

// emptyLeafOf answers the call leaf whose empty reading proves that nothing of a failed clone
// runs, when the reaper kept one: the attempt failed its exec, the reaper names no child for it,
// and it kept on disk that the leaf it cloned into read populated 0 once the clone was reaped.
// The reaper's startWithEnv says why that reading covers every process the clone could have
// made. Anything less, a standalone clone with no leaf above all, answers false.
func emptyLeafOf(at reaper.Attempt) (uint64, bool) {
	if at.State != reaper.StateFailed || !at.Cloned || at.Child.PID != 0 || !at.LeafEmpty || at.LeafID == 0 {
		return 0, false
	}
	return at.LeafID, true
}

// execFailedDetail names a failed exec's close. It is built from the reaper's record alone, so
// it is the same on every try, and a close the log took whose answer was lost is taken again.
func execFailedDetail(what string, at reaper.Attempt) string {
	return fmt.Sprintf("%s: its clone's exec failed (%s), and the reaper read its call leaf %d empty once the clone was reaped",
		what, at.ExecError, at.LeafID)
}

// noForkProof aborts the attempt in its reaper and asks the reaper to prove that no clone was made
// under it. The abort is irreversible and kept before it is answered, so no launch can follow the
// proof. A reaper that cannot prove it leaves the right open: an attempt that cloned is never
// closed as one that did not.
//
// The reaper must already hold the attempt. Every right this executor consumes was claimed in its
// generation's reaper first, so a reaper that does not list it is not the one the right was taken
// for, or lost its record: its abort would write a tombstone, which proves only that this reaper
// will not clone the attempt, and the absence would be read as proof. That right stays open.
func noForkProof(launcher *reaper.Client, attempt uuid.UUID, why string) (string, error) {
	at, err := attemptIn(launcher, attempt)
	if err != nil {
		return "", err
	}
	if at.Cloned || at.State == reaper.StateStarted || at.State == reaper.StateFailed {
		return "", fmt.Errorf("executor: the reaper holds attempt %s as %s and cloned, so no abort can prove it", attempt, at.State)
	}
	if err := launcher.Abort(attempt); err != nil {
		return "", fmt.Errorf("executor: abort attempt %s in its reaper: %w", attempt, err)
	}
	proved, err := launcher.NoFork(attempt)
	if err != nil {
		return "", fmt.Errorf("executor: ask the reaper whether attempt %s cloned: %w", attempt, err)
	}
	if !proved {
		return "", fmt.Errorf("executor: the reaper aborted attempt %s but does not prove that nothing was cloned under it", attempt)
	}
	return fmt.Sprintf("the reaper aborted attempt %s and proved that no clone was made under it: %s", attempt, why), nil
}

// refuseUnkept ends a call whose attempt this executor could not keep after the log granted its
// right, so the reaper was never asked to clone for it. The claim the reaper holds proves
// nothing, so the reaper aborts the attempt and proves that no clone was made before the call
// ends as not_started on that proof. A reaper that cannot prove it leaves the right consumed:
// the close is kept to try again before this executor reports on a stop, and the call is not
// said to be not started.
//
// The right was consumed, and the not_started write closes only a right never consumed, so the
// reaper's proof closes it here as an abort, as it does for any launch the reaper refused before
// a clone. A close the log cannot take yet is kept for the stop path.
func (e *Executor) refuseUnkept(ctx context.Context, r command.Run, output string, gen *generation, attempt, launcher uuid.UUID, keepErr error) error {
	why := "the executor could not keep its attempt, so it did not ask the reaper to fork: " + keepErr.Error()
	launch := ticketClose{session: r.Session, gen: gen, attempt: attempt, launcher: launcher, what: "call " + r.Call, refused: keepErr}
	proof, err := noForkProof(gen.launcher, attempt, why)
	if err != nil {
		e.closeFailed(launch, err)
		e.removeCall(r.Session, r.Call, output)
		return fmt.Errorf("executor: %s could not keep its attempt %s, and its reaper did not prove that nothing was cloned: %w",
			r.Call, attempt, errors.Join(keepErr, err))
	}
	if err := e.tryClose(ctx, launch); err != nil {
		e.closeFailed(launch, err)
	}
	return e.refuseStart(ctx, r, output, &sessionlog.NotStartedAttempt{AttemptID: attempt, LauncherID: launcher, Proof: proof},
		fmt.Errorf("%w: %w", ErrNoFork, keepErr))
}

// attemptIn is the reaper's record of one attempt. An attempt the reaper does not list is
// ErrNoClaim: no record, which is never read as no clone.
func attemptIn(launcher *reaper.Client, attempt uuid.UUID) (reaper.Attempt, error) {
	if launcher == nil {
		return reaper.Attempt{}, ErrNoReaperLaunch
	}
	held, err := launcher.Attempts()
	if err != nil {
		return reaper.Attempt{}, fmt.Errorf("executor: read the reaper's record of attempt %s: %w", attempt, err)
	}
	for _, at := range held {
		if at.AttemptID == attempt {
			return at, nil
		}
	}
	return reaper.Attempt{}, fmt.Errorf("executor: attempt %s: %w", attempt, reaper.ErrNoClaim)
}

// ticketsOpen says whether the incarnation still holds a launch right the log has not closed.
// A right that cannot be read is counted as open: the incarnation is then reported as owing,
// which is the answer that cannot complete a stop wrongly.
func (e *Executor) ticketsOpen(ctx context.Context, session uuid.UUID, executorID string, incarnation uuid.UUID) bool {
	open, err := e.cfg.Log.OpenLaunchTickets(ctx, session, executorID, incarnation)
	if err != nil {
		e.cfg.Logf("executor: read the open launch rights of %s: %v", incarnation, err)
		return true
	}
	for _, t := range open {
		e.cfg.Logf("executor: incarnation %s still owes: its %s right %s is %s", incarnation, t.LaunchKind, t.AttemptID, t.State)
	}
	return len(open) > 0
}
