package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrate/quotametrics"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

const (
	callerPullRequestReads  = "pull_request_reads"
	callerMergeStateReads   = "merge_state_reads"
	callerOutbox            = "outbox"
	callerReviewPermission  = "review_permission"
	callerDefaultBranch     = "default_branch"
	callerRoleFile          = "role_file"
	callerWatchedRun        = "watched_run"
	callerBootLinks         = "boot_links"
	callerProjectVisibility = "project_visibility"
	callerRepositoryRefresh = "repository_refresh"
	callerAppLogins         = "app_logins"
	callerAppKeyProof       = "app_key_proof"
	callerIntakePrepare     = "intake_prepare"
	callerBootRename        = "boot_rename"
	callerRateReading       = "rate_reading"
)

const rateReadBound = 30 * time.Second

const rateReadingKeyless = "github rate reading: the App is on token_command and holds no key to list its installations under, so it is not read"

const rateReadingStarts = "github rate reading: reading the GitHub rate counters of each installation of each App the daemon holds a key for"

var tlsTimeouts = &tlstimeout.Recorder{Client: "legion", Stderr: os.Stderr, Start: procgroup.NoReaper}

var clientBase http.RoundTripper = http.DefaultTransport

func countingTokens(apps config.GitHubApps, githubAPI string, released func(context.Context, []appauth.Release), log *slog.Logger) (*appauth.Manager, *githubrate.Counter) {
	counter := githubrate.NewCounter()
	githubrest.SetTransport(counter.Transport(githubrest.APIRoot(githubAPI), tlstimeout.Transport(clientBase, tlsTimeouts)))
	tokens := appauth.New(apps, appauth.Options{BaseURL: githubAPI, Log: log, HTTPClient: githubrest.HTTPClient(), Counter: counter, Released: released})
	return tokens, counter
}

const gitHubQuotaListenAddrVariable = "LEGION_GITHUB_QUOTA_METRICS_LISTEN_ADDR"

type gitHubQuotaListener struct {
	listener net.Listener
	server   http.Server
	served   chan struct{}
}

func listenGitHubQuota(address string) (*gitHubQuotaListener, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("%s: listen on %s: %w", gitHubQuotaListenAddrVariable, address, err)
	}
	return &gitHubQuotaListener{
		listener: listener,
		server: http.Server{
			ReadHeaderTimeout: 2 * time.Second,
			ReadTimeout:       5 * time.Second,
			WriteTimeout:      5 * time.Second,
			IdleTimeout:       15 * time.Second,
		},
	}, nil
}

func (q *gitHubQuotaListener) observe(counter *githubrate.Counter) {
	q.server.Handler = quotametrics.Handler(counter.EnableQuotaObservation())
}

func (q *gitHubQuotaListener) serve(log *slog.Logger) {
	address := q.listener.Addr().String()
	log.Info("github quota metrics listening", "address", address)
	q.served = make(chan struct{})
	go func() {
		defer close(q.served)
		if err := q.server.Serve(q.listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("github quota metrics: the listener stopped serving", "address", address, "error", err)
		}
	}()
}

func (q *gitHubQuotaListener) close() {
	_ = q.server.Close()
	_ = q.listener.Close()
	if q.served != nil {
		<-q.served
	}
}

type rateApps interface {
	ListInstallations(context.Context, appauth.AppRole) (appauth.AppInstallations, error)
	ReadToken(context.Context, appauth.AppRole, string) (appauth.Lease, error)
}

type rateApp struct {
	role appauth.AppRole
	id   string
}

type rateKept struct {
	repository    ghrepo.Repository
	core, graphQL rateReset
	owner         string
	permissions   map[string]string
}

type rateReset struct {
	at      time.Time
	sampled bool
}

func (h rateReset) readAt(reset, at time.Time) rateReset {
	if !reset.IsZero() {
		h = rateReset{at: reset}
	}
	if githubrate.InLastMinute(at, h.at) {
		h.sampled = true
	}
	return h
}

type rateReader struct {
	apps                        rateApps
	counter                     *githubrate.Counter
	readable, keyless           []rateApp
	viaCipher                   bool
	project, process, githubAPI string
	log                         *slog.Logger
	readBound                   time.Duration
	after                       func(time.Duration) <-chan time.Time
	now                         func() time.Time
	installations               map[string]map[string]rateKept
	slugs                       map[string]string
	listed                      atomic.Pointer[[]githubrateevents.Scope]
}

type rateTarget struct {
	app          rateApp
	slug         string
	listed       int
	installation appauth.ListedInstallation
}

