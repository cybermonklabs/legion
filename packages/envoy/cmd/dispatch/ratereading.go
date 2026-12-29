package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const rateReadingCaller = githubrate.ReadingCaller

func runRateReading(ctx context.Context, client *githubapp.Client, log *slog.Logger, beforeReset time.Duration, scopes *githubRateScopes) {
	readRates(ctx, client, log, nil, beforeReset, scopes)
}

func readRates(ctx context.Context, client *githubapp.Client, log *slog.Logger, clk clock.Clock, beforeReset time.Duration, scopes *githubRateScopes) {
	process, err := os.Hostname()
	if err != nil {
		slog.Warn("dispatch: the GitHub rate reading names no process: the host name could not be read", "error", err)
	}
	reading := newRateReading(client, log, process, clk, beforeReset)
	reading.scopes = scopes
	reading.run(ctx)
}

type rateReading struct {
	client        *githubapp.Client
	log           *slog.Logger
	process       string
	clock         clock.Clock
	beforeReset   time.Duration
	appID         string
	appSlug       string
	repositories  map[int64]repositoryName
	installations map[int64]readingHeld
	listed        int
	suspended     map[int64]struct{}
	scopes        *githubRateScopes
}

type readingHeld struct {
	resets      counterResets
	owner       string
	permissions map[string]string
}

type counterResets struct {
	core, graphql knownReset
}

type knownReset struct {
	at    time.Time
	tried bool
}

func (k *knownReset) observe(reset, at time.Time) {
	if !reset.IsZero() {
		*k = knownReset{at: reset}
	}
	if githubrate.InLastMinute(at, k.at) {
		k.tried = true
	}
}

func (k knownReset) untried(now time.Time) (time.Time, bool) {
	return k.at, k.at.After(now) && !k.tried
}

func newRateReading(client *githubapp.Client, log *slog.Logger, process string, clk clock.Clock, beforeReset time.Duration) *rateReading {
	return &rateReading{
		client: client, log: log, process: process, clock: cmp.Or[clock.Clock](clk, clock.Real()),
		beforeReset:  beforeReset,
		repositories: map[int64]repositoryName{}, installations: map[int64]readingHeld{},
		suspended: map[int64]struct{}{},
	}
}

func (r *rateReading) run(ctx context.Context) {
	ctx = githubrate.WithCaller(ctx, rateReadingCaller)
	for {
		resets := r.pass(ctx)
		now := r.clock.Now()
		at, _ := githubrate.NextWithin(now, resets, r.beforeReset)
		if r.clock.Sleep(ctx, at.Sub(now)) != nil {
			return
		}
	}
}

type repositoryName struct {
	owner, name string
}

func (r *rateReading) pass(ctx context.Context) []time.Time {
	installations, err := r.client.ReadInstallations(ctx)
	if ctx.Err() != nil {
		return nil
	}
	r.app(ctx, installations)
	line := githubrate.Reading{Program: "dispatch", Process: r.process, AppID: r.appID, AppSlug: r.appSlug}
	if err != nil {
		line.AppJWT = r.client.AppJWTCalls()
		r.refusedList(line, "list the App's installations: "+err.Error())
		return r.untriedResets()
	}
	line.Installations = len(installations)
	appID, _ := strconv.ParseInt(r.appID, 10, 64)
	r.scopes.listed(installations, appID)
	start := r.clock.Now()
	slices.SortStableFunc(installations, func(a, b githubapp.Installation) int {
		return lastMinuteFirst(r.inLastMinute(start, a.ID), r.inLastMinute(start, b.ID))
	})
	var listed map[int64]repositoryName
	var known map[int64]readingHeld
	for _, installation := range installations {
		if !installation.Live() {
			if _, logged := r.suspended[installation.ID]; !logged {
				r.suspended[installation.ID] = struct{}{}
				r.log.Info("dispatch: skipped a suspended GitHub App installation",
					"installation_id", strconv.FormatInt(installation.ID, 10), "owner", installation.AccountLogin)
			}
			continue
		}
		if known == nil {
			listed = make(map[int64]repositoryName, len(installations))
			known = make(map[int64]readingHeld, len(installations))
		}
		reading := line
		reading.Owner = installation.AccountLogin
		reading.InstallationID = strconv.FormatInt(installation.ID, 10)
		reading.Permissions = installation.Granted
		if installation.AppID != 0 {
			reading.AppID = strconv.FormatInt(installation.AppID, 10)
		}
		if installation.AppSlug != "" {
			reading.AppSlug = installation.AppSlug
		}
		var err error
		reading.Core, reading.GraphQL, err = r.read(ctx, installation.ID, &reading)
		if ctx.Err() != nil {
			return nil
		}
		at := r.clock.Now()
		held := r.installations[installation.ID]
		held.resets.core.observe(reading.Core.Reset, at)
		held.resets.graphql.observe(reading.GraphQL.Reset, at)
		held.owner, held.permissions = installation.AccountLogin, installation.Granted
		reading.BeforeReset = githubrate.InLastMinute(at, held.resets.core.at, held.resets.graphql.at)
		if err != nil {
			reading.Error = err.Error()
		}
		reading.AppJWT = r.client.AppJWTCalls()
		githubrate.Write(r.log, reading)
		known[installation.ID] = held
		if repository, ok := r.repositories[installation.ID]; ok {
			listed[installation.ID] = repository
		}
	}
	if len(known) == 0 {
		if line.Installations == 0 {
			line.Error = "GET /app/installations listed no installation of the App"
		} else {
			line.Error = fmt.Sprintf("GET /app/installations listed only suspended installations (%d total)", line.Installations)
		}
		line.AppJWT = r.client.AppJWTCalls()
		clear(r.repositories)
		clear(r.installations)
		githubrate.Write(r.log, line)
		return nil
	}
	r.repositories = listed
	r.installations = known
	r.listed = line.Installations
	return r.untriedResets()
}

