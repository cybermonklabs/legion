package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

// appCallBounds are the bounds of the start's App calls, the logins read (appLoginsAtBoot) and the
// key proof (proveAppKeys), which bound some of the runtime's own reads too (callBounds). A daemon
// is given its bounds (overrides.appCalls, openWorkflow's appCalls), the production ones
// (productionAppCalls) where it is given none, so a test that shortens them shortens them for the
// daemons it boots alone.
type appCallBounds struct {
	// attempt bounds one attempt at an App call: the bot identity lookups and each App's read of
	// its installations under its JWT answer in well under a second, so an attempt that runs this
	// long holds a request GitHub never answered.
	attempt time.Duration
	// retry is the wait between attempts that failed transiently.
	retry bootprobe.Retry
	// rateLimits is how the start waits for GitHub's rate limit (rateLimitPolicy).
	rateLimits rateLimitPolicy
	// clock is the time every wait of the start's App calls reads and waits on: GitHub's rate
	// limit (startWaits) and the waits between attempts, transient, pending or waiting
	// (bootprobe.RunOn). Production's is the wall clock; a test's moves on by each wait at once, so
	// a wait for GitHub's reset or for the minute a refusal that names no time asks costs the test
	// nothing. It is not openWorkflow's clock: the machines' test clocks (daemon_test.go's
	// stillClock) return from Sleep at once without moving, so a rate-limit wait on them would never
	// end and the start would spin.
	clock bootprobe.Clock
}

// productionAppCalls are the bounds a daemon's start runs on. An attempt lasts 15 s. The wait
// between attempts that failed transiently is 5 s doubling to 30 s, five attempts. At worst the
// boot waits 2 min 20 s (five 15 s attempts and 65 s between them) before it refuses, naming the
// last failure. The API listens only after the key proof, so /healthz is refused meanwhile; the
// rest of a boot takes a second or two, which leaves a boot that passes on the last attempt inside
// the 180 s `claude-backend-tmux.sh` gives a daemon to answer /healthz. A wait for GitHub's rate
// limit is none of these attempts: it lasts until the time GitHub names, within the start's own
// bound (appAttempt, rateLimits). Of that policy, a wait lasts at most an hour, the window of
// GitHub's REST limit, so a spent counter is waited until its reset and a Retry-After longer than
// that is not waited whole. All waits of one start end 70 minutes after the first, the hour and ten
// minutes more: measured refusals end 5.6 to 13.9 minutes after the first exit.
// A refusal that names no time waits a minute, the least GitHub's REST documentation gives.
func productionAppCalls() appCallBounds {
	return appCallBounds{
		attempt:    15 * time.Second,
		retry:      bootprobe.Retry{Initial: 5 * time.Second, Max: 30 * time.Second, Attempts: 5},
		rateLimits: rateLimitPolicy{Max: time.Hour, Bound: 70 * time.Minute, NoTime: time.Minute},
		clock:      bootprobe.WallClock{},
	}
}

// callBounds are the bounds this runtime's daemon was given (appCalls), the production ones
// where it was given none.
func (w *workflowRuntime) callBounds() appCallBounds {
	if w.appCalls != nil {
		return *w.appCalls
	}
	return productionAppCalls()
}

// appTransient is a failure GitHub reports as its own trouble (appauth.TransientError).
func appTransient(err error) bool {
	var transient *appauth.TransientError
	return errors.As(err, &transient)
}

