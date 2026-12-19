package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// The rate reading logs, for each installation GitHub lists for each App the daemon holds a key
// for, one github_rate_reading line (githubrate.Write): GitHub's used count, limit and reset of the
// installation's REST core counter and of its GraphQL counter, the daemon's own answered calls on
// each since that counter's reset, by the code path that made them (githubrate.Counter), and the
// GraphQL points of those calls, measured and bounded, by the same paths. An installation on an
// owner no repository of the project is on gets an informational line instead
// (rateReadingNoRepository). A pass runs as the workflow starts, and each next one when
// githubrate.Next says it is due after the last: an Interval later, or BeforeReset before the
// earliest reset the reading holds of any installation, which is how the last minute of each
// counter's hour is read. GitHub budgets each installation, not each program, so the counters are
// the whole installation's, other programs' calls included; the own counts are calls, not GitHub's
// units, so the used count less them is no measure of anyone else's use.

// The caller kinds of the daemon's code paths that call GitHub, each a githubrate.WithCaller on the
// context of that path's calls, so the reading counts the daemon's own calls on an installation
// by the path that made them. A call no path tagged counts as githubrate.Other. Three are tagged
// in their own packages: the handoff route's read of a pull request (internal/api,
// handoff_pull_request), token mode's check of a released token (internal/appauth,
// token_identity) and the read of the shared leak check (internal/leakguard, leak_check).
const (
	// callerPullRequestReads is the per-issue read (readIssuePullRequest).
	callerPullRequestReads = "pull_request_reads"
	// callerMergeStateReads is the merge-state reads of both ladders: the per-issue one
	// (readMergeState) and the per-base batches a push to a base owes (readBaseMergeStates).
	callerMergeStateReads = "merge_state_reads"
	// callerOutbox is every row the outbox runs (outbox.Run).
	callerOutbox = "outbox"
	// callerReviewBody is the read of a review body Envoy capped (reviewBody).
	callerReviewBody = "review_body"
	// callerReviewPermission is the read of a review author's permission (readPermission).
	callerReviewPermission = "review_permission"
	// callerDefaultBranch is the read of a repository's name and default branch
	// (defaultBranches.fetch).
	callerDefaultBranch = "default_branch"
	// callerRoleFile is the read of a repository's role file for a launch, the controller's
	// repository's skills among it (repositoryRoles.fetch).
	callerRoleFile = "role_file"
	// callerWatchedRun is the bounded read of newer runs replacing a cancelled watched run.
	callerWatchedRun = "watched_run"
	// callerRateReading is the rate reading's own calls (rateReader.pass).
	callerRateReading = "rate_reading"
)

// rateReadBound bounds one App's installation list, and on its own each installation's mint and
// reads: each of those calls answers in well under a second, so one that runs this long holds a
// request GitHub never answered, and its bound ends it rather than holding every installation read
// after it in the pass. An installation whose bound ends has its line, carrying the deadline.
const rateReadBound = 30 * time.Second

// rateReadingKeyless is what the reading logs once, as it starts, for each App on token_command:
// such an App holds no key to sign the JWT its installations are listed under, so no reading runs
// for it, and the log says so rather than leave its lines missing unexplained.
const rateReadingKeyless = "github rate reading: the App is on token_command and holds no key to list its installations under, so it is not read"

// rateReadingStarts is what the reading logs once, as it starts, when the daemon holds the key of
// at least one App, with each App it reads and the Interval: Dispatch's main logs the same line,
// so a log store finds a reader's start beside its first lines, and tells a reading that started
// and wrote nothing from one that never ran.
const rateReadingStarts = "github rate reading: reading the GitHub rate counters of each installation of each App the daemon holds a key for"

// rateReadingNoRepository is what each pass logs, at INFO, for an installation on an owner no
// repository of the project is on: a read lease names one repository of the owner, so this daemon
// mints none there and reads nothing, and a daemon of a project with repositories there reads it.
const rateReadingNoRepository = "github rate reading: the project names no repository of the installation's owner, so this daemon does not read it"

