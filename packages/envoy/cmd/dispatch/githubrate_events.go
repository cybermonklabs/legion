package main

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	mergecancel "github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

// dispatchGitHubCallers is every caller kind Dispatch's calls to GitHub count under, each listed in
// every github_rate message, with no calls where it made none: each tagged where its caller calls
// GitHub (githubrate.WithCaller), and githubrate.Other for a call nothing tagged.
// TestEveryGitHubCallerCountsUnderItsOwnKind fails on a kind its rows record that this list lacks.
var dispatchGitHubCallers = []string{
	api.GitHubCaller,      // the API's routes
	api.GitHubProxyCaller, // the GitHub proxy, /api/github/rest/*
	api.ResultsCaller,
	accesslog.HistoryCaller, // a pull request's history read, whichever part asked for it
	string(githubreads.ArchitectureImport),
	string(githubreads.DeliveryReconcile),
	string(githubreads.CIReconcile),
	string(githubreads.WebhookRedelivery),
	cireconcile.VerifyCaller,
	delivery.ParentPullRequestsCaller,
	delivery.IntakeCaller,
	mergewindow.GitHubCaller,
	mergebot.GitHubCaller,
	mergecancel.GitHubCaller,
	rateReadingCaller,
	mergeStateCaller,
	githubrate.Other,
}

// githubRatePublicationsMetric counts each github_rate message Dispatch publishes, by its result:
// stored (the notification stream took it), duplicate (the stream already held a message under its
// id) or failed (no stream confirmed a copy).
const githubRatePublicationsMetric = "envoy_dispatch_github_rate_publications_total"

// newGitHubRatePublications is githubRatePublicationsMetric on met, each result's series declared
// at 0.
func newGitHubRatePublications(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(githubRatePublicationsMetric,
		"github_rate messages this Dispatch process published, by result: stored (the notification stream took it), duplicate (the stream held a message under its id already) or failed (no stream confirmed a copy)")
	for _, result := range []string{"stored", "duplicate", "failed"} {
		counter.Declare([2]string{"result", result})
	}
	return counter
}

// githubRateSeenWindow is how long an installation a client of the process registered a token of
// (githubRateScopes.see) stays in the set after its last token, as a daemon keeps an installation
// its token command released (internal/daemon's rateReleaseWindow): a token lives an hour, and a
// quiet week reads as one.
const githubRateSeenWindow = 7 * 24 * time.Hour

// githubRateScopes is Dispatch's github_rate set: each live installation of the App its rate
// reading last listed (rateReading.pass), each other installation a client of the process
// registered a token of within githubRateSeenWindow (see: the merge-group cancel App's, the merge
// bot writer's), each App it holds a key for, and its none scope. A list GitHub refused keeps the
// installations listed before it; an answered list replaces them, so an installation no longer
// listed, and one not seen for githubRateSeenWindow, leaves the set and gets one last message.
type githubRateScopes struct {
	apps []int64
	// now is the clock seen installations are aged by; time.Now.
	now func() time.Time

	mu            sync.Mutex
	installations []githubrateevents.Scope
	seen          map[int64]seenInstallation
}

// seenInstallation is an installation a client registered a token of, and when it last did.
type seenInstallation struct {
	scope githubrateevents.Scope
	at    time.Time
}

// newGitHubRateScopes is the set of apps, with no installation listed or seen yet; an App id that
// is not positive is left out, since the App's calls are counted under its client id then and no
// message names that.
func newGitHubRateScopes(apps ...int64) *githubRateScopes {
	held := []int64{}
	for _, app := range apps {
		if app > 0 && !slices.Contains(held, app) {
			held = append(held, app)
		}
	}
	return &githubRateScopes{apps: held, now: time.Now, seen: map[int64]seenInstallation{}}
}

// listed takes the installations an answered list of the App held, app being the App's id where
// the list names none: each live one becomes an installation scope on its account.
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

// see takes an installation a client of the process registered a token of
// (githubrate.Counter.OnInstallation): app's installation on account. One with no numeric id or no
// account names no subject and is not taken; an App id that is not numeric (an end-to-end App's
// client id) is left out of its scope.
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

// scopes is the set now: the listed installations, the seen ones no list names, the Apps, then the
// none scope. A seen installation older than githubRateSeenWindow is let go.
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

// githubRateStore stores one github_rate envelope on the notification stream under its message id
// and answers whether the stream already held a message under that id. Dispatch's is its NATS
// client's github_rate publish (busGitHubRate, in startup_message_bus.go, the one file of the
// server that holds that client).
type githubRateStore func(ctx context.Context, envelope listenerwire.Envelope) (duplicate bool, err error)

// githubRatePublish is the Publish of Dispatch's github_rate messages: each through store, on its
// own subject under its message id to the notification stream, counted on publications by its
// result.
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

// githubRatePass is Dispatch's github_rate publisher (githubrateevents.Pass): every whole minute of
// clk (clock.Real() where nil), once ready answers that ClickHouse's durable reads the lane
// (busGitHubRateReady), one message for each scope of scopes, quiet minutes included, with the
// windows counter holds, the calls and holds its accumulator took since the scope's last message,
// stored through store and counted on publications. Its stop ends by stopBy where that is set and
// comes before githubrateevents.ShutdownGrace (githubrateevents.Config.StopBy).
func githubRatePass(store githubRateStore, ready githubrateevents.Ready, counter *githubrate.Counter, scopes *githubRateScopes,
	identity githubrateevents.Identity, publications *metrics.Counter, clk clock.Clock, stopBy func() time.Time, log *slog.Logger) *githubrateevents.Pass {
	return githubrateevents.NewPass(githubrateevents.Config{
		Identity: identity, Counter: counter, Accumulator: counter.Accumulator(), Scopes: scopes.scopes,
		Publish: githubRatePublish(store, publications), Ready: ready, Log: log, Clock: clk, StopBy: stopBy,
	})
}
