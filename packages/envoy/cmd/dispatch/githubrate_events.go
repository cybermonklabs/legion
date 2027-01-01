package main

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/githubrateevents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	apidelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cireconcile"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapi"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubreads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	mergecancel "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

var dispatchGitHubCallers = []string{
	core.GitHubCaller,
	githubapi.GitHubProxyCaller,
	checkkit.ResultsCaller,
	apidelivery.CheckStatesGitHubCaller,
	string(githubreads.ArchitectureImport),
	string(githubreads.DeliveryReconcile),
	string(githubreads.CIReconcile),
	cievents.RepairCaller,
	string(githubreads.WebhookRedelivery),
	cireconcile.VerifyCaller,
	delivery.AppCoverageCaller,
	delivery.ParentPullRequestsCaller,
	delivery.IntakeCaller,
	mergewindow.GitHubCaller,
	mergebot.GitHubCaller,
	mergecancel.GitHubCaller,
	rateReadingCaller,
	mergeStateCaller,
	ciCompareCaller,
	githubrate.Other,
}

const githubRatePublicationsMetric = "envoy_dispatch_github_rate_publications_total"

func newGitHubRatePublications(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(githubRatePublicationsMetric,
		"github_rate messages this Dispatch process published, by result: stored (the notification stream took it), duplicate (the stream held a message under its id already) or failed (no stream confirmed a copy)")
	for _, result := range []string{"stored", "duplicate", "failed"} {
		counter.Declare([2]string{"result", result})
	}
	return counter
}

const githubRateSeenWindow = 7 * 24 * time.Hour

type githubRateScopes struct {
	apps []int64
	now  func() time.Time

	mu            sync.Mutex
	installations []githubrateevents.Scope
	seen          map[int64]seenInstallation
}

type seenInstallation struct {
	scope githubrateevents.Scope
	at    time.Time
}

func newGitHubRateScopes(apps ...int64) *githubRateScopes {
	held := []int64{}
	for _, app := range apps {
		if app > 0 && !slices.Contains(held, app) {
			held = append(held, app)
		}
	}
	return &githubRateScopes{apps: held, now: time.Now, seen: map[int64]seenInstallation{}}
}

func (s *githubRateScopes) listed(installations []githubapp.Installation, app int64) {
	if s == nil {
		return
	}
	scopes := []githubrateevents.Scope{}
	for _, installation := range installations {
		if !installation.Live() {
			continue
		}
		scopes = append(scopes, githubrateevents.InstallationScope(cmp.Or(installation.AppID, app), installation.ID, installation.AccountLogin))
	}
	slices.SortFunc(scopes, func(a, b githubrateevents.Scope) int { return cmp.Compare(a.InstallationID, b.InstallationID) })
	s.mu.Lock()
	defer s.mu.Unlock()
	s.installations = scopes
}

func (s *githubRateScopes) see(app, installation, account string) {
	id, err := strconv.ParseInt(installation, 10, 64)
	if err != nil || id <= 0 || account == "" {
		return
	}
	appID, _ := strconv.ParseInt(app, 10, 64)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen[id] = seenInstallation{scope: githubrateevents.InstallationScope(appID, id, account), at: s.now()}
}

func (s *githubRateScopes) scopes() []githubrateevents.Scope {
	s.mu.Lock()
	scopes := slices.Clone(s.installations)
	now := s.now()
	var seen []githubrateevents.Scope
	for id, installation := range s.seen {
		switch {
		case now.Sub(installation.at) > githubRateSeenWindow:
			delete(s.seen, id)
		case !slices.ContainsFunc(scopes, func(listed githubrateevents.Scope) bool { return listed.InstallationID == id }):
			seen = append(seen, installation.scope)
		}
	}
	s.mu.Unlock()
	slices.SortFunc(seen, func(a, b githubrateevents.Scope) int { return cmp.Compare(a.InstallationID, b.InstallationID) })
	scopes = append(scopes, seen...)
	for _, app := range s.apps {
		scopes = append(scopes, githubrateevents.AppScope(app))
	}
	return append(scopes, githubrateevents.NoneScope(githubrateevents.ProgramDispatch))
}

type githubRateStore func(ctx context.Context, envelope listenerwire.Envelope) (duplicate bool, err error)

func githubRatePublish(store githubRateStore, publications *metrics.Counter) githubrateevents.Publish {
	return func(ctx context.Context, envelope listenerwire.Envelope) error {
		duplicate, err := store(ctx, envelope)
		result := "stored"
		switch {
		case err != nil:
			result = "failed"
		case duplicate:
			result = "duplicate"
		}
		publications.Inc([2]string{"result", result})
		return err
	}
}

func githubRatePass(store githubRateStore, ready githubrateevents.Ready, counter *githubrate.Counter, scopes *githubRateScopes,
	identity githubrateevents.Identity, publications *metrics.Counter, clk clock.Clock, firstAfter time.Duration, stopBy func() time.Time, log *slog.Logger) *githubrateevents.Pass {
	return githubrateevents.NewPass(githubrateevents.Config{
		Identity: identity, Counter: counter, Accumulator: counter.Accumulator(), Scopes: scopes.scopes,
		Publish: githubRatePublish(store, publications), Ready: ready, Log: log, Clock: clk, StopBy: stopBy,
		FirstAfter: firstAfter,
	})
}