// appAttempt is one attempt at call, an App call of the start (the App logins read or the key
// proof), bounded by the start's attempt bound (appCallBounds.attempt). The error the attempt
// returns decides its outcome, in this
// order. No error passes. A token_command still running past the bound (appauth.ErrCommandPending,
// most often for a grant that waits on a person's approval) is pending, and a pending attempt
// spends no retry: the command goes on, and the next attempt joins it, so the start waits for the
// grant with one request and never kills it. GitHub's rate limit is a wait on the start's waits
// until the time GitHub names, and spends no retry either, since it says nothing about the App;
// once those waits reach the start's end, it is a refusal (limitOutcome). GitHub's own trouble
// (appTransient) is transient. So is an attempt that failed because its own bound ended while the
// start's ctx is still alive: a request GitHub has not answered is GitHub's trouble, not the
// App's, and it runs again within the start's retry (appCallBounds.retry) rather than refusing the
// start. Any other error is a refusal.
//
// Under an App's JWT the next attempt of its installation read joins the shared read still in
// flight (appauth.Manager.InstalledOwners), which appauth drops at its installationReadLimit
// (1 min) when GitHub never answers it, inside the production retry's worst case of 2 min 20 s, so an
// attempt after that asks GitHub afresh. In token mode the installation read and the logins read
// are both the App's token_command's release of every installation, whose run appauth's
// runTokenCommand shares: an attempt whose bound ends while the command runs is pending
// (ErrCommandPending), the next attempt joins the run still going, and a run that finishes
// between two attempts is kept for the next one (appauth's finishedRunKeep), so the command does
// not run again for it. The logins read shares those runs; appauth's anyInstallation says why the
// key proof never takes a release the logins read was answered with. The logins read keeps the
// installation it took until it has read the App's login under it (appauth's loginRelease), and
// an attempt of it reads only the Apps whose login no attempt before it read (appLoginsAtBoot):
// each App's command runs again for the logins read only after a run of it failed, or once the
// release it took has come within appauth's refreshWindow of its expiry.
func appAttempt(waits *startWaits, call string, attempt func(context.Context) error) func(context.Context) bootprobe.Outcome {
	return func(ctx context.Context) bootprobe.Outcome {
		bounded, cancel := context.WithTimeout(ctx, waits.bounds.attempt)
		defer cancel()
		err := attempt(bounded)
		if err == nil {
			return bootprobe.Outcome{Passed: true}
		}
		if errors.Is(err, appauth.ErrCommandPending) {
			return bootprobe.Outcome{Pending: err.Error()}
		}
		if outcome, limited := limitOutcome(err, waits, call); limited {
			return outcome
		}
		if appTransient(err) || errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return bootprobe.Outcome{Detail: err.Error()}
		}
		return bootprobe.Outcome{Refusal: err}
	}
}

// limitOutcome is the outcome of an attempt at the start's call that failed with err, when err is
// GitHub's rate limit on an App call (bootLimit): a wait until the time the start's waits give
// (startWaits.wait), with the limit as GitHub's answer gave it (limitSummary), or, once those waits
// have reached their end, a refusal naming the call, the time the start waited, and GitHub's last
// answer with its message. limited is false for every other err.
func limitOutcome(err error, waits *startWaits, call string) (outcome bootprobe.Outcome, limited bool) {
	answer, limited := bootLimit(err)
	if !limited {
		return bootprobe.Outcome{}, false
	}
	until, waited, ended := waits.wait(call, answer)
	if ended {
		return bootprobe.Outcome{Refusal: fmt.Errorf("the %s waited %s for GitHub's rate limit, the most a start waits, and GitHub still refuses it: GitHub answered %s %s with %s: %s: %w",
			call, bootprobe.ShownWait(waited), answer.Method, answer.Path, limitSummary(answer), answer.Body, err)}, true
	}
	return bootprobe.Outcome{RateLimit: limitSummary(answer), Until: until, Waited: waited, Detail: err.Error()}, true
}

// limitSummary is what an answer that refused a start's call for GitHub's rate limit says of the
// limit: its status and the rate-limit headers that decide a wait, as GitHub sent them ("" for
// each it did not send), as limitAttributes gives them on the default-branch read's lines.
func limitSummary(answer *githubrest.Answer) string {
	limit := answer.Limit
	return fmt.Sprintf("%d (Retry-After %q, X-RateLimit-Remaining %q, X-RateLimit-Reset %q, X-RateLimit-Resource %q)",
		answer.Status, limit.RetryAfter, limit.Remaining, limit.Reset, limit.Resource)
}

// bootLimit is GitHub's answer to an App call of the start that failed with err — the App logins
// read or the key proof, whose error carries the answer appauth read (appauth.AnswerError) — when
// that answer is GitHub's rate limit (answerLimit). How long GitHub asks the start to wait the
// start reads from the answer's headers at its own time (startWaits.wait).
func bootLimit(err error) (*githubrest.Answer, bool) {
	var refused *appauth.AnswerError
	if !errors.As(err, &refused) {
		return nil, false
	}
	if _, limited := answerLimit(refused.Answer); !limited {
		return nil, false
	}
	return refused.Answer, true
}

// rateLimitPolicy is how the start waits for GitHub's rate limit:
// Max, the longest one wait lasts, whatever GitHub names; Bound, how long after the start's first
// such wait every one of them ends, none ending at all when it is zero; and NoTime, the wait for a
// call's first refusal that names no time, doubled for each further one of the same call.
type rateLimitPolicy struct {
	Max, Bound, NoTime time.Duration
}

