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

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// rateReadingCaller is the caller kind of every call the rate reading makes to GitHub
// (githubrate.WithCaller), so its own reads show among the calls it reports.
const rateReadingCaller = "rate_reading"

// runRateReading logs the GitHub App's installation counters until ctx ends. The first pass
// runs at once. GitHub does not announce resets; githubrate.NextWithin schedules the next pass
// at the earliest of githubrate.Interval or the lead (normally githubrate.BeforeReset) before
// an untried reset, at once if it is already inside githubrate.LastMinute. Those installations
// go first, but a pass reads every live installation: a suspended one counts in the list's
// installations and is not read. GitHub keeps several windows of one installation's counter at
// once, each with its own reset, and the endpoint chooses which window charges a call, so the
// reading holds the reset of every live window of each counter in the process's
// githubrate.Counter and the reset its own answer named, idle or not (githubrate.Resets), and
// takes a line in the last minute of each. A new counter reading replaces its resets with the
// ones it reads. Failures keep them; a passed reset or an unlisted installation is forgotten. A
// line written in an installation's last minute, even an error from a failed list or read, marks
// the reset tried, whatever its header drifts to within githubrate.ResetDrift, so repeated
// failure does not spin until the reset.
//
// A pass uses Client.ReadInstallations to list every page of GET /app/installations with the
// App JWT, bypassing the regular cache. It mints an installation token, reads the REST core
// headers from GET /repos/OWNER/REPO/actions/workflows?per_page=1 on the first repository
// named by GET /installation/repositories?per_page=1, and reads resources.graphql from
// GET /rate_limit. A 404 evicts the remembered repository. A response without a usable
// repository can still supply the core headers, even for a refusal or malformed listing.
// Each answer goes into the window it names in the process's githubrate.Counter
// (Client.RateBucket), and one the Counter counts in no window fails the reading. Each
// installation costs one charged core request after the repository is cached, and one additional
// call when a listing finds a repository; each live window of any installation adds a pass in its
// last minute, which reads every installation. The probes bypass the shared primary hold
// (Client.ReadPastHold); a returned limit still updates the ledger, under the window that refused
// where the refusal names one. They stop on a secondary hold this process observed
// (Client.SecondaryUntil, githubrate.Counter), which follows Retry-After with the fallback and cap
// in githubrate's secondaryWait.
//
// Each pass logs its readings with githubrate.Write. Every process with the App private key
// reads without a lease. githubrate.Counter describes what the process counts.
func runRateReading(ctx context.Context, client *githubapp.Client, log *slog.Logger, beforeReset time.Duration) {
	readRates(ctx, client, log, nil, beforeReset)
}

// readRates is runRateReading on clk, which says what time it is and waits for the next pass
// (clock.Real() where it is nil). The reading's own resets and GitHub's answers are compared on
// it, so a test that moves it runs a pass due at a reset's last minute at once.
func readRates(ctx context.Context, client *githubapp.Client, log *slog.Logger, clk clock.Clock, beforeReset time.Duration) {
	process, err := os.Hostname()
	if err != nil {
		slog.Warn("dispatch: the GitHub rate reading names no process: the host name could not be read", "error", err)
	}
	newRateReading(client, log, process, clk, beforeReset).run(ctx)
}

// rateReading is what one process's reading keeps from pass to pass: the App's numeric id and
// fallback slug from GET /app, the first repository each installation listed, whose answer the
// core counter is read from, what it holds of each listed installation (held), and each suspended
// installation it has logged, so the process logs a suspension once. A listed installation's
// current slug takes precedence.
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
}

// readingHeld is what the reading holds of one installation the App's last answered list held:
// its two counters' resets, and the owner and permissions that list gave it, which the line of a
// pass whose list GitHub refuses names (refusedList).
type readingHeld struct {
	resets      counterResets
	owner       string
	permissions map[string]string
}

// counterResets is one installation's two counters' resets as the reading last read them
// (githubrate.Resets).
type counterResets struct {
	core, graphql githubrate.Resets
}

// inLastMinute is whether at is in the last minute before one of the resets held, of either
// counter: a line written at at says before_reset.
func (c *counterResets) inLastMinute(at time.Time) bool {
	return c.core.InLastMinute(at) || c.graphql.InLastMinute(at)
}

// newRateReading is a reading through client and log, named process, on clock, that knows nothing
// of any installation yet.
func newRateReading(client *githubapp.Client, log *slog.Logger, process string, clk clock.Clock, beforeReset time.Duration) *rateReading {
	return &rateReading{
		client: client, log: log, process: process, clock: cmp.Or[clock.Clock](clk, clock.Real()),
		beforeReset:  beforeReset,
		repositories: map[int64]repositoryName{}, installations: map[int64]readingHeld{},
		suspended: map[int64]struct{}{},
	}
}

