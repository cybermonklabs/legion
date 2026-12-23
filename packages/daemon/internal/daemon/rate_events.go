package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrateevents"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The daemon's github_rate messages (package githubrateevents): at each whole minute, for each
// scope of the daemon's set, one message on Envoy's notification stream, quiet minutes included, carrying the
// scope's live rate windows as the daemon's githubrate.Counter holds them from GitHub's answers,
// the daemon's calls since the scope's last message by caller kind (rateCallers), rate resource and
// status class, and each secondary limit the counter noted since then, as a hold of cause
// secondary_limit. They make no call to GitHub.
//
// The set is each installation of each App the rate reading lists (one the daemon holds a key for,
// or one on token_command that Cipher's App operations endpoint lists), as the reading's last
// list of the App's installations held it (rateReader.listedScopes); each installation a
// token_command of one of the daemon's Apps released a token for in the previous 7 days
// (rateReleaseWindow), as each release wrote it to github_rate_installations (recordRateReleases);
// each App (githubrateevents.AppScope), whose message carries the calls its JWT signed (the token
// manager marks each one the App's, appauth's appRequest); and the daemon's none scope
// (githubrateevents.NoneScope), which carries its calls under no installation and no App. An
// installation that leaves the set gets one last message with leaving true.
//
// The messages go on the daemon's own NATS connection, the workflow's (workflowRuntime.conn), to
// the notification stream through JetStream (githubrateevents.JetStreamPublish), never through
// the listener's HTTP route, which refuses the github_rate lane. The grant the NATS auth service
// answers a daemon with (natsgrant.Daemon()) publishes notifications.envoy.github_rate.>, the
// three subject forms of the kind, and no other notification subject, and the stream's
// acknowledgements come on _INBOX.>, which it subscribes.

// rateCallers is every caller kind of the daemon's code paths that call GitHub (the callers of
// rate_reading.go and of pod updates, the kinds tagged in their own packages, and the token
// request a mint sends under the App's JWT, appauth.TokenMintCaller), and githubrate.Other, the
// kind of a call no path tagged: each github_rate message lists each, with no calls where it made
// none in the minute.
var rateCallers = []string{
	callerPullRequestReads, callerMergeStateReads, callerOutbox, callerReviewPermission,
	callerDefaultBranch, callerRoleFile, callerWatchedRun, callerBootLinks, callerProjectVisibility,
	callerRepositoryRefresh, callerAppLogins, callerAppKeyProof, callerIntakePrepare, callerBootRename,
	callerRateReading, callerPodUpdate,
	api.HandoffPullRequestCaller, api.ReviewAssignCaller, api.ReviewSubmitCaller, api.AttestationCaller,
	api.ControllerCredentialCaller, api.CloseRootReadCaller, appauth.TokenIdentityCaller, appauth.TokenMintCaller,
	leakguard.CheckCaller, supervise.LaunchCaller, runtime.CredentialRefreshCaller, runtime.OrphanSweepCaller,
	githubrate.Other,
}

// rateReleaseWindow is how long an installation a token_command released stays in the daemon's set
// after its last release: one 7 days old is still in it, and one older has left it.
const rateReleaseWindow = 7 * 24 * time.Hour

// rateReleaseBound bounds a release's write of its installations to github_rate_installations, and
// each pass's read of them: each is one statement on the daemon's own database, which answers in
// milliseconds, so one that runs this long holds a database that is not answering, and its bound
// ends it rather than holding the token's release, or the minute's messages, behind it.
const rateReleaseBound = 5 * time.Second

// The lines the daemon's github_rate messages log.
const (
	// rateEventsStarts is logged once, at info, as the messages start, with the identity they
	// carry.
	rateEventsStarts = "github rate messages: publishing the daemon's GitHub API use at each whole minute"
	// rateEventsNotStarted is logged, at error, where the daemon's NATS connection cannot carry
	// them, and none is published.
	rateEventsNotStarted = "github rate messages: the daemon's NATS connection cannot publish them, so none is published"
	// rateEventsAppNotNumber is logged once, at warn, for an App whose configured id is no
	// number, which no message can name.
	rateEventsAppNotNumber = "github rate messages: the App's id is no number, so no message names the App or its installations"
	// rateReleasesUnread is logged, at warn, by a pass whose read of github_rate_installations
	// failed: the pass ages the last read that succeeded instead.
	rateReleasesUnread = "github rate messages: the installations token_command released cannot be read, so the last read is aged instead"
	// rateReleaseUnwritten is logged, at warn, where a release's installations were not written:
	// the daemon's set leaves out such an installation until a release of it is written.
	rateReleaseUnwritten = "github rate messages: a token_command release's installations were not written, so the daemon's set may leave them out"
)

// rateRelease is one row of github_rate_installations: an installation a token_command released,
// its App, the account it is installed on, and when the daemon last read a release of it.
type rateRelease struct {
	installation, app int64
	account           string
	lastSeen          time.Time
}

