package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/codegraphbases/readprofiles"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
)

const codegraphLease = "codegraph-bases"

func (state *startupState) runCodegraphRole() {
	ctx, boot := state.ctx, state.boot
	var database *store.Store
	if boot.MigrateStep {
		database = openStepDatabase(ctx, boot, state.leaseCallers, nil)
		if database == nil {
			return
		}
	} else {
		var err error
		database, err = openServerStore(ctx, boot, state.leaseCallers, nil)
		if err == nil {
			err = database.Migrate(ctx)
		}
		if err != nil {
			slog.ErrorContext(ctx, "dispatch codegraph bases: open and migrate database", "error", err)
			os.Exit(1)
		}
	}
	defer database.Pool.Close()
	if boot.Codegraph.testOnly || boot.Codegraph.discoveryOnly {
		logCodegraphStartupCatalog(ctx, database.Pool)
	}

	var github *codegraphGitHub
	if !boot.Codegraph.discoveryOnly {
		var err error
		github, err = newCodegraphGitHub(boot, state.appCfg, githubapp.WithLimits(ratelimit.New(database.Pool)))
		if err != nil {
			slog.ErrorContext(ctx, "dispatch codegraph bases: configure GitHub client", "error", err)
			os.Exit(1)
		}
	}
	stats := newCodegraphMetrics(state.met)
	listener, err := listenDispatch(boot)
	if err != nil {
		slog.ErrorContext(ctx, "dispatch codegraph bases: listen", "error", err)
		os.Exit(1)
	}
	server := newHTTPServer(codegraphHTTP(database.Pool, state.met, stats), time.Now, accesslog.NewObserver(state.met, nil))
	logProcessRoles(ctx, boot, len(state.declaredCallers), strconv.Itoa(os.Getpid()))
	serveErr := startServing(ctx, state.cancel, server, listener)
	// The role listens on DueChannel through its own connection; the hub sends the wake again after
	// each subscription, so the scheduler reads the committed due chains after it listens.
	hub := &pglisten.Hub{Owner: "dispatch codegraph bases", Dial: func(dial context.Context) (*pgx.Conn, error) {
		return database.Pool.Dedicated(dial, store.ListenerApplicationPrefix+"codegraph-bases")
	}}
	wake := hub.Wake(codegraphsched.DueChannel)
	listening := make(chan struct{})
	go func() {
		defer close(listening)
		hub.Run(ctx)
	}()
	stopped := state.runner.startTrackedJob(jobCodegraphBases, func() {
		runCodegraphScheduler(ctx, database.Pool, state.leases.jobs[jobCodegraphBases], boot.Codegraph, github, boot.GitHubAPIBase, stats, wake)
	})
	slog.InfoContext(ctx, "dispatch: role jobs", "roles", boot.Roles.String(), "jobs", state.runner.started)
	<-ctx.Done()
	stats.ready.Store(false)
	shutdown, cancel := context.WithTimeout(context.Background(), httpDrainBeforeDocuments)
	defer cancel()
	_ = server.Shutdown(shutdown)
	waitForJob(stopped)
	<-listening
	select {
	case <-serveErr:
		os.Exit(1)
	default:
	}
}

type codegraphGitHub struct {
	app     *githubapp.Client
	airlock *codegraphAirlock
}

// codegraphGrantTimeout bounds one grant exchange at the broker, the same foreground budget as the
// comparison reader's (repositoryTokenAcquisitionTimeout in brokertokens). Head and readLag run in
// the scheduler's pass, so a grant whose policy stays stale past it fails that pass's read with its
// cause, and the next pass asks again.
const codegraphGrantTimeout = 20 * time.Second

const codegraphGrantReason = "Dispatch's CodeGraph scheduler reads its source repositories"

type codegraphAirlock struct {
	broker    *brokertokens.Client
	profiles  map[string]string
	github    *githubapp.Client
	transport http.RoundTripper
}