func newRateReader(apps rateApps, counter *githubrate.Counter, configured config.GitHubApps, project, githubAPI string, log *slog.Logger) *rateReader {
	process, err := os.Hostname()
	if err != nil {
		log.Warn("github rate reading: the host's name cannot be read, so each line names no process", "error", err)
	}
	r := &rateReader{apps: apps, counter: counter, project: project, process: process, githubAPI: githubAPI, log: log,
		readBound: rateReadBound, after: time.After, now: time.Now, installations: map[string]map[string]rateKept{}, slugs: map[string]string{}}
	byRole := map[appauth.AppRole]config.GitHubApp{appauth.Implement: configured.Implement, appauth.Review: configured.Review}
	seen := map[string]bool{}
	for _, role := range appauth.Roles {
		if app := byRole[role]; app.TokenCommand == "" && !seen[app.AppID] {
			seen[app.AppID] = true
			r.readable = append(r.readable, rateApp{role: role, id: app.AppID})
		}
	}
	for _, role := range appauth.Roles {
		if app := byRole[role]; app.TokenCommand != "" && app.AppOperationsURL != "" && !seen[app.AppID] {
			seen[app.AppID] = true
			r.readable = append(r.readable, rateApp{role: role, id: app.AppID})
			r.viaCipher = true
		}
	}
	for _, role := range appauth.Roles {
		if app := byRole[role]; app.TokenCommand != "" && !seen[app.AppID] {
			seen[app.AppID] = true
			r.keyless = append(r.keyless, rateApp{role: role, id: app.AppID})
		}
	}
	return r
}

func (r *rateReader) run(ctx context.Context) {
	for _, app := range r.keyless {
		r.log.Info(rateReadingKeyless, "app", app.role, "app_id", app.id)
	}
	if len(r.readable) == 0 {
		return
	}
	ids := make([]string, 0, len(r.readable))
	for _, app := range r.readable {
		ids = append(ids, app.id)
	}
	start := rateReadingStarts
	if r.viaCipher {
		start = "github rate reading: reading the GitHub rate counters of each listed installation"
	}
	r.log.Info(start, "app_ids", ids, "interval", githubrate.Interval.String())
	for ctx.Err() == nil {
		r.pass(ctx)
		if ctx.Err() != nil {
			return
		}
		now := r.now()
		due, _ := githubrate.Next(now, r.heldResets(now))
		select {
		case <-ctx.Done():
		case <-r.after(due.Sub(now)):
		}
	}
}

func (r *rateReader) heldResets(now time.Time) []time.Time {
	var resets []time.Time
	for _, installations := range r.installations {
		for id, kept := range installations {
			for _, held := range []*rateReset{&kept.core, &kept.graphQL} {
				if !held.at.After(now) {
					*held = rateReset{}
				} else if !held.sampled {
					resets = append(resets, held.at)
				}
			}
			installations[id] = kept
		}
	}
	return resets
}

func (r *rateReader) pass(ctx context.Context) {
	ctx = githubrate.WithCaller(ctx, callerRateReading)
	var targets []rateTarget
	kept := map[string]map[string]rateKept{}
	for _, app := range r.readable {
		if ctx.Err() != nil {
			return
		}
		list, cancel := context.WithTimeout(ctx, r.readBound)
		listed, err := r.apps.ListInstallations(list, app.role)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.refusedList(app, err)
			continue
		}
		r.slugs[app.id] = listed.Slug
		if len(listed.Installations) == 0 {
			delete(r.installations, app.id)
			r.write(githubrate.Reading{AppID: app.id, AppSlug: listed.Slug, Error: "GET /app/installations listed no installation of the App"})
			continue
		}
		kept[app.id] = make(map[string]rateKept, len(listed.Installations))
		for _, installation := range listed.Installations {
			targets = append(targets, rateTarget{app: app, slug: listed.Slug, listed: len(listed.Installations), installation: installation})
		}
	}
	r.keepListed(kept, targets)
	now := r.now()
	soonest := func(target rateTarget) (time.Time, bool) {
		held := r.installations[target.app.id][target.installation.ID]
		var first time.Time
		for _, reset := range []time.Time{held.core.at, held.graphQL.at} {
			if githubrate.InLastMinute(now, reset) && (first.IsZero() || reset.Before(first)) {
				first = reset
			}
		}
		return first, !first.IsZero()
	}
	slices.SortStableFunc(targets, func(a, b rateTarget) int {
		aReset, aLast := soonest(a)
		bReset, bLast := soonest(b)
		switch {
		case aLast && bLast:
			return aReset.Compare(bReset)
		case aLast:
			return -1
		case bLast:
			return 1
		default:
			return 0
		}
	})
	for _, target := range targets {
		if ctx.Err() != nil {
			return
		}
		installation := target.installation
		state := r.installations[target.app.id][installation.ID]
		reading := r.readInstallation(ctx, target.app, installation, &state)
		if ctx.Err() != nil {
			return
		}
		state.owner, state.permissions = installation.Owner, installation.Permissions
		kept[target.app.id][installation.ID] = state
		reading.AppID, reading.AppSlug, reading.Owner, reading.InstallationID = target.app.id, target.slug, installation.Owner, installation.ID
		reading.Installations, reading.Permissions = target.listed, installation.Permissions
		r.write(reading)
	}
	maps.Copy(r.installations, kept)
}

