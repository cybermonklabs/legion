package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"runtime"

	"strconv"
	"strings"

	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchbody/lineending"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/roles"

	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/pglisten"
)

var ProjectKeyPattern = regexp.MustCompile(contracts.ProjectKeyPattern)

// projectKeyProblem is every route's refusal of a value that is not a project key: the field it
// came in and the rule, worded once in contracts (PROJECT_KEY_RULE) so the dispatch command and
// the server say the same thing.
func ProjectKeyProblem(field, value string) string {
	return fmt.Sprintf("%s %q is not a project key: %s", field, value, contracts.ProjectKeyRule)
}

// ServiceTokenVerifier verifies a Kubernetes pod's projected service-account token against the
// issuer its iss names among those Dispatch trusts, and answers the name DISPATCH_OIDC_ISSUER gives
// that issuer, empty for its one bare issuer URL, with the token's claims, decoding the verified
// payload into each of into as well. *oidc.VerifierSet is the one Dispatch serves with: until a
// token's issuer is discovered its VerifyClaims fails with an error matching
// oidc.ErrIssuerUnavailable.
type ServiceTokenVerifier interface {
	VerifyClaims(ctx context.Context, raw string, into ...any) (issuer string, claims oidc.Claims, err error)
}

// AgentPublisher is what a person's targeted message is queued through when no store of the
// listener's holds its session (queueForUnknownSession, message_queue_publish.go): the bus client
// (*bus.Client) where the deployment has NATS, and an AgentPublishRecorder in a test process that
// has none.
type AgentPublisher interface {
	// PublishReportingDuplicateWithin publishes the envelope and returns once the stream has
	// acknowledged it, reporting whether the stream already held it. ctx bounds the whole publish,
	// and a publish whose ctx has ended sends nothing.
	PublishReportingDuplicateWithin(context.Context, contracts.Envelope) (bool, error)
}

// WriteDestinationResolver reads destinations for stored events without publishing them. It asks
// Envoy within the context that envoy returns, and the database within ctx.
// It can return partial destinations with an error.
type WriteDestinationResolver func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error)

// Deps are the API's application dependencies. A module's new field goes in its part, in
// deps_<module>.go.
type Deps struct {
	ProcessRoles roles.Set

	Store    *store.Store
	Identity identity.Identity
	// IdentityCache is the process's identity cache: the personal tokens this server resolves are
	// kept there (personalTokenActor), and the revoke and the scope change of one drop it there
	// once they commit, as Identity keeps and drops each sign-in's in the same cache where the
	// process shares it (cmd/dispatch's requestIdentityFor). Nil keeps nothing.
	IdentityCache *identity.Cache
	AgentTokens   *auth.SharedAgentTokens
	// Origins is the server's web origins, canonical first (text.ServerOrigins of DepsInput's
	// ServerURL, ServedOrigins and FormerOrigins): a dashboard URL of any of them that a text or a
	// request writes is read as the reference its page names.
	Origins text.Origins
	Docs    docs.API
	// WhoamiOrigins is the server's origins as GET /api/v1/whoami names them: the router's one
	// origin table's list (routes: hostOrigins.origins), the list GET /auth/whoami names, so the
	// dispatch command reads the list the page reads and the API keeps no copy of the settings it
	// is built from. nil, where neither list is set or no router built the API, names none.
	WhoamiOrigins       []string
	PushPublicKey       string
	PushEndpointOrigins []string
	PushCanonicalOrigin string   `json:"-" dispatch:"private"`
	PushFormerOrigins   []string `json:"-" dispatch:"private"`
	// ReferenceReadGate wraps each single read a read of several records runs
	// (GET /api/v2/reference-reads, referenceReadsMux), outside that read's mount and layers: the
	// gate the router holds every /api/v1 path to before its mux runs (routes: gateAPIV1Member,
	// beside endAPIV1), so a member is refused as its single read sent alone is - once /api/v1 has
	// ended, 410 API_V1_ENDED. The router sets it as it registers the API; nil, as a test that
	// mounts the API with no router leaves it, wraps nothing.
	ReferenceReadGate func(http.Handler) http.Handler
	Routes            []Route
	Reads             func(name string) Read
	BoundHandlers     map[HandlerKey]http.HandlerFunc
	// Embedder embeds a search request's query for meaning search (LEGION-549), and its Identity
	// is the only one search compares queries with (INFRA-393); nil means Dispatch has no
	// embedder, and search answers keyword-only on every request, always setting
	// SearchResponse.Degraded.
	Embedder embed.Embedder
	// RewriteDefine is a person's Rewrite and Define (rewrite_define.go); nil is
	// a deployment that sets no model group for them (cmd/dispatch:
	// DISPATCH_REWRITE_DEFINE_MODEL_*), whose Rewrite and Define routes answer 503.
	RewriteDefine *RewriteDefine
	// TestModels are the models a request may name in its Dispatch-Test-Model header in place of
	// Rewrite's and Define's own model (test_model.go; cmd/dispatch: DISPATCH_TEST_MODELS), each
	// with its share of its deployment's pacer. Only a server with TestHooksEnabled reads the
	// header; nil names none.
	TestModels               map[string]reviewer.Model
	Envoy                    *envoy.Client
	Events                   *events.Broker
	ResolveWriteDestinations WriteDestinationResolver
	// Files holds uploaded files' bytes outside Postgres (cmd/dispatch: DISPATCH_FILE_STORE_BUCKET);
	// nil keeps them in each version's row, and a row that still holds bytes is served from the
	// row either way (files.BackfillRows moves them).
	Files files.Store
	// LargeFileStorage is the place the deployment keeps files larger than an upload may be
	// (cmd/dispatch: DISPATCH_LARGE_FILE_STORAGE); the refusal of such an upload names it
	// (uploadTooLarge). Empty is a deployment that names none.
	LargeFileStorage string
	TestHooksEnabled bool
	// SafeDeleteHooks are the test switches shared with the document service.
	SafeDeleteHooks *safedeletehooks.Switches
	// BeforeDeliveryCommit is what a test process runs inside the transaction of every write
	// that makes a delivery, after its write batch and before its commit, with the kind and the
	// id of the post it writes; its error rolls that write back. nil, which every deployment
	// leaves it, runs nothing; only a test process sets it (cmd/dispatch:
	// DISPATCH_TEST_DELIVERY_COMMIT, under the test hooks), so an end-to-end run can hold a
	// write open at that point and kill the process there, or end it in a rollback. register
	// wires it into the server's own seam (server.beforeDeliveryCommit), which a test of this
	// package sets directly and with the transaction beside it.
	BeforeDeliveryCommit func(ctx context.Context, postKind, postID string) error
	// Notices is the process's one shared LISTEN connection (the pglisten.Hub cmd/dispatch
	// builds), the one a message create's and a Retry's wait for the relay's outcome hears on: the
	// relay's settle notice (dispatch_delivery_settled) for the attempt it waits on, and the hub's
	// redial, after which a notice sent while it had no connection is read again. Its handlers are
	// registered before the hub runs. Nil is a server that hears none.
	Notices *pglisten.Hub
	// CredentialCheck is how often a document socket and a live socket resolve their caller again
	// (whileCallerResolves), each closing at the first check that refuses the caller. The check
	// reads the identity cache (IdentityCache) and a broker token's kept answer
	// (ciphertoken.Verifier.LiveKeptUntil), so a check inside an entry's life costs no statement
	// and no introspection. How soon a revoked credential's sockets close at
	// defaultCredentialCheck is said there for a broker token, and at defaultSocketCheckBound for a
	// sign-in and a personal token.
	CredentialCheck time.Duration
	// RouteRosterTTL replaces how long a stored listener answer serves issue reads and agents
	// lists (routeRosterTTL, issue_route_status.go). Zero keeps five seconds; only a test process
	// sets another (cmd/dispatch: DISPATCH_TEST_ROUTE_ROSTER_TTL, under the test hooks), so a row
	// that reads two processes inside one answer's life needs no timing window.
	RouteRosterTTL time.Duration
	// ListenerTakeoverWindow replaces how long a sender keeps trying a listener that is being
	// replaced (listenerTakeoverWindow, envoy_resolve.go). Zero keeps twelve seconds; a
	// deployment leaves it zero, and only a test process sets another (cmd/dispatch:
	// DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW, under the test hooks), so a send to a session that
	// is gone settles without sleeping the production window.
	ListenerTakeoverWindow time.Duration
	// DefineBound replaces how long one Define may run (DefineBound, definitions.go). Zero keeps
	// 150 seconds; a deployment leaves it zero, and only a test process sets a shorter one
	// (cmd/dispatch: DISPATCH_TEST_DEFINE_BOUND, under the test hooks), so a browser row whose
	// Define the database holds sees Dispatch end it without sleeping the production bound.
	DefineBound time.Duration
	AdviceBound time.Duration
	// HorizonStallAfter and HorizonWarnEvery replace how long a pending event-horizon
	// observation waits before the process logs its stall warning, and how often each of that
	// Horizon's three warnings repeats - the stall warning while the stall stands, the
	// failed-observation warning and the failed-persist warning (events.Horizon.SetStallWarning).
	// Zero keeps the horizon's own five and thirty seconds; a deployment leaves both zero, and
	// only a test process sets another (cmd/dispatch: DISPATCH_TEST_HORIZON_STALL_AFTER and
	// DISPATCH_TEST_HORIZON_WARN_EVERY, under the test hooks), so a test whose wait keys on the
	// stall warning sees it inside its own patience.
	HorizonStallAfter time.Duration
	HorizonWarnEvery  time.Duration
	HorizonClock      clock.Clock
	// LiveSocketAge is how long a GET /ws/live socket lives before it closes with 4001 (max age),
	// drawn as it opens. Nil draws it uniformly from [contracts.LiveSocketMinAge,
	// contracts.LiveSocketMaxAge), so the sockets a deploy opened together do not all end
	// together; a test returns a fixed age.
	LiveSocketAge func() time.Duration
	// LiveSocketClock is what a GET /ws/live socket's read deadlines run on: the pong deadline, two
	// heartbeats after the page's last pong, the wait for the page's close frame once the socket
	// sent its own (liveSocketCloseWait), and the drain's wait for the rest of a frame past the read
	// limit, liveSocketCloseWait too, which takes the pong deadline's place (endReads). Nil is
	// clock.Real(), as a deployment leaves it; only a test sets another, a clocktest fake on which
	// no page's reads end until the test moves it there. It is not Clock, so a test that moves the
	// server's clock through its credential checks or to a socket's age ends no read with it.
	LiveSocketClock clock.Clock
	// LiveSocketPingClock is what a GET /ws/live socket's heartbeat runs on: the ping, and the
	// heartbeat frame beside it, its writer sends every defaultStreamHeartbeat, arming each next
	// one once the one before it is written (clock.Ticker). Nil is clock.Real(), as a deployment
	// leaves it; only a test sets another, a clocktest fake it moves a heartbeat at a time. It is
	// neither Clock nor LiveSocketClock, so a test that holds a socket's reads or moves the
	// server's clock still has its sockets pinged on the wall clock.
	LiveSocketPingClock clock.Clock
	// GoingStreamPollClock is what an open going stream's poll runs on: the wait of goingStreamPoll
	// between two reads of the record for the frames its run stored since the last
	// (streamGoingAnswer). Nil is clock.Real(), as a deployment leaves it; only a test sets
	// another, a clocktest fake it moves to each poll a stream has armed. It is not Clock, so a
	// test that holds the server's clock, as the going routes' rig does, still has its streams
	// poll on the wall clock.
	GoingStreamPollClock clock.Clock
	// BodyDrainClock is what a drain of a request's body reads its deadline from: the read
	// deadline it sets on the connection is bodyDrainLimit past this clock's now as the drain
	// begins (readFor), and the connection judges it on the wall clock. Nil is clock.Real(), as a
	// deployment leaves it; only a test sets another, a clocktest fake that stands at the moment
	// the test judges the deadline from. It is not Clock, so a test whose server's clock stands at
	// a fixed date still has each drain bounded bodyDrainLimit past the wall clock's now.
	BodyDrainClock clock.Clock
	// PollClock is what the server's polls and the retries of its background reads wait on: the
	// event feed head's waits and the bound they run to (eventFeedHead), and the delivery hub's
	// waits before it reads its change cursor or takes its feed again (intake, seedEvents). The
	// event stream relay's waits run on the relay's own clock
	// (eventStreamRelay.clock). Nil is clock.Real(), as a deployment leaves it; only a test sets
	// another, a clocktest fake it moves to each wait armed on it. It is not Clock, so a test that
	// holds the server's clock still, as many of this package's do, still has these waits end on
	// the wall clock.
	PollClock clock.Clock
	// ListenerRosterUncached is for end-to-end test processes only: every read of the listener's
	// session list (route_status on an issue read, GET /api/v1/agents and GET /api/v2/agents) asks
	// the listener rather than reading the stored answer every process shares (the route_roster
	// row), so a test that changes the listener's sessions sees the change at its next read. A
	// deployment leaves it false.
	ListenerRosterUncached bool
	// Metrics is the process's registry, which register adds the API's own gauges and counters
	// to; nil adds none, as this package's tests run.
	Metrics *metrics.Registry
	// Shares is the process's ledger of each caller's database time (accesslog.Shares), which
	// every access line this package writes charges: the table's routes (routeHandler), the
	// document socket and the live socket. Nil charges nothing, as this package's tests run.
	Shares *accesslog.Shares
	// DashboardEntry is the entry chunk (`/assets/index-*.js`) of the dashboard build this process
	// serves, "" when it serves none; GET /api/v1/dashboard/builds answers it as serving, and GET
	// /api/v2/dashboard-builds marks the build whose entry it is as serving.
	DashboardEntry string
	// BuildCommit is the legion commit this process was built from, which cmd/dispatch holds in
	// its own `buildCommit` and the image build stamps (docker/Dockerfile's LEGION_COMMIT). It
	// is hashed into every list validator (listETag), so two builds never answer one ETag for
	// two bodies; a build nothing stamped - every `go test` binary, a devbox `go run` - leaves
	// it empty, which is one identity for every such build and is why a deploy is what it is
	// for rather than a key anything depends on being unique.
	BuildCommit string
	// DashboardAssets is the store of the files every dashboard build published, its source maps
	// among them, which GET /api/v2/source-maps/{file} reads (getSourceMap). routes.BuildAppContext
	// adapts the router's asset store to it; nil, as in the Go test rigs that build no store,
	// answers every map 404.
	DashboardAssets DashboardAssets
	// Clock is the clock these timers of this package run on: the check on which a socket
	// resolves its caller again (whileCallerResolves), a live socket's age (serveLiveSocket), the
	// delivery hub's moments and its one timer, which wakes its worker for a view's recompute, a
	// window's expiry or the freshness verdict's crossing (register's hubClockOf), the bound on
	// listRouteRoster's read of the listener's session list (routeRosterTimeout, or
	// rosterCache.timeout where a test sets one), the budget of a broadcast's resolution of its
	// recipients (resolveBroadcastSessions, broadcastResolveAllowance), the listener client's
	// window, the related-item check's allowance (relatedBounds), an agent view's wait for its
	// replay (agentStreamReplayTimeout), its re-arm
	// of the session (agentStreamWatchInterval) and its retry after a failed relay call
	// (agentStreamRetry), a going run's window and its stream's deadline (startGoingRun,
	// streamGoingAnswer), the since read's wait (sinceHorizon), the bounded closure read's start,
	// budget and context bound (inClosureRead), a failed feed's retry (endEventsAfterFailure), a
	// test-hook call's timeout and its poll (testHookFanout.call), the moment each agent-state
	// cutoff is judged against (parseAgentStateCutoff refuses a cutoff that stands more than
	// agentStateCutoffSkew ahead of this clock's reading) and the time each access-log line records
	// (accesslog.HandlerOn), which a test hands AnswersLatency's clock too. A test that hands the
	// server a fake standing at another moment than the wall clock therefore sends its marks from
	// that fake. This clock also runs the keyed run bound (IdempotencyRunLimit), the claim,
	// settlement and release bookkeeping bounds (claimRequestKey, settleRequestKey,
	// releaseRequestKey), the ticker for lease renewals (keyedLeaseRenewal, renewRequestKeyLease),
	// and the slow-write hook's delay (slowedByTestHook). It runs the related-item check's meaning
	// deadline (relatedMeaningAllowance) and cross-project grace (crossProjectGrace), its record
	// and retry bounds (relatedRecordTimeout, relatedRecordRetryTimeout), the bound on embedQuery
	// (searchEmbedTimeout), a hedged search's hedge and its keyword read's deadline
	// (runHedgedMeaningSearch), and the near-copy gate and record bounds (duplicateGate,
	// nearCopyRecordTimeout). Every bound this package puts on a listener lookup runs on it, as
	// the listener client's own window does. The deploy routes (POST /api/v1/deploys and POST
	// /api/v2/deploys) judge a deploy's deployed_at, and stamp a deploy that names none, at
	// Clock's now (recordDeploy, which both call), and each route that takes an
	// agent-state cutoff - a Clear, a read mark or a dismissal mark: the agent-state write and an
	// agent mark under /api/v2, the Inbox's read and dismissal, a thread's read mark, and the
	// /api/v2 thread and Inbox marks - judges it against Clock's now plus agentStateCutoffSkew
	// (parseAgentStateCutoff). A Define use (recordDefineUse) and a Rewrite request's
	// writing_check_events row (recordWritingCheck) are dated at Clock's now, whose UTC day a
	// reader of those records counts them on. GET /api/v1/merge-window/repos/{owner}/{name}/tail
	// makes its plan at Clock's now, which the window's bounds on its reads of GitHub and of the
	// queue are judged from (delivery.ReadWindowTail). The delivery timeline, measures and pipeline
	// reads and the Legion board (getDeliveryTimeline, getDeliveryMeasures, getDeliveryPipeline and
	// getLegionBoard, at /api/v1 and /api/v2) answer the computed_at of Clock's now, the pipeline
	// the at of that now where the request names none and the board its facts as of it, as the
	// delivery hub computing the same bodies does. Nil, which every deployment leaves it, is
	// clock.Real(), for a server Register builds and for one built directly alike
	// (server.clock); a test passes a clocktest.Fake and moves it.
	Clock clock.Clock
	// Telemetry reads the event store's views: the Legion board's numbers (cmd/dispatch:
	// DISPATCH_CLICKHOUSE_READ_USER beside DISPATCH_CLICKHOUSE_URL; telemetry.NewReader). Nil, a
	// deployment with no ClickHouse or no read user, shows current state alone and says "telemetry
	// not configured" where the numbers would be (telemetryStatusOf).
	Telemetry *telemetry.Reader
	// Logger is where the server writes the lines it writes through log: each request's access-log
	// line and the one debug line of a request its client closed (accesslog.HandlerOn), and every
	// line of each route, loop and helper that calls
	// log, since a function that writes one line there writes all of its lines there. Nil means
	// each of them goes to the handler slog.Default() has when the line is written, as every
	// deployment runs; a line of any other function of the package, which writes through slog
	// itself, goes there whatever Logger is. A test that reads the server's lines passes one of its
	// own, so it runs beside the others.
	Logger           *slog.Logger
	ChecksDeps       `dispatch:"private"`
	IssuesDeps       `dispatch:"private"`
	DeploysDeps      `dispatch:"private"`
	DocumentsDeps    `dispatch:"private"`
	SearchDeps       `dispatch:"private"`
	GoingDeps        `dispatch:"private"`
	GithubDeps       `dispatch:"private"`
	ArchitectureDeps `dispatch:"private"`
	DeliveryDeps     `dispatch:"private"`
	IdentityDeps     `dispatch:"private"`
	AgentsDeps       `dispatch:"private"`
	PostsDeps        `dispatch:"private"`
	ProjectsDeps     `dispatch:"private"`
	GraphDeps        `dispatch:"private"`
}