// tlsTimeouts is the record the daemon writes to its standard error when a call meets `net/http:
// TLS handshake timeout` (tlstimeout.Recorder.Record) through its GitHub REST client
// (countingTokens), its agent-secrets login's client (secretsBrokerClient), or a client
// cipherclient.HTTPClient makes once daemonBrokerClient has handed it to RecordBrokerTLSTimeouts:
// its Dispatch credential's trade at the secrets broker, and its machine identity's own exchange.
// It writes the host, the phases of a fresh Go handshake and a curl handshake to it, this
// process's CPU and the cgroup's, at most once a minute. Its curl starts through
// procgroup.NoReaper: the daemon reaps no child it did not start. The Dispatch client records
// none: its own 10 s bound on each request (dispatch's requestTimeout) ends a call before
// http.DefaultTransport's 10 s handshake timer, which starts only once the connection is made,
// could. A test replaces it.
var tlsTimeouts = &tlstimeout.Recorder{Client: "legion", Stderr: os.Stderr, Start: procgroup.NoReaper}

// countingTokens is the daemon's own token manager for apps at the GitHub root githubAPI (empty is
// api.github.com) and the rate counter it counts on: the process's REST client is put on the
// counter's transport (githubrest.SetTransport), the manager calls GitHub with that same client
// (githubrest.HTTPClient), and it tells the counter each installation token it is given. So every
// call the daemon makes with an installation token, the manager's own and every workflow read's,
// counts on that installation. The counter's transport sends over githubTransport, which waits at
// most githubAnswerWait for each answer's headers, with a record of each TLS handshake timeout it
// meets (tlsTimeouts). The caller owns the transport from
// then on, and gives it back with githubrest.SetTransport(nil) when the manager's workflow ends.
func countingTokens(apps config.GitHubApps, githubAPI string, log *slog.Logger) (*appauth.Manager, *githubrate.Counter) {
	counter := githubrate.NewCounter()
	githubrest.SetTransport(counter.Transport(tlstimeout.Transport(githubTransport(githubAnswerWait), tlsTimeouts)))
	tokens := appauth.New(apps, appauth.Options{BaseURL: githubAPI, Log: log, HTTPClient: githubrest.HTTPClient(), Counter: counter})
	return tokens, counter
}

// githubAnswerWait is how long the daemon's GitHub transport waits for the headers of an answer
// after it sends a request (githubTransport). GitHub ends a REST request it cannot answer in ten
// seconds itself, so a request whose headers have not come in a minute is stalled, and failing it
// frees every launch and read waiting on it. A body that streams, as a tarball's does, is not
// bounded by it.
const githubAnswerWait = time.Minute

// githubTransport is the process's own transport's settings (processTransport), waiting at most
// wait for the headers of each answer after a request is sent (http.Transport.ResponseHeaderTimeout).
func githubTransport(wait time.Duration) *http.Transport {
	transport := processTransport.Clone()
	transport.ResponseHeaderTimeout = wait
	return transport
}

// processTransport is http.DefaultTransport as the process started with it, read in a package
// variable's initializer, which Go runs before a test binary's TestMain puts the default transport
// under a guard of its own type (testtransport.Install), so githubTransport can copy it there too.
var processTransport = http.DefaultTransport.(*http.Transport)

// rateApps is the installation list and read lease the rate reader needs. The daemon's Manager
// answers both calls, and a test can stand in for it to check the reader's deadlines and stop.
type rateApps interface {
	ListInstallations(context.Context, appauth.AppRole) (appauth.AppInstallations, error)
	ReadToken(context.Context, appauth.AppRole, string, []string) (appauth.Lease, error)
}

// rateApp is one App of the daemon's configuration as the reading takes it: its id, and the role
// whose configuration it is reached through, which for an App the daemon holds a key for is the
// first role holding that key.
type rateApp struct {
	role appauth.AppRole
	id   string
}