func (r *rateReader) keepListed(answered map[string]map[string]rateKept, targets []rateTarget) {
	owners := map[string]map[string]string{}
	for app, held := range r.installations {
		if _, ok := answered[app]; ok {
			continue
		}
		owners[app] = make(map[string]string, len(held))
		for id, kept := range held {
			owners[app][id] = kept.owner
		}
	}
	for _, target := range targets {
		if owners[target.app.id] == nil {
			owners[target.app.id] = map[string]string{}
		}
		owners[target.app.id][target.installation.ID] = target.installation.Owner
	}
	var scopes []githubrateevents.Scope
	for _, app := range slices.Sorted(maps.Keys(owners)) {
		appID, err := strconv.ParseInt(app, 10, 64)
		if err != nil {
			continue
		}
		for _, id := range slices.Sorted(maps.Keys(owners[app])) {
			if installation, err := strconv.ParseInt(id, 10, 64); err == nil {
				scopes = append(scopes, githubrateevents.InstallationScope(appID, installation, owners[app][id]))
			}
		}
	}
	r.listed.Store(&scopes)
}

func (r *rateReader) listedScopes() []githubrateevents.Scope {
	if listed := r.listed.Load(); listed != nil {
		return *listed
	}
	return nil
}

func (r *rateReader) refusedList(app rateApp, err error) {
	refusal := fmt.Sprintf("list the %s App's installations: %v", app.role, err)
	held := r.installations[app.id]
	if len(held) == 0 {
		r.write(githubrate.Reading{AppID: app.id, AppSlug: r.slugs[app.id], Error: refusal})
		return
	}
	at := r.now()
	for _, id := range slices.Sorted(maps.Keys(held)) {
		kept := held[id]
		beforeReset := githubrate.InLastMinute(at, kept.core.at, kept.graphQL.at)
		kept.core, kept.graphQL = kept.core.readAt(time.Time{}, at), kept.graphQL.readAt(time.Time{}, at)
		held[id] = kept
		r.write(githubrate.Reading{AppID: app.id, AppSlug: r.slugs[app.id], Owner: kept.owner, InstallationID: id,
			Installations: len(held), Permissions: kept.permissions, BeforeReset: beforeReset, Error: refusal})
	}
}

func (r *rateReader) write(reading githubrate.Reading) {
	reading.Program, reading.Process, reading.Project = "daemon", r.process, r.project
	githubrate.Write(r.log, reading)
}

func (r *rateReader) readInstallation(ctx context.Context, app rateApp, installation appauth.ListedInstallation, state *rateKept) githubrate.Reading {
	ctx, cancel := context.WithTimeout(ctx, r.readBound)
	defer cancel()
	core, graphQL, coreSchedule, err := r.readCounters(ctx, app, installation, state)
	var points, bound map[string]int
	if err == nil {
		core.Own, graphQL.Own, points, bound = r.counter.OwnWithPoints(installation.ID, core.Reset.Equal(coreSchedule))
	}
	at := r.now()
	state.core = state.core.readAt(coreSchedule, at)
	state.graphQL = state.graphQL.readAt(graphQL.Reset, at)
	beforeReset := githubrate.InLastMinute(at, state.core.at, state.graphQL.at)
	if err != nil {
		return githubrate.Reading{Error: err.Error(), BeforeReset: beforeReset}
	}
	if !at.Before(coreSchedule) || !at.Before(graphQL.Reset) {
		return githubrate.Reading{Error: "a counter reset before its own-call snapshot; the reading spans two rate windows", BeforeReset: beforeReset}
	}
	return githubrate.Reading{Core: core, GraphQL: graphQL, GraphQLPoints: points, GraphQLPointsBound: bound, BeforeReset: beforeReset}
}

