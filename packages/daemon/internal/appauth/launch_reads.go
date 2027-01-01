package appauth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	// launchSends is the failed sends of a launch chain's controller credential before the chain
	// parks it: the first send and five more.
	launchSends = 6
	// launchHourlyTries is the hourly tries a parked credential gets before only a request or an
	// answer from GitHub wakes a try.
	launchHourlyTries = 24
	launchTryGap      = time.Hour
)

const launchCredential = "the controller launch's GitHub credential"

// LaunchReads bounds the GitHub reads of the daemon's controller launches. The keeper starts a
// launch chain with a spawn request or a relaunch, and the chain ends when the controller runs. In
// a chain:
//   - a relaunch takes the App's owners from the last listing the Manager holds, of any age, and
//     reads them only where it holds none, or where the listing lacks the owner the launch asks for;
//   - a credential that fails on a GitHub read is sent again at most five times, then parked;
//   - a parked credential sends nothing. It is tried once at a new spawn request, once at the first
//     answer GitHub gives the App to any caller, and once an hour for 24 hours; after those, a spawn
//     request, a relaunch or an answer wakes one try, at most one an hour. A restarted daemon holds
//     nothing parked.
//
// Out of a chain, the credential reads as ControllerCredential does.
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
	renewed       bool
	asked         bool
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
	l.renewed = l.parked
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
	l.asked = l.parked
}

// Running ends the chain: the controller runs.
func (l *LaunchReads) Running() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active, l.relaunch, l.renewed, l.asked = false, false, false, false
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
	if l == nil {
		return ControllerCredential(source, served, renames, installed, left, log)
	}
	answers, _ := source.(appAnswers)
	credential := ControllerCredential(relaunchSource{Source: source, reads: l, answers: answers}, served, renames, installed, left, log)
	return func(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error) {
		if err := l.admit(answers); err != nil {
			return ghconfig.Bundle{}, err
		}
		bundle, err := credential(ctx, defaultOwner)
		l.settle(err)
		return bundle, err
	}
}

// appAnswers is what a Manager holds of GitHub's answers for LaunchReads.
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
	recovered := answers != nil && answers.answeredSince(l.role, l.lastTry) && (spent || !l.recoveryTried)
	switch {
	case l.renewed && (gap || !spent):
	case recovered && (gap || !spent):
		l.recoveryTried = true
	case gap && !spent:
		l.hourly++
	case gap && l.asked:
	default:
		next, wait := l.nextLocked(now)
		return &ParkedRead{Cause: l.cause, Next: next, RetryAfter: wait}
	}
	l.lastTry, l.renewed, l.asked = now, false, false
	return nil
}

func (l *LaunchReads) settle(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.active {
		return
	}
	if err == nil {
		if l.parked {
			l.log.Info("controller: a parked GitHub read of the controller's launch answered", "read", launchCredential)
		}
		l.clearLocked()
		return
	}
	if !gitHubFailed(err) {
		return
	}
	l.failed++
	l.cause = err.Error()
	if !l.parked && l.failed < launchSends {
		return
	}
	if !l.parked {
		l.parked, l.hourly, l.recoveryTried = true, 0, false
	}
	l.lastTry = l.now()
	next, _ := l.nextLocked(l.lastTry)
	l.log.Warn("controller: a GitHub read of the controller's launch is parked", "read", launchCredential,
		"cause", l.cause, "failedSends", l.failed, "next", next)
}

func (l *LaunchReads) clearLocked() {
	l.failed, l.cause, l.parked, l.hourly, l.recoveryTried = 0, "", false, 0, false
	l.lastTry = time.Time{}
}

// nextLocked names the next trigger of the parked credential and the wait until a launch can next
// try it on its own.
func (l *LaunchReads) nextLocked(now time.Time) (string, time.Duration) {
	at := l.lastTry.Add(launchTryGap)
	wait := at.Sub(now)
	if l.hourly < launchHourlyTries {
		return fmt.Sprintf("next try: %s (hourly try %d of %d), or sooner at a new spawn request for the project or at the next answer GitHub gives the %s App",
			at.UTC().Format(time.RFC3339), l.hourly+1, launchHourlyTries, l.role), max(wait, 0)
	}
	if wait <= 0 {
		wait = launchTryGap
	}
	return fmt.Sprintf("next try: the next spawn request, relaunch or answer GitHub gives the %s App, at most one an hour (none before %s); the %d hourly tries are spent",
		l.role, at.UTC().Format(time.RFC3339), launchHourlyTries), wait
}

// gitHubFailed reports a credential that failed on a GitHub read, or on the token command that
// stands for GitHub in token mode.
func gitHubFailed(err error) bool {
	return errors.As(err, new(*TransientError)) || errors.As(err, new(*AnswerError)) || errors.As(err, new(*commandFailed))
}
