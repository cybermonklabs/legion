package daemon

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The daemon's hold on its project (store.ProjectLock): run takes it right after its store opens,
// before it reads or writes anything of the store, checks it while it runs, and lets it go last,
// so a second live daemon of the project on the same database waits for this one, and then stops.

const (
	// projectLockCheck is how often the daemon checks its project's hold (projectHold.watch).
	projectLockCheck = 10 * time.Second
	// projectLockCheckBound bounds one check of the hold, and the naming of the boot on its session
	// (projectHold.nameBoot): a session that gives no answer within it is lost.
	projectLockCheckBound = 5 * time.Second
	// projectIdleBound is the idle_session_timeout of the hold's session, on PostgreSQL 14 and
	// later: the server ends a session that sends nothing for that long, so a daemon that went
	// silent (a lost host, a frozen process) lets its project go. It is six checks, whatever a test
	// sets the interval to, so no change of the interval can pass it; and it is the longest a
	// silent holder can hold the next boot.
	projectIdleBound = 6 * projectLockCheck
	// projectLockSpan is the least time the boot's tries of its project's hold span before it
	// stops (projectLockWait): a deleted pod's 30 s between SIGTERM and SIGKILL, for a replacement
	// that starts while its predecessor stops, and the idle bound, for a predecessor that went
	// silent.
	projectLockSpan = 90 * time.Second
)

// projectLockWait is the boot's wait for its project's hold: a try, then the next 1, 2 and 4 s
// later, and every 5 s from then on, so a boot takes the hold within 5 s of its predecessor's
// release; and as many tries as it takes the waits between them to span projectLockSpan
// (retrySpanning): 21 tries, whose waits add up to 92 s.
var projectLockWait = retrySpanning(bootprobe.Retry{Initial: time.Second, Max: 5 * time.Second}, projectLockSpan)

// retrySpanning is retry with the fewest attempts whose waits between them, each as bootprobe.Run
// waits it (bootprobe.Retry.Delay), add up to span at least: the waits storeOpenLongest adds up.
func retrySpanning(retry bootprobe.Retry, span time.Duration) bootprobe.Retry {
	retry.Attempts = 1
	for waited := time.Duration(0); waited < span; retry.Attempts++ {
		waited += retry.Delay(retry.Attempts - 1)
	}
	return retry
}

// projectHold is the daemon's hold on its project while run runs: the store's hold, and the
// goroutine that checks it.
type projectHold struct {
	lock    *store.ProjectLock
	project string
	log     *slog.Logger
	// every is overrides.projectLockCheck, or the production projectLockCheck where that is zero.
	every time.Duration
	// exit ends the process when another daemon took the hold: os.Exit, or
	// overrides.exitProcess.
	exit func(code int, holder string)
	// holdStep is overrides.holdStep; nil tells no one.
	holdStep func(step string)
	// cancel ends the check, and done is closed once its goroutine has returned.
	cancel context.CancelFunc
	done   chan struct{}
}

// takeProjectHold takes project's hold in st's database, through bootprobe.Run under the probe name
// `project lock`, as the store opens: a hold another session has (store.ErrProjectHeld) is the one
// failure it tries again, each wait logged with the refusal, which names the holder, and every
// other failure ends the tries. Each try is bounded as one attempt to open the store is
// (storeOpenAttempt), since it dials the same server. The tries are projectLockWait's, or
// overrides.projectLockWait's. Once they are spent it answers the last refusal, a
// *store.ProjectHeldError, rather than bootprobe's own error, so `legion start` prints which
// daemon holds the project. A ctx that ends ends the tries, and a hold the last try took as it
// ended is let go again.
//
// Once taken, it logs one line naming the hold, its host, pid and server session, and starts the
// check (watch) on ctx.
func takeProjectHold(ctx context.Context, st *store.Store, project string, o overrides, log *slog.Logger) (*projectHold, error) {
	retry := projectLockWait
	if o.projectLockWait != nil {
		retry = *o.projectLockWait
	}
	var lock *store.ProjectLock
	var held *store.ProjectHeldError
	err := bootprobe.Run(ctx, "project lock", retry, log, readinessAttempt(func(attempt context.Context) error {
		var err error
		lock, err = st.TakeProject(attempt, project, store.ProjectLockOptions{IdleBound: projectIdleBound, Log: log})
		held = nil
		errors.As(err, &held)
		return err
	}, storeOpenAttempt, func(err error) bool { return errors.Is(err, store.ErrProjectHeld) }))
	if err != nil {
		if lock != nil {
			// The stop came as the try that took the hold returned.
			releaseProjectLock(ctx, lock, project, log)
		}
		if held != nil && ctx.Err() == nil {
			return nil, held
		}
		return nil, err
	}
	log.Info("legion daemon took its project's hold", "project", project, "host", lock.Host(), "pid", lock.PID(), "serverPid", lock.ServerPID())
	hold := &projectHold{
		lock: lock, project: project, log: log,
		every: cmp.Or(o.projectLockCheck, projectLockCheck), exit: o.exit(), holdStep: o.holdStep,
		done: make(chan struct{}),
	}
	var checking context.Context
	checking, hold.cancel = context.WithCancel(ctx)
	go hold.watch(checking)
	return hold, nil
}

// deposed is the leader gate's Deposed function of the daemon of project: a write of its store
// found that another boot of the project took a newer leader epoch (pg.ErrDeposed). It logs one
// ERROR line and ends the process with status 1 through the exit the hold uses
// (overrides.exitProcess, else os.Exit), so the daemon runs no drain, stamps no boot and makes no
// other write, as on a lost hold (projectHold.check). The pool calls it once.
func deposed(project string, o overrides, log *slog.Logger) func(*pg.DeposedError) {
	exit := o.exit()
	return func(e *pg.DeposedError) {
		log.Error("legion daemon was deposed: another boot of its project took a newer leader epoch",
			"project", project, "epoch", e.Epoch, "storedEpoch", e.StoredEpoch, "storedBoot", e.StoredBoot)
		exit(1, "")
	}
}