// defaultStreamHeartbeat is how often a live socket pings its page and sends it a heartbeat frame;
// the page's pong deadline is two of them (serveLiveSocket). It is not how often a socket resolves
// its caller again, which is Deps.CredentialCheck.
const DefaultStreamHeartbeat = 15 * time.Second

// server holds the construction fields used by named composite literals and one embedded state
// value for each handler concern. New fields belong to the state file for their concern, so
// independent work does not converge on this declaration.
type Server struct {
	Deps Deps `json:"-" dispatch:"private"`
	// telemetry is Deps.Telemetry, the reads of the event store's views, nil where the deployment
	// configures none; each read takes a Scope of one project for one caller (telemetryScope).
	Telemetry *telemetry.Reader `json:"-" dispatch:"private"`
	// lifetime bounds every live socket and the loops that serve them: it is the process's own
	// context, cancelled when the server is shutting down, so a deploy closes each live socket
	// with 1012, ending every subscription it carries, and http.Server.Shutdown is not held for
	// its whole budget by a connection that never goes idle. The delivery hub and the event
	// stream relay run on it. It bounds no delivery: a send a request leaves running (a
	// broadcast's recipients) finishes across the signal, and the wait Register returns holds
	// shutdown for it (detached). Register sets it from its lifetime parameter and refuses a nil one, since nothing would
	// ever end the work it bounds; a test passes its own t.Context(). A server a test builds
	// directly has none unless the test sets it (directServer sets context.Background()).
	Lifetime context.Context `json:"-" dispatch:"private"`
	// rosters is how this process reads and refreshes the stored listener answer every process's
	// issue reads judge routes against and agents lists list (issue_route_status.go). Only
	// register gives it non-zero TTLs.
	Rosters RosterCache `json:"-" dispatch:"private"`
	// listAnswers keeps what the comment list and the activity feed last answered, under the ETag
	// each answers with, so a warm read of either writes bytes instead of making them again
	// (list_answers.go). Every server register mounts has one; a server a test builds directly
	// (directServer) has none, and every method of the cache takes a nil one, which keeps
	// nothing.
	ListAnswers               *ListAnswerCache `json:"-" dispatch:"private"`
	ServerRouteState          `dispatch:"private"`
	ServerSearchState         `dispatch:"private"`
	ServerReadWorkersState    `dispatch:"private"`
	ServerSourceMapsState     `dispatch:"private"`
	ServerDeliveryState       `dispatch:"private"`
	ServerDeliveryCommitState `dispatch:"private"`
	ServerCommentsState       `dispatch:"private"`
	ServerEventState          `dispatch:"private"`
	ServerLiveState           `dispatch:"private"`
	ServerWriteState          `dispatch:"private"`
	ServerPrioritiesState     `dispatch:"private"`
	ServerNoticeState         `dispatch:"private"`
	ServerResultsState        `dispatch:"private"`
	ServerQuestionsState      `dispatch:"private"`
	ServerAuthState           `dispatch:"private"`
	ServerIssueMapsState      `dispatch:"private"`
	ServerBroadcastState      `dispatch:"private"`
	ServerGitHubState         `dispatch:"private"`
	ServerDocumentsState      `dispatch:"private"`
	ServerAgentsState         `dispatch:"private"`
	ServerGoingState          `dispatch:"private"`
	ServerIssueListState      `dispatch:"private"`
	ServerSessionsState       `dispatch:"private"`
}

