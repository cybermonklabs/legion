package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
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

const rateReleaseWindow = 7 * 24 * time.Hour

const rateReleaseBound = 5 * time.Second

const (
	rateEventsStarts       = "github rate messages: publishing the daemon's GitHub API use at each whole minute"
	rateEventsNotStarted   = "github rate messages: the daemon's NATS connection cannot publish them, so none is published"
	rateEventsAppNotNumber = "github rate messages: the App's id is no number, so no message names the App or its installations"
	rateReleasesUnread     = "github rate messages: the installations token_command released cannot be read, so the last read is aged instead"
	rateReleaseUnwritten   = "github rate messages: a token_command release's installations were not written, so the daemon's set may leave them out"
)

type rateRelease struct {
	installation, app int64
	account           string
	lastSeen          time.Time
}

type rateEvents struct {
	counter         *githubrate.Counter
	pool            store.TxPool
	identity        githubrateevents.Identity
	apps, commanded []int64
	listed          func() []githubrateevents.Scope
	now             func() time.Time
	log             *slog.Logger
	kept            []rateRelease
	stopBy          func() time.Time
	firstTick       <-chan time.Time
}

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

func (w *workflowRuntime) startRateEvents(ctx context.Context, stopBy func() time.Time) (stop func()) {
	if w.rateEvents == nil {
		return func() {}
	}
	w.rateEvents.stopBy = stopBy
	rates, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		w.rateEvents.run(rates, w.conn.Load())
	}()
	return func() {
		cancel()
		<-stopped
	}
}

func (w *workflowRuntime) observeGitHub(ctx context.Context, quota *gitHubQuotaListener) {
	if quota != nil {
		quota.serve(w.log)
	}
	if w.rates == nil && w.receipts == nil {
		return
	}
	observing, cancel := context.WithCancel(ctx)
	var running sync.WaitGroup
	if w.rates != nil {
		running.Go(func() { w.rates.run(observing) })
	}
	if w.receipts != nil {
		running.Go(func() { w.receipts.Run(observing) })
	}
	w.stopRateReads = sync.OnceFunc(func() {
		cancel()
		running.Wait()
	})
}

func (w *workflowRuntime) publishRateEvents(ctx context.Context, stopBy func() time.Time) {
	w.stopRateEvents = sync.OnceFunc(w.startRateEvents(ctx, stopBy))
}

func (w *workflowRuntime) stopObservingGitHub() {
	if w == nil {
		return
	}
	for _, stop := range []func(){w.stopRateEvents, w.stopRateReads} {
		if stop != nil {
			stop()
		}
	}
}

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
