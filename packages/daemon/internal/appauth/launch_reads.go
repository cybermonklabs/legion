package appauth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const (
	launchSends       = 6
	launchHourlyTries = 24
	launchTryGap      = time.Hour
)

const launchCredential = "the controller launch's GitHub credential"

// LaunchReads bounds the GitHub reads of the daemon's controller launches. The keeper starts a
// launch chain with a spawn request or a relaunch, and the chain ends when the controller runs. In
// a chain:
//   - a relaunch takes the App's owners from the last listing the Manager holds, of any age, and
//     reads them only where it holds none, or where the listing lacks the owner the launch asks for;
//   - a credential GitHub does not answer (an outage, a rate limit, no answer in time) is sent
//     again at most five times, then parked. A definite answer, and a failure that is not
//     GitHub's, such as a token command's or a wait on a person's approval, is not counted and
//     ends the park;
//   - a parked credential sends nothing. Nothing wakes its launch: the machine's retries and the
//     keeper's relaunches call it. It lets through the first call after a new spawn request, the
//     first call after GitHub answers the App for another caller, and 24 hourly tries, each at
//     least an hour after the try before it; after those, it lets through one call after a spawn
//     request, a relaunch or such an answer, at most one an hour. A restarted daemon holds
//     nothing parked.
//
// Out of a chain, and for a credential refresh in one, the credential reads as ControllerCredential does.
type LaunchReads struct {
	now  func() time.Time
	log  *slog.Logger
	role AppRole

	mu            sync.Mutex
	active        bool
	relaunch      bool
	failed        int
	cause         string
	parked        bool
	lastTry       time.Time
	hourly        int
	spawnOwed     bool
	relaunchOwed  bool
	recoveryTried bool
}

func NewLaunchReads(now func() time.Time, log *slog.Logger) *LaunchReads {
	if now == nil {
		now = time.Now
	}
	if log == nil {
		log = slog.Default()
	}
	role, _ := AppRoleFor(claim.RoleController, Planned{})
	return &LaunchReads{now: now, log: log, role: role}
}

// ParkedRead is the answer of a controller credential its launch chain parked. It sent nothing.
type ParkedRead struct {
	Cause      string
	Next       string
	RetryAfter time.Duration
}

func (e *ParkedRead) Error() string { return parkedReason(e.Cause, e.Next) }

func parkedReason(cause, next string) string {
	return fmt.Sprintf("%s is parked after failed GitHub reads (the last: %s); %s", launchCredential, cause, next)
}

// Spawn begins a chain at a new spawn request for the controller. A parked credential owes it one try.
func (l *LaunchReads) Spawn() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active, l.relaunch = true, false
	l.spawnOwed = l.parked
}

// Relaunch marks the keeper's relaunch of a controller that stopped. Once the hourly tries are
// spent, a parked credential owes it one try, at most one an hour.
func (l *LaunchReads) Relaunch() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active, l.relaunch = true, true
	l.relaunchOwed = l.parked
}

// Running ends the chain: the controller runs.
func (l *LaunchReads) Running() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active, l.relaunch, l.spawnOwed, l.relaunchOwed = false, false, false, false
	l.clearLocked()
}

// Parked names the parked credential, its last failure and its next trigger, or is empty.
func (l *LaunchReads) Parked() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.active || !l.parked {
		return ""
	}
	next, _ := l.nextLocked(l.now())
	return parkedReason(l.cause, next)
}

// ControllerCredential is ControllerCredential bounded by the launch chain. A nil LaunchReads bounds nothing.
func (l *LaunchReads) ControllerCredential(source Source, served func(ghrepo.Repository) bool, renames ghrepo.Renames,
	installed *Installed, left *LeftOut, log *slog.Logger) runtime.ControllerCredential {
	unbounded := ControllerCredential(source, served, renames, installed, left, log)
	if l == nil {
		return unbounded
	}
	answers, _ := source.(appAnswers)
	credential := ControllerCredential(relaunchSource{Source: source, reads: l, answers: answers}, served, renames, installed, left, log)
	return func(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error) {
		if githubrate.CallerOf(ctx) == runtime.CredentialRefreshCaller {
			return unbounded(ctx, defaultOwner)
		}
		if err := l.admit(answers); err != nil {
			return ghconfig.Bundle{}, err
		}
		bundle, err := credential(ctx, defaultOwner)
		l.settle(err)
		return bundle, err
	}
}