// queryer is the pgx surface shared by *store.Pool and pgx.Tx, so one loader
// serves both the plain-read and in-transaction paths. A loader that reads
// several statements at once queues them in one batch on it (loadArtifactDetails,
// loadAskDetails) rather than spending a round trip on each.
type Queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
}

// detachedFrom is ctx for work a request hands to the server's background work (detached.Go),
// which runs on past the request: the request's values without its cancellation
// (context.WithoutCancel), and without its access-log line (accesslog.Detached), so the work's
// statements and waits for a connection add nothing to the request's db_ms, db_calls and
// db_wait_ms, whether they run before its line is written or after. None of that work notes a
// caller or a search on the line (accesslog.Note, accesslog.NoteSearch), so the mask takes
// nothing else from it.
func DetachedFrom(ctx context.Context) context.Context {
	return accesslog.Detached(context.WithoutCancel(ctx))
}

// goReadWorker counts a read worker for a test that joins it. Production leaves readWorkers nil
// and starts the same goroutine without a counter.
func (s *Server) GoReadWorker(work func()) {
	if workers := s.ReadWorkers; workers != nil {
		workers.Go(work)
		return
	}
	go work()
}

const MeaningSearchLimit = 4
const SearchBusyRetryAfterSeconds = 1

// meaningSlotWait is how long an interactive search waits in line for a meaning slot before it
// answers by keywords alone (runSearch). A slot is held for the query's embedding and the meaning
// statement, which can run to searchStatementBound (15 s), so a short wait seldom outlasts a held
// search; what it buys is that a slot given back within it goes to the searches that waited, in
// the order they came (semaphore.Weighted is first in, first out), rather than to whichever retry
// arrives first. Two seconds keeps the worst wait a small part of the bound, and the keyword read
// that follows a wait that ran out keeps the bound of its own. A server waits it unless a test
// set server.slotWait (meaningSlotWaitBound).
const MeaningSlotWait = 2 * time.Second

// meaningSlotWaitBound is how long an interactive search waits in line for a meaning slot:
// whatever the server was built with, else meaningSlotWait. Only a test sets the field, so a row
// that does not mean to race the wait is not a race against 2 s of wall clock.
func (s *Server) MeaningSlotWaitBound() time.Duration {
	return cmp.Or(s.SlotWait, MeaningSlotWait)
}

// meaningSlots bounds concurrent query embeddings and meaning statements. An interactive search
// waits up to meaningSlotWaitBound for a shared slot, and searches by keywords alone when none
// came free (runKeywordBusy). A search of the present whose kinds run no meaning arm takes a
// shared slot if one is free, and with none answers by its keyword statement (runSearch). The
// question answerer waits for a shared slot within its deadline. Related checks also need one of
// the relatedWork places, so those checks cannot occupy the final shared slot.
type meaningSlots struct {
	shared      *semaphore.Weighted
	relatedWork *semaphore.Weighted
}

// meaningSearchSlots is the process's one meaningSlots, which every route and direct server
// caller shares; the first call makes it.
func (s *Server) MeaningSearchSlots() meaningSlots {
	s.MeaningSlotsOnce.Do(func() {
		s.MeaningSlots = meaningSlots{
			shared:      semaphore.NewWeighted(MeaningSearchLimit),
			relatedWork: semaphore.NewWeighted(MeaningSearchLimit - 1),
		}
	})
	return s.MeaningSlots
}

// errMeaningSlotsBusy is waitInteractive's answer when no shared slot came free within its wait
// while the search's own context still ran.
var errMeaningSlotsBusy = errors.New("no meaning-search slot came free within the wait")

// tryInteractive takes a shared slot for an interactive search if one is free now.
func (s meaningSlots) tryInteractive() bool {
	return s.shared.TryAcquire(1)
}

// waitInteractive waits in line up to wait (meaningSlotWaitBound) for a shared slot, for an
// interactive search that found none free (tryInteractive). It answers nil with the slot held,
// errMeaningSlotsBusy with none held when the wait ran out, or the context's own error, with none
// held, when ctx ended first.
func (s meaningSlots) waitInteractive(ctx context.Context, wait time.Duration) error {
	bounded, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if err := s.shared.Acquire(bounded, 1); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errMeaningSlotsBusy
	}
	return nil
}

// searchBusyError is the refusal of a search that found no meaning slot and whose keyword read
// found nothing either: 503 SEARCH_BUSY with Retry-After, so a caller that asks again knows how
// long the server wants it to wait, and no reader takes the empty keyword page for "nothing
// matches". The message says what happened and what the answer means, and asks for no retry: a
// refusal that tells every caller to try again multiplies the load that caused it.
func searchBusyError() *ApiError {
	refusal := Errorf(apicode.SearchBusy,
		"every meaning-search slot was held, so the meaning half of this search never ran, and a search by keywords alone found nothing: its result is unknown, and this is not an empty result")
	refusal.RetryAfter = SearchBusyRetryAfterSeconds
	return refusal
}

// waitForAnswerer gives the question answerer a shared slot within its own deadline.
func (s meaningSlots) waitForAnswerer(ctx context.Context) error {
	return s.shared.Acquire(ctx, 1)
}

// release returns a shared slot held by the caller.
func (s meaningSlots) release() {
	s.shared.Release(1)
}

// errMeaningSlotWait distinguishes a related read that never took a slot from a read
// that started and failed or ran out of time.
var errMeaningSlotWait = errors.New("wait for a meaning-search slot")

// relatedMeaningSlot is a single goroutine's hold on the two places a related read needs.
// The caller can defer release once, then release and take again between reads.
type relatedMeaningSlot struct {
	slots meaningSlots
	held  bool
}

// take reserves a related place and a shared slot unless the hold already has both.
// If the context ends before both are available, take leaves neither held.
func (h *relatedMeaningSlot) take(ctx context.Context) error {
	if h.held {
		return nil
	}
	if err := h.slots.relatedWork.Acquire(ctx, 1); err != nil {
		return fmt.Errorf("%w: %w", errMeaningSlotWait, err)
	}
	if err := h.slots.shared.Acquire(ctx, 1); err != nil {
		h.slots.relatedWork.Release(1)
		return fmt.Errorf("%w: %w", errMeaningSlotWait, err)
	}
	h.held = true
	return nil
}

// release gives back the place and the slot the hold has, if it has them.
func (h *relatedMeaningSlot) release() {
	if !h.held {
		return
	}
	h.held = false
	h.slots.release()
	h.slots.relatedWork.Release(1)
}

// liveSocketPattern is the path of the live socket, which register mounts beside the table: the
// route whose request line reads the page's build off the query (accesslog.LiveSocketRoute).
const LiveSocketPattern = accesslog.LiveSocketRoute

// GitHubCaller is the caller kind of every call to GitHub a row of the route table makes
// (githubrate.WithCaller), which the rate reading and the GitHub series on /metrics count the
// process's own calls by, unless a narrower kind tags the call: the results read's (ResultsCaller).
const GitHubCaller = "api"

// errCredentialExpired is the cause whileCallerResolves cancels a socket's context with once the
// credential its upgrade carried has expired (identity.ErrCredentialExpired). ygo reads CloseCode
// off the cause and sends the document socket's peer that close frame, and the live socket reads
// the cause itself (liveSocket.write).
var ErrCredentialExpired error = credentialExpired{}

// credentialExpired is that cause's type: an error whose CloseCode ygo sends.
type credentialExpired struct{}

func (credentialExpired) Error() string {
	return "the credential this socket was opened with has expired; the page opens it again with a fresh one"
}

// CloseCode is the close frame ygo sends the document socket's peer: the document socket's code
// for a socket whose admission no longer stands, on which the provider reconnects and the
// reconnect is admitted again (contracts.DocumentAdmissionRevokedCloseCode).
func (credentialExpired) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}

// signInLogin is the person the request's sign-in resolves to (Identity.Login): the sign-in
// cookie, or under DISPATCH_IDENTITY=iap the request's IAP assertion. It reads no Authorization
// header. With no identity configured it is 500 IDENTITY_ERROR. It is the one read of a sign-in
// that the API's caller (optionalActor) and the document socket's credential check
// (documentSocketStillResolves) make, and it is a span of the request's time on
// authentication under the browser credential it reads (authTime): inside a caller's own span it
// adds nothing, and on a check's request, which carries none, it times nothing. It names the
// credential before it refuses a server with no identity, so that upgrade's time is observed too.
// It repeats TimeSignIn's span rather than calling it, which names the credential and calls Login
// on one Identity it is given.
func (s *Server) SignInLogin(r *http.Request) (string, error) {
	timed := AuthTimeOf(r.Context())
	timed.Start()
	defer timed.Stop()
	timed.Name(CredentialSignIn, s.Deps.Identity, r)
	if s.Deps.Identity == nil {
		return "", Errorf(apicode.IdentityError, "identity service unavailable")
	}
	return s.Deps.Identity.Login(r)
}

// apiError is a refusal a handler returns rather than writes: its code, which carries the name
// and the status each version answers it with, and its message. writeHandlerError writes it for
// the version of the request it answers.
type ApiError struct {
	Code           apicode.Code `json:"-" dispatch:"private"`
	Message        string       `json:"-" dispatch:"private"`
	statusOverride int          // ANSWER_NOT_KEPT uses the original answer's status.
	// retryAfter is the Retry-After the answer carries, in whole seconds, and 0 for an answer
	// that carries none. Only a refusal that knows when the caller may come back sets it, as
	// brokerTokenActor's 503 PROOF_STORE_UNAVAILABLE does with 1. writeHandlerError writes the
	// header.
	RetryAfter int `json:"-" dispatch:"private"`
	// scope is the OAuth scope a missing-scope refusal names, and is empty for every other
	// refusal. Only missingScopeError sets it; writeHandlerError writes the challenge header
	// from it, so a refusal a handler returns as an error is the same answer refuseMissingScope
	// writes directly.
	scope string
}

func (e *ApiError) Error() string { return e.Message }

// statusFor is the status e answers r with, in the version r's route serves.
func (e *ApiError) StatusFor(r *http.Request) int {
	_, status, _ := CodePair(RequestAPIVersion(r), e.Code)
	return status
}