func (r *rateReading) refusedList(line githubrate.Reading, refusal string) {
	line.Error = refusal
	if len(r.installations) == 0 {
		githubrate.Write(r.log, line)
		return
	}
	at := r.clock.Now()
	line.Installations = r.listed
	for _, id := range slices.Sorted(maps.Keys(r.installations)) {
		held := r.installations[id]
		reading := line
		reading.Owner, reading.Permissions = held.owner, held.permissions
		reading.InstallationID = strconv.FormatInt(id, 10)
		reading.BeforeReset = githubrate.InLastMinute(at, held.resets.core.at, held.resets.graphql.at)
		held.resets.core.observe(time.Time{}, at)
		held.resets.graphql.observe(time.Time{}, at)
		r.installations[id] = held
		githubrate.Write(r.log, reading)
	}
}

func (r *rateReading) inLastMinute(at time.Time, installation int64) bool {
	resets := r.installations[installation].resets
	for _, known := range []knownReset{resets.core, resets.graphql} {
		if reset, untried := known.untried(at); untried && githubrate.InLastMinute(at, reset) {
			return true
		}
	}
	return false
}

func lastMinuteFirst(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	default:
		return 1
	}
}

func (r *rateReading) untriedResets() []time.Time {
	now := r.clock.Now()
	var untried []time.Time
	for installation, held := range r.installations {
		for _, known := range []*knownReset{&held.resets.core, &held.resets.graphql} {
			if !known.at.After(now) {
				*known = knownReset{}
			}
			if reset, ok := known.untried(now); ok {
				untried = append(untried, reset)
			}
		}
		r.installations[installation] = held
	}
	return untried
}

func (r *rateReading) app(ctx context.Context, installations []githubapp.Installation) {
	for _, installation := range installations {
		if installation.AppID != 0 {
			r.appID = strconv.FormatInt(installation.AppID, 10)
		}
		if installation.AppSlug != "" {
			r.appSlug = installation.AppSlug
		}
	}
	if r.appID != "" && r.appSlug != "" {
		return
	}
	id, slug, err := r.client.AppIdentity(ctx)
	if err != nil {
		slog.Warn("dispatch: the GitHub rate reading names the App by what its installation list named: GET /app failed", "error", err)
		return
	}
	r.appID = cmp.Or(r.appID, strconv.FormatInt(id, 10))
	r.appSlug = cmp.Or(r.appSlug, slug)
}

