package daemon

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/bootprobe"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	legionclock "github.com/cybermonklabs/legion/packages/envoy/clock"
)

const (
	projectLockCheck      = 10 * time.Second
	projectLockCheckBound = 5 * time.Second
	projectIdleBound      = 6 * projectLockCheck
	projectLockSpan       = 90 * time.Second
)

var projectLockWait = retrySpanning(bootprobe.Retry{Initial: time.Second, Max: 5 * time.Second}, projectLockSpan)

func retrySpanning(retry bootprobe.Retry, span time.Duration) bootprobe.Retry {
	retry.Attempts = 1
	for waited := time.Duration(0); waited < span; retry.Attempts++ {
		waited += retry.Delay(retry.Attempts - 1)
	}
	return retry
}

type projectHold struct {
	lock     *store.ProjectLock
	project  string
	log      *slog.Logger
	every    time.Duration
	clock    legionclock.Clock
	exit     func(code int, holder string)
	holdStep func(step string)
	cancel   context.CancelFunc
	done     chan struct{}
}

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
		every: cmp.Or(o.projectLockCheck, projectLockCheck), clock: cmp.Or(o.projectLockClock, legionclock.Real()), exit: o.exit(), holdStep: o.holdStep,
		done: make(chan struct{}),
	}
	var checking context.Context
	checking, hold.cancel = context.WithCancel(ctx)
	go hold.watch(checking)
	return hold, nil
}

func deposed(o overrides, log *slog.Logger) func(*pg.DeposedError) {
	exit := o.exit()
	return func(e *pg.DeposedError) {
		log.Error("legion daemon was deposed: another boot of its project took a newer leader epoch",
			"project", e.Project, "epoch", e.Epoch, "storedEpoch", e.StoredEpoch, "storedBoot", e.StoredBoot)
		exit(1, "")
	}
}

func (o overrides) exit() func(code int, holder string) {
	if o.exitProcess != nil {
		return o.exitProcess
	}
	return func(code int, _ string) { os.Exit(code) }
}

func (h *projectHold) watch(ctx context.Context) {
	defer close(h.done)
	ticker := legionclock.NewTicker(h.clock, h.every, false)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C():
			ticker.Took()
		}
		if !h.check(context.WithoutCancel(ctx)) {
			return
		}
		ticker.Next()
	}
}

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

func (h *projectHold) logLoss(outcome store.ProjectCheckOutcome) {
	if outcome.Loss != nil {
		h.log.Warn("legion daemon lost its project's hold's session; it takes the hold again on a new one", "project", h.project, "loss", outcome.Loss)
	}
}

func (h *projectHold) nameBoot(ctx context.Context, boot int64) {
	naming, cancel := context.WithTimeout(context.WithoutCancel(ctx), projectLockCheckBound)
	defer cancel()
	if err := h.lock.NameBoot(naming, boot); err != nil {
		h.log.Warn("legion daemon could not name its boot on its project's hold", "project", h.project, "boot", boot, "error", err)
	}
}

func (h *projectHold) stopCheck(step string) {
	h.cancel()
	<-h.done
	if h.holdStep != nil {
		h.holdStep(step)
	}
}

func (h *projectHold) release(ctx context.Context) {
	h.stopCheck("release")
	releaseProjectLock(ctx, h.lock, h.project, h.log)
}

func releaseProjectLock(ctx context.Context, lock *store.ProjectLock, project string, log *slog.Logger) {
	releasing, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockReleaseTimeout)
	defer cancel()
	if err := lock.Release(releasing); err != nil {
		log.Warn("legion daemon could not let its project's hold go cleanly; the server frees it as the hold's session ends", "project", project, "error", err)
	}
}