func Errorf(code apicode.Code, format string, args ...any) *ApiError {
	return &ApiError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// parseQueryInt reads one query parameter as an integer within [min, max]. present is false
// when the caller did not supply the parameter at all; a parameter repeated, not an integer, or
// outside the bound is present with valid false. issue_page.go's parseIssuePage and search.go's
// handler each format their own code and message around a false valid, since the two routes
// disagree on them.
func ParseQueryInt(query url.Values, field string, min, max int) (value int, present, valid bool) {
	values, ok := query[field]
	if !ok {
		return 0, false, false
	}
	parsed, err := strconv.Atoi(values[0])
	if len(values) != 1 || err != nil || parsed < min || parsed > max {
		return 0, true, false
	}
	return parsed, true, true
}

// parseQueryBool reads one query parameter as true or false, as parseQueryInt reads one as an
// integer: present is false when the request carried no value the route reads, and a value that
// is neither "true" nor "false" is present with valid false, so each route writes its own code
// and message around it. Four handlers read such a parameter, in three ways: search's
// ?keywords_only= (GET /api/v1/search and GET /api/v1/search/results), the ?keywords_only= of GET
// /api/v1/projects/{key}/related, the ?planned_or_rated= of GET /api/v1/projects/{key}/plans, and
// the /api/v1 document lists' ?include_deleted= (includeDeletedQuery). Every reading is carried
// here rather than one being changed to match another: trim cuts the value's surrounding
// whitespace before it is read, which search does and the related, plans and document-list routes
// do not; readFirst reads the parameter as url.Values.Get does - the first value, however many
// were sent, and a blank one as no value at all - which the related and plans routes do where
// search and the document-list routes refuse a repeated or a blank one.
func ParseQueryBool(query url.Values, field string, trim, readFirst bool) (value, present, valid bool) {
	values, ok := query[field]
	if !ok {
		return false, false, false
	}
	first := values[0]
	if trim {
		first = strings.TrimSpace(first)
	}
	if readFirst {
		if first == "" {
			return false, false, false
		}
	} else if len(values) != 1 {
		return false, true, false
	}
	switch first {
	case "false":
		return false, true, true
	case "true":
		return true, true, true
	}
	return false, true, false
}

func (s *Server) OptionalActor(r *http.Request) (model.Actor, bool, error) {
	if caller, ok := r.Context().Value(ResolvedCallerKey{}).(ResolvedCaller); ok {
		return caller.Actor, caller.Human, caller.Err
	}
	timed := AuthTimeOf(r.Context())
	timed.Start()
	defer timed.Stop()
	presented, token := s.CredentialOf(r)
	timed.Name(presented, s.Deps.Identity, r)
	switch presented {
	case CredentialBrokerToken:
		return s.BrokerTokenActor(r)
	case credentialNoBearer:
		return model.Actor{}, false, Errorf(apicode.Unauthorized, "invalid bearer token")
	case credentialSharedToken:
		accesslog.Note(r.Context(), accesslog.KindSharedToken, "")
		// A credential that holds no scope, not the absence of one: the deployment's one
		// shared token is nobody's, so it acts as no person.
		return model.Actor{Credential: scopelessCredential}, false, nil
	case CredentialServiceToken:
		return s.serviceTokenActor(r, token)
	case credentialPersonalToken:
		actor, err := s.personalTokenActor(r.Context(), token)
		if err != nil {
			return model.Actor{}, false, err
		}
		if actor.Owner == nil {
			return model.Actor{}, false, Errorf(apicode.Unauthorized, "invalid bearer token")
		}
		var tokenID string
		if actor.Credential != nil {
			tokenID = actor.Credential.TokenID
		}
		accesslog.NoteToken(r.Context(), accesslog.KindToken, *actor.Owner, tokenID)
		return actor, false, nil
	}
	// What is left is credentialSignIn: no Authorization header, or a blank one.
	login, err := s.SignInLogin(r)
	if err != nil {
		return model.Actor{}, false, err
	}
	accesslog.Note(r.Context(), accesslog.KindUser, login)
	// A person at a browser is the person, so their cookie holds every scope and names no agent
	// that acted for them. The cookie proved the login, so the actor is Proven.
	return model.Actor{Kind: "user", ID: login, Credential: personCredential, Proven: true}, true, nil
}

// credentialKind is the credential a request presents, as credentialOf names it.
type credentialKind int

const (
	// credentialSignIn is a request with no Authorization header, or a blank one, whose caller is
	// whoever the deployment's sign-in (Deps.Identity) reads it as, or nobody.
	CredentialSignIn credentialKind = iota
	// credentialBrokerToken is an access token the secrets broker issued, under the DPoP scheme.
	CredentialBrokerToken
	// credentialNoBearer is an Authorization header Dispatch reads no token from: a scheme other
	// than Bearer and DPoP, or either with no token. No credential matches it.
	credentialNoBearer
	// credentialSharedToken is the deployment's shared agent token (DISPATCH_AGENT_TOKEN).
	credentialSharedToken
	// credentialServiceToken is a bearer shaped as a JWT, where Dispatch verifies service-account
	// tokens (Deps.OIDC).
	CredentialServiceToken
	// credentialPersonalToken is every other bearer, which only a personal token can be
	// (personalTokenActor).
	credentialPersonalToken
)

// credentialOf names the credential r presents, with the bearer token it carries where
// optionalActor reads one, in the order optionalActor resolves them. It is the one place that
// order is written: optionalActor resolves a request by it, and the read-only gate resolves a
// personal token before the route does by it too (resolvePersonalToken), so the two cannot
// disagree about which request presents one. It reads r's Authorization header and compares its
// bearer with the shared token's values (auth.MatchesSharedAgentToken, which logs a value on its
// way out), and asks no store, no sign-in and no verifier.
func (s *Server) CredentialOf(r *http.Request) (credentialKind, string) {
	if _, presented := ciphertoken.Presented(r); presented {
		return CredentialBrokerToken, ""
	}
	token, present := auth.BearerToken(r)
	switch {
	case !present:
		return CredentialSignIn, ""
	case token == "":
		return credentialNoBearer, ""
	case auth.MatchesSharedAgentToken(r, token, s.Deps.AgentTokens):
		return credentialSharedToken, ""
	case s.Deps.OIDC != nil && oidc.LooksLikeJWT(token):
		return CredentialServiceToken, token
	}
	return credentialPersonalToken, token
}

// The three credentials every request of their kind shares. Each is a fact of the deployment
// rather than of one request — a browser's cookie holds every scope (model.Scopes: person,
// approve, p0, settings and issue-create), the shared agent token holds none, and a verified
// service-account token of the one bare issuer URL holds none with ServiceAccount set — and the
// cookie's is on the dashboard's hottest path, so allocating any of them per request would be
// waste. Nothing writes a Credential or appends to its Scopes: Holds reads, actScopes copies the
// slice header onto the act it records, and tokenScopes builds a set of its own.
var (
	scopelessCredential      = &model.Credential{}
	serviceAccountCredential = &model.Credential{ServiceAccount: true}
	personCredential         = &model.Credential{Scopes: model.Scopes}
)

// serviceTokenClaims are the verified claims beyond oidc.Claims read from a Kubernetes projected
// service-account token to key its database-time charge: its jti, else the bound pod's uid
// under kubernetes.io.
type serviceTokenClaims struct {
	JTI        string `json:"jti"`
	Kubernetes struct {
		Pod struct {
			UID string `json:"uid"`
		} `json:"pod"`
	} `json:"kubernetes.io"`
}

// tokenID is the token's own key for database-time charging: its verified jti, else its bound
// pod's uid, or "" when the token carries neither.
func (c serviceTokenClaims) tokenID() string {
	return cmp.Or(strings.TrimSpace(c.JTI), strings.TrimSpace(c.Kubernetes.Pod.UID))
}

// verifyServiceToken verifies raw with verifier and reads its registered and Kubernetes projected
// token claims from the verified payload, with the name of the issuer that took it
// (ServiceTokenVerifier).
func verifyServiceToken(ctx context.Context, verifier ServiceTokenVerifier, raw string) (string, oidc.Claims, serviceTokenClaims, error) {
	var extra serviceTokenClaims
	issuer, claims, err := verifier.VerifyClaims(ctx, raw, &extra)
	if err != nil {
		return "", oidc.Claims{}, serviceTokenClaims{}, err
	}
	return issuer, claims, extra, nil
}

// serviceTokenActor authenticates a JWT-shaped bearer as a Kubernetes pod's
// projected service-account token. A rejected token is a 401 of its own: it
// never falls through to the personal-token lookup, so OIDC_TOKEN_INVALID tells
// an operator the token was verified and refused rather than simply unknown. A
// token the verifier could not judge because its issuer has not been discovered
// is a 503 OIDC_ISSUER_UNAVAILABLE, never a 401: the caller retries rather than
// reads its token as refused. While any service-account list has an entry, a verified token is
// accepted only on a route whose caller kind names the list that holds it (callerKindFacts.services).
// Dispatch records the actor's subject alone, so a named issuer's token must match a listed issuer
// and subject even when the lists are empty: two trusted clusters can run accounts of one name.
func (s *Server) serviceTokenActor(r *http.Request, token string) (model.Actor, bool, error) {
	issuer, claims, extra, err := verifyServiceToken(r.Context(), s.Deps.OIDC, token)
	if errors.Is(err, oidc.ErrIssuerUnavailable) {
		return model.Actor{}, false, Errorf(apicode.OIDCIssuerUnavailable,
			"the service-account token issuer cannot be reached; try again in a minute")
	}
	if err != nil {
		reason := oidc.Reason(err)
		// The class only. The error carries the token's own unverified iss and
		// aud, which an unauthenticated caller chooses: optionalActor runs
		// before any authorization, so logging them lets anyone write what they
		// like into the operator's log on every request.
		slog.Warn("dispatch: service-account token rejected", "reason", reason)
		return model.Actor{}, false, Errorf(apicode.OIDCTokenInvalid,
			"service-account token rejected (%s)", reason)
	}
	accesslog.NoteToken(r.Context(), accesslog.KindService, serviceCaller(issuer, claims.Subject), extra.tokenID())
	if !servesServiceToken(MountedServiceList(r.Context()), s.ServiceSubjectLists(), issuer, claims.Subject) {
		return model.Actor{}, false, ErrServiceTokenOffItsRoute
	}
	// A credential that holds no scope, not the absence of one: a pod's projected token proves a
	// workload and no person, so it acts as nobody.
	credential := serviceAccountCredential
	if issuer != "" {
		credential = &model.Credential{ServiceAccount: true, ServiceAccountIssuer: issuer}
	}
	return model.Actor{Service: &claims.Subject, Credential: credential}, false, nil
}

func MountedServiceList(ctx context.Context) ServiceList {
	route, mounted := mountedRoute(ctx)
	if !mounted {
		return serviceListNone
	}
	return CallerKindFactsOf(route.Caller.Kind).Services
}

// serviceCaller is the caller the access-log line names for a verified service-account token: its
// subject, after the name of its issuer and a slash where DISPATCH_OIDC_ISSUER names its issuers,
// so two trusted clusters' service accounts of one name are two callers on the line.
func serviceCaller(issuer, subject string) string {
	if issuer == "" {
		return subject
	}
	return issuer + "/" + subject
}

func (s *Server) RecordedActor(r *http.Request, caller model.Actor, present bool, supplied *model.Actor) (model.Actor, error) {
	actor, noted, err := s.ResolveRecordedActor(r, caller, present, supplied)
	if err == nil {
		NoteActorSession(r, noted, supplied)
	}
	return actor, err
}

func NoteActorSession(r *http.Request, noted string, supplied *model.Actor) {
	if noted == "" {
		return
	}
	accesslog.Note(r.Context(), accesslog.KindSession, noted)
	if named := bodySession(supplied); named != "" {
		accesslog.NoteActingSession(r.Context(), named)
	}
}

func (s *Server) ResolveRecordedActor(r *http.Request, caller model.Actor, present bool, supplied *model.Actor) (model.Actor, string, error) {
	if present {
		return caller.Recorded(), "", nil
	}
	actor, noted, err := s.ResolveBearerSession(r, caller, supplied)
	if err != nil {
		return model.Actor{}, "", err
	}
	return actor.Recorded(), noted, nil
}

// credentialProvesSession is whether the request's credential proved a session of its own - a
// broker-issued token, which the broker binds to one session - rather than a caller that must
// name its session in the body.
func CredentialProvesSession(authenticated model.Actor) bool {
	return authenticated.Kind == "session" && authenticated.ID != ""
}

// actorNamesWriter is whether a request body names a writer at all: an actor carrying a kind or
// an id, either of which is the caller saying who writes. A body that names neither leaves the
// writer to the credential.
func ActorNamesWriter(supplied *model.Actor) bool {
	return supplied != nil && (strings.TrimSpace(supplied.ID) != "" || strings.TrimSpace(supplied.Kind) != "")
}

// actScopes is the scopes an act records of credential: the ones of model.Scopes, which an act's
// reader may ask about (ActorAct.Holds; DISPATCH_SCOPES and ActorActSchema in @legion/contracts).
// An act records the credential's whole set, so the act of a personal token that holds p0 records
// p0, though no reader of a recorded act asks for it: they ask for approve alone.
// legion-status, which a Legion daemon's own broker token holds and holds alone, proves that token
// for the records a daemon writes of an issue, its step records, its plans, its role holders and
// the step_session of its own project's handoffs (isIssueDaemon). It is not a grant an act
// carries, so such a credential's act records no scope.
// No credential holds it beside another
// scope (model.Credential), so every other credential's scopes are recorded whole, with no copy.
func actScopes(credential *model.Credential) []string {
	if credential.Holds(model.ScopeLegionStatus) {
		return nil
	}
	return credential.Scopes
}

// bearerSessionActor resolves the acting session for a bearer caller: the caller names its own
// session in the request body, and what the token itself proved — a personal token's owner, a
// service token's verified subject — stays attached for attribution. Neither is ever taken from
// the body, which a caller controls. The session is the caller the access-log line names, since
// it is the one a reader of the log is looking for; the token's own proof is already noted.
//
// A credential that proved a session of its own — a broker-issued token, which the broker binds
// to one session — decides it instead, so such a caller need not name itself at all. A body
// actor is then only an agreement: one that names the same session is taken, for its Origin,
// which nothing else carries; one that names any other writer is 403 ACTOR_SESSION_MISMATCH,
// rather than silently recording the write as a session the caller merely asked for. The refusal
// names no session ID: it points the caller at whoami, which names the session the credential
// proved. Every credential that proves no session — a cookie, a personal token, a Kubernetes
// service-account token — is held to the person rule (RefuseSessionOfAnotherPerson) before it
// names a session. A delegated token's line names, and its time is charged to, the session that
// acts for its subject (BrokerTokenActor), while the actor it resolves stays that subject. It
// notes that session on the request's access-log line, so call it only where its answer becomes
// the request's actor: a probe whose answer may be discarded calls ResolveBearerSession, which
// decides alone and notes nothing, and notes the session it returns on the branch that proceeds
// as it.
func (s *Server) BearerSessionActor(r *http.Request, authenticated model.Actor, supplied *model.Actor) (model.Actor, error) {
	actor, noted, err := s.ResolveBearerSession(r, authenticated, supplied)
	if err == nil {
		NoteActorSession(r, noted, supplied)
	}
	return actor, err
}

func (s *Server) ResolveBearerSession(r *http.Request, authenticated model.Actor, supplied *model.Actor) (model.Actor, string, error) {
	// The origin of the body's actor is free text a reader is shown, so it is stored with line
	// feeds alone (pmdoc.LineFeeds), as every free text a write stores is, on both branches below.
	// The id is left as sent: it names the writer.
	supplied = actorWithOriginLineFeeds(supplied)
	if CredentialProvesSession(authenticated) {
		// A body that names no writer at all leaves the session to the credential; one that names
		// anything else than that same session is the mismatch.
		named := ActorNamesWriter(supplied)
		if named && (supplied.Kind != "session" || strings.TrimSpace(supplied.ID) != authenticated.ID) {
			return model.Actor{}, "", Errorf(apicode.ActorSessionMismatch,
				"this request's credential acts for a session of its own, and its actor names another writer; GET /api/v1/whoami names the credential's session")
		}
		// Recorded: the actor a handler writes and compares carries no credential, as a stored
		// actor decoded from JSON carries none (model.Actor.Recorded). It keeps the Proven mark
		// brokerTokenActor set, with or without an owner, since the credential, not the body,
		// named this session.
		actor := authenticated.Recorded()
		if supplied != nil {
			actor.Origin = supplied.Origin
		}
		// The credential itself proved this session, and for a token the broker scoped to a
		// person it proved whose session it is too (brokerTokenActor sets Owner from the token
		// and never from a body). That pair is what R14 calls "a session the server itself
		// proved theirs", and the store ties the two with an alias_of tuple on the next write
		// (graphstore.aliases). The act names the session the credential proved, exactly as
		// actingPerson names the agent that acted for a person, and is SessionProven for the same
		// reason actingPerson's is: the credential, not the request, named that session. The
		// actor's kind and id are left as they were, so every stored author, every event and
		// every reader keeps the shape it has.
		//
		// A delegated token's actor already carries the daemon session that acted for the
		// subject as its proven act (brokerTokenActor), which this self-act must not replace:
		// graphstore.provedOwner gives that proven subject the same owner alias.
		//
		// A session named in a request body earns none of this: the branch below, which every
		// credential that proves no session of its own takes, records the session the caller
		// asked for, no act and no Proven mark, because an actor that merely claims a session
		// proves nothing about whose it is (R14).
		if actor.Act == nil && actor.Owner != nil && *actor.Owner != "" && authenticated.Credential != nil &&
			authenticated.Credential.Session == authenticated.ID {
			actor.Act = &model.ActorAct{
				Session:       authenticated.ID,
				SessionProven: true,
				Scopes:        actScopes(authenticated.Credential),
			}
		}
		return actor, notedSession(actor.ID, authenticated.Credential), nil
	}
	if supplied == nil || supplied.Kind != "session" || strings.TrimSpace(supplied.ID) == "" {
		return model.Actor{}, "", Errorf(apicode.ActorKind, "bearer callers require actor.kind session")
	}
	if err := s.RefuseSessionOfAnotherPerson(r.Context(), authenticated.Owner, supplied.ID); err != nil {
		return model.Actor{}, "", err
	}
	WarnOfALoneCR(r, "actor.id", supplied.ID)
	return model.Actor{
		Kind:    "session",
		ID:      supplied.ID,
		Origin:  supplied.Origin,
		Owner:   authenticated.Owner,
		Service: authenticated.Service,
	}, supplied.ID, nil
}

// refuseSessionOfAnotherPerson is the person rule for a session a request names rather than
// proves: a session acts for the person whose broker-issued token proved it last
// (access.SessionOfAnotherPerson), so a credential that names a person - a personal token, which
// names its owner, or a broker-issued token naming a session other than its own - may name a
// session a broker token proved last for that same person, from any of that person's machines, or
// one no broker token proved, and is refused a session one proved last for another person, 403
// ACTOR_SESSION_MISMATCH. person is the person the credential names, nil where it names none: the
// deployment's shared token and a service-account token name no person, so this rule cannot judge
// them and leaves them as they were. The refusal names neither the session nor its person; it
// points at whoami, which names the person the caller's own credential acts for.
func (s *Server) RefuseSessionOfAnotherPerson(ctx context.Context, person *string, session string) error {
	if person == nil || s.Deps.Store == nil {
		return nil
	}
	login, named := model.CanonicalLogin(*person), strings.TrimSpace(session)
	if login == "" || named == "" {
		return nil
	}
	another, err := access.SessionOfAnotherPerson(ctx, s.Deps.Store.Pool, named, login)
	if err != nil {
		return err
	}
	if another {
		return Errorf(apicode.ActorSessionMismatch,
			"the session this request names acts for another person, whose credential proved it; GET /api/v1/whoami names the person this request's credential acts for")
	}
	return nil
}

// pathSessionOfThePerson holds a session a route names in its path, one whose follow or
// subscription a credential holding the person scope changes for a session other than its own, to
// the person rule (refuseSessionOfAnotherPerson): acting is the person actingPerson answered, by
// canonical login. A browser's cookie names no session to act as and is not judged here. It
// answers false once it has written the refusal.
func (s *Server) pathSessionOfThePerson(w http.ResponseWriter, r *http.Request, acting model.Actor, session string) bool {
	if acting.Act == nil {
		return true
	}
	if err := s.RefuseSessionOfAnotherPerson(r.Context(), &acting.ID, session); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

// actorWithOriginLineFeeds is supplied, a body's actor, with each member of its origin written
// with line feeds alone (pmdoc.LineFeeds): supplied itself where no member holds a carriage
// return, else a copy, so the actor the body decoded is left as it was. The id stays as sent.
func actorWithOriginLineFeeds(supplied *model.Actor) *model.Actor {
	if supplied == nil || supplied.Origin == nil {
		return supplied
	}
	origin := supplied.Origin
	lined := *origin
	lined.Host, lined.Machine, lined.Cwd = lineending.ToLF(origin.Host), lineending.ToLF(origin.Machine), lineending.ToLF(origin.Cwd)
	lined.Tmux, lined.Pane, lined.SessionTitle = lineending.ToLF(origin.Tmux), lineending.ToLF(origin.Pane), lineending.ToLF(origin.SessionTitle)
	if lined == *origin {
		return supplied
	}
	// Copied to the heap only here: taking lined's address would move it there on every call.
	actor := *supplied
	actor.Origin = new(lined)
	return &actor
}

// writeAuthenticationError answers a caller that did not resolve: 401 NO_IDENTITY, or 503
// SIGNIN_UNAVAILABLE for a person whose lapsed confirmation the sign-in issuer could not renew,
// with the code and message identity.Refusal gives each, as identity.WriteError renders them;
// anything else as writeHandlerError does. Only identity's own sentinels reach identity.Refusal,
// so a service-account token's issuer outage (serviceTokenActor's OIDC_ISSUER_UNAVAILABLE) never
// reads as the sign-in issuer's.
func (s *Server) WriteAuthenticationError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, identity.ErrNoIdentity) || errors.Is(err, identity.ErrSignInUnavailable) {
		code, message := identity.Refusal(err)
		WriteError(w, r, code, message)
		return
	}
	s.WriteHandlerError(w, r, err)
}