// rateKept is what the reading keeps of one installation an App listed, from one pass to the next:
// the first repository the installation listed, zero until it is listed, whose answer the core
// counter is read from; each counter's reset as the last reading that read that counter found
// it, kept while later readings of the installation fail, which schedules the passes before them;
// and the owner and permissions the App's last list gave it, which the line of a pass whose list
// GitHub refuses still names.
type rateKept struct {
	repository    ghrepo.Repository
	core, graphQL rateReset
	owner         string
	permissions   map[string]string
}

// rateReset is one counter's reset as the reading holds it, zero where none is known or the one
// known has passed, and whether a pass read the installation in that reset's last minute. Only a
// reset not so read schedules the reading before it (githubrate.Next), so a reset GitHub names a
// second later at the next read, as it does within one hour, schedules no second early pass.
type rateReset struct {
	at      time.Time
	sampled bool
}

// readAt is the counter's reset once a reading taken at at read reset, zero where it read none: a
// reset read replaces the one held, and the reset held is marked sampled where at is in its last
// minute. A reading that failed there marks it too, so an installation whose reading keeps failing
// is read once in each last minute rather than pass after pass until the reset.
func (h rateReset) readAt(reset, at time.Time) rateReset {
	if !reset.IsZero() {
		h = rateReset{at: reset}
	}
	if githubrate.InLastMinute(at, h.at) {
		h.sampled = true
	}
	return h
}

// rateReader is the rate reading of one daemon. Only run's goroutine touches its fields once
// it runs.
type rateReader struct {
	// apps lists each App's installations under its JWT and mints their read leases.
	apps    rateApps
	counter *githubrate.Counter
	// keyed is each App the daemon holds a key for, once per App id; keyless each App on
	// token_command, which is not read.
	keyed, keyless []rateApp
	// project is the daemon's project key, process the host it runs on, and githubAPI the
	// GitHub REST root the reading's own calls go to (empty is api.github.com).
	project, process, githubAPI string
	log                         *slog.Logger
	// repositories is the repositories the project works, under the names GitHub holds them by,
	// one of whose owner each installation's read lease names (namedRepository).
	repositories func() []ghrepo.Repository
	// ready is closed by the daemon's first read of the live records (repositories.liveReadDone),
	// which the first pass waits for; nil waits for nothing.
	ready <-chan struct{}
	// readBound is rateReadBound; a test shortens it.
	readBound time.Duration
	// after is the wait before the next pass, time.After; a test cuts it short.
	after func(time.Duration) <-chan time.Time
	// now is the clock the reading's schedule, its order and its window checks read, time.Now;
	// a test moves it.
	now func() time.Time
	// installations is what the reading keeps of each installation, by App id and then
	// installation id: only those the App's last list that GitHub answered held. slugs is the slug
	// each App's last list named it by.
	installations map[string]map[string]rateKept
	slugs         map[string]string
}

// rateTarget is one installation a pass reads: the App that listed it, the slug and the count of
// installations that App's list gave, and the installation as listed.
type rateTarget struct {
	app          rateApp
	slug         string
	listed       int
	installation appauth.ListedInstallation
}