// startWaits is one start's waits for GitHub's rate limit on one start's bounds (their
// rateLimits) and their clock, which bootprobe.RunOn waits on too: the App logins read and then the
// key proof, which openWorkflow runs one after the other (wait). end is the start's end, zero
// until its first wait sets it Bound after that wait begins; noTime is the last wait each App call
// took for a refusal that named no time; and waited is the time the start has spent in its waits.
// bounds are the start's App-call bounds, whose attempt and retry the start's calls run on
// (appAttempt, appLoginsAtBoot, proveAppKeys).
type startWaits struct {
	bounds appCallBounds
	end    time.Time
	noTime map[string]time.Duration
	waited time.Duration
}

// newStartWaits is one start's waits on bounds.
func newStartWaits(bounds appCallBounds) *startWaits {
	return &startWaits{bounds: bounds, noTime: map[string]time.Duration{}}
}

// wait is the wait for GitHub's rate limit on the start's App call call (the logins read, the key
// proof), asked as soon as the call's attempt returned with answer, GitHub's refusal. Where GitHub
// named a time, the wait is the one its headers ask for at the bounds' clock's now
// (LimitHeaders.WaitAt) with at most Max; where it named none, NoTime for the call's first such
// refusal of the start and two times its wait before for each further one. It says until when, at
// the start's end at the latest, and the time the start has waited so far, this wait included
// (register); or, once now is at or past the start's end, ended, with no wait: the call then ends
// the start. GitHub's wait is read at now rather than taken from answer.RetryAfter, which
// githubrest read on the host's clock, so the wait, its until and the start's end are on one
// clock.
func (s *startWaits) wait(call string, answer *githubrest.Answer) (until time.Time, waited time.Duration, ended bool) {
	now := s.bounds.clock.Now()
	if !s.end.IsZero() && !now.Before(s.end) {
		return now, s.waited, true
	}
	wait, named := answer.Limit.WaitAt(now)
	wait = min(wait, s.bounds.rateLimits.Max)
	if !named {
		wait = s.bounds.rateLimits.NoTime
		if last, ok := s.noTime[call]; ok {
			wait = 2 * last
		}
		s.noTime[call] = wait
	}
	until, waited = s.register(now, now.Add(wait))
	return until, waited, false
}

// register counts a wait from begin until until, cut at the start's end, and says until and the
// time the start has waited so far: the sum of its waits, each cut at the end. The start's calls
// run one after the other, so no two of its waits overlap. The start's first wait sets its end,
// Bound after that wait begins.
func (s *startWaits) register(begin, until time.Time) (time.Time, time.Duration) {
	if s.end.IsZero() && s.bounds.rateLimits.Bound > 0 {
		s.end = begin.Add(s.bounds.rateLimits.Bound)
	}
	if !s.end.IsZero() && until.After(s.end) {
		until = s.end
	}
	s.waited += until.Sub(begin)
	return until, s.waited
}

// distinctApps is each role App that is an App of its own: both, or under
// github_apps.one_app_for_both_roles the implement App alone, since the review role is that App,
// and a read of it as the review App would read the one App again (in token mode, run its
// token_command again).
func distinctApps(oneApp bool) []appauth.AppRole {
	if oneApp {
		return []appauth.AppRole{appauth.Implement}
	}
	return appauth.Roles
}