func (s *Server) RequireActor(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	actor, err := s.RecordedActor(r, caller, human, supplied)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Actor{}, false
	}
	return actor, true
}

// decodeOptionalJSON decodes the request body into dst when the request carries one, so a route
// whose body is optional (a cookie caller sends none; a bearer names its session in `actor`)
// accepts both. It writes the decode error and returns false on a malformed body.
func (s *Server) DecodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.ContentLength == 0 {
		return true
	}
	if err := DecodeJSON(r, dst); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

// insufficientScopeChallenge is the WWW-Authenticate header RFC 6750 section 3.1 gives a refusal
// for a scope the credential does not hold. Both ways of writing that refusal go through it, so
// a caller cannot tell them apart by the challenge.
func insufficientScopeChallenge(scope string) string {
	return fmt.Sprintf("Bearer error=%q, scope=%q", "insufficient_scope", scope)
}

// refuseMissingScope answers 403 OAUTH_SCOPE_REQUIRED for one scope the request's credential
// does not hold, under the challenge RFC 6750 section 3.1 gives that refusal. writeError sets no
// header, so the header goes on here and the body through it, which keeps the refusal the same
// shape as every other.
func RefuseMissingScope(w http.ResponseWriter, r *http.Request, scope, message string) {
	w.Header().Set("WWW-Authenticate", insufficientScopeChallenge(scope))
	WriteError(w, r, apicode.OAuthScopeRequired, message)
}

// missingScopeError is refuseMissingScope as an error, for a check that cannot run at the gate
// because what it reads is known only once a row is loaded (recordAnswer's approval asks).
// writeHandlerError writes the challenge header from the error's scope, so such a refusal is the
// gate's own answer in every part a caller can see.
func MissingScopeError(scope, message string) *ApiError {
	return &ApiError{Code: apicode.OAuthScopeRequired, Message: message, scope: scope}
}

