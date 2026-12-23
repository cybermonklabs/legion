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

// registrationWritesPerMinute is the refill rate of the broker's per-address account bucket in
// one broker process (DefaultAccountLimit in packages/envoy/internal/cipher/api/limits.go). The
// daemon is one address, so this rate cannot empty its bucket. A burst of 1 spends none of the
// bucket's burst of 200, which enrollments and releases share.
const registrationWritesPerMinute = 3000

func (c *Client) registrationLimiter() *wakepace.Limiter {
	c.registrationsOnce.Do(func() {
		c.registrations = wakepace.New(registrationWritesPerMinute, 1, nil)
	})
	return c.registrations
}

// registrationRetryInitial and registrationRetryMax bound the wait after a write that failed or
// that the broker refused for a reason a retry can change: the first wait is
// registrationRetryInitial, each one after it doubles, up to registrationRetryMax. A write the
// broker takes resets it. Package-level so tests can shrink them.
var (
	registrationRetryInitial = 15 * time.Second
	registrationRetryMax     = 5 * time.Minute
)

// PodSessionRenewal is one pod's registration to trade under a session, as KeepPodSession keeps it
// written.
type PodSessionRenewal struct {
	// PodUID names the pod in the log lines. The broker reads the pod from the token each write
	// presents, never from this.
	PodUID string
	// Session is the session name the pod may trade under.
	Session string
	// Thumbprint is the RFC 7638 thumbprint of the role's own key, which the role's shim hello
	// named: every write sends it, so the registration stays bound to that key alone.
	Thumbprint string
	// Generation is the launch generation of the process the registration is for, which every
	// write sends: the broker writes a registration only at a generation at least the one it holds.
	Generation int64
	// Binding writes without waiting for its reserved turn until the broker first takes this
	// registration. A new key must be bound before the role can trade with it.
	Binding bool
	// Taken reports the first write the broker takes, once, whether it ran in KeepPodSession's
	// call or later on the clock. It runs without the keeper's lock and must not block.
	Taken func()
	// Latest answers the claim's current generation, read when an answer comes back at a later
	// generation than r.Generation: an answered generation above it is one no process of this claim
	// reached, so the registration is one this daemon never made (SupersededError.Foreign). Nil
	// reads every later generation as a later process of this claim's.
	Latest func() int64
	// Token answers the pod token a write presents: the pod's own projected ServiceAccount token
	// for the broker's audience. It is asked once per write, so a write hours after the pod
	// started presents the token the pod holds then.
	Token func(ctx context.Context) (string, error)
	// After runs f once d has passed and answers a stop, which reports whether it kept f from
	// running: the daemon's clock.
	After func(d time.Duration, f func()) (stop func() bool)
	// Now reads the clock After arms its timers on; nil reads the client's own clock.
	Now func() time.Time
	// Bound is the longest one write may take, its token's read included; zero leaves it to ctx
	// and the client's own HTTP timeout.
	Bound time.Duration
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

// podSessionKeeper owns one registration's timer and writes. mu orders a stop against taking a
// queued write and against scheduling its successor; no write overlaps its predecessor.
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
	// A write joins flying under mu before it starts, and none joins after halt. stop therefore
	// waits only for a write already in flight, never for a turn held by a timer.
	flying sync.WaitGroup
}

func (k *podSessionKeeper) log() *slog.Logger {
	return k.client.log().With("pod", k.r.PodUID, "session", k.r.Session, "generation", k.r.Generation)
}

// requestLocked spends exactly one turn for this write. A queued write holds that turn until
// fire takes it, without a second reservation.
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

// write reads the token only after its turn is taken. Its own bound never includes queue time.
// A stop does not cancel it: the outcome belongs to the write that was already in flight.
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

// attempt reports the last stage reached, including whether the broker supplied an answer.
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

// fire either takes an already reserved write or asks for the next retry or renewal. halt and
// fire both hold mu while ending a wait, so even a timer firing after its stop logs nothing twice.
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

// cancellationLocked records whichever cause reached the keeper first. Reading ctx here also
// covers a timer or stop that got ahead of the context's AfterFunc.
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

// halt drops a timer, but leaves a write already in flight to log its outcome and the
// registration's cancellation when it is answered.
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
