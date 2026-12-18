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

// runRateReading is Dispatch's GitHub rate reading (githubrate): each pass lists the App's
// installations and logs one github_rate_reading line for each live installation through log,
// with the installation's permissions as the list named them, the used count, the limit and the
// reset of its REST core counter and its GraphQL counter as the reading's own answers named them,
// this process's own calls on each counter by caller kind, summed from every live window of that
// counter, each of those windows, and the GraphQL points those own calls measured and bounded by
// caller kind, all read at one moment (client.RateSnapshot), and on every line, a failed one's
// too, the process's calls under the App's JWT since it started by caller kind
// (client.AppJWTCalls). The first pass runs at once and each next one at the time
// githubrate.NextWithin selects using the beforeReset lead (githubrate.BeforeReset in a
// deployment) and the resets of listed installations not yet tried in their last minute: the reset
// of every live window of each counter and the reset of the reading's own answer
// (githubrate.Resets), so the reading takes a line in the last minute of every window. If a pass
// ends in a window's last minute but read the installation before that minute, the next pass runs
// at once. A reset the reading tried in its last minute asks for nothing more, whatever its header
// drifts to within githubrate.ResetDrift. A pass that fails to read a counter keeps the resets read
// before it. Each installation's line says before_reset when it was written in the last minute
// before one of that installation's resets, those of every live window of either counter, whether
// the pass was regular or scheduled before a reset, and whether the reading succeeded or failed: a
// failed reading there is a before_reset line carrying its error. It runs until ctx ends.
//
// The reading logs one INFO github_rate_reading line for each live installation, as JSON on
// stderr through log, a logger of its own beside the process's text lines. The fields are program
// ("dispatch"), process (the host name), project (empty), app_id and app_slug (the App's id and
// current slug as the installation list names them for each installation, with GET /app read
// only where the list names neither, and its failure failing no reading), owner, installation_id,
// installations (how many the list held, suspended ones included), permissions (each permission
// the installation grants the App and its access, as GET /app/installations named them, {} where
// it named none, on error lines too; a value that is not text is left out) and before_reset, then
// core_used, core_limit, core_reset, core_own, core_windows, graphql_used, graphql_limit,
// graphql_reset, graphql_own, graphql_windows, graphql_points_own and graphql_points_bound, and
// last app_jwt_own, on every line.
// A reading that fails carries error in place of the counters, their windows and the two point
// fields, and still carries app_jwt_own: a refused token mint (which github_rate_limits still
// holds under the App's scope), a secondary limit that holds the installation, a read GitHub did
// not answer or answered with no counter, GET /rate_limit refused, an answer the process's Counter
// counts in no window (a reset that has passed, or no reset while other than one window is live:
// githubrate.Counter.Observe), or a counter that reset before the own-call snapshot.
// The error holds at most 1,024 bytes (githubrate.ErrorLimit): a longer one is cut at a whole
// character and ends with the length it was cut from. An answered list logs one line per live
// installation. If the list fails, refusedList logs one error line per remembered installation,
// retaining its owner, permissions and installation count, with before_reset from its known
// resets. An answered empty list, or a failed list with no remembered installation, logs one error
// line naming no installation and carrying no permissions, and a list that holds only suspended
// installations logs one such line carrying how many it held.
//
// GitHub keeps several windows of one installation's counter at once, the endpoint choosing which
// one charges a call, each with its own used count, limit and reset. core_windows and
// graphql_windows name each live window of the counter in the process's githubrate.Counter,
// ordered by reset, as a list of {"used", "limit", "reset", "own"}: the largest used count GitHub
// answered in it, its limit, its reset (RFC 3339) and this process's own calls in it by caller
// kind, [] where no window is live. A window is live from the first answer that names it until its
// reset passes, and an answer that names no window opens none: an idle answer (used 0), or one with
// no reset. core_used, core_limit and core_reset are the window the reading's own core answer named
// this pass: an answer on another window than the one read before is that window's reading, and
// the reading writes no other line for it. core_own is the sum of the own counts of core_windows,
// and graphql_own of graphql_windows, exactly: the line's own counts are summed from the windows it
// writes, read at one moment (client.RateSnapshot).
//
// core_own and graphql_own are this process's own calls on that counter in every live window,
// summed, by caller kind. Every githubapp client of the process counts on one githubrate.Counter
// (githubapp.WithRateCounter): the three that call with an installation token, the API's, which
// the architecture importer, the delivery intakes, the delivery reconcile with its pull-request
// close step, and the merge window's reconcile and evaluator share, the CI reconcile's, and the
// merge-group cancel App's (githubapp.NewCancelClient, built only where
// DISPATCH_MERGE_GROUP_CANCELS names an entry), and the webhook redelivery sweep's. It learns each
// token a client mints with its installation, and each call counts under the kind its context
// carries. The account link's OAuth client (githuboauth) counts on no Counter: GitHub charges
// none of its calls to an installation, since its /user read spends the person's own limit and
// its token requests and revocation the App's OAuth client's.
//
// The kinds are architecture_import, delivery_reconcile and ci_reconcile for those leased passes
// (the one githubreads.Begin of each pass names its read and tags its calls), architecture_import
// also for the import a push of a source's branch starts (architecture.Importer.Pushed), ci_verify
// for the CI verify loop's answers to verify and read requests, merge_window for every call of the
// merge window's reconcile passes and refreshes and its evaluator's passes (mergewindow.Run), the
// reads that confirm the conflict worker's token mints among them (mergewindow.GitHubCaller),
// merge_group_cancel for the merge-group cancel's worker (mergecancel.Worker), merge_bot for the
// merge bot's reads, webhook_intake for the two delivery intakes, results for the results read
// (api.server.deriveCIResults) whichever route reads it, proxy for the GitHub proxy
// (/api/github/rest/*), api for every other route of the API, rate_reading for the reading itself,
// and other for a call nothing tagged, which no caller of the process makes
// (TestEveryGitHubCallerCountsUnderItsOwnKind). webhook_redelivery
// would appear in them only were the sweep to call with an installation token, and it calls with
// the App's JWT alone, so its calls count in app_jwt_own.
//
// The reading prints no line of the cancel App's installation: it lists the primary App's
// installations alone. The cancel's calls with installation tokens count on the shared counter
// but appear in no core_own or graphql_own line. Its App-JWT calls appear in app_jwt_own under
// merge_group_cancel. Its "dispatch: merge group cancel request" lines carry its calls and their
// rate headers.
//
// A call under the App's JWT is in neither own count, since GitHub charges it to no installation:
// the webhook redelivery sweep's calls, the installation list and lookups, and the token mints.
// Neither is GitHub's GET /rate_limit endpoint, at the API root or at a GitHub Enterprise Server's
// /api/v3 root, which costs nothing, nor an answer of 304 Not Modified, which GitHub charges an
// authenticated request nothing for. A read of a repository named rate_limit is counted like any
// other.
// app_jwt_own counts the calls under the App's JWT instead, each answered one since the process
// started, by caller kind, never reset, since no installation's counter holds them; each line
// carries the process's count as it stood when that line was written. A token mint counts there
// under the caller kind its context carries.
// The used counts are REST requests or GraphQL points, while the own counts are answered calls:
// a GraphQL query can cost several points, and a refused REST call can cost nothing, so
// subtracting the own counts does not measure every other holder's use.
// graphql_points_own is the GraphQL points this process's own queries with the installation's
// tokens measured in every live GraphQL window, summed, by caller kind: each answer costs the rise
// of its X-RateLimit-Used over the largest used count the process's earlier answers in its window
// named, and an equal or a lower count none. graphql_points_bound, by caller kind, is the whole
// used count of each answer that had no such count before it in its window, the answer that
// opened the window among them: that count includes the answer's own cost, so it bounds that cost.
// GitHub's used count covers the whole installation, so a rise or a bound can include points
// another holder spent. Each rise and each bound goes to the caller kind of the answer that made
// it, so a kind's figures are the rises and bounds its answers made, not its own cost: a costly
// answer that comes after another kind's higher count adds nothing. Their sum over every kind, in
// each window, is the largest used count the process's own answers named in it, so it bounds the
// points of every own call GitHub charged up to that answer.
//
// The calls these counts hold also count in the GitHub series on /metrics under the same caller
// kinds (api.RegisterGitHubCalls; the package documentation names the series).
//
// It runs in every process and takes no lease: the own counts are the process's, the used count
// is every holder's, and each process's lines name it by its host name. A pass costs each
// installation one core call, the workflows read; one more where the installation's repository
// is listed again, at its first pass and after GitHub answered the remembered one 404. Each live
// window of any installation adds a pass in its last minute, which reads every installation.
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