func (s *Server) RefuseLimitedToken(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	read := route.Read.Writes == ReadWritesNothingForAPI
	name := route.Method + " " + route.Pattern
	// A cut holds no answer on a route that refuses it, either socket's, nor on a read that holds no
	// history (asOfNoHistory). whoami and GET /api/v2/me (asOfCaller) name the cut, and a row of
	// kind answers answers at it. The reads of several records (asOfMemberReads) leave each single
	// read to answer that token.
	refusesACut := route.RefusesCut || (read && route.Read.AsOf == AsOfNoHistoryForAPI)
	noPastAnswer := "; " + name + " holds no past answer"
	introspection, resultsScope, approveOnly, deploysScope := route.CallerIntrospection, route.ResultsScope, route.ApproveOnly, route.DeploysScope
	createsCredential, refuseReadOnly := route.CreatesCredential, route.Read.RefuseReadOnly
	judge, publisherReads := route.Judge, route.PublisherReads
	delegationAdmitted := AdmitsDelegation(route.Policy(), route.Method)
	limitedTokenRefusal := func(r *http.Request) (code apicode.Code, message string, refused bool) {
		if !deploysScope && deploysOnlyRequest(r) {
			return apicode.DeploysOnlyToken, s.DeploysRefusal, true
		}
		if isDispatchJudge(r) && !judgeAdmits(judge, r) {
			return apicode.Unauthorized, "invalid bearer token", true
		}
		if legionPublisherRequest(r) && (readOnlyCredential(r.Context()) == nil || r.Method != http.MethodGet || !publisherReads || r.URL.RawPath != "") {
			return apicode.ReadOnlyToken, LegionPublisherReadRefusal, true
		}
		if introspection {
			return
		}
		if !resultsScope && resultsOnlyRequest(r) {
			return apicode.ResultsOnlyToken, s.ResultsRefusal, true
		}
		if !approveOnly && approveOnlyRequest(r) {
			return apicode.ApproveOnlyToken, s.ApproveRefusal, true
		}
		if delegatedRequest(r) && !delegationAdmitted {
			refusal := DelegationRefusal("this route is not a session read or a permitted text answer operation")
			return refusal.Code, refusal.Message, true
		}
		if createsCredential && signInApproveRequest(r) {
			return apicode.BrowserSignInRequired, CredentialNeedsBrowserRefusal, true
		}
		credential := readOnlyCredential(r.Context())
		switch {
		case credential == nil:
			return
		case refusesACut && !credential.Cut.IsZero():
			return apicode.AsOfTokenNotServed, "this token reads Dispatch as of " + CutText(credential.Cut) + noPastAnswer, true
		case !read || refuseReadOnly:
			return apicode.ReadOnlyToken, readOnlyRefusal, true
		}
		return
	}
	return func(w http.ResponseWriter, r *http.Request) {
		timed := AuthTimeOf(r.Context())
		timed.Start()
		r = s.ResolvePersonalToken(r)
		// Before any answer, so a refusal here or by any layer behind carries it too.
		w = NameTokenExpiry(w, r)
		code, message, refused := limitedTokenRefusal(r)
		timed.Stop()
		if refused {
			WriteError(w, r, code, message)
			return
		}
		next(w, r)
	}
}

// The broker verifies the service name before this gate. A session name or an
// HTTP header cannot give a caller the Legion publisher's permission.
func legionPublisherRequest(r *http.Request) bool {
	actor, ok := resolvedActor(r.Context())
	return ok && LegionPublisher(actor)
}

func LegionPublisher(actor model.Actor) bool {
	return actor.Service != nil && *actor.Service == "legion-full-suite-publisher"
}

const LegionPublisherReadRefusal = "this credential reads only Legion merge-bot staging records"

func signInApproveRequest(r *http.Request) bool {
	credential := ResolvedCredential(r.Context())
	return credential != nil && credential.SignInApprove
}

// credentialNeedsBrowserRefusal is the message of the refusal shared by the whole-route gate
// (refuseLimitedToken) and the state gate (writeCredentialNeedsBrowser).
const CredentialNeedsBrowserRefusal = "this request presents a box sign-in token with approve; sign in to Dispatch in a browser to use this credential route"

func resultsOnlyRequest(r *http.Request) bool {
	credential := ResolvedCredential(r.Context())
	return credential != nil && credential.ResultsOnly
}

func deploysOnlyRequest(r *http.Request) bool {
	credential := ResolvedCredential(r.Context())
	return credential != nil && credential.DeploysOnly
}

// readOnlyRefusal is the message of every 403 READ_ONLY_TOKEN refuseLimitedToken answers: one
// text that names no route, since the read class is the table's own and a refusal that listed it
// would be stale the day a row joins it.
const readOnlyRefusal = "this request's credential is a read-only token, which may call only the GET routes Dispatch classes as reads: nothing ran"

// socketRoute is a socket as refuseLimitedToken reads it: it holds no past answer to serve at a cut.
func SocketRoute(pattern string) ApiRoute {
	return ApiRoute{RouteRow: RouteRow{Method: http.MethodGet, Pattern: pattern, RefusesCut: true}}
}

// cutText is a cut (model.Credential.Cut) as Dispatch writes it, in the answers of GET
// /api/v1/whoami and GET /api/v2/me and in the refusal of a token that carries a cut: RFC 3339 in
// UTC, with every fractional digit it has.
func CutText(cut time.Time) string {
	return cut.UTC().Format(time.RFC3339Nano)
}

// resolvePersonalToken is r with its personal token resolved through optionalActor and carried on
// its context (resolvedCallerKey), its refusal included, where nothing has decided r's caller yet,
// the server has a store, and r presents a personal token as optionalActor reads it
// (credentialOf); any other r is answered as it is. optionalActor answers a later call with what
// this carried, so the token is looked up once a request, as a DPoP proof is presented once. A
// server with no store holds no personal token, so it resolves none here, and a row that takes no
// credential answers as it did before the gate rather than reach for a store it lacks.
//
// It resolves no other credential, though optionalActor would resolve any: none other can be
// read-only and undecided here, and resolving one would change the rows that take no credential
// (GET /api/v1, GET /api/v1/schema/blocks, GET /api/v2, GET /api/v2/block-schema), which never
// resolve their caller. A sign-in is read from the store, and some sign-ins record their person
// (Deps.Identity); the shared token and a service-account token name their caller on the
// access-log line, and the second is verified.
func (s *Server) ResolvePersonalToken(r *http.Request) *http.Request {
	if _, decided := r.Context().Value(ResolvedCallerKey{}).(ResolvedCaller); decided || s.Deps.Store == nil {
		return r
	}
	if presented, _ := s.CredentialOf(r); presented != credentialPersonalToken {
		return r
	}
	return s.WithResolvedCaller(r)
}

// withResolvedCaller is r carrying its caller as optionalActor resolves it, its refusal included
// (resolvedCallerKey): optionalActor answers a later call with what this carried, and every layer
// behind and the handler read that result.
func (s *Server) WithResolvedCaller(r *http.Request) *http.Request {
	actor, human, err := s.OptionalActor(r)
	return r.WithContext(context.WithValue(r.Context(), ResolvedCallerKey{}, ResolvedCaller{Actor: actor, Human: human, Err: err}))
}

// asOfParameter is the query parameter that asks a read for what existed at a past time.
const AsOfParameter = "as_of"

func (s *Server) ActingPerson(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	actor, ok := s.ActingPersonWithCredential(w, r)
	actor.Credential = nil // Writers record a person, not the credential used to resolve them.
	return actor, ok
}

func (s *Server) ActingPersonWithCredential(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	if !actor.Credential.Holds(model.ScopePerson) {
		RefuseMissingScope(w, r, model.ScopePerson, fmt.Sprintf(
			"this request's credential does not hold the %s scope, which this route requires", model.ScopePerson))
		return model.Actor{}, false
	}
	return s.actingPersonOf(w, r, actor)
}

// PersonLogin is the person a credential acts for, as actingPerson records them: the cookie
// caller's own login, else the owner the credential names, in canonical form
// (model.CanonicalLogin); false for a credential that does not hold the person scope.
func PersonLogin(actor model.Actor) (string, bool) {
	if !actor.Credential.Holds(model.ScopePerson) {
		return "", false
	}
	person := actor.ID
	if actor.Owner != nil {
		person = *actor.Owner
	}
	return model.CanonicalLogin(person), true
}

func (s *Server) actingPersonOf(w http.ResponseWriter, r *http.Request, actor model.Actor) (model.Actor, bool) {
	session := actor.Credential.Session
	if actor.Credential.TokenID != "" || session != "" {
		sent := RequestSessionSent(r)
		WarnOfALoneCR(r, "session", sent)
		named := strings.TrimSpace(sent)
		if named != "" {
			if session != "" && named != session {
				WriteError(w, r, apicode.ActorSessionMismatch,
					"this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session")
				return model.Actor{}, false
			}
			if session == "" {
				person, _ := PersonLogin(actor)
				if err := s.RefuseSessionOfAnotherPerson(r.Context(), &person, named); err != nil {
					s.WriteHandlerError(w, r, err)
					return model.Actor{}, false
				}
			}
			accesslog.NoteActingSession(r.Context(), named)
			session = named
		}
	}
	personWithCredential := personActor(actor, session)
	if GoingMutation(r.Context()) != nil && actor.Act != nil && actor.Act.Agent == model.ActAgentCommandBar {
		personWithCredential.Act = actor.Act
	}
	personWithCredential.Credential = actor.Credential
	return personWithCredential, true
}

// personActor is the actor of the person caller's credential acts for, as actingPerson answers
// it: the cookie caller's own login, else the owner the credential names, in its canonical form,
// with an act naming the credential that acted where that credential names an agent (a personal
// token, or a broker-issued token's session), session the session the act records. The credential
// holds the person scope, so it is not nil.
func personActor(caller model.Actor, session string) model.Actor {
	credential := caller.Credential
	person := caller.ID
	if caller.Owner != nil {
		person = *caller.Owner
	}
	var act *model.ActorAct
	if credential.TokenID != "" || credential.Session != "" {
		act = &model.ActorAct{
			Session: session,
			// Only the session the credential itself proved; one a personal token's `?session=`
			// names is the caller's word.
			SessionProven: session != "" && session == credential.Session,
			TokenID:       credential.TokenID,
			TokenName:     credential.TokenName,
			Scopes:        actScopes(credential),
		}
	}
	// Proven: every credential that holds the person scope proves its person - the cookie its
	// login, a personal or broker-issued token the owner it names.
	return model.Actor{Kind: "user", ID: model.CanonicalLogin(person), Act: act, Proven: true}
}

func (s *Server) ActSessionFromBody(w http.ResponseWriter, r *http.Request, actor model.Actor, supplied *model.Actor) (model.Actor, bool) {
	WarnLoneCRActSession(r, actor, supplied)
	named := bodySession(supplied)
	if actor.Act == nil || named == "" {
		return actor, true
	}
	if actor.Act.Session != "" && actor.Act.Session != named {
		WriteError(w, r, apicode.ActorSessionMismatch,
			"this request acts for a session of its own, and its actor names another session; GET /api/v1/whoami names the session its credential proved, and otherwise its session parameter names it")
		return model.Actor{}, false
	}
	if !s.NoteBodyActingSession(w, r, actor, supplied) {
		return model.Actor{}, false
	}
	// A copy, so a handler holding the actor actingPerson answered keeps the act it was given.
	act := *actor.Act
	act.SessionProven = act.SessionProven && act.Session == named
	act.Session = named
	actor.Act = &act
	return actor, true
}

func (s *Server) NoteBodyActingSession(w http.ResponseWriter, r *http.Request, actor model.Actor, supplied *model.Actor) bool {
	named := bodySession(supplied)
	if actor.Act != nil && named != "" && (actor.Act.Session == "" || actor.Act.Session == named) {
		if actor.Act.Session == "" {
			if err := s.RefuseSessionOfAnotherPerson(r.Context(), &actor.ID, named); err != nil {
				s.WriteHandlerError(w, r, err)
				return false
			}
		}
		accesslog.NoteActingSession(r.Context(), named)
	}
	return true
}

func bodySession(supplied *model.Actor) string {
	if supplied == nil || supplied.Kind != "session" {
		return ""
	}
	return strings.TrimSpace(supplied.ID)
}

// warnLoneCRActSession warns of a lone CR in the body's session id when actor records an act.
// It reads the raw id before any trim. The v2 ask state route also calls it before a no-op
// comparison can bypass actSessionFromBody.
func WarnLoneCRActSession(r *http.Request, actor model.Actor, supplied *model.Actor) {
	if actor.Act != nil && supplied != nil && supplied.Kind == "session" {
		WarnOfALoneCR(r, "actor.id", supplied.ID)
	}
}