// run reads a pass at once, then uses githubrate.NextWithin with r.beforeReset to schedule each
// next pass until ctx ends.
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

// repositoryName is the repository an installation's core counter is read on: the owner and the
// name of the full_name GitHub listed, held to the names GitHub allows (refs.SplitGitHubRepo, the
// rule every place that builds a GitHub path reads) where the listing is read, so the path built
// from them is never one of a name with no owner or no name.
type repositoryName struct {
	owner, name string
}

// pass reads and logs each live installation the App lists. It returns future resets not yet
// tried in their last minute, for githubrate.NextWithin, and reads installations about to reset
// first. It skips suspended installations and logs each suspension once per process.
// A failed counter read logs an error and preserves the previous reset. A failed list
// (refusedList) logs one line for each known installation and marks resets tried in their last
// minute. If no installations are known, the error names none. A list with no live installation
// logs one error and forgets all resets. No pass is silent unless ctx ends before it can log.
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
		held := r.installations[installation.ID]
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
		reading = r.readInstallation(ctx, reading, installation.ID, &held)
		if ctx.Err() != nil {
			return nil
		}
		held.owner, held.permissions = installation.AccountLogin, installation.Granted
		// Read after the installation's own mint, which is a call under the App's JWT.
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
	// Installations no longer live or listed leave the reading and its reset schedule.
	r.repositories = listed
	r.installations = known
	r.listed = line.Installations
	return r.untriedResets()
}

// refusedList logs the lines of a pass whose list of the App's installations GitHub refused with
// refusal, line being the pass's line before any installation: one error line for each
// installation the reading holds, in the order of their ids, with the owner, the permissions and
// the count the App's last answered list gave, and before_reset from the resets the reading holds
// of that installation, so an owner whose list fails in a last minute still has a line for that
// minute; and the one line naming no installation where the reading holds none. What the reading
// holds is kept, each reset among it marked tried where this pass is in its last minute, as a
// failed reading marks it, so a list that keeps failing there schedules no pass at once after
// pass. The daemon's reading does the same (internal/daemon's refusedList).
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
		reading.BeforeReset = held.resets.inLastMinute(at)
		held.resets.core.Tried(at)
		held.resets.graphql.Tried(at)
		r.installations[id] = held
		githubrate.Write(r.log, reading)
	}
}

// inLastMinute is whether a reset the reading holds of installation, of either counter, and has
// not tried in its last minute, is in that minute at at.
func (r *rateReading) inLastMinute(at time.Time, installation int64) bool {
	resets := r.installations[installation].resets
	return resets.core.UntriedInLastMinute(at) || resets.graphql.UntriedInLastMinute(at)
}

// lastMinuteFirst orders an installation in a counter's last minute before one that is not.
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

// untriedResets is every reset the reading holds still ahead on the reading's clock and not yet
// tried in its last minute; one that has passed is not among them, and is held only until the
// next reading of its installation replaces it (githubrate.Resets.Untried).
func (r *rateReading) untriedResets() []time.Time {
	now := r.clock.Now()
	var untried []time.Time
	for _, held := range r.installations {
		untried = append(untried, held.resets.core.Untried(now)...)
		untried = append(untried, held.resets.graphql.Untried(now)...)
	}
	return untried
}

// app keeps the App's numeric id and slug the reading names a line by, from installations, the
// list this pass read: each installation object names both (app_id, app_slug), and the last one
// named wins, so a renamed App's lines take its new slug. GET /app (githubapp.Client.AppIdentity)
// is read only where the list named either of them nowhere and the reading holds none, as a failed
// or empty list does. A failure there is logged and fails no reading: a line then names the App
// by what the list named, or by nothing.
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

// readInstallation reads installation's two counters (read), then each live window of each
// counter, with this process's own calls in it, and the GraphQL points those calls measured and
// bounded, read last and at once (githubapp.Client.RateSnapshot), so the reading's own calls are
// among them, as the daemon's reading does. It fills line, the installation's line as the pass
// names it, and answers it: the counters, the windows (core_windows, graphql_windows), their sums
// as the own counts (core_own, graphql_own) and the points, or the failure alone, and
// before_reset either way; every other field stays as the pass set it. held's resets take the
// windows and the reading's own answers (githubrate.Resets.Read), a failed reading's that read a
// counter before it failed among them. A counter whose reset passed before the snapshot is a
// failure: the counter GitHub answered is the old hour's and the own counts the new one's.
func (r *rateReading) readInstallation(ctx context.Context, line githubrate.Reading, installation int64, held *readingHeld) githubrate.Reading {
	core, graphql, err := r.read(ctx, installation)
	var coreWindows, graphQLWindows []githubrate.Window
	var points, bound map[string]int
	if !core.Reset.IsZero() || !graphql.Reset.IsZero() {
		coreWindows, graphQLWindows, points, bound = r.client.RateSnapshot(installation)
	}
	at := r.clock.Now()
	held.resets.core.Read(coreWindows, core.Reset, at)
	held.resets.graphql.Read(graphQLWindows, graphql.Reset, at)
	line.BeforeReset = held.resets.inLastMinute(at)
	if err == nil && (!at.Before(core.Reset) || !at.Before(graphql.Reset)) {
		err = errors.New("a counter reset before its own-call snapshot; the reading spans two rate windows")
	}
	if err != nil {
		line.Error = err.Error()
		return line
	}
	core.Own, graphql.Own = githubrate.OwnOf(coreWindows), githubrate.OwnOf(graphQLWindows)
	line.Core, line.GraphQL, line.CoreWindows, line.GraphQLWindows = core, graphql, coreWindows, graphQLWindows
	line.GraphQLPoints, line.GraphQLPointsBound = points, bound
	return line
}

