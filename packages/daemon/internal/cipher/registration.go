package cipher

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

const RegistrationRenewal = 6 * time.Hour

const registrationWritesPerMinute = 3000

func (c *Client) registrationLimiter() *wakepace.Limiter {
	c.registrationsOnce.Do(func() {
		c.registrations = wakepace.New(registrationWritesPerMinute, 1, nil)
	})
	return c.registrations
}

var (
	registrationRetryInitial = 15 * time.Second
	registrationRetryMax     = 5 * time.Minute
)

type PodSessionRenewal struct {
	PodUID     string
	Session    string
	Thumbprint string
	Generation int64
	Binding    bool
	Taken      func()
	Verified   func(time.Time)
	// Refused hears each final refusal of a write. A refusal that the broker itself answers is asked again at the
	// slowest pace of a retry, since a person can repair it while the process lives.
	Refused func(error)
	Latest  func() int64
	Token   func(ctx context.Context) (string, error)
	After   func(d time.Duration, f func()) (stop func() bool)
	Now     func() time.Time
	Bound   time.Duration
}

func (c *Client) KeepPodSession(ctx context.Context, r PodSessionRenewal) (stop func(), err error) {
	if r.Now == nil {
		r.Now = c.clockOrReal().Now
	}
	k := &podSessionKeeper{client: c, r: r, ctx: ctx}
	unhook := context.AfterFunc(ctx, func() { k.halt("context ended") })
	stop = func() {
		unhook()
		k.halt("stopped")
		k.flying.Wait()
	}
	k.mu.Lock()
	run := k.requestLocked()
	if !run && k.ended {
		err = ctx.Err()
	}
	k.mu.Unlock()
	if run {
		err = k.write()
	}
	return stop, err
}

type podSessionKeeper struct {
	client *Client
	r      PodSessionRenewal
	ctx    context.Context

	mu      sync.Mutex
	pending func() bool
	waiting string
	reason  string
	ended   bool
	active  bool
	failed  int
	writes  int
	taken   bool
	flying  sync.WaitGroup
}

func (k *podSessionKeeper) log() *slog.Logger {
	return k.client.log().With("pod", k.r.PodUID, "session", k.r.Session, "generation", k.r.Generation)
}

func (k *podSessionKeeper) requestLocked() bool {
	k.writes++
	if k.cancellationLocked() != "" {
		k.cancelWriteLocked("pod token")
		return false
	}
	now := k.r.Now()
	at := k.client.registrationLimiter().Reserve(now)
	if wait := at.Sub(now); wait > 0 && !(k.r.Binding && !k.taken) {
		level := slog.LevelInfo
		if wait > maxRetryAfter {
			level = slog.LevelWarn
		}
		k.log().Log(k.ctx, level, "agent-secrets: the pod's session registration is queued",
			"write", k.writes, "write_at", at.UTC().Format(time.RFC3339Nano), "queued_for", wait.String())
		k.armLocked(wait, "queued")
		return false
	}
	k.active = true
	k.flying.Add(1)
	return true
}