func (s *Server) CallerHoldsScope(r *http.Request, scope string) bool {
	actor, _, ok := AdmittedCallerOf(r)
	return ok && actor.Credential.Holds(scope)
}

// capExceededError names how far a text field is over its cap so one trim lands:
// "<field> is N characters over the M-character limit (L/M)". Lengths are UTF-16 units
// (text.Units16).
func CapExceededError(field string, length, limit int) *ApiError {
	return Errorf(apicode.CapExceeded,
		"%s is %d characters over the %d-character limit (%d/%d)", field, length-limit, limit, length, limit)
}

// countExceededError is capExceededError for item counts (options, labels), under the code of the
// field it counts.
func CountExceededError(code apicode.Code, field string, count, limit int) *ApiError {
	return Errorf(code,
		"%s is %d over the %d-item limit (%d/%d)", field, count-limit, limit, count, limit)
}

// blockBoundError is what a route answers an itemblocks.Check with: nil where the body broke no
// rule, else the refusal the typed error words, under the code that rule is refused by. A bound
// broken (itemblocks.CapExceeded names the block, itemblocks.CountExceeded the count) carries
// CAP_EXCEEDED, the code every cap refusal carries; a body holding an ask block
// (itemblocks.DecisionBlock) carries DECISION_BLOCK_IN_BODY, since what it is refused for is
// what it holds rather than how long it is. Every route that checks a body calls this one
// helper, so a route added later cannot word the same refusal differently.
func BlockBoundError(err error) *ApiError {
	if err == nil {
		return nil
	}
	var decision *itemblocks.DecisionBlock
	if errors.As(err, &decision) {
		return Errorf(apicode.DecisionBlockInBody, "%s", err)
	}
	return Errorf(apicode.CapExceeded, "%s", err)
}

// The reasons a route's DecisionBlockExempt gives for leaving an ask block in its body unrefused.
// The ask writes are left alone by one decision: the same card is drawn for an ask block written
// in an ask's question, an option's label, an answer's text or a resolution's reason, and none of
// those writes is refused, because an ask already reaches a person, so a block inside one is ugly
// rather than silent; because that wording is held by the ask's own check (validateAskWording,
// asks.go) and not by the body bound the rule sits beside; and because refusing a person's answer
// text would stop the person answering the ask, which the rule exists to keep possible. Each
// /api/v2 route of the same writes is left alone for its /api/v1 route's reason.
const (
	AskExemption = "an ask's question and options are held by validateAskWording, and an ask block in an ask is left alone, as an ask's own wording is"
)

func CapExceeded(w http.ResponseWriter, r *http.Request, field string, length, limit int) {
	err := CapExceededError(field, length, limit)
	WriteError(w, r, err.Code, err.Message)
}

// requireUUIDPath rejects a `{id}` path value that is no id with 400 code, the kind's
// <KIND>_ID_INPUT, before it reaches a uuid column (where pgx would surface it as a 500). kind
// names the id in the message: "ask", "comment", "message", and the kinds idPathProblem words as
// whole uuids.
//
// The value it reads is the one the prefix layer left (resolveIDPrefixes): an id written as a
// unique prefix is already the whole id by the time this runs, and what reaches here is an id
// nothing carries or a value that is no id at all. So the refusal states the rule a caller can
// act on - a whole uuid, or a prefix of it long enough to name one item - rather than telling
// them to write the whole id, which is no longer what the route needs.
//
// A value uuid.Parse reads in one of its other spellings reaches here already rewritten to the
// canonical one: the prefix layer canonicalizes the {id} of every route that takes one
// (canonicalizeUUIDPath), so this parse only decides whether the value is an id at all.
func RequireUUIDPath(w http.ResponseWriter, r *http.Request, kind string, code apicode.Code) bool {
	if _, err := uuid.Parse(r.PathValue("id")); err != nil {
		WriteError(w, r, code, IdPathProblem(kind))
		return false
	}
	return true
}

// idPathProblem is how a route refuses a path id that names nothing, worded once so every route
// that reads one says the same thing. An ask's, a comment's and a message's id is resolved from
// a prefix before a handler sees it (routeDecl.ID), so their rule is a whole uuid or a prefix of
// one long enough to name a single item. A handoff's and a thread's is not, so theirs is the
// whole uuid it has always been.
func IdPathProblem(kind string) string {
	switch kind {
	case "ask", "comment", "message":
		return kind + " id must be a whole uuid or a unique prefix of 8 characters or more"
	}
	return kind + " id must be a full uuid"
}

// maxJSONRequestBytes is the most bytes of a JSON body a route reads when its body has no limit of
// its own (routeRow.BodyLimit): the contract's bound, contracts.JSONRequestMaxBytes, which the dashboard
// holds a write of a priority's text within, as the int64 http.MaxBytesReader takes.
const MaxJSONRequestBytes int64 = contracts.JSONRequestMaxBytes

type MaxBytesDiscarder struct{}

func (MaxBytesDiscarder) Header() http.Header             { return nil }
func (MaxBytesDiscarder) Write(value []byte) (int, error) { return len(value), nil }
func (MaxBytesDiscarder) WriteHeader(int)                 {}

// actorInput is the body of every route whose only input is who acts.
type ActorInput struct {
	Actor *model.Actor `json:"actor"`
}

func DecodeJSON(r *http.Request, value any) error {
	return DecodeJSONWithin(r, value, MaxJSONRequestBytes, ErrJSONTooLarge)
}

// decodeJSONWithin is decodeJSON for a route whose body has a limit of its own (routeRow.BodyLimit): a body
// past limit bytes is tooLarge, the 413 that route answers one with.
func DecodeJSONWithin(r *http.Request, value any, limit int64, tooLarge *ApiError) error {
	body, err := ReadJSONBody(r, value, limit, tooLarge)
	if err != nil {
		return err
	}
	LogUndeclaredMembers(r, value, body)
	return nil
}

// decodeJSONBody is decodeJSON for a route that reads its body's bytes again for what the decoded
// value cannot say, such as whether a member was there at all (replaceFieldsRefusal); it answers
// them.
func DecodeJSONBody(r *http.Request, value any) ([]byte, error) {
	body, err := ReadJSONBody(r, value, MaxJSONRequestBytes, ErrJSONTooLarge)
	if err != nil {
		return nil, err
	}
	LogUndeclaredMembers(r, value, body)
	return body, nil
}

// decodeJSONTestHook is decodeJSON for a route this tree alone calls: the test hooks, mounted only
// under Deps.TestHooksEnabled. No page or command of another build reaches one, so a member the
// hook does not declare is a mistake in the test that sent it, and is refused by name rather than
// ignored.
func DecodeJSONTestHook(r *http.Request, value any) error {
	body, err := ReadJSONBody(r, value, MaxJSONRequestBytes, ErrJSONTooLarge)
	if err != nil {
		return err
	}
	return RefuseUndeclaredMembers(value, body)
}

// refuseUndeclaredMembers is decodeJSONTestHook's refusal on its own, for a test hook that reads
// its body itself and decodes it after: it answers the error naming the top-level members of body
// that value's type does not declare, and nil when it declares them all.
func RefuseUndeclaredMembers(value any, body []byte) error {
	if undeclared := UndeclaredMembers(value, body); len(undeclared) > 0 {
		return Errorf(apicode.InvalidJSON, "the hook does not take: %s", strings.Join(undeclared, ", "))
	}
	return nil
}

// readJSONBody decodes r's body, at most limit bytes of it, into value and returns the bytes it
// read, for the caller to judge the members value does not declare by. A body past limit is
// tooLarge, the 413 the route answers one with. Once readJSONBodyAllowingNUL has decoded and
// checked the body, an issue write's dependency list included, unstorableJSON refuses a U+0000
// in any string.
func ReadJSONBody(r *http.Request, value any, limit int64, tooLarge *ApiError) ([]byte, error) {
	body, err := ReadJSONBodyAllowingNUL(r, value, limit, tooLarge)
	if err != nil {
		return nil, err
	}
	if refusal := UnstorableJSON("", body); refusal != nil {
		return nil, refusal
	}
	return body, nil
}

// readJSONBodyAllowingNUL is readJSONBody without its refusal of U+0000, for the routes that
// check what their body carries as another route checks it, under that route's name for it: the
// markdown round trips of both versions (decodeRoundTrip at /api/v1, and at /api/v2 the decoder,
// since both rows' bodies say TextChecked), the inline one refusing its text's U+0000 as the
// upload refuses its content's (postMarkdownRoundTrip) and the file one its bytes' as the upload
// refuses its file part's (documentTextRefusal). Each of the four ignores a U+0000 in a member its
// body does not declare. A body that checks its own members (routing.JSONBodyValidator: an issue write's
// dependency list) checks them once its first JSON value decodes and before bytes after that value
// are refused, as the decode's own type faults are.
func ReadJSONBodyAllowingNUL(r *http.Request, value any, limit int64, tooLarge *ApiError) ([]byte, error) {
	if refusal := JsonContentTypeRefusal(r); refusal != nil {
		return nil, refusal
	}
	r.Body = http.MaxBytesReader(MaxBytesDiscarder{}, r.Body, limit)
	var read bytes.Buffer
	decoder := json.NewDecoder(io.TeeReader(r.Body, &read))
	if err := decoder.Decode(value); err != nil {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			return nil, tooLarge
		}
		if naming, ok := value.(routing.JSONFaultNamer); ok {
			err = naming.FirstJSONFault(read.Bytes(), err)
		}
		return nil, invalidJSONBody(err)
	}
	if checked, ok := value.(routing.JSONBodyValidator); ok {
		if err := checked.ValidateJSONBody(read.Bytes()); err != nil {
			return nil, err
		}
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			return nil, tooLarge
		}
		return nil, Errorf(apicode.InvalidJSON, "request body must contain one JSON value")
	}
	if err := CheckCommentAfterBody(r); err != nil {
		return nil, err
	}
	return read.Bytes(), nil
}

func invalidJSONBody(err error) error {
	return Errorf(apicode.InvalidJSON, "invalid JSON body: %v", err)
}

// WriteJSON writes body as the JSON response with the given status.
func WriteJSON(w http.ResponseWriter, status int, body any) {
	if writer, ok := w.(routing.JSONWriter); ok {
		writer.WriteJSON(status, body)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Warn("dispatch: write json failed", "error", err)
	}
}

// errorBody is the body of every refusal writeError answers, on every route.
type ErrorBody struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

// writeError is the error writer of both API versions: it answers code as the version the
// mount put on the request names it (requestAPIVersion), with its v1 name and status on a
// /api/v1 route and its v2 ones on a /api/v2 route. A code the version does not answer - the
// zero Code, a code of the other version alone, or AnswerNotKept, whose status is the call's
// (writeErrorAt) - is the server's own mistake, answered 500 INTERNAL with the site that wrote
// it logged (renderCode). So a v2-only code written on a /api/v1 route answers 500: a handler or
// helper both versions share must never return or write a v2-only code (one /api/v1 alone answers
// likewise on /api/v2); a refusal only /api/v2 gives is decided on a path only /api/v2 takes.
func WriteError(w http.ResponseWriter, r *http.Request, code apicode.Code, message string) {
	WriteVersionedError(w, RequestAPIVersion(r), code, 0, message)
}

// writeErrorAt is writeError for the code whose status is the call's (apicode.AnswerNotKept,
// the status of the first answer a keyed write could not keep): it answers that code at status,
// and any other code as writeError answers a code the version does not answer.
func writeErrorAt(w http.ResponseWriter, r *http.Request, code apicode.Code, status int, message string) {
	WriteVersionedError(w, RequestAPIVersion(r), code, status, message)
}