func (r *rateReading) read(ctx context.Context, installation int64, reading *githubrate.Reading) (core, graphql githubrate.Bucket, err error) {
	if err := r.held(installation); err != nil {
		return core, graphql, err
	}
	token, err := r.client.Token(ctx, installation)
	if err != nil {
		return core, graphql, fmt.Errorf("mint a token of installation %d: %w", installation, err)
	}
	var recent bool
	core, recent = r.client.RecentCore(installation, r.installations[installation].resets.core.at, r.clock.Now())
	if !recent {
		if core, err = r.core(ctx, installation, token); err != nil {
			return core, graphql, err
		}
	}
	accepted, conflict := r.client.RateBucket(installation, githubrate.Core, core)
	githubrate.WriteConflict(r.log, reading, githubrate.Core, &core, conflict)
	core = accepted
	body, status, header, err := r.pastHold(githubapp.Unconditional(ctx), installation, token, "/rate_limit")
	if err == nil {
		err = githubapp.CheckResponse(status, header, body)
	}
	if err != nil {
		return core, graphql, fmt.Errorf("read the GraphQL counter: GET /rate_limit: %w", err)
	}
	graphql, err = githubrate.GraphQLBucket(body)
	if err != nil {
		return core, graphql, fmt.Errorf("read the GraphQL counter: %w", err)
	}
	accepted, conflict = r.client.RateBucket(installation, githubrate.GraphQL, graphql)
	githubrate.WriteConflict(r.log, reading, githubrate.GraphQL, &graphql, conflict)
	graphql = accepted
	core.Own, graphql.Own, reading.GraphQLPoints, reading.GraphQLPointsBound = r.client.OwnCalls(installation)
	if at := r.clock.Now(); !at.Before(core.Reset) || !at.Before(graphql.Reset) {
		return core, graphql, errors.New("a counter reset before its own-call snapshot; the reading spans two rate windows")
	}
	return core, graphql, nil
}

func (r *rateReading) held(installation int64) error {
	if until := r.client.SecondaryUntil(installation); until.After(r.clock.Now()) {
		return fmt.Errorf("a GitHub secondary rate limit holds installation %d until %s, as GitHub answered this process; nothing was sent", installation, until.UTC().Format(time.RFC3339))
	}
	return nil
}

func (r *rateReading) pastHold(ctx context.Context, installation int64, token, path string) ([]byte, int, http.Header, error) {
	if err := r.held(installation); err != nil {
		return nil, 0, nil, err
	}
	return r.client.ReadPastHold(ctx, token, path)
}

func (r *rateReading) core(ctx context.Context, installation int64, token string) (githubrate.Bucket, error) {
	repository, answered, err := r.repository(ctx, installation, token)
	if err != nil {
		if answered != nil {
			if core, unread := githubrate.CoreBucket(answered); unread == nil {
				return core, nil
			}
		}
		return githubrate.Bucket{}, err
	}
	path := "/repos/" + url.PathEscape(repository.owner) + "/" + url.PathEscape(repository.name) + "/actions/workflows?per_page=1"
	_, status, header, err := r.pastHold(ctx, installation, token, path)
	if err != nil {
		return githubrate.Bucket{}, fmt.Errorf("read the core counter: %w", err)
	}
	if status == http.StatusNotFound {
		delete(r.repositories, installation)
	}
	core, err := githubrate.CoreBucket(header)
	if err != nil {
		return githubrate.Bucket{}, fmt.Errorf("read the core counter from GET %s (status %d): %w", path, status, err)
	}
	return core, nil
}

func (r *rateReading) repository(ctx context.Context, installation int64, token string) (repository repositoryName, answered http.Header, err error) {
	if repository, ok := r.repositories[installation]; ok {
		return repository, nil, nil
	}
	body, status, header, err := r.pastHold(ctx, installation, token, "/installation/repositories?per_page=1")
	if err != nil {
		return repositoryName{}, nil, fmt.Errorf("list installation %d's repositories: %w", installation, err)
	}
	if err := githubapp.CheckResponse(status, header, body); err != nil {
		return repositoryName{}, header, fmt.Errorf("list installation %d's repositories: %w", installation, err)
	}
	var listed struct {
		Repositories []struct {
			FullName string `json:"full_name"`
		} `json:"repositories"`
	}
	if err := json.Unmarshal(body, &listed); err != nil {
		return repositoryName{}, header, fmt.Errorf("decode installation %d's repositories: %w", installation, err)
	}
	if len(listed.Repositories) == 0 {
		return repositoryName{}, header, errors.New("the installation lists no repository to read the core counter on")
	}
	owner, name, err := refs.SplitGitHubRepo(listed.Repositories[0].FullName)
	if err != nil {
		return repositoryName{}, header, fmt.Errorf("the installation lists no repository to read the core counter on: its first %w", err)
	}
	repository = repositoryName{owner: owner, name: name}
	r.repositories[installation] = repository
	return repository, nil, nil
}