func (r *rateReader) readCounters(ctx context.Context, app rateApp, installation appauth.ListedInstallation, state *rateKept) (core, graphQL githubrate.Bucket, coreSchedule time.Time, err error) {
	if installation.Suspended {
		return core, graphQL, coreSchedule, errors.New("GitHub lists the installation as suspended, and mints no token of a suspended installation")
	}
	if err := r.secondaryHeld(installation.ID); err != nil {
		return core, graphQL, coreSchedule, err
	}
	lease, err := r.apps.ReadToken(ctx, app.role, installation.Owner)
	if err != nil {
		return core, graphQL, coreSchedule, fmt.Errorf("mint the %s App's read token on %s: %w", app.role, installation.Owner, err)
	}
	if lease.Installation != installation.ID {
		return core, graphQL, coreSchedule, fmt.Errorf("the %s App's read token on %s is of installation %q, not of the installation GitHub lists", app.role, installation.Owner, lease.Installation)
	}
	if core, err = r.core(ctx, installation.ID, lease.Token, state); err != nil {
		return core, graphQL, coreSchedule, err
	}
	accepted, conflict := r.counter.Observe(installation.ID, githubrate.Core, core)
	coreSchedule = accepted.Reset
	if conflict != nil {
		reading := githubrate.Reading{Program: "daemon", Process: r.process, AppID: app.id, Owner: installation.Owner, InstallationID: installation.ID}
		githubrate.WriteConflict(r.log, &reading, githubrate.Core, &core, conflict)
	}
	if conflict == nil || !core.Reset.After(coreSchedule) {
		core = accepted
	}
	if err := r.secondaryHeld(installation.ID); err != nil {
		return core, graphQL, coreSchedule, err
	}
	var limits json.RawMessage
	if err := (githubrest.Client{Token: lease.Token, API: githubrest.APIRoot(r.githubAPI)}).Get(ctx, "/rate_limit", &limits); err != nil {
		return core, graphQL, coreSchedule, fmt.Errorf("read the GraphQL counter: GET /rate_limit: %w", err)
	}
	if graphQL, err = githubrate.GraphQLBucket(limits); err != nil {
		return core, graphQL, coreSchedule, fmt.Errorf("read the GraphQL counter: %w", err)
	}
	accepted, conflict = r.counter.Observe(installation.ID, githubrate.GraphQL, graphQL)
	if conflict != nil {
		reading := githubrate.Reading{Program: "daemon", Process: r.process, AppID: app.id, Owner: installation.Owner, InstallationID: installation.ID}
		githubrate.WriteConflict(r.log, &reading, githubrate.GraphQL, &graphQL, conflict)
	}
	graphQL = accepted
	return core, graphQL, coreSchedule, nil
}

func (r *rateReader) secondaryHeld(installation string) error {
	if r.counter == nil {
		return nil
	}
	if until := r.counter.SecondaryUntil(installation); until.After(r.now()) {
		return fmt.Errorf("a GitHub secondary rate limit holds installation %s until %s, as GitHub answered this daemon; nothing was sent", installation, until.UTC().Format(time.RFC3339))
	}
	return nil
}

func (r *rateReader) core(ctx context.Context, installation, token string, state *rateKept) (githubrate.Bucket, error) {
	if state.repository.IsZero() {
		repository, answered, err := r.firstRepository(ctx, token)
		if err != nil {
			if core, unread := githubrate.CoreBucket(answered); unread == nil {
				return core, nil
			}
			return githubrate.Bucket{}, fmt.Errorf("read the installation's first repository: %w", err)
		}
		state.repository = repository
		if err := r.secondaryHeld(installation); err != nil {
			return githubrate.Bucket{}, err
		}
	}
	repository := state.repository
	headers, err := githubrest.Client{Token: token, API: githubrest.RepositoryAPI(r.githubAPI, repository)}.GetHeaders(ctx, "/actions/workflows?per_page=1", nil)
	var refused *githubrest.Answer
	if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
		state.repository = ghrepo.Repository{}
	}
	core, unread := githubrate.CoreBucket(headers)
	if unread != nil {
		if err == nil {
			err = unread
		}
		return githubrate.Bucket{}, fmt.Errorf("read the core counter from GET /repos/%s/actions/workflows: %w", repository, err)
	}
	return core, nil
}

func (r *rateReader) firstRepository(ctx context.Context, token string) (repository ghrepo.Repository, answered http.Header, err error) {
	var listed struct {
		Repositories []struct {
			FullName string `json:"full_name"`
		} `json:"repositories"`
	}
	answered, err = githubrest.Client{Token: token, API: githubrest.APIRoot(r.githubAPI)}.GetHeaders(ctx, "/installation/repositories?per_page=1", &listed)
	if err != nil {
		return ghrepo.Repository{}, answered, err
	}
	if len(listed.Repositories) == 0 {
		return ghrepo.Repository{}, answered, errors.New("the installation holds no repository to read the core counter on")
	}
	repository, err = ghrepo.Parse("the installation's first repository", listed.Repositories[0].FullName)
	if err != nil {
		return ghrepo.Repository{}, answered, err
	}
	return repository, answered, nil
}