func newCodegraphGitHub(boot bootConfig, app *auth.AppConfig, options ...githubapp.Option) (*codegraphGitHub, error) {
	if err := refuseCodegraphGitHubCredential(boot, app); err != nil {
		return nil, err
	}
	if len(boot.Codegraph.gitHubReadProfiles) == 0 {
		redirects := &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone(), CheckRedirect: codegraphSameOriginRedirects}
		client, err := githubapp.New(app, boot.GitHubAPIBase, append(slices.Clip(options), githubapp.WithHTTPClient(redirects))...)
		if err != nil {
			return nil, err
		}
		return &codegraphGitHub{app: client}, nil
	}
	airlock, err := newCodegraphAirlock(boot, options...)
	if err != nil {
		return nil, err
	}
	return &codegraphGitHub{airlock: airlock}, nil
}

func refuseCodegraphGitHubCredential(boot bootConfig, app *auth.AppConfig) error {
	if !boot.Roles.Has(roles.CodegraphBases) || boot.Codegraph.discoveryOnly {
		return nil
	}
	key, profiles := app != nil && app.PEM != "", len(boot.Codegraph.gitHubReadProfiles) > 0
	switch {
	case !key && !profiles:
		return fmt.Errorf("the CodeGraph scheduler reads GitHub only with a credential: set the primary GitHub App key (DISPATCH_APP_PEM_B64) or %s", readprofiles.Setting)
	case key && profiles:
		return fmt.Errorf("the CodeGraph scheduler reads through the airlock proxy alone with %s, so the primary GitHub App key must be unset on its pod", readprofiles.Setting)
	}
	return nil
}

func newCodegraphAirlock(boot bootConfig, options ...githubapp.Option) (*codegraphAirlock, error) {
	broker, err := brokertokens.NewPod(brokertokens.PodConfig{
		BrokerURL: boot.AgentSecretsURL,
		Token:     cipherclient.ProjectedToken{Path: boot.AgentSecretsTokenFile, Setting: cipher.TokenFileSetting},
		Service:   boot.Codegraph.gitHubReadService,
		Reason:    codegraphGrantReason,
		ProxyURL:  boot.MergeBotBroker.ProxyURL,
		CAFile:    boot.MergeBotBroker.CAFile,
	})
	if err != nil {
		return nil, fmt.Errorf("open the scheduler's broker session: %w", err)
	}
	httpClient := broker.HTTPClient()
	httpClient.CheckRedirect = codegraphSameOriginRedirects
	github, err := githubapp.NewRepositoryReader(boot.GitHubAPIBase, func(context.Context, string, string) (string, int64, time.Time, error) {
		return "", 0, time.Time{}, githubapp.ErrNoInstallation
	}, append(slices.Clip(options), githubapp.WithHTTPClient(httpClient))...)
	if err != nil {
		return nil, err
	}
	return &codegraphAirlock{broker: broker, profiles: boot.Codegraph.gitHubReadProfiles, github: github, transport: httpClient.Transport}, nil
}

func codegraphSameOriginRedirects(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if from := via[0].URL; !strings.EqualFold(req.URL.Scheme, from.Scheme) || !strings.EqualFold(req.URL.Host, from.Host) {
		return fmt.Errorf("refused a redirect from %s://%s to another origin, %s://%s", from.Scheme, from.Host, req.URL.Scheme, req.URL.Host)
	}
	return nil
}

func logCodegraphStartupCatalog(ctx context.Context, database *store.Pool) {
	read, cancel := context.WithTimeout(ctx, codegraphIOTimeout)
	defer cancel()
	var empty bool
	err := database.QueryRow(read, `
		select (select count(*) = 2 and bool_and(revision = 0) from codegraph_lists)
		    and not exists (select 1 from codegraph_sources)
		    and not exists (select 1 from codegraph_engines)
		    and not exists (select 1 from codegraph_chains)
		    and not exists (select 1 from codegraph_runs)
		    and not exists (select 1 from codegraph_attempts)
		    and not exists (select 1 from codegraph_withdrawals)`).Scan(&empty)
	if err != nil {
		slog.WarnContext(ctx, "dispatch codegraph bases: could not read the startup catalog", "error", err)
		return
	}
	slog.InfoContext(ctx, "dispatch codegraph bases: startup catalog", "catalog_empty", empty)
}