// read reads installation's two counters with a token of its own, REST core as core reads it and
// GraphQL from GET /rate_limit, each as the process's Counter takes the answer into the window it
// names (githubapp.Client.RateBucket). An answer the Counter counts in no window, one whose reset
// has passed or one with no reset while other than one window is live, is an error. It returns
// each counter as far as GitHub answered it, a core counter read before a later read failed among
// them. Every read is sent past the shared ledger's hold on the installation
// (githubapp.Client.ReadPastHold): the installation the ledger holds is one that spent its budget,
// and its reading is the one that says so. A secondary limit GitHub answered the installation's
// token with is the one hold the reading obeys (held).
func (r *rateReading) read(ctx context.Context, installation int64) (core, graphql githubrate.Bucket, err error) {
	if err := r.held(installation); err != nil {
		return core, graphql, err
	}
	token, err := r.client.Token(ctx, installation)
	if err != nil {
		return core, graphql, fmt.Errorf("mint a token of installation %d: %w", installation, err)
	}
	core, err = r.core(ctx, installation, token)
	if err != nil {
		return core, graphql, err
	}
	if core, err = r.client.RateBucket(installation, githubrate.Core, core); err != nil {
		return core, graphql, err
	}
	body, status, header, err := r.pastHold(ctx, installation, token, "/rate_limit")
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
	if graphql, err = r.client.RateBucket(installation, githubrate.GraphQL, graphql); err != nil {
		return core, graphql, err
	}
	return core, graphql, nil
}

// held is the error of a secondary limit that holds installation's reads on the reading's clock,
// and nil when none does. GitHub asks a client to send nothing while a secondary limit holds, and
// warns that it may ban an integration that goes on. The limit is the one the process's Counter
// noted from GitHub's own answer to one of the installation's tokens, whichever client of the
// process sent it (githubapp.Client.SecondaryUntil), so a secondary limit another process met is
// not seen here. A primary limit is not one: its refusal still names the spent counter, which is
// what the reading reads.
func (r *rateReading) held(installation int64) error {
	if until := r.client.SecondaryUntil(installation); until.After(r.clock.Now()) {
		return fmt.Errorf("a GitHub secondary rate limit holds installation %d until %s, as GitHub answered this process; nothing was sent", installation, until.UTC().Format(time.RFC3339))
	}
	return nil
}

// pastHold is githubapp.Client.ReadPastHold of path with token, sent unless a secondary limit
// holds installation (held), as one GitHub answered an earlier read of this pass with can.
func (r *rateReading) pastHold(ctx context.Context, installation int64, token, path string) ([]byte, int, http.Header, error) {
	if err := r.held(installation); err != nil {
		return nil, 0, nil, err
	}
	return r.client.ReadPastHold(ctx, token, path)
}

// core is installation's REST core counter as the headers of
// GET /repos/OWNER/REPO/actions/workflows?per_page=1 on its first repository name it, whatever
// GitHub answered the read with: a refusal at the limit names the counter as any answer does.
// Where the listing of the installation's repositories gives no repository to read, though GitHub
// answered it (a refusal, no repository, a name that is no repository's, a body that is no JSON),
// the counter is read from the listing's own answer instead, which is a core call's too.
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
		// The repository is gone or out of the installation; the next pass lists another.
		delete(r.repositories, installation)
	}
	core, err := githubrate.CoreBucket(header)
	if err != nil {
		return githubrate.Bucket{}, fmt.Errorf("read the core counter from GET %s (status %d): %w", path, status, err)
	}
	return core, nil
}

// repository is the first repository GET /installation/repositories?per_page=1 lists for
// installation, read with token once and remembered. Where GitHub answered the listing and it
// gives no repository, answered is the headers of that answer, which the core counter can be read
// from; it is nil where GitHub gave no answer, and where the repository was remembered.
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