func (k *podSessionKeeper) write() error {
	defer k.flying.Done()
	writing, cancel := k.ctx, context.CancelFunc(func() {})
	if k.r.Bound > 0 {
		writing, cancel = k.client.clockOrReal().WithTimeout(k.ctx, k.r.Bound)
	}
	expires, stage, err := k.attempt(writing)
	cancel()

	k.mu.Lock()
	k.active = false
	reason := k.cancellationLocked()
	log := k.log().With("write", k.writes)
	var wait time.Duration
	var waiting string
	notify := false
	switch {
	case err == nil:
		k.failed, wait, waiting = 0, RegistrationRenewal, "renewal"
		log.Info("agent-secrets: registered the pod to trade under its session",
			"expires_at", expires.UTC().Format(time.RFC3339), "next_write_in", wait.String())
		notify = !k.taken && k.r.Taken != nil
		k.taken = true
	case IsPermanent(err):
		var superseded *SupersededError
		if errors.As(err, &superseded) && k.r.Latest != nil {
			superseded.Latest = k.r.Latest()
			superseded.Foreign = superseded.Answered > superseded.Latest
		}
		var answer *APIError
		if reason == "" && errors.As(err, &answer) {
			wait, waiting = registrationRetryMax, "retry"
			log.Error("agent-secrets: the broker refused the pod's session registration; asking again", "retry_in", wait.String(), "error", err)
			break
		}
		log.Error("agent-secrets: the pod's session registration cannot be written for this pod; not writing it again", "error", err)
		if reason != "" {
			k.cancelRegistrationLocked("write", stage)
		} else {
			k.ended = true
		}
	case reason != "":
		k.cancelWriteLocked(stage)
	default:
		k.failed++
		left, _ := k.client.routeWait(podSessionsPath, k.client.clockOrReal().Now())
		wait = max(backoff{initial: registrationRetryInitial, most: registrationRetryMax, failed: k.failed}.wait(), left)
		waiting = "retry"
		log.Warn("agent-secrets: the pod's session registration was not written; writing it again", "retry_in", wait.String(), "error", err)
	}
	if reason != "" && !k.ended {
		k.cancelRegistrationLocked("write", stage)
	} else if waiting != "" && !k.ended {
		k.armLocked(wait, waiting)
	}
	k.mu.Unlock()
	if err == nil && reason == "" && k.r.Verified != nil {
		k.r.Verified(expires)
	} else if reason == "" && IsPermanent(err) && k.r.Refused != nil {
		k.r.Refused(err)
	} else if notify {
		k.r.Taken()
	}
	return err
}

func (k *podSessionKeeper) attempt(ctx context.Context) (time.Time, string, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, "pod token", err
	}
	token, err := k.r.Token(ctx)
	if err != nil {
		return time.Time{}, "pod token", fmt.Errorf("read the pod's token: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return time.Time{}, "pod token", err
	}
	expires, answered, err := k.client.registerPodSession(ctx, k.r.PodUID, token, k.r.Session, k.r.Thumbprint, k.r.Generation, k.r.Verified != nil)
	stage := "call"
	if answered {
		stage = "answered"
	}
	return expires, stage, err
}

func (k *podSessionKeeper) armLocked(wait time.Duration, waiting string) {
	k.waiting = waiting
	k.pending = k.r.After(wait, k.fire)
}

func (k *podSessionKeeper) fire() {
	k.mu.Lock()
	if k.ended {
		k.mu.Unlock()
		return
	}
	waiting := k.waiting
	k.pending, k.waiting = nil, ""
	if k.cancellationLocked() != "" {
		k.cancelWaitLocked(waiting)
		k.mu.Unlock()
		return
	}
	run := true
	if waiting == "queued" {
		k.active = true
		k.flying.Add(1)
	} else {
		run = k.requestLocked()
	}
	k.mu.Unlock()
	if run {
		_ = k.write()
	}
}

func (k *podSessionKeeper) cancellationLocked() string {
	if k.reason == "" && k.ctx.Err() != nil {
		k.reason = "context ended"
	}
	return k.reason
}

func (k *podSessionKeeper) cancelWriteLocked(stage string) {
	k.log().Info("agent-secrets: the pod's session registration write was cancelled",
		"write", k.writes, "reason", k.reason, "stage", stage)
	k.cancelRegistrationLocked("write", stage)
}

func (k *podSessionKeeper) cancelRegistrationLocked(at, stage string) {
	log := k.log()
	if at == "write" {
		log = log.With("write", k.writes, "stage", stage)
	}
	log.Info("agent-secrets: the pod's session registration was cancelled", "reason", k.reason, "at", at)
	k.ended = true
}

func (k *podSessionKeeper) cancelWaitLocked(waiting string) {
	if waiting == "queued" {
		k.cancelWriteLocked("queued")
	} else {
		k.cancelRegistrationLocked(waiting, "")
	}
}

func (k *podSessionKeeper) halt(reason string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.ended || k.reason != "" {
		return
	}
	if k.cancellationLocked() == "" {
		k.reason = reason
	}
	if k.active {
		return
	}
	if k.pending != nil {
		k.pending()
		k.pending = nil
		k.cancelWaitLocked(k.waiting)
		k.waiting = ""
	}
}