type appAnswers interface {
	heldOwners(role AppRole) ([]string, bool)
	answeredSince(role AppRole, since time.Time) bool
}

type relaunchSource struct {
	Source
	reads   *LaunchReads
	answers appAnswers
}

func (s relaunchSource) installedOwnersHolding(ctx context.Context, role AppRole, holds func([]string) bool) ([]string, error) {
	if s.answers != nil && s.reads.relaunching() {
		if owners, held := s.answers.heldOwners(role); held && holds(owners) {
			return owners, nil
		}
	}
	return installedOwnersHolding(ctx, s.Source, role, holds)
}

func (l *LaunchReads) relaunching() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.active && l.relaunch
}

func (l *LaunchReads) admit(answers appAnswers) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.active || !l.parked {
		return nil
	}
	now := l.now()
	gap := !now.Before(l.lastTry.Add(launchTryGap))
	spent := l.hourly >= launchHourlyTries
	recovered := answers != nil && (spent || !l.recoveryTried) && answers.answeredSince(l.role, l.lastTry)
	switch {
	case l.spawnOwed && (gap || !spent):
	case recovered && (gap || !spent):
		l.recoveryTried = true
	case gap && !spent:
		l.hourly++
	case gap && l.relaunchOwed:
	default:
		next, wait := l.nextLocked(now)
		return &ParkedRead{Cause: l.cause, Next: next, RetryAfter: wait}
	}
	l.lastTry, l.spawnOwed, l.relaunchOwed = now, false, false
	return nil
}

func (l *LaunchReads) settle(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.active {
		return
	}
	if !gitHubFailed(err) {
		if l.parked {
			l.log.Info("controller: a parked GitHub read of the controller's launch ended: its try did not fail on GitHub",
				"read", launchCredential, "error", err)
		}
		l.clearLocked()
		return
	}
	l.failed++
	l.cause = err.Error()
	if l.failed < launchSends {
		return
	}
	l.parked = true
	l.lastTry = l.now()
	next, _ := l.nextLocked(l.lastTry)
	l.log.Warn("controller: a GitHub read of the controller's launch is parked", "read", launchCredential,
		"cause", l.cause, "failedSends", l.failed, "next", next)
}

func (l *LaunchReads) clearLocked() {
	l.failed, l.cause, l.parked, l.hourly, l.recoveryTried = 0, "", false, 0, false
	l.lastTry = time.Time{}
}

func (l *LaunchReads) nextLocked(now time.Time) (string, time.Duration) {
	at := l.lastTry.Add(launchTryGap)
	wait := at.Sub(now)
	if l.hourly < launchHourlyTries {
		return fmt.Sprintf("next try: %s (hourly try %d of %d); a new spawn request for the project tries it at once, and the first launch try after GitHub answers the %s App for another caller is let through",
			at.UTC().Format(time.RFC3339), l.hourly+1, launchHourlyTries, l.role), max(wait, 0)
	}
	if wait <= 0 {
		wait = launchTryGap
	}
	return fmt.Sprintf("next try: the first launch try after a spawn request, a relaunch or an answer GitHub gives the %s App for another caller, at most one an hour (none before %s); the %d hourly tries are spent",
		l.role, at.UTC().Format(time.RFC3339), launchHourlyTries), wait
}

func gitHubFailed(err error) bool {
	if Pending(err) || errors.As(err, new(*commandFailed)) || errors.As(err, new(*commandOutlived)) {
		return false
	}
	return errors.As(err, new(*TransientError))
}