func codegraphHTTP(database *store.Pool, registry *metrics.Registry, stats *codegraphMetrics) http.Handler {
	mux := http.NewServeMux()
	check := func(w http.ResponseWriter, r *http.Request) {
		version, err := database.Healthy(r.Context())
		if err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			SchemaVersion int `json:"schema_version"`
		}{version})
	}
	healthzPath.HandleFunc(mux, check)
	readyzPath.HandleFunc(mux, func(w http.ResponseWriter, r *http.Request) {
		if !stats.ready.Load() {
			http.Error(w, "builder admission is unverified", http.StatusServiceUnavailable)
			return
		}
		check(w, r)
	})
	livezPath.HandleFunc(mux, livez)
	metricsPath.Handle(mux, registry.Handler())
	return refuseContentSniffing(mux)
}

func runCodegraphScheduler(ctx context.Context, database *store.Pool, leases duty.Leases, config codegraphConfig, github *codegraphGitHub, githubURL string, stats *codegraphMetrics, wake <-chan struct{}) {
	var backend *codegraphBackend
	var scheduler *codegraphsched.Scheduler
	defer func() {
		if backend != nil {
			_ = backend.store.Client.Close()
		}
	}()
	var repaired time.Time
	pass := func(caller context.Context, checkOwner func(context.Context) error, scan bool) (<-chan struct{}, bool) {
		if config.discoveryOnly {
			target := fmt.Sprintf("projects/%s/locations/%s/clusters/%s", config.managerProject, config.managerLocation, config.managerCluster)
			if _, err := config.managerConfig(caller); err != nil {
				slog.ErrorContext(caller, "dispatch codegraph bases: discover build manager", "target", target, "error", err)
			} else {
				slog.WarnContext(caller, "dispatch codegraph bases: build manager discovery succeeded in discovery-only mode", "target", target)
			}
			return nil, false
		}
		if backend == nil {
			var err error
			backend, err = openCodegraphBackend(ctx, config, github, githubURL, stats)
			if err != nil {
				slog.ErrorContext(caller, "dispatch codegraph bases: prepare builder admission", "error", err)
				return nil, false
			}
		}
		if scheduler == nil {
			if err := backend.checkAdmission(caller); err != nil {
				return nil, false
			}
			if config.testOnly {
				scheduler = codegraphsched.NewTestOnly(database, backend, time.Now)
			} else {
				scheduler = codegraphsched.New(database, backend, time.Now)
				if config.sourceBundleBucket != "" {
					scheduler.WithSourceBundles(backend)
				}
			}
			stats.ready.Store(true)
		}
		run := scheduler.ReconcileOwned
		if scan {
			run = scheduler.TickOwned
		}
		if err := run(caller, checkOwner); err != nil && caller.Err() == nil {
			slog.ErrorContext(caller, "dispatch codegraph bases: reconcile builder Jobs", "error", err, "due_scan", scan)
		}
		if now := time.Now(); now.Sub(repaired) >= codegraphsched.RepairInterval && caller.Err() == nil {
			repaired = now
			if err := backend.readQueueEligibility(caller); err != nil && caller.Err() == nil {
				slog.WarnContext(caller, "dispatch codegraph bases: admission eligibility is unknown", "error", err)
			}
			if err := scheduler.Repair(caller); err != nil && caller.Err() == nil {
				slog.ErrorContext(caller, "dispatch codegraph bases: repair due chains", "error", err)
			}
		}
		return scheduler.BundleStageDone(), true
	}
	poll := time.NewTicker(codegraphAttemptPoll)
	defer poll.Stop()
	codegraphPasses(ctx, func(due time.Time, body func(context.Context, func(context.Context) error) time.Time) {
		duty.ExclusiveWatched(ctx, nil, leases, database, codegraphLease, due, codegraphAttemptPoll,
			func(caller context.Context, checkOwner func(context.Context) error) time.Time {
				defer func() {
					if scheduler != nil {
						scheduler.StopBundleStage()
					}
				}()
				return body(caller, checkOwner)
			})
	}, pass, wake, poll.C)
}