// rateEvents is the daemon's github_rate messages: the counter they read, the identity they carry
// and how the daemon's set is made.
type rateEvents struct {
	counter  *githubrate.Counter
	pool     store.TxPool
	identity githubrateevents.Identity
	// apps is each configured App's id, once each, in the order of the roles; commanded those of
	// them no role holds a key for, whose installations come from github_rate_installations.
	apps, commanded []int64
	// listed is the rate reading's last list of the installations of the Apps it reads (listedScopes).
	listed func() []githubrateevents.Scope
	// now is the clock a pass ages the releases by, time.Now; a test moves it with the minutes it
	// drives the pass at.
	now func() time.Time
	log *slog.Logger
	// kept is the last read of github_rate_installations that succeeded, which a pass whose read
	// fails ages instead (releasedSince). Only the pass's goroutine touches it.
	kept []rateRelease
	// stopBy is the latest the pass's stop may run until (githubrateevents.Config.StopBy): the end of
	// the daemon's stop budget, which startRateEvents sets before the pass starts; nil leaves
	// githubrateevents.ShutdownGrace as the bound.
	stopBy    func() time.Time
	firstTick <-chan time.Time
}

// newRateEvents is the github_rate messages of the daemon of project, configured with configured's
// Apps, counting on counter, which from here on takes every call it counts and every secondary
// limit it notes into the messages (githubrate.Counter.SetAccumulator, with holds: the daemon keeps
// no ledger of its holds besides its counter). pool is the daemon's database, holding
// github_rate_installations; listed is the rate reading's list of the installations of the Apps
// it reads.
// The messages name now as process_started_at: the workflow makes them once, at its boot, so each
// boot starts the seq of every scope again under a start of its own, and a process that boots two
// workflows, as a test binary does, repeats no message id.
func newRateEvents(counter *githubrate.Counter, pool store.TxPool, configured config.GitHubApps, project string,
	listed func() []githubrateevents.Scope, log *slog.Logger) *rateEvents {
	counter.SetAccumulator(githubrate.NewAccumulator(rateCallers...), true)
	e := &rateEvents{counter: counter, pool: pool,
		identity: githubrateevents.NewIdentity(githubrateevents.ProgramDaemon, project, time.Now()), listed: listed, now: time.Now, log: log}
	keyed := map[int64]bool{}
	for _, app := range []config.GitHubApp{configured.Implement, configured.Review} {
		text := strings.TrimSpace(app.AppID)
		if text == "" {
			continue
		}
		id, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			log.Warn(rateEventsAppNotNumber, "app_id", text)
			continue
		}
		if _, seen := keyed[id]; !seen {
			e.apps = append(e.apps, id)
		}
		keyed[id] = keyed[id] || app.TokenCommand == ""
	}
	for _, id := range e.apps {
		if !keyed[id] {
			e.commanded = append(e.commanded, id)
		}
	}
	return e
}

// run publishes the daemon's github_rate messages on conn at each whole minute (passOn) until ctx
// ends. Where conn cannot carry them, the counter's accumulator is taken off it: no message would
// take what it holds, and each secondary limit the counter notes would be one more hold kept for
// the life of the process.
func (e *rateEvents) run(ctx context.Context, conn *nats.Conn) {
	pass, err := e.passOn(ctx, conn)
	if err != nil {
		e.counter.SetAccumulator(nil, false)
		e.log.Error(rateEventsNotStarted, "error", err)
		return
	}
	e.log.Info(rateEventsStarts, "deployment", e.identity.Deployment, "process", e.identity.Process, "project", e.identity.Project)
	if e.firstTick != nil {
		select {
		case at := <-e.firstTick:
			pass.Once(ctx, at)
		case <-ctx.Done():
		}
	}
	pass.Run(ctx)
}

// passOn is the daemon's github_rate pass (githubrateevents.Pass), publishing on conn through
// JetStream once ClickHouse's durable reads the lane (githubrateevents.DurableReads). Each pass's
// set is read without ctx's cancellation (scopes): the pass's final read at a stop comes after ctx
// has ended, and a read under the ended ctx would fail and log a stop as a failed read. Each read
// is bounded by rateReleaseBound alone, the stop's read too; the stop's readiness wait and sends
// end by githubrateevents.ShutdownGrace or stopBy, where that comes first, and the daemon's own
// stop budget (awaitStop) bounds the whole stop.
func (e *rateEvents) passOn(ctx context.Context, conn *nats.Conn) (*githubrateevents.Pass, error) {
	if conn == nil {
		return nil, errors.New("the workflow holds no NATS connection")
	}
	js, err := jetstream.New(conn)
	if err != nil {
		return nil, fmt.Errorf("open JetStream on the daemon's NATS connection: %w", err)
	}
	reads := context.WithoutCancel(ctx)
	return githubrateevents.NewPass(githubrateevents.Config{
		Identity: e.identity, Counter: e.counter, Accumulator: e.counter.Accumulator(),
		Scopes:  func() []githubrateevents.Scope { return e.scopes(reads) },
		Publish: githubrateevents.JetStreamPublish(js), Ready: githubrateevents.DurableReads(js), Log: e.log,
		StopBy: e.stopBy,
	}), nil
}