// appLoginsAtBoot reads each App's bot login under its own JWT (appauth.Logins), which needs no
// installation, so a daemon serving no repository yet still knows the review App's login, as one
// attempt run again after a failure GitHub reports as its own trouble (appauth.TransientError) and
// after GitHub's rate limit, waited out on the start's waits (appAttempt); any other failure is
// refused at once. An attempt after one App's login was read reads only the other's, as the key
// proof skips an App it proved (proveAppKeys): in token mode each read of an App is a run of its
// token_command, which may wait on a person's approval of a grant.
//
// It returns the review App's login, which the engine reads every push and review against
// (workflow's byReviewApp): a review by that login decides a round only when its Legion footer
// names the session the reviewer's claim records (byReviewer) and the pull request's current head
// (RefusesRound), a push by it is recorded as the review App's, and the daemon reads such a
// review's whole body and never asks GitHub for its author's write access (reviewBody,
// reviewerCanWrite). Two Apps keep a review from coming from the account that wrote the change
// (config.GitHubApps), so one login for both roles is refused, unless the file sets
// github_apps.one_app_for_both_roles (oneApp): then the review role is the implement App, whose
// login alone is read (distinctApps) and returned. A login that is empty is refused either way: an
// empty login is no one's (byReviewApp), so no review would ever be the reviewer's own.
func appLoginsAtBoot(ctx context.Context, apps appauth.Logins, oneApp bool, waits *startWaits, log *slog.Logger) (string, error) {
	const call = "GitHub App logins read"
	logins := map[appauth.AppRole]string{}
	err := bootprobe.RunOn(ctx, waits.bounds.clock, call, waits.bounds.retry, log, appAttempt(waits, call, func(ctx context.Context) error {
		for _, role := range distinctApps(oneApp) {
			if _, read := logins[role]; read {
				continue
			}
			login, err := apps.AppLogin(ctx, role)
			if err != nil {
				return err
			}
			logins[role] = login
		}
		return nil
	}))
	if err != nil {
		return "", err
	}
	review, implement := logins[appauth.Review], logins[appauth.Implement]
	switch {
	case oneApp && implement == "":
		return "", fmt.Errorf("the implement App names no bot login: github_apps.one_app_for_both_roles runs it in both roles, and the engine tells the reviewer's reviews by its login")
	case oneApp:
		return implement, nil
	case review == "" || review == implement:
		// Each login is GitHub's answer to an App read, so it prints only as a login GitHub allows,
		// and a login GitHub answered empty prints empty.
		shown := func(login string) string {
			if login == "" {
				return ""
			}
			return githubrest.ShownLogin(login)
		}
		return "", fmt.Errorf("the review App names bot login %q and the implement App %q; the workflow needs two different Apps",
			shown(review), shown(implement))
	}
	return review, nil
}

// proveAppKeys proves each role App's key with GitHub's App-level read of its installations
// (appauth.OwnerInstallations.InstalledOwners: GET /app/installations under the App's JWT, or, for
// an App on token_command, the command's release of every installation), one App after the other,
// both reads as one attempt run again after a failure GitHub reports as its own trouble
// (appauth.TransientError), with a pending command spending no attempt (appAttempt): the two Apps
// share one retry budget, so the boot spends at most the start's retry on GitHub's trouble however the
// failures fall between them, and an attempt after one App's read answered reads only the other's.
// Under github_apps.one_app_for_both_roles (oneApp) it reads the implement App alone (distinctApps).
// GitHub's rate limit on either read spends no attempt either: it is waited out on the start's
// waits until the time GitHub names (appAttempt), and a read GitHub still refuses for it once
// those waits have reached the start's end stops the boot, naming the call, the time waited,
// GitHub's answer and the App (limitOutcome). Any other failure stops the boot with a refusal that
// names the App. A key GitHub takes is the whole proof: an App with no installation boots, and one
// WARN line names it, since a project works in each repository both role Apps reach and an
// operator may install an App after the daemon is up. The owners each read answers are recorded
// as the boot's read of that App's installations (appauth.Installed.RecordProof) once both are
// proved, the one App's for both roles, so every launch's addressing names its App's own owners
// from the first launch on (plan.appOwners). That read is kept apart from a bundle's: the drift
// check never compares a pod against it (appauth.GitHubDirs), since no mint has run at boot to say
// which of those owners a bundle leaves out. Nothing of the boot mints a token for an owner.
func proveAppKeys(ctx context.Context, apps appauth.OwnerInstallations, installed *appauth.Installed, oneApp bool, waits *startWaits, log *slog.Logger) error {
	const call = "GitHub App key proof"
	read := distinctApps(oneApp)
	owners := make(map[appauth.AppRole][]string, len(appauth.Roles))
	err := bootprobe.RunOn(ctx, waits.bounds.clock, call, waits.bounds.retry, log, appAttempt(waits, call, func(ctx context.Context) error {
		for _, role := range read {
			if _, proved := owners[role]; proved {
				continue
			}
			answered, err := apps.InstalledOwners(ctx, role)
			if err != nil {
				return fmt.Errorf("prove the %s App's key by reading its installations: %w", role, err)
			}
			owners[role] = answered
		}
		return nil
	}))
	if err != nil {
		return err
	}
	if oneApp {
		owners[appauth.Review] = owners[appauth.Implement]
	}
	for _, role := range appauth.Roles {
		installed.RecordProof(role, owners[role])
	}
	for _, role := range read {
		if len(owners[role]) == 0 {
			log.Warn("workflow: a GitHub App is installed on no account, so its role reaches no repository until an account installs it",
				"app", string(role))
			continue
		}
		log.Info("legion workflow proved a GitHub App's key", "app", string(role), "installedOn", owners[role])
	}
	return nil
}