// codegraphAttemptPoll is how often the role observes its open attempts, their retries and its
// maintenance between wakes. That pass reads no due chain (Scheduler.ReconcileOwned).
const codegraphAttemptPoll = 30 * time.Second

// codegraphPasses runs the role's passes under its lease until ctx ends. The role reads the
// committed due chains (scan) at its first pass and after each wake, never at a poll: a push, a gap
// or one of the role's own events sends DueChannel, and the hub sends every wake again after each
// subscription and resubscription of its LISTEN, so a mark committed while the role was not
// listening is read by the scan that follows the subscription (ruling 213 item 6). pass returns the
// bundle stage's done channel, nil when no stage runs, and whether the scheduler ran.
func codegraphPasses(ctx context.Context, lease func(due time.Time, body func(context.Context, func(context.Context) error) time.Time),
	pass func(context.Context, func(context.Context) error, bool) (<-chan struct{}, bool), wake <-chan struct{}, poll <-chan time.Time) {
	scan := true
	for due := time.Now(); ctx.Err() == nil; {
		lease(due, func(caller context.Context, checkOwner func(context.Context) error) time.Time {
			served := due
			var notified <-chan struct{}
			for checkOwner(caller) == nil {
				done, ran := pass(caller, checkOwner, scan)
				if !ran {
					return served
				}
				scan = false
				if done == nil {
					return served
				}
				if done == notified {
					done = nil
				}
				select {
				case served = <-poll:
				case <-wake:
					scan = true
				case <-done:
					notified = done
				case <-caller.Done():
					return served
				}
			}
			return served
		})
		select {
		case due = <-poll:
		case <-wake:
			scan, due = true, time.Now()
		case <-ctx.Done():
			return
		}
	}
}

func codegraphPush(database *store.Pool) func(context.Context, delivery.CodegraphPush) error {
	admin := codegraphsched.NewAdmin(database, time.Now)
	return func(ctx context.Context, push delivery.CodegraphPush) error {
		chains, err := admin.Pushed(ctx, codegraphsched.Push{Repo: push.Repo, Branch: push.Branch, RepositoryID: push.RepositoryID,
			Before: push.Before, After: push.After, PushedAt: push.PushedAt})
		if err == nil && chains > 0 {
			slog.InfoContext(ctx, "dispatch codegraph bases: push marked chains due", "repo", push.Repo, "repository_id", push.RepositoryID,
				"branch", push.Branch, "after", push.After, "pushed_at", push.PushedAt, "chains", chains)
		}
		return err
	}
}

// codegraphGap is the delivery layer's gap hook (ruling 213 item 4): codegraphsched.Admin.Gap marks
// each chain of the source of a lost, expired or given-up GitHub message due, every enabled
// source's where the repository is unknown, and wakes the role.
func codegraphGap(database *store.Pool) func(context.Context, delivery.CodegraphGap) (int64, error) {
	admin := codegraphsched.NewAdmin(database, time.Now)
	return func(ctx context.Context, gap delivery.CodegraphGap) (int64, error) {
		return admin.Gap(ctx, gap.RepositoryID)
	}
}

// codegraphDefaultBranch is the intake's hook for GitHub's repository edited event that changes a
// default branch (ruling 213 item 5): codegraphsched.Admin.DefaultBranchChanged moves the source to
// the new branch, marks its chains due and wakes the role.
func codegraphDefaultBranch(database *store.Pool) func(context.Context, delivery.CodegraphDefaultBranch) error {
	admin := codegraphsched.NewAdmin(database, time.Now)
	return func(ctx context.Context, change delivery.CodegraphDefaultBranch) error {
		chains, err := admin.DefaultBranchChanged(ctx, change.RepositoryID, change.From, change.To)
		if err == nil && chains > 0 {
			slog.InfoContext(ctx, "dispatch codegraph bases: a default-branch change moved the source and marked chains due",
				"repo", change.Repo, "repository_id", change.RepositoryID, "from", change.From, "to", change.To, "chains", chains)
		}
		return err
	}
}