// startRateEvents starts the daemon's github_rate pass (rateEvents.run) on the workflow's NATS
// connection and returns its stop. The pass runs past ctx, serve's: serve calls the stop once the
// API's drain and the workflow's loops are over, so the pass's final messages count the calls they
// make while they end. The stop cancels the pass and waits for its final flush, whose readiness
// wait and sends end by stopBy, the end of the daemon's stop budget, and whose read of the set is
// bounded by rateReleaseBound (passOn). A workflow with no rate events starts nothing.
func (w *workflowRuntime) startRateEvents(ctx context.Context, stopBy func() time.Time) (stop func()) {
	if w.rateEvents == nil {
		return func() {}
	}
	w.rateEvents.stopBy = stopBy
	rates, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		// The connection connect opened, on which the grant the NATS auth service answers a daemon
		// with publishes the github_rate subjects.
		w.rateEvents.run(rates, w.conn.Load())
	}()
	return func() {
		cancel()
		<-stopped
	}
}

// scopes is the daemon's set at its clock's now: each installation the rate reading's last list
// held, each installation one of its token_command Apps released within rateReleaseWindow
// (releasedSince), each App, and its none scope.
func (e *rateEvents) scopes(ctx context.Context) []githubrateevents.Scope {
	var set []githubrateevents.Scope
	if e.listed != nil {
		set = append(set, e.listed()...)
	}
	if len(e.commanded) > 0 {
		for _, release := range e.releasedSince(ctx, e.now()) {
			set = append(set, githubrateevents.InstallationScope(release.app, release.installation, release.account))
		}
	}
	for _, app := range e.apps {
		set = append(set, githubrateevents.AppScope(app))
	}
	return append(set, githubrateevents.NoneScope(githubrateevents.ProgramDaemon))
}

// releasedSince is each installation of one of the daemon's token_command Apps whose last release
// is no more than rateReleaseWindow before at, from github_rate_installations, in the order of
// their ids. A read that fails is logged and the last read that succeeded is aged instead, so a
// database that does not answer for a minute sends no installation its last message.
func (e *rateEvents) releasedSince(ctx context.Context, at time.Time) []rateRelease {
	read, cancel := context.WithTimeout(ctx, rateReleaseBound)
	releases, err := store.ReadOnly(read, e.pool, "read github_rate_installations", func(ctx context.Context, tx pgx.Tx) ([]rateRelease, error) {
		rows, err := tx.Query(ctx, `select installation_id, app_id, account, last_seen_at from github_rate_installations
			where app_id = any($1) order by installation_id`, e.commanded)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (rateRelease, error) {
			var release rateRelease
			err := row.Scan(&release.installation, &release.app, &release.account, &release.lastSeen)
			return release, err
		})
	})
	cancel()
	if err != nil {
		e.log.Warn(rateReleasesUnread, "error", err)
	} else {
		e.kept = releases
	}
	oldest := at.Add(-rateReleaseWindow)
	var since []rateRelease
	for _, release := range e.kept {
		if !release.lastSeen.Before(oldest) {
			since = append(since, release)
		}
	}
	return since
}

// recordRateReleases is the token manager's hook for each token_command release
// (appauth.Options.Released): it writes every installation the release names to
// github_rate_installations in pool, in one statement bounded by rateReleaseBound, moving each
// installation's last_seen_at forward to the release, and never back, with the App and the account
// the release names. An installation whose id or App id is no number is left out. A write that
// fails is logged and the release goes on: the token is the caller's, and the set leaves the
// installation out only until a later release of it is written.
func recordRateReleases(pool store.TxPool, log *slog.Logger) func(context.Context, []appauth.Release) {
	return func(ctx context.Context, releases []appauth.Release) {
		installations := make([]int64, 0, len(releases))
		apps := make([]int64, 0, len(releases))
		accounts := make([]string, 0, len(releases))
		seen := make([]time.Time, 0, len(releases))
		for _, release := range releases {
			installation, installationErr := strconv.ParseInt(release.Installation, 10, 64)
			app, appErr := strconv.ParseInt(release.AppID, 10, 64)
			if installationErr != nil || appErr != nil {
				log.Warn(rateReleaseUnwritten, "app_id", release.AppID, "installation_id", release.Installation, "account", release.Account,
					"error", "the installation's id or its App's is no number")
				continue
			}
			installations, apps = append(installations, installation), append(apps, app)
			accounts, seen = append(accounts, release.Account), append(seen, release.At.UTC())
		}
		if len(installations) == 0 {
			return
		}
		write, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), rateReleaseBound)
		defer cancel()
		err := store.Transact(write, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into github_rate_installations (installation_id, app_id, account, last_seen_at)
				select * from unnest($1::bigint[], $2::bigint[], $3::text[], $4::timestamptz[])
				on conflict (installation_id) do update
				set app_id = excluded.app_id, account = excluded.account, last_seen_at = excluded.last_seen_at
				where github_rate_installations.last_seen_at <= excluded.last_seen_at`, installations, apps, accounts, seen)
			return err
		})
		if err != nil {
			log.Warn(rateReleaseUnwritten, "installations", installations, "error", err)
		}
	}
}
