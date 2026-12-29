package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/bootprobe"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
)

type appCallBounds struct {
	attempt    time.Duration
	retry      bootprobe.Retry
	rateLimits rateLimitPolicy
	clock      bootprobe.Clock
}

func productionAppCalls() appCallBounds {
	return appCallBounds{
		attempt:    15 * time.Second,
		retry:      bootprobe.Retry{Initial: 5 * time.Second, Max: 30 * time.Second, Attempts: 5},
		rateLimits: rateLimitPolicy{Max: time.Hour, Bound: 70 * time.Minute, NoTime: time.Minute},
		clock:      bootprobe.WallClock{},
	}
}

func (w *workflowRuntime) callBounds() appCallBounds {
	if w.appCalls != nil {
		return *w.appCalls
	}
	return productionAppCalls()
}

func appTransient(err error) bool {
	var transient *appauth.TransientError
	return errors.As(err, &transient)
}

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

func limitSummary(answer *githubrest.Answer) string {
	limit := answer.Limit
	return fmt.Sprintf("%d (Retry-After %q, X-RateLimit-Remaining %q, X-RateLimit-Reset %q, X-RateLimit-Resource %q)",
		answer.Status, limit.RetryAfter, limit.Remaining, limit.Reset, limit.Resource)
}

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

type rateLimitPolicy struct {
	Max, Bound, NoTime time.Duration
}

type startWaits struct {
	bounds appCallBounds
	end    time.Time
	noTime map[string]time.Duration
	waited time.Duration
}

func newStartWaits(bounds appCallBounds) *startWaits {
	return &startWaits{bounds: bounds, noTime: map[string]time.Duration{}}
}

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

func distinctApps(oneApp bool) []appauth.AppRole {
	if oneApp {
		return []appauth.AppRole{appauth.Implement}
	}
	return appauth.Roles
}

func appLoginsAtBoot(ctx context.Context, apps appauth.Logins, oneApp bool, waits *startWaits, log *slog.Logger) (string, error) {
	ctx = githubrate.WithCaller(ctx, callerAppLogins)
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
		return "", fmt.Errorf("the review App names bot login %q and the implement App %q; the workflow needs two different Apps", review, implement)
	}
	return review, nil
}

func proveAppKeys(ctx context.Context, readOwners func(context.Context, appauth.AppRole) ([]string, error), installed *appauth.Installed, oneApp bool, waits *startWaits, log *slog.Logger) error {
	ctx = githubrate.WithCaller(ctx, callerAppKeyProof)
	const call = "GitHub App key proof"
	read := distinctApps(oneApp)
	owners := make(map[appauth.AppRole][]string, len(appauth.Roles))
	err := bootprobe.RunOn(ctx, waits.bounds.clock, call, waits.bounds.retry, log, appAttempt(waits, call, func(ctx context.Context) error {
		for _, role := range read {
			if _, proved := owners[role]; proved {
				continue
			}
			answered, err := readOwners(ctx, role)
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