// writeVersionedError is writeError and writeErrorAt for a version given rather than read from a
// request, which the writer that refuses from inside a ResponseWriter needs: the drain holds
// no request, and the mount builds it with the route's version (drainingWriter.begin). status is
// the call's status for a code that takes one, and 0 for every other.
func WriteVersionedError(w http.ResponseWriter, version ApiVersion, code apicode.Code, status int, message string) {
	name, answered := renderCode(version, code, status)
	WriteJSON(w, answered, ErrorBody{Code: name, Error: message})
}

// refusalPair is the name and status the request's version answers code with, for a refusal
// whose body carries more than errorBody does (editPreconditionError, issueClaimedError and the
// like): the handler writes that body with this name and status, as writeError would write its
// own.
func RefusalPair(r *http.Request, code apicode.Code) (string, int) {
	return renderCode(RequestAPIVersion(r), code, 0)
}

// codePair is the name and status code answers with under version, and whether that version
// answers it at all. A code whose status is the call's answers with status 0 here.
func CodePair(version ApiVersion, code apicode.Code) (string, int, bool) {
	if version == ApiV2 {
		return code.Name(), code.Status(), code.InV2()
	}
	return code.V1Name(), code.V1Status(), code.InV1()
}

// renderCode is the name and status code answers with under version. callStatus is the status
// of a code that takes its status from the call, and 0 for any other. A code the version does
// not answer, or one given a status it does not take (or not given the one it does), renders as
// INTERNAL 500, and the site that wrote it - the first caller outside the writers - is logged,
// since only the server's own code can be at fault.
func renderCode(version ApiVersion, code apicode.Code, callStatus int) (string, int) {
	name, status, answers := CodePair(version, code)
	if code.StatusFromCall() {
		status = callStatus
	}
	if !answers || code.StatusFromCall() != (callStatus != 0) {
		slog.Error("dispatch: a refusal was written with a code its API version does not answer",
			"code", code.String(), "version", int(version), "call_status", callStatus, "site", refusalSite())
		name, status, _ = CodePair(version, apicode.InternalError)
	}
	return name, status
}

// refusalSite is the file and line of the first caller outside the error writers, for
// renderCode's log line.
func refusalSite() string {
	pcs := make([]uintptr, 16)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		switch frame.Function[strings.LastIndex(frame.Function, ".")+1:] {
		case "renderCode", "WriteVersionedError", "WriteError", "writeErrorAt", "RefusalPair", "WriteHandlerError":
		default:
			return frame.File + ":" + strconv.Itoa(frame.Line)
		}
		if !more {
			return "unknown"
		}
	}
}

func EncodeJSON(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode JSON: %w", err)
	}
	return data, nil
}

func (s *Server) AppendEvent(ctx context.Context, tx pgx.Tx, event model.Event) (model.Event, error) {
	return s.Deps.Events.Append(ctx, tx, event)
}

// appendCausingEvent is appendEvent for an event that causes a write of the node and tuple store
// made before it existed (graphstore.Uncaused): the event's append and the append of what that
// write stated under it, in one batch, the second naming the event's id as the id sequence left it
// (graphstore.LatestEvent). A route that writes as it goes pays one statement for the two, as
// it paid for the event alone.
func (s *Server) AppendCausingEvent(ctx context.Context, tx pgx.Tx, event model.Event, stated graphstore.Uncaused) (model.Event, error) {
	var appended model.Event
	err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if err := s.Deps.Events.QueueAppend(b, event, func(written model.Event) { appended = written }); err != nil {
			return err
		}
		graphstore.QueueCaused(b, stated, graphstore.LatestEvent)
		return nil
	})
	return appended, err
}

// publish hands each event to the broker and then the store of the display trees of the stored
// texts their payloads carry to the server's background work (storeEventDisplayTrees). ctx is the
// caller's own: a route's request context, which by here has committed and holds no connection of
// the pool, or a background writer's. A caller that publishes while its transaction is still open
// stores nothing, and loses no tree by it: such an event carries a text its own write already
// stored.
func (s *Server) Publish(ctx context.Context, committed ...model.Event) {
	for _, event := range committed {
		s.Deps.Events.Publish(event)
	}
	events.ObserveCommitted(ctx, committed...)
	s.StoreEventDisplayTrees(ctx, committed)
}

// clock is the clock the server's timers run on and the deploy routes and every route that judges
// an agent-state cutoff read their now from (Deps.Clock names each): Deps.Clock, clock.Real()
// where that is nil, for a server Register builds and for one built directly alike, so no server
// literal sets a clock.
// It is also the clock the server stamps the moments it dates itself with, rather than the
// database: a priority's acts (its create, its writes and its removal) and an issue's advances
// relation. A test that judges such a stamp sets Deps.Clock, through clocktest.WithNow where the
// server's timers must keep running on another clock, so its stamps and its timers read one clock,
// as they do in production.
func (s *Server) Clock() clock.Clock {
	if s.Deps.Clock != nil {
		return s.Deps.Clock
	}
	return clock.Real()
}

// log is the logger a line of the server is written to (Deps.Logger names which): Deps.Logger, or
// the default logger as it is now when that is nil, so a server built with none writes exactly
// where slog.Info would. It answers the logger rather than writing the line itself, so each line
// still names its own call site as its source. Nothing keeps its answer: whatever writes later on
// the server's behalf keeps Deps.Logger and calls this again at each line, since an answer kept
// would hold the default as it was when kept.
func (s *Server) Log() *slog.Logger {
	if s.Deps.Logger == nil {
		return slog.Default()
	}
	return s.Deps.Logger
}

// pollClock is what the server's polls and the retries of its background reads wait on
// (Deps.PollClock names each): Deps.PollClock, clock.Real() where that is nil.
func (s *Server) PollClock() clock.Clock {
	if s.Deps.PollClock != nil {
		return s.Deps.PollClock
	}
	return clock.Real()
}

// begin opens a transaction of the shared pool. Under a boundedTransaction context it sets
// Postgres's limits before it answers (limitToTransactionBound), so they hold from before the
// caller's first lock.
func (s *Server) Begin(ctx context.Context) (pgx.Tx, error) {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return nil, Errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	tx, err := s.Deps.Store.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	if err := limitToTransactionBound(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		return nil, fmt.Errorf("set the transaction's bound: %w", err)
	}
	return tx, nil
}

// readyPool is the pool a route reads through before it opens its transaction, with the
// refusal begin would make when there is no database.
func (s *Server) ReadyPool() (*store.Pool, error) {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return nil, Errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	return s.Deps.Store.Pool, nil
}

// lockIssue takes the issue's owner lock and returns its lifecycle status, closed or not. It is
// the lock requireOpenOwnerStatus takes, without the closed refusal, for the writes a closed
// issue still takes: a message, its deliveries and the agent's reply to one. The read is the
// statement after the lock, sent with it, so it sees a close the lock's previous holder
// committed while this one waited (store.LockOwnerAndRead).
func (s *Server) LockIssue(ctx context.Context, tx pgx.Tx, key string) (string, error) {
	status, _, err := IssueStatus(ctx, key, LockedOwnerRead(tx))
	return status, err
}

// issueStatusRead reads an issue's lifecycle status and whether it is open.
const issueStatusRead = `select status, closed_at is null from issues where key = $1`

// issueStatus is that read made through read: under the issue's owner lock for the check that
// decides (lockIssue, ownerStatus), and through the pool for the check a comment makes before
// its transaction opens, which reads exactly what the locked check will. It refuses nothing:
// each write that a closed issue refuses decides that from open. An issue ctx marks as one its
// request's caller does not read (hidesIssue) answers pgx.ErrNoRows, as a key no issue has, reading
// nothing.
func IssueStatus(ctx context.Context, key string, read OwnerRead) (string, bool, error) {
	if HidesIssue(ctx, key) {
		return "", false, pgx.ErrNoRows
	}
	var status string
	var open bool
	if err := read(ctx, store.IssueOwner(key), issueStatusRead, []any{key}, &status, &open); err != nil {
		return "", false, err
	}
	return status, open, nil
}

// closedWrite says, of one write that takes the owner's lock through ownerStatus, whether a
// closed issue takes it. A closed issue still takes a comment that is not a suggestion, a
// message, their deliveries and an agent's reply to one (takenWhenClosed); every other write that
// asks here -- an ask, a suggestion, an upload, a document edit and a named version (before the
// document service is called), a handoff, a review, an action on an existing comment -- is
// refusedWhenClosed. The writes that read the issue row for themselves never reach this and
// refuse on their own: a claim (issue_claim.go), a PATCH outside a closed issue's allow-list
// (issue_patch.go), a check result, which a closed issue takes for an after_merge or
// default_branch check (results.go), and a document rebuild with supplied markdown
// (artifact_rebuild.go), which the document service refuses with docs.ErrIssueClosed
// (docs/rebuild.go; writeHandlerError turns it into the same 409 ISSUE_CLOSED).
type closedWrite bool

const (
	TakenWhenClosed   closedWrite = false
	RefusedWhenClosed closedWrite = true
)

// errIssueClosed is the refusal of a write that a closed issue does not take.
var ErrIssueClosed error = Errorf(apicode.IssueClosed, "issue is closed")

// refuseClosed is the one place the writes that take the owner's lock through ownerStatus refuse
// a closed owner: the locked checks (requireOpenOwnerStatus, lockCommentOwner, lockedComment) and
// the pooled pre-check a comment with mentions and an upload make before their transaction opens
// (refuseOwnerBeforeResolving) all decide here. It is not every closed-issue refusal the API
// makes: closedWrite names the writes that decide for themselves. open is what the owner's row
// read (ownerStatus, issueStatus): an issue is open until it closed, and a project document
// always is.
func RefuseClosed(open bool, write closedWrite) error {
	if write == RefusedWhenClosed && !open {
		return ErrIssueClosed
	}
	return nil
}

// namedVersionDiff is the diff a named version's event carries: from the version before it to it.
// Either may be the version this transaction has just queued (ledger), which the table holds only
// once Commit has run its insert, so each is taken from the ledger when it is that version, and
// read from the table otherwise (transactionVersionMarkdown). A previous version that stores no
// markdown - the file a document was before an upload made it one (storeArtifact), whose
// converting upload names its version when it carries a summary - is read as the empty text, so
// the diff is the whole of the named version.
func (s *Server) NamedVersionDiff(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifactID string, version model.Version) (*string, error) {
	if !version.Named || version.Number < 2 {
		return nil, nil
	}
	previous, found, err := transactionVersionMarkdown(ctx, tx, ledger, artifactID, version.Number-1)
	if err != nil {
		return nil, fmt.Errorf("load previous artifact version: %w", err)
	}
	if !found {
		return nil, nil
	}
	current, found, err := transactionVersionMarkdown(ctx, tx, ledger, artifactID, version.Number)
	if err == nil && !found {
		err = pgx.ErrNoRows
	}
	if err != nil {
		return nil, fmt.Errorf("load current artifact version: %w", err)
	}
	diff := text.UnifiedDiff(previous, current)
	return &diff, nil
}

// transactionVersionMarkdown is the markdown of version number of artifactID as tx sees it once its
// queue has run: the ledger's, when it is the version this transaction queued
// (docs.Ledger.PendingVersionMarkdown), else the stored row's text (versions.Text), the empty text
// for a stored file version, which holds no markdown. False when neither holds it.
func transactionVersionMarkdown(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifactID string, number int) (string, bool, error) {
	if markdown, pending := ledger.PendingVersionMarkdown(artifactID, number); pending {
		return markdown, true, nil
	}
	stored, err := versions.Text(ctx, tx, artifactID, number)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return stored.Text, err == nil, err
}
