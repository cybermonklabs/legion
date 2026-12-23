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

// RegistrationRenewal is how long after a pod-session registration's last write the daemon writes
// it again. The broker honours a registration oauthstore.PodSessionRetention (24 hours) past its
// last write, and every renewal of a session's broker token is a fresh exchange that checks it, so
// a quarter of that keeps a live session's registration written with 18 hours to spare: a broker
// or registrar outage shorter than that costs the session nothing.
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

// PodSessionRenewal is one pod's registration to trade under a session, as KeepPodSession keeps it
// written.
type PodSessionRenewal struct {
	PodUID     string
	Session    string
	Thumbprint string
	Generation int64
	Binding    bool
	Taken      func()
	Latest     func() int64
	Token      func(ctx context.Context) (string, error)
	After      func(d time.Duration, f func()) (stop func() bool)
	Now        func() time.Time
	Bound      time.Duration
}

// KeepPodSession asks for r's registration and keeps it written until stop is called or ctx
// ends, on r.After: again RegistrationRenewal after each write the broker takes, and after a write
// that failed or that the broker refused for a reason a retry can change (IsPermanent false: a
// 5xx, a 408, a 429, an expired pod token, POD_REGISTRAR_NOT_LISTED, a broker out of reach, a
// token the pod did not hand over) on a backoff from registrationRetryInitial doubling to
// registrationRetryMax, or after what is left of the wait the broker's 503 asked for before the
// route takes another write where that is longer (Client.awaitRoute: the answer when it cannot
// read the key set of the token's issuer, a minute at most). Every write sends r.Thumbprint and
// r.Generation. A permanent refusal ends it, and so do an answer the broker made for another pod
// or key than r's (AnswerMismatchError), an answer at a later generation than r's
// (SupersededError: a later process of this claim's registration, or, above the claim's current
// generation, one this daemon never made, which the error's own message names), and a renewal
// named with no thumbprint (MissingThumbprintError): no later write of the same registration could
// be taken. Each write's outcome is logged, naming the pod and the session and never a token;
// every permanent refusal is one Error line whose error says which it is.
//
// Every write reserves a turn on the client's shared limiter before it reads the pod's token or
// starts r.Bound. A binding write runs in the call; another writes in the call only where its turn
// is now, and otherwise waits on r.After. It returns that first write's error where it ran in the
// call, and nil where it was queued, and a stop. The stop drops the write scheduled next and
// returns only once a write in flight, if any, has been answered: it does not cancel that write,
// which runs under r.Bound in ctx. A caller that writes the same session's next registration after
// the stop knows this one's last write has landed before it. ctx's end cancels the write in
// flight and stops the renewal too.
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
		writing, cancel = context.WithTimeout(k.ctx, k.r.Bound)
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
	if notify {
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
	expires, answered, err := k.client.registerPodSession(ctx, k.r.PodUID, token, k.r.Session, k.r.Thumbprint, k.r.Generation)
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