// newRateReader is the reading of configured's Apps through apps, counting on counter, the
// counter apps tells of each token it mints, each installation's read lease naming one of
// repositories of its owner, its first pass taken once ready is closed. Two roles that name one
// App read it once.
func newRateReader(apps rateApps, counter *githubrate.Counter, configured config.GitHubApps, project, githubAPI string,
	repositories func() []ghrepo.Repository, ready <-chan struct{}, log *slog.Logger) *rateReader {
	process, err := os.Hostname()
	if err != nil {
		log.Warn("github rate reading: the host's name cannot be read, so each line names no process", "error", err)
	}
	r := &rateReader{apps: apps, counter: counter, project: project, process: process, githubAPI: githubAPI, log: log, repositories: repositories, ready: ready,
		readBound: rateReadBound, after: time.After, now: time.Now, installations: map[string]map[string]rateKept{}, slugs: map[string]string{}}
	byRole := map[appauth.AppRole]config.GitHubApp{appauth.Implement: configured.Implement, appauth.Review: configured.Review}
	seen := map[string]bool{}
	// Every role holding a key is taken before any role on token_command, so a key either role of
	// an App holds reads that App.
	for _, role := range appauth.Roles {
		if app := byRole[role]; app.TokenCommand == "" && !seen[app.AppID] {
			seen[app.AppID] = true
			r.keyed = append(r.keyed, rateApp{role: role, id: app.AppID})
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

// run says once that each keyless App is not read, and, when the daemon holds an App's key, that
// the reading starts (rateReadingStarts); then, once the daemon's first read of the live records
// has given it the project's repositories (ready), it takes a pass, and each next one when
// githubrate.Next says it is due after the last, from the resets the reading holds that no pass
// has read in their last minute (heldResets), until ctx ends. A daemon holding no App's key reads
// nothing.
func (r *rateReader) run(ctx context.Context) {
	for _, app := range r.keyless {
		r.log.Info(rateReadingKeyless, "app", app.role, "app_id", app.id)
	}
	if len(r.keyed) == 0 {
		return
	}
	ids := make([]string, 0, len(r.keyed))
	for _, app := range r.keyed {
		ids = append(ids, app.id)
	}
	r.log.Info(rateReadingStarts, "app_ids", ids, "interval", githubrate.Interval.String())
	if r.ready != nil {
		select {
		case <-ctx.Done():
			return
		case <-r.ready:
		}
	}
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

// heldResets is every reset the reading holds of any installation that is still to come at now
// and that no pass has read in its last minute: what githubrate.Next schedules the next pass by,
// due at once for one already in its last minute. A reset now past is dropped.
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

// pass lists every keyed App's installations, then writes one line for each installation listed,
// reading first, across every App, the installations in a counter's last minute by the resets the
// reading holds of them, the soonest reset first, then the rest in the order the Apps listed them,
// and keeps what the next pass needs. Listing every App before reading any one keeps an App's
// last-minute reading from waiting on every installation of the Apps before it. An installation
// whose mint or read fails has its line all the same, carrying the failure, so a pass writes as
// many lines as each list held; an installation on an owner no repository of the project is on
// has an informational line instead (rateReadingNoRepository), since this daemon mints nothing
// there. A failed reading keeps the resets the installation's last readings
// read. A list GitHub refuses writes the lines of the installations the reading holds of the App
// (refusedList); a list naming no installation writes one line naming none and carrying the empty
// list: a pass that wrote nothing for an App the daemon holds a key for would be silent, with
// nothing to tell a refused or empty list from a reading never taken. A list GitHub answered keeps
// only the installations it holds. Each list, and each installation's mint and reads, has
// readBound of its own, so a stalled call cannot stop every later reading. A pass the daemon's stop
// cuts short writes nothing more: that stop is not GitHub's failure. Every call counts as
// callerRateReading's.
func (r *rateReader) pass(ctx context.Context) {
	ctx = githubrate.WithCaller(ctx, callerRateReading)
	var targets []rateTarget
	kept := map[string]map[string]rateKept{}
	for _, app := range r.keyed {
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
		named, ok := r.namedRepository(installation.Owner)
		if !ok {
			state.owner, state.permissions = installation.Owner, installation.Permissions
			kept[target.app.id][installation.ID] = state
			r.log.Info(rateReadingNoRepository, "program", "daemon", "process", r.process, "project", r.project,
				"app_id", target.app.id, "app_slug", target.slug, "owner", installation.Owner, "installation_id", installation.ID)
			continue
		}
		reading := r.readInstallation(ctx, target.app, installation, named, &state)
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

// refusedList writes the lines of a pass whose list of app's installations GitHub refused with
// err: one error line for each installation the reading holds of the App, in the order of their
// ids, with the owner, the permissions and the count the App's last list gave, and before_reset
// from the resets the reading knows of that installation, so an owner whose list fails in a last
// minute still has a line for that minute; and the one line naming no installation for an App the
// reading holds none of. What the reading held of the App is kept, each reset among it that is in
// its last minute marked tried, as a failed reading marks it, so a list that keeps failing there
// schedules no pass at once after pass.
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

// write logs reading as this daemon's.
func (r *rateReader) write(reading githubrate.Reading) {
	reading.Program, reading.Process, reading.Project = "daemon", r.process, r.project
	githubrate.Write(r.log, reading)
}

// readInstallation reads installation's two counters under a read lease of its own naming named,
// the core counter as rateReader.core reads it and the GraphQL counter from GET /rate_limit, then
// the daemon's own calls on each and the GraphQL points they measured and bounded
// (githubrate.Counter.OwnWithPoints), read last so the reading's own calls are among them. It
// returns the counters, or the failure alone. The line says before_reset when the
// reading was taken in the last minute before one of the installation's known resets, the ones it
// read or, where it read none, the ones the reading holds from before: so a failed try in a last
// minute is a before_reset line carrying its error, which says that minute was tried and read
// nothing, rather than a line that reads as taken outside it. A counter whose reset passed before
// the own counts were read is a failure: the counter GitHub answered is the old hour's and the own
// counts the new one's.
//
// state is what the reading keeps of the installation: the first repository the core read lists
// and forgets, and each counter's reset, which a reading that read it replaces, a failed reading
// that read the core counter before it failed among them, and which is marked read in its last
// minute where this reading was taken there (rateReset.readAt). The mint and every read share
// readBound, independently of every other installation.
func (r *rateReader) readInstallation(ctx context.Context, app rateApp, installation appauth.ListedInstallation, named ghrepo.Repository, state *rateKept) githubrate.Reading {
	ctx, cancel := context.WithTimeout(ctx, r.readBound)
	defer cancel()
	core, graphQL, err := r.readCounters(ctx, app, installation, named, state)
	var points, bound map[string]int
	if err == nil {
		core.Own, graphQL.Own, points, bound = r.counter.OwnWithPoints(installation.ID)
	}
	at := r.now()
	state.core = state.core.readAt(core.Reset, at)
	state.graphQL = state.graphQL.readAt(graphQL.Reset, at)
	beforeReset := githubrate.InLastMinute(at, state.core.at, state.graphQL.at)
	if err != nil {
		return githubrate.Reading{Error: err.Error(), BeforeReset: beforeReset}
	}
	if !at.Before(core.Reset) || !at.Before(graphQL.Reset) {
		return githubrate.Reading{Error: "a counter reset before its own-call snapshot; the reading spans two rate windows", BeforeReset: beforeReset}
	}
	return githubrate.Reading{Core: core, GraphQL: graphQL, GraphQLPoints: points, GraphQLPointsBound: bound, BeforeReset: beforeReset}
}

// readCounters is readInstallation's reads: the counters as far as GitHub answered them, a core
// counter read before the GraphQL read failed among them, and the failure. An installation GitHub
// lists as suspended is read no further, since GitHub mints no token of it, and neither is one a
// secondary limit holds (secondaryHeld), before any call and between its calls. The read lease
// names named alone, one repository the project works on the installation's owner, since a lease
// naming none would reach every repository the installation holds.
func (r *rateReader) readCounters(ctx context.Context, app rateApp, installation appauth.ListedInstallation, named ghrepo.Repository, state *rateKept) (core, graphQL githubrate.Bucket, err error) {
	if installation.Suspended {
		return core, graphQL, errors.New("GitHub lists the installation as suspended, and mints no token of a suspended installation")
	}
	if err := r.secondaryHeld(installation.ID); err != nil {
		return core, graphQL, err
	}
	lease, err := r.apps.ReadToken(ctx, app.role, installation.Owner, []string{named.Name()})
	if err != nil {
		return core, graphQL, fmt.Errorf("mint the %s App's read token on %s: %w", app.role, named, err)
	}
	if lease.Installation != installation.ID {
		return core, graphQL, fmt.Errorf("the %s App's read token on %s is of installation %q, not of the installation GitHub lists", app.role, installation.Owner, lease.Installation)
	}
	if core, err = r.core(ctx, installation.ID, lease.Token, state); err != nil {
		return core, graphQL, err
	}
	accepted, conflict := r.counter.Observe(installation.ID, githubrate.Core, core)
	if conflict != nil {
		reading := githubrate.Reading{Program: "daemon", Process: r.process, AppID: app.id, Owner: installation.Owner, InstallationID: installation.ID}
		githubrate.WriteConflict(r.log, &reading, githubrate.Core, &core, conflict)
	}
	core = accepted
	if err := r.secondaryHeld(installation.ID); err != nil {
		return core, graphQL, err
	}
	var limits json.RawMessage
	if err := (githubrest.Client{Token: lease.Token, API: githubrest.APIRoot(r.githubAPI)}).Get(ctx, "/rate_limit", &limits); err != nil {
		return core, graphQL, fmt.Errorf("read the GraphQL counter: GET /rate_limit: %w", err)
	}
	if graphQL, err = githubrate.GraphQLBucket(limits); err != nil {
		return core, graphQL, fmt.Errorf("read the GraphQL counter: %w", err)
	}
	accepted, conflict = r.counter.Observe(installation.ID, githubrate.GraphQL, graphQL)
	if conflict != nil {
		reading := githubrate.Reading{Program: "daemon", Process: r.process, AppID: app.id, Owner: installation.Owner, InstallationID: installation.ID}
		githubrate.WriteConflict(r.log, &reading, githubrate.GraphQL, &graphQL, conflict)
	}
	graphQL = accepted
	return core, graphQL, nil
}

// namedRepository is the first by name of the repositories the project works (repositories) whose
// owner is owner, compared without case, and whether there is one.
func (r *rateReader) namedRepository(owner string) (ghrepo.Repository, bool) {
	if r.repositories == nil {
		return ghrepo.Repository{}, false
	}
	held := r.repositories()
	slices.SortFunc(held, func(a, b ghrepo.Repository) int {
		return strings.Compare(strings.ToLower(a.String()), strings.ToLower(b.String()))
	})
	for _, repo := range held {
		if strings.EqualFold(repo.Owner(), owner) {
			return repo, true
		}
	}
	return ghrepo.Repository{}, false
}

// secondaryHeld is the error of a secondary limit that holds installation's calls on the reading's
// clock, and nil when none does. GitHub asks a client to send nothing while a secondary limit
// holds, and warns that it may ban an integration that goes on. The limit is the one the daemon's
// Counter noted from GitHub's own answer to one of the installation's tokens, whichever of the
// daemon's calls met it (githubrate.Counter.SecondaryUntil), so one another program met is not
// seen here. A primary limit is not one: its refusal still names the spent counter, which is what
// the reading reads.
func (r *rateReader) secondaryHeld(installation string) error {
	if r.counter == nil {
		return nil
	}
	if until := r.counter.SecondaryUntil(installation); until.After(r.now()) {
		return fmt.Errorf("a GitHub secondary rate limit holds installation %s until %s, as GitHub answered this daemon; nothing was sent", installation, until.UTC().Format(time.RFC3339))
	}
	return nil
}

// core is the installation's REST core counter, read with token, as the headers of
// GET /repos/OWNER/REPO/actions/workflows?per_page=1 on its first repository name it, whatever
// GitHub answered the read with: a refusal at the limit names the counter as any answer does, and
// it is the answer of a spent hour the reading most needs. Where the listing of the installation's
// repositories gives no repository to read, though GitHub answered it (a refusal, no repository, a
// name that is no repository's, a body that is no JSON), the counter is read from the listing's
// own answer instead, which is a core call's too, as Dispatch reads it. A repository GitHub
// answers 404 is the installation's no longer, and is forgotten for the next pass to list another.
// The workflows read after a listing is not sent where the listing met a secondary limit of the
// installation (secondaryHeld).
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

// firstRepository is the first repository GET /installation/repositories?per_page=1 lists for
// token's installation, and the headers of GitHub's answer, whatever it answered, nil where there
// was no answer: the core counter can be read from them where the listing names no repository.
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