// exit is the process's exit (overrides.exitProcess), os.Exit where the overrides set none.
func (o overrides) exit() func(code int, holder string) {
	if o.exitProcess != nil {
		return o.exitProcess
	}
	return func(code int, _ string) { os.Exit(code) }
}

// watch checks the hold every h.every until ctx ends or a check finds another daemon holding the
// project (check). A check runs to its end, within its own bound, whatever ctx does: ctx ends the
// checks between two of them only. A check cut short would read its own cancellation as a lost
// session and close it, letting the project go before the stop's drain and stamp, while the next
// daemon of the project waits on the hold. The hold's statements run on its own connection,
// outside the pool, so the check takes no hold mark of the pool's.
func (h *projectHold) watch(ctx context.Context) {
	defer close(h.done)
	ticker := time.NewTicker(h.every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if !h.check(context.WithoutCancel(ctx)) {
			return
		}
	}
}

// check checks the hold once, within projectLockCheckBound (store.ProjectLock.Check), logs what it
// found, and reports whether the checks go on. A session that answers and holds the key logs
// nothing. A session lost logs one line naming the loss, then what the take on a new session
// found: the hold taken again; the daemon's own earlier session still holding the key, which the
// server ends at its idle bound at the latest; or a dial or take that failed; each of which the
// next check acts on. Another daemon holding the key logs one error naming it and ends the process
// at once (h.exit) with no drain, no stamp of the boot and no other write to the store, since that
// daemon now drives the store; the checks end there.
func (h *projectHold) check(ctx context.Context) bool {
	checking, cancel := context.WithTimeout(ctx, projectLockCheckBound)
	outcome, err := h.lock.Check(checking)
	cancel()
	h.logLoss(outcome)
	var lost *store.ProjectLostError
	if errors.As(err, &lost) {
		h.log.Error("legion daemon lost its project's hold to another daemon", "project", h.project,
			"holder", lost.Holder.ApplicationName, "holderPid", lost.Holder.PID, "holderServerPid", lost.Holder.ServerPID)
		h.exit(1, lost.Holder.ApplicationName)
		return false
	}
	switch {
	case err != nil:
		h.log.Warn("legion daemon could not check its project's hold; the next check tries again", "project", h.project, "error", err)
	case outcome.State == store.ProjectCheckTakenAgain:
		h.log.Warn("legion daemon took its project's hold again after its session ended", "project", h.project, "serverPid", outcome.ServerPID)
	case outcome.State == store.ProjectCheckOwnEarlierSession:
		h.log.Warn("legion daemon's project hold is still held by its own earlier session, which the server has yet to end; the next check takes it again",
			"project", h.project, "serverPid", outcome.ServerPID)
	case outcome.State == store.ProjectCheckNotTaken:
		h.log.Warn("legion daemon could not take its project's hold again; the next check tries again", "project", h.project, "error", outcome.NotTaken)
	}
	return true
}

// logLoss logs why a check read the hold's session as lost, where it did.
func (h *projectHold) logLoss(outcome store.ProjectCheckOutcome) {
	if outcome.Loss != nil {
		h.log.Warn("legion daemon lost its project's hold's session; it takes the hold again on a new one", "project", h.project, "loss", outcome.Loss)
	}
}

// nameBoot names the daemon_boot row boot on the hold's session (store.ProjectLock.NameBoot),
// within projectLockCheckBound, so a boot the hold refuses names this one. A failure is logged and
// stops nothing: the hold still refuses a second daemon, whose refusal then names no boot, and a
// session that no longer answers is the check's to take again, named for the boot.
func (h *projectHold) nameBoot(ctx context.Context, boot int64) {
	naming, cancel := context.WithTimeout(context.WithoutCancel(ctx), projectLockCheckBound)
	defer cancel()
	if err := h.lock.NameBoot(naming, boot); err != nil {
		h.log.Warn("legion daemon could not name its boot on its project's hold", "project", h.project, "boot", boot, "error", err)
	}
}

// stopCheck stops the check and waits for its goroutine to return, then tells overrides.holdStep
// step, where a test set it. A check in flight runs to its end first, within its bound (watch says
// why). Stopping a stopped check does nothing more than tell step.
func (h *projectHold) stopCheck(step string) {
	h.cancel()
	<-h.done
	if h.holdStep != nil {
		h.holdStep(step)
	}
}

// release ends the hold, last of run's steps on every return after the take: it stops the check,
// if the stop has not, then lets the project go (releaseProjectLock).
func (h *projectHold) release(ctx context.Context) {
	h.stopCheck("release")
	releaseProjectLock(ctx, h.lock, h.project, h.log)
}

// releaseProjectLock lets lock go (store.ProjectLock.Release) on a context the shutdown did not
// cancel, within lockReleaseTimeout: the unlock frees the key before it answers, so the next boot
// of the project, which an in-process restart starts as soon as run returns, takes it at once. A
// release that fails is logged: the session is closed either way, and the server frees the key as
// it ends that session.
func releaseProjectLock(ctx context.Context, lock *store.ProjectLock, project string, log *slog.Logger) {
	releasing, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockReleaseTimeout)
	defer cancel()
	if err := lock.Release(releasing); err != nil {
		log.Warn("legion daemon could not let its project's hold go cleanly; the server frees it as the hold's session ends", "project", project, "error", err)
	}
}