// counterResets is one installation's two counters' resets as the reading last read them: the
// reset of every live window of each counter in the process's Counter, and the reset of the
// reading's own answer (githubrate.Resets), each with whether a line of the installation was
// written in its last minute since, so the reading has had its last-minute chance at it. A line
// that failed counts as tried: a reading tried again at once would ask GitHub again in a loop
// until the reset, for as long as GitHub refused.
type counterResets struct {
	core, graphql githubrate.Resets
}

// inLastMinute is whether at is in the last minute before one of the resets held, of either
// counter: a line written at at says before_reset.
func (c *counterResets) inLastMinute(at time.Time) bool {
	return c.core.InLastMinute(at) || c.graphql.InLastMinute(at)
}

// readResets takes into resets installation's counter as a line written at at read it. Where the
// line read the counter, answered being the reset of the window its answer named, the resets
// become those of the counter's live windows in the process's Counter (githubapp.Client.RateWindows)
// and answered, which the Counter holds no window of where the answer was idle and named none.
// Where the line did not read it, a zero answered, the resets read before stay, each marked tried
// when at is in its last minute.
func (r *rateReading) readResets(resets *githubrate.Resets, installation int64, counter string, answered, at time.Time) {
	if answered.IsZero() {
		resets.Tried(at)
		return
	}
	resets.Read(r.client.RateWindows(installation, counter), answered, at)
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
		// The resets take this reading's: each counter it read holds the resets of its live
		// windows and of the reading's own answer, and one it did not read keeps the resets read
		// before. The line says before_reset when the reading was taken in the last minute before
		// one of them, so a failed reading in a last minute is a before_reset line carrying its
		// error: that minute was tried and read nothing.
		at := r.clock.Now()
		held := r.installations[installation.ID]
		r.readResets(&held.resets.core, installation.ID, githubrate.Core, reading.Core.Reset, at)
		r.readResets(&held.resets.graphql, installation.ID, githubrate.GraphQL, reading.GraphQL.Reset, at)
		held.owner, held.permissions = installation.AccountLogin, installation.Granted
		reading.BeforeReset = held.resets.inLastMinute(at)
		if err != nil {
			reading.Error = err.Error()
		}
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
	for installation, held := range r.installations {
		untried = append(untried, held.resets.core.Untried(now)...)
		untried = append(untried, held.resets.graphql.Untried(now)...)
		r.installations[installation] = held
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

// read reads installation's two counters with a token of its own, REST core as core reads it and
// GraphQL from GET /rate_limit, each as the process's Counter takes the answer into the window it
// names (githubapp.Client.RateBucket), then each live window of each counter and the GraphQL points
// the process's own calls measured and bounded in them, read at one moment
// (githubapp.Client.RateSnapshot), which it puts on reading, read last so the reading's own calls
// are among them, and this process's own calls on each counter, summed from those same windows, so
// a line's own counts are exactly the sums of the windows it writes. An answer the Counter counts
// in no window, one whose reset has passed or one with no reset while other than one window is
// live, is an error, and so is a counter whose reset passed before the own-call snapshot, rather
// than an old reading paired with the new hour's own calls. Every read is sent past the shared
// ledger's hold on the installation (githubapp.Client.ReadPastHold): the installation the ledger
// holds is one that spent its budget, and its reading is the one that says so. A secondary limit
// GitHub answered the installation's token with is the one hold the reading obeys (held).
func (r *rateReading) read(ctx context.Context, installation int64, reading *githubrate.Reading) (core, graphql githubrate.Bucket, err error) {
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
	reading.CoreWindows, reading.GraphQLWindows, reading.GraphQLPoints, reading.GraphQLPointsBound = r.client.RateSnapshot(installation)
	core.Own, graphql.Own = githubrate.OwnOf(reading.CoreWindows), githubrate.OwnOf(reading.GraphQLWindows)
	if at := r.clock.Now(); !at.Before(core.Reset) || !at.Before(graphql.Reset) {
		return core, graphql, errors.New("a counter reset before its own-call snapshot; the reading spans two rate windows")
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
