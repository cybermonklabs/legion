package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"regexp"

	"slices"
	"strings"

	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchbody/lineending"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/roles"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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
// listener's holds its session (QueueForUnknownSession, api/conversations/message_queue_publish.go): the bus client
// (*bus.Client) where the deployment has NATS, and in dispatchd-test, the testhooks build, an
// AgentPublishRecorder in a process that has none.
type AgentPublisher interface {
	// PublishSessionCopy publishes the envelope on subject, one of its session's own, under the
	// message id msgID, and returns once the stream has acknowledged it, reporting whether the
	// stream already held it. A copy that leaves less than native.OriginHeaderRoomBytes free under the
	// server's max payload is bus.ErrTooLarge. ctx bounds the whole publish, and a publish whose
	// ctx has ended sends nothing.
	PublishSessionCopy(ctx context.Context, subject string, envelope contracts.Envelope, msgID string) (duplicate bool, err error)
}

// WriteDestinationResolver reads destinations for stored events without publishing them. It asks
// Envoy within the context that envoy returns, and the database within ctx.
// It can return partial destinations with an error.
type WriteDestinationResolver func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error)

// ExperimentSettings gives Dispatch access to experiment records and controls reuse of Store reads.
// The MLflow record is null with a reason unless the URL, audience, account and name are set.
type ExperimentSettings struct {
	// MLflowURL is DISPATCH_MLFLOW_URL, the HTTPS base URL of the MLflow that holds the
	// experiments' runs.
	MLflowURL string
	// MLflowAudience is DISPATCH_MLFLOW_AUDIENCE, the audience of the identity token
	// MLflow's proxy admits.
	MLflowAudience string
	// MLflowAccount is DISPATCH_MLFLOW_ACCOUNT, the service account whose identity token
	// Dispatch mints at IAM Credentials with its own access token.
	MLflowAccount        string
	MLflowExperimentName string
	// IAMCredentialsURL is the origin of IAM Credentials. Empty uses Google's origin.
	IAMCredentialsURL string
	// HTTP is the client for IAM Credentials and MLflow. The reads follow no redirects.
	HTTP *http.Client
	// ResultCachePublicOnly enables the item cache while all projects remain public.
	ResultCachePublicOnly bool
	// ResultCacheAccess supplies the same-copy proof required by the configured cache mode.
	ResultCacheAccess ExperimentAccessProvider
}

// ExperimentAccessSignal identifies the answering Store copy and its certified access epoch.
// DependencyRevision changes when eligibility of an experiment's session ties or attribution changes.
// A usable signal is complete and has a copy ID, a nonzero epoch and a dependency revision.
type ExperimentAccessSignal struct {
	Copy               string
	Epoch              uint64
	DependencyRevision string
	Complete           bool
}

// ExperimentAccessProvider binds an experiment item read to current Store authority.
// Fill invokes the read once using a context that keeps every Store statement on one answering
// copy and in the same state as the returned signal. Current independently verifies the answering
// copy, epoch and dependency revision are still current. A provider returns no complete signal
// without those proofs.
type ExperimentAccessProvider interface {
	Fill(context.Context, telemetry.Scope, func(context.Context) error) (ExperimentAccessSignal, error)
	Current(context.Context, telemetry.Scope) (ExperimentAccessSignal, error)
}

// ExperimentMembershipCoverage holds the Store's completeness watermarks for the membership
// records and the experiment ties. A zero time means the Store has supplied no watermark.
type ExperimentMembershipCoverage struct {
	Memberships, Experiment time.Time
}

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
	// WhoamiOrigins is the server's origins as GET /api/v1/whoami and GET /api/v2/me name them: the
	// router's one origin table's list (routes: hostOrigins.origins), the list GET /auth/whoami names,
	// so the dispatch command reads the list the page reads and the API keeps no copy of the settings
	// it is built from. nil, where neither list is set or no router built the API, names none.
	WhoamiOrigins       []string
	PushPublicKey       string
	PushEndpointOrigins []string
	PushCanonicalOrigin string   `json:"-" dispatch:"private"`
	PushFormerOrigins   []string `json:"-" dispatch:"private"`
	Routes              []Route
	Reads               func(name string) routing.Read
	BoundHandlers       map[HandlerKey]http.HandlerFunc
	// Embedder embeds a search request's query for meaning search (LEGION-549), and its Identity
	// is the only one search compares queries with (INFRA-393); nil means Dispatch has no
	// embedder, and search answers keyword-only on every request, always setting
	// SearchResponse.Degraded.
	Embedder embed.Embedder
	// RewriteDefine is a person's Rewrite and Define (rewrite_define.go); nil is
	// a deployment that sets no model group for them (cmd/dispatch:
	// DISPATCH_REWRITE_DEFINE_MODEL_*), whose Rewrite and Define routes answer 503.
	RewriteDefine            *RewriteDefine
	Envoy                    envoy.Directory
	Events                   *events.Broker
	ResolveWriteDestinations WriteDestinationResolver
	// Files holds uploaded files' bytes outside Postgres (cmd/dispatch: DISPATCH_FILE_STORE_BUCKET);
	// nil keeps them in each version's row, and a row that still holds bytes is served from the
	// row either way (files.BackfillRows moves them).
	Files files.Store
	// TestHooks is the switch of the test hooks (TestHooks): on, routes() mounts each hook at its
	// two paths (ServedDeclarations) and register starts the hooks' fan-out (startTestHooks). It is
	// empty in the production build, which holds no hook; dispatchd-test's main turns it on.
	TestHooks TestHooks
	// LargeFileStorage is the place the deployment keeps files larger than an upload may be
	// (cmd/dispatch: DISPATCH_LARGE_FILE_STORAGE); the refusal of such an upload names it
	// (uploadTooLarge). Empty is a deployment that names none.
	LargeFileStorage string
	// InvocationsDeclared controls the whole-document OpenAPI declaration, never invocation handling.
	InvocationsDeclared bool
	// Notices is the process's one shared LISTEN connection (the pglisten.Hub cmd/dispatch
	// builds), the one a message create's and a Retry's wait for the relay's outcome hears on: the
	// relay's settle notice (dispatch_delivery_settled) for the attempt it waits on, and the hub's
	// redial, after which a notice sent while it had no connection is read again. The sockets'
	// access answers and the delivery hub hear their channels on it too, and events.LogWaker wakes
	// the delivery hub and the event stream relay through it. Its handlers are registered before the
	// hub runs. Nil is a server that hears none.
	Notices *pglisten.Hub
	// CredentialCheck is how often a document socket and a live socket resolve their caller again
	// (WhileCallerResolves). Each closes at the first check that refuses the caller.
	//
	// It is also how old a write's last credential resolution may be when more of its body comes
	// (LateBodyAsk), before its first storing write takes a connection after a GitHub read or
	// archive check, or, on a broker token, before that write commits (WithWriteCredentialCheck). A
	// credential that no longer resolves refuses the write.
	//
	// The check reads the identity cache (IdentityCache) and a broker token's kept answer
	// (ciphertoken.Verifier.LiveKeptUntil), so a check inside an entry's life costs no statement
	// and no introspection. A late body on a person's pod's token still reads its session's move
	// (session_moves) each time (CallerResolvesAgain). How soon a revoked credential's sockets
	// close is said at defaultCredentialCheck for a broker token, and at DefaultSocketCheckBound
	// for a sign-in and a personal token.
	CredentialCheck time.Duration
	// RouteRosterTTL replaces how long a stored listener answer serves issue reads and agents
	// lists (routeRosterTTL, issue_route_status.go). Zero keeps five seconds; only a test process
	// sets another (cmd/dispatch: DISPATCH_TEST_ROUTE_ROSTER_TTL, in dispatchd-test), so a row
	// that reads two processes inside one answer's life needs no timing window.
	RouteRosterTTL time.Duration
	// ListenerTakeoverWindow replaces how long a sender keeps trying a listener that is being
	// replaced (listenerTakeoverWindow, envoy_resolve.go). Zero keeps twelve seconds; a
	// deployment leaves it zero, and only a test process sets another (cmd/dispatch:
	// DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW, in dispatchd-test), so a send to a session that
	// is gone settles without sleeping the production window.
	ListenerTakeoverWindow time.Duration
	// DefineBound replaces how long one Define may run (DefineBound, definitions.go). Zero keeps
	// 150 seconds; a deployment leaves it zero, and only a test process sets a shorter one
	// (cmd/dispatch: DISPATCH_TEST_DEFINE_BOUND, in dispatchd-test), so a browser row whose
	// Define the database holds sees Dispatch end it without sleeping the production bound.
	DefineBound time.Duration
	AdviceBound time.Duration
	// HorizonStallAfter and HorizonWarnEvery replace how long a pending event-horizon
	// observation waits before the process logs its stall warning, and how often each of that
	// Horizon's three warnings repeats - the stall warning while the stall stands, the
	// failed-observation warning and the failed-persist warning (events.Horizon.SetStallWarning).
	// Zero keeps the horizon's own five and thirty seconds; a deployment leaves both zero, and
	// only a test process sets another (cmd/dispatch: DISPATCH_TEST_HORIZON_STALL_AFTER and
	// DISPATCH_TEST_HORIZON_WARN_EVERY, in dispatchd-test), so a test whose wait keys on the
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
	// SocketAccessClock is what the check of what open sockets may see runs on, and the limit of
	// an agent view's question whether its reader may see the agent. Nil is clock.Real(), as a
	// deployment leaves it; only a test sets another. It is not Clock, so a test that moves the
	// server's clock from one timer to the next meets none of the check's and cuts no question.
	SocketAccessClock clock.Clock
	// GoingStreamPollClock is what an open going stream's poll runs on: the wait of goingStreamPoll
	// between two reads of the record for the frames its run stored since the last
	// (streamGoingAnswer), and what a command run's stream measures its checks and its keepalive
	// on (streamGoingRunEvents). Nil is clock.Real(), as a deployment leaves it; only a test sets
	// another, a clocktest fake it moves past the waits a stream has armed. It is not Clock, so a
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
	// waits before it reads where the event log stands again (untilSeeded). The
	// event stream relay's waits run on the relay's own clock
	// (events.EventStreamRelay). Nil is clock.Real(), as a deployment leaves it; only a test sets
	// another, a clocktest fake it moves to each wait armed on it. It is not Clock, so a test that
	// holds the server's clock still, as many of this package's do, still has these waits end on
	// the wall clock.
	PollClock clock.Clock
	// Metrics is the process's registry, which register adds the API's own gauges and counters
	// to; nil adds none, as this package's tests run.
	Metrics *metrics.Registry
	// TreeLocks counts in Metrics what the issue-tree locks of each server of these Deps cost: the API's
	// writes and the boot repair's.
	TreeLocks TreeLockSeries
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
	// among them, which GET /assets/{chunk}.js.map reads (platform.SourceMapRoute). routes.BuildAppContext
	// adapts the router's asset store to it; nil, as in the Go test rigs that build no store,
	// answers every map 404.
	DashboardAssets DashboardAssets
	// Clock is the clock these timers of this package run on: the check on which a socket
	// resolves its caller again (WhileCallerResolves), a live socket's age (serveLiveSocket), the
	// delivery hub's moments and its one timer, which wakes its worker for a view's recompute
	// (register's HubClockOf), the bound on
	// listRouteRoster's read of the listener's session list (routeRosterTimeout, or
	// rosterCache.timeout where a test sets one), the budget of a broadcast's resolution of its
	// recipients (resolveBroadcastSessions, broadcastResolveAllowance), the listener client's
	// window, the related-item check's allowance (RelatedBounds), an agent view's wait before it asks
	// for its replay again (agentStreamReplayTimeout), how long each such request stays open
	// (agentStreamReplayBound), its re-arm
	// of the session (agentStreamWatchInterval) and its retry after a failed relay call
	// (agentStreamRetry), a going run's window and its stream's deadline (startGoingRun,
	// streamGoingAnswer), the since read's wait (sinceHorizon), the bounded closure read's start,
	// budget and context bound (inClosureRead), a failed feed's retry (endEventsAfterFailure), a
	// test-hook call's timeout and its poll (testHookFanout.call), the moment each agent-state
	// cutoff is judged against (parseAgentStateCutoff refuses a cutoff that stands more than
	// agentStateCutoffSkew ahead of this clock's reading) and the time each access-log line records
	// (accesslog.HandlerOn). A test that hands the
	// server a fake standing at another moment than the wall clock therefore sends its marks from
	// that fake. This clock also runs the keyed run bound (IdempotencyRunLimit), the claim,
	// settlement and release bookkeeping bounds (ClaimRequestKey, SettleRequestKey,
	// ReleaseRequestKey), the ticker for lease renewals (keyedLeaseRenewal, RenewRequestKeyLease),
	// and the slow-write hook's delay (slowedByTestHook). It runs the related-item check's meaning
	// deadline (relatedMeaningAllowance) and cross-project grace (crossProjectGrace), its record
	// and retry bounds (relatedRecordTimeout, relatedRecordRetryTimeout), the bound on embedQuery
	// (searchEmbedTimeout), and the near-copy gate and record bounds (DuplicateGate,
	// nearCopyRecordTimeout). Every bound this package puts on a listener lookup runs on it, as
	// the listener client's own window does. POST /api/v2/deploys judges a deploy's deployed_at,
	// and stamps a deploy that names none, at Clock's now (recordDeploy), and each route that takes an
	// agent-state cutoff - a Clear, a read mark or a dismissal mark: the agent-state write and an
	// agent mark under /api/v2, the Inbox's read and dismissal, a thread's read mark, and the
	// /api/v2 thread and Inbox marks - judges it against Clock's now plus agentStateCutoffSkew
	// (parseAgentStateCutoff). A Define use (recordDefineUse) and a Rewrite request's
	// writing_check_events row (recordWritingCheck) are dated at Clock's now, whose UTC day a
	// reader of those records counts them on. GET /api/v1/merge-window/repos/{owner}/{name}/tail
	// makes its plan at Clock's now, which the window's bounds on its reads of GitHub and of the
	// queue are judged from (delivery.ReadWindowTail). The Legion board (getLegionBoard) answers the
	// computed_at of Clock's now and its facts as of it, as the delivery hub computing the same body
	// does. Nil, which every deployment leaves it, is
	// clock.Real(), for a server Register builds and for one built directly alike
	// (server.clock); a test passes a clocktest.Fake and moves it.
	Clock clock.Clock
	// CheckInClock judges check-ins: their due times, next due times, marks and the now a check-in
	// answer gives. Nil is Clock. A testhooks build moves it alone, so a test moves due times without
	// moving the database's clock that orders a reminder against posts. It gives the time alone
	// (checkins.Clock): no check-in waits on a timer or a deadline of its own.
	CheckInClock checkins.Clock
	// Telemetry reads the event store's views: the Legion board's numbers (cmd/dispatch:
	// DISPATCH_CLICKHOUSE_READ_USER beside DISPATCH_CLICKHOUSE_URL; telemetry.NewReader). Nil, a
	// deployment with no ClickHouse or no read user, shows current state alone and says "telemetry
	// not configured" where the numbers would be (TelemetryStatusOf).
	Telemetry *telemetry.Reader
	// Experiments configures the experiment record read. The zero value reads no run.
	Experiments          ExperimentSettings
	ExperimentMembership ExperimentMembershipCoverage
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
	// ExperimentActivityHandler is the GET /api/v2/activity handler bound to the registered process's cache.
	ExperimentActivityHandler http.HandlerFunc `json:"-" dispatch:"private"`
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
	ListAnswers            *ListAnswerCache `json:"-" dispatch:"private"`
	ServerRouteState       `dispatch:"private"`
	ServerSearchState      `dispatch:"private"`
	ServerReadWorkersState `dispatch:"private"`
	ServerSourceMapsState  `dispatch:"private"`
	ServerDeliveryState    `dispatch:"private"`
	ServerCommentsState    `dispatch:"private"`
	ServerEventState       `dispatch:"private"`
	ServerLiveState        `dispatch:"private"`
	ServerWriteState       `dispatch:"private"`
	ServerPrioritiesState  `dispatch:"private"`
	ServerNoticeState      `dispatch:"private"`
	ServerResultsState     `dispatch:"private"`
	ServerQuestionsState   `dispatch:"private"`
	ServerFenceState       `dispatch:"private"`
	ServerAuthState        `dispatch:"private"`
	ServerIssueMapsState   `dispatch:"private"`
	ServerBroadcastState   `dispatch:"private"`
	ServerGitHubState      `dispatch:"private"`
	ServerDocumentsState   `dispatch:"private"`
	ServerAgentsState      `dispatch:"private"`
	ServerGoingState       `dispatch:"private"`
	ServerIssueListState   `dispatch:"private"`
	ServerSessionsState    `dispatch:"private"`
}

// Queryer is the pgx surface shared by *store.Pool and pgx.Tx, so one loader
// serves both the plain-read and in-transaction paths. A loader that reads
// several statements at once queues them in one batch on it (LoadArtifactDetails)
// rather than spending a round trip on each.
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
// nothing else from it. It is without the request's auth timer too (withoutAuthTime), so its access
// reads add nothing to that request's time, and without the write check (store.WithoutBeforeWrite), so
// the work goes on after the request's credential has ended.
func DetachedFrom(ctx context.Context) context.Context {
	return store.WithoutAttempt(WithoutAuthTime(accesslog.Detached(context.WithoutCancel(ctx))))
}

// GoDetached starts work that goes on after ctx's request, and ends the request's attempts (GoReserved). It
// reports false, and runs nothing, once a stop began.
func (s *Server) GoDetached(ctx context.Context, work func()) bool {
	worker, admitted := s.Detached.Reserve()
	if !admitted {
		return false
	}
	GoReserved(ctx, worker, work)
	return true
}

// GoReserved starts work on worker's place, and ends the attempts of ctx's request: work goes on after them,
// so a further run would start it again.
func GoReserved(ctx context.Context, worker *duty.Reservation, work func()) {
	store.AttemptFrom(ctx).RecordDurable("work that outlives the request started")
	worker.Go(work)
}

func OnContextEnd(ctx context.Context, callback func()) func() {
	var running duty.Work
	running.Begin(1)
	stop := context.AfterFunc(ctx, func() {
		defer running.Done()
		callback()
	})
	return func() {
		running.Stop()
		if stop() {
			running.Done()
		}
		running.Wait()
	}
}

// GoReadWorker runs work on ReadWork, which a shutdown joins. No new attempt of ctx's request follows one
// that ends while work still runs. ReadWorkers counts it too, for the tests that wait for the read workers
// alone: ReadWork also holds work that lasts as long as the server. It reports false, and runs nothing, once
// a stop began.
func (s *Server) GoReadWorker(ctx context.Context, work func()) bool {
	ended := store.RoomAttemptFrom(ctx).StartRead()
	s.ReadWorkers.Begin(1)
	if !s.ReadWork.Go(func() {
		defer s.ReadWorkers.Done()
		defer ended()
		work()
	}) {
		s.ReadWorkers.Done()
		ended()
		return false
	}
	return true
}

// DefaultMeaningSlots is how many meaning slots a process has where SearchDepsInput.MeaningSlots
// is zero.
const DefaultMeaningSlots = 4

// MinMeaningSlots is the fewest meaning slots with which related checks, which leave one slot to
// searches, can run.
const MinMeaningSlots = 2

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

// meaningSlots bounds concurrent query embeddings and meaning statements. An interactive search
// waits up to meaningSlotWaitBound for a shared slot, and searches by keywords alone when none
// came free (runKeywordBusy). A search of the present whose kinds run no meaning arm takes a
// shared slot if one is free, and with none answers by its keyword statement (runSearch). The
// question answerer waits for a shared slot within its deadline. Related checks also need one of
// the relatedWork places, so those checks cannot occupy the final shared slot.
//
// filtered is the process's one extended-budget place. A search filtered by status, author or a
// written time whose document or comment slice is above its kind's exact-read bound tries to take
// it once, without waiting, before its count passes (meaningQueue.build), and gives it back only
// once its meaning queue has stopped (meaningQueue.stop). Such a search spends up to 1 s on
// documents and 4 s on comments beside its other slices, while it holds a shared slot and its
// helpers' connections, so a few of them at once would hold every slot for seconds. A search
// refused the place runs no count pass: it walks each such slice with the walk's first graph
// search alone, within the slice's share of the time left, marked filter_budget.
type MeaningSlots struct {
	Shared      *semaphore.Weighted `json:"-" dispatch:"private"`
	RelatedWork *semaphore.Weighted `json:"-" dispatch:"private"`
	Filtered    *semaphore.Weighted `json:"-" dispatch:"private"`
}

func (s *Server) MeaningSlotCount() int {
	return cmp.Or(s.Deps.MeaningSlots, DefaultMeaningSlots)
}

func (s MeaningSlots) TryFilteredPlace() bool {
	return s.Filtered.TryAcquire(1)
}

func (s MeaningSlots) ReleaseFilteredPlace() {
	s.Filtered.Release(1)
}

// ErrMeaningSlotsBusy is WaitInteractive's answer when no shared slot came free within its wait
// while the search's own context still ran.
var ErrMeaningSlotsBusy = errors.New("no meaning-search slot came free within the wait")

// TryInteractive takes a shared slot for an interactive search if one is free now.
func (s MeaningSlots) TryInteractive() bool {
	return s.Shared.TryAcquire(1)
}

// WaitInteractive waits in line up to wait (meaningSlotWaitBound) for a shared slot, for an
// interactive search that found none free (TryInteractive). It answers nil with the slot held,
// ErrMeaningSlotsBusy with none held when the wait ran out, or the context's own error, with none
// held, when ctx ended first.
func (s MeaningSlots) WaitInteractive(ctx context.Context, wait time.Duration) error {
	bounded, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if err := s.Shared.Acquire(bounded, 1); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrMeaningSlotsBusy
	}
	return nil
}

// WaitForAnswerer gives the question answerer a shared slot within its own deadline.
func (s MeaningSlots) WaitForAnswerer(ctx context.Context) error {
	return s.Shared.Acquire(ctx, 1)
}

// release returns a shared slot held by the caller.
func (s MeaningSlots) Release() {
	s.Shared.Release(1)
}

// liveSocketPattern is the path of the live socket, which register mounts beside the table: the
// route whose request line reads the page's build off the query (accesslog.LiveSocketRoute).
const LiveSocketPattern = accesslog.LiveSocketRoute

// GitHubCaller is the caller kind of every call to GitHub a row of the route table makes
// (githubrate.WithCaller), which the rate reading and the GitHub series on /metrics count the
// process's own calls by, unless a narrower kind tags the call: the results read's (ResultsCaller).
const GitHubCaller = "api"

// errCredentialExpired is the cause WhileCallerResolves cancels a socket's context with once the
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

func Errorf(code apicode.Code, format string, args ...any) *apicode.Refused {
	return apicode.Refuse(code, format, args...)
}

var ErrShuttingDown = Errorf(apicode.ShuttingDown, "the server is shutting down")

func InputErrorf(input string, code apicode.Code, format string, args ...any) *apicode.Refused {
	return apicode.RefuseInput(input, code, format, args...)
}

func (s *Server) OptionalActor(r *http.Request) (actor model.Actor, human bool, err error) {
	if caller, ok := r.Context().Value(ResolvedCallerKey{}).(ResolvedCaller); ok {
		return caller.Actor, caller.Human, caller.Err
	}
	err = s.AskCredential(r, func() error {
		actor, human, err = s.presentedActor(r)
		return err
	})
	if err == nil {
		HoldCaller(r.Context(), actor, human)
	}
	return actor, human, err
}

func (s *Server) presentedActor(r *http.Request) (model.Actor, bool, error) {
	timed := AuthTimeOf(r.Context())
	timed.Start()
	defer timed.Stop()
	presented, token := PresentedCredential(&s.Deps, r)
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
		return model.Actor{Credential: ScopelessCredential}, false, nil
	case CredentialServiceToken:
		return s.ServiceTokenActor(r, token)
	case CredentialPersonalToken:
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
	return signedInPerson(login), true, nil
}

// credentialKind is the credential a request presents, as PresentedCredential names it.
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
	// CredentialPersonalToken is every other bearer, which only a personal token can be
	// (personalTokenActor).
	CredentialPersonalToken
)

// PresentedCredential names the credential r presents to a server of deps, with the bearer token it
// carries where optionalActor reads one, in the order optionalActor resolves them, on r's timer. It
// is the one place that order is written: optionalActor resolves a request by it, the read-only gate
// resolves a personal token before the route does by it (resolvePersonalToken), and a refusal of a
// credential's kind is observed by it (NameCredential), so none of them can disagree about which
// credential a request presents. It reads r's Authorization header and compares its bearer with the
// shared token's values (auth.MatchesSharedAgentToken, which logs a value on its way out), and asks
// no store, no sign-in and no verifier.
func PresentedCredential(deps *Deps, r *http.Request) (credentialKind, string) {
	defer AuthTimeOf(r.Context()).Span()()
	if _, presented := ciphertoken.Presented(r); presented {
		return CredentialBrokerToken, ""
	}
	token, present := auth.BearerToken(r)
	switch {
	case !present:
		return CredentialSignIn, ""
	case token == "":
		return credentialNoBearer, ""
	case auth.MatchesSharedAgentToken(r, token, deps.AgentTokens):
		return credentialSharedToken, ""
	case deps.OIDC != nil && oidc.LooksLikeJWT(token):
		return CredentialServiceToken, token
	}
	return CredentialPersonalToken, token
}

func (s *Server) CredentialOf(r *http.Request) (credentialKind, string) {
	return PresentedCredential(&s.Deps, r)
}

// The three credentials every request of their kind shares. Each is a fact of the deployment
// rather than of one request — a browser's cookie holds every scope (model.Scopes: person,
// approve, p0, settings and issue-create), the shared agent token holds none, and a verified
// service-account token of the one bare issuer URL holds none with ServiceAccount set — and the
// cookie's is on the dashboard's hottest path, so allocating any of them per request would be
// waste. Nothing writes a Credential or appends to its Scopes: Holds reads, ActScopes copies the
// slice header onto the act it records, and tokenScopes builds a set of its own.
var (
	ScopelessCredential      = &model.Credential{}
	serviceAccountCredential = &model.Credential{ServiceAccount: true}
	PersonCredential         = &model.Credential{Scopes: model.Scopes}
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

// ServiceTokenActor authenticates a JWT-shaped bearer as a Kubernetes pod's
// projected service-account token. A rejected token is a 401 of its own: it
// never falls through to the personal-token lookup, so OIDC_TOKEN_INVALID tells
// an operator the token was verified and refused rather than simply unknown. A
// token the verifier could not judge because its issuer has not been discovered
// is a 503 OIDC_ISSUER_UNAVAILABLE, never a 401: the caller retries rather than
// reads its token as refused. While any service-account list has an entry, a verified token is
// accepted only on a route whose caller kind names the list that holds it (callerKindFacts.services).
// Dispatch records the actor's subject alone, so a named issuer's token must match a listed issuer
// and subject even when the lists are empty: two trusted clusters can run accounts of one name.
func (s *Server) ServiceTokenActor(r *http.Request, token string) (model.Actor, bool, error) {
	issuer, claims, extra, err := verifyServiceToken(r.Context(), s.Deps.OIDC, token)
	if errors.Is(err, oidc.ErrIssuerUnavailable) {
		return model.Actor{}, false, DependencyRefusal(r.Context(), err, Errorf(apicode.OIDCIssuerUnavailable,
			"the service-account token issuer cannot be reached; try again in a minute"), nil)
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
	if !s.mountServesServiceToken(r.Context(), issuer, claims.Subject) {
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

func mountedServiceLists(ctx context.Context) []ServiceList {
	route, mounted := MountedRoute(ctx)
	if !mounted {
		return []ServiceList{serviceListNone}
	}
	if !route.HasCases() {
		return []ServiceList{CallerKindFactsOf(route.Caller.Kind).Services}
	}
	var lists []ServiceList
	for _, entry := range route.Entries {
		lists = append(lists, CallerKindFactsOf(entry.Route.Caller.Kind).Services)
	}
	return lists
}

// DecidesServiceTokens reports whether the mounted route decides a service account's token before
// any of its layers: where the deployment names any account, and where a list of the route refuses
// every account while it is empty.
func (s *Server) DecidesServiceTokens(ctx context.Context) bool {
	lists := s.ServiceSubjectLists()
	return lists.AnySubject() || slices.ContainsFunc(mountedServiceLists(ctx), func(served ServiceList) bool { return lists[served].HeldWhenEmpty })
}

func (s *Server) mountServesServiceToken(ctx context.Context, issuer, subject string) bool {
	lists := s.ServiceSubjectLists()
	return slices.ContainsFunc(mountedServiceLists(ctx), func(served ServiceList) bool { return servesServiceToken(served, lists, issuer, subject) })
}

// HoldServiceAccountToEntry refuses a service account that the address of a route with cases
// admitted for another of them, as the entry's own address refuses it.
func (s *Server) HoldServiceAccountToEntry(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, decided := r.Context().Value(ResolvedCallerKey{}).(ResolvedCaller)
		if decided && caller.Err == nil && caller.Actor.Service != nil && caller.Actor.Credential != nil && caller.Actor.Credential.ServiceAccount &&
			!s.mountServesServiceToken(r.Context(), caller.Actor.Credential.ServiceAccountIssuer, *caller.Actor.Service) {
			s.WriteAuthenticationError(w, r, ErrServiceTokenOffItsRoute)
			return
		}
		next(w, r)
	}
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
	if err != nil {
		return model.Actor{}, err
	}
	if err := s.WriteAsSession(r, caller, noted, supplied); err != nil {
		return model.Actor{}, err
	}
	return actor, nil
}

func NoteActorSession(r *http.Request, noted string, supplied *model.Actor) {
	if noted == "" {
		return
	}
	accesslog.Note(r.Context(), accesslog.KindSession, noted)
	if named := apiform.NamedSession(supplied); named != "" {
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

// ActScopes is the scopes an act records of credential: the ones of model.Scopes, which an act's
// reader may ask about (ActorAct.Holds; DISPATCH_SCOPES and ActorActSchema in @legion/contracts).
// An act records the credential's whole set, so the act of a personal token that holds p0 records
// p0, though no reader of a recorded act asks for it: they ask for approve alone.
// legion-status, which a Legion daemon's own broker token holds and holds alone, proves that token
// for the records a daemon writes of an issue, its step records, its plans, its role holders and
// the step_session of its own project's handoffs (isIssueDaemon). It is not a grant an act
// carries, so such a credential's act records no scope.
// No credential holds it beside another
// scope (model.Credential), so every other credential's scopes are recorded whole, with no copy.
func ActScopes(credential *model.Credential) []string {
	if credential.Holds(model.ScopeLegionStatus) {
		return nil
	}
	return credential.Scopes
}

// BearerSessionActor resolves the session a bearer caller acts as, records that it is in use, and charges
// the request's database time to it or, for a delegated token, to the session that acts for its subject. A
// caller that may discard the answer takes ResolveBearerSession, which records and charges nothing. A
// check that makes no request takes SessionActorOf.
func (s *Server) BearerSessionActor(r *http.Request, authenticated model.Actor, supplied *model.Actor) (model.Actor, error) {
	actor, noted, err := s.ResolveBearerSession(r, authenticated, supplied)
	if err != nil {
		return model.Actor{}, err
	}
	if err := s.WriteAsSession(r, authenticated, noted, supplied); err != nil {
		return model.Actor{}, err
	}
	return actor, nil
}

func (s *Server) ResolveBearerSession(r *http.Request, authenticated model.Actor, supplied *model.Actor) (model.Actor, string, error) {
	actor, noted, err := s.ResolveSessionOfAnyLength(r, authenticated, supplied)
	if err == nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
		err = apiform.RefuseLongWriter(actor, graphstore.MaxAddressBytes)
	}
	if err != nil {
		return model.Actor{}, "", err
	}
	return actor, noted, nil
}

func (s *Server) ResolveSessionOfAnyLength(r *http.Request, authenticated model.Actor, supplied *model.Actor) (model.Actor, string, error) {
	actor, err := sessionActorOfAnyLength(r.Context(), s.Database(), authenticated, supplied)
	if err != nil {
		return model.Actor{}, "", err
	}
	if CredentialProvesSession(authenticated) {
		return actor, notedSession(actor.ID, authenticated.Credential), nil
	}
	apiform.WarnLoneCR(r.Context(), "actor.id", actor.ID)
	return actor, strings.TrimSpace(actor.ID), nil
}

func SessionActorOf(ctx context.Context, q Queryer, authenticated model.Actor, supplied *model.Actor) (model.Actor, error) {
	actor, err := sessionActorOfAnyLength(ctx, q, authenticated, supplied)
	if err == nil {
		err = apiform.RefuseLongWriter(actor, graphstore.MaxAddressBytes)
	}
	if err != nil {
		return model.Actor{}, err
	}
	return actor, nil
}

func sessionActorOfAnyLength(ctx context.Context, q Queryer, authenticated model.Actor, supplied *model.Actor) (model.Actor, error) {
	supplied = actorWithOriginLineFeeds(supplied)
	if CredentialProvesSession(authenticated) {
		named := ActorNamesWriter(supplied)
		if named && (supplied.Kind != "session" || strings.TrimSpace(supplied.ID) != authenticated.ID) {
			return model.Actor{}, Errorf(apicode.ActorSessionMismatch,
				"this request's credential acts for a session of its own, and its actor names another writer; GET /api/v1/whoami names the credential's session")
		}
		actor := authenticated.Recorded()
		if supplied != nil {
			actor.Origin = supplied.Origin
		}
		// A delegated actor already names the daemon that acted for its subject.
		if actor.Act == nil && actor.Owner != nil && *actor.Owner != "" && authenticated.Credential != nil &&
			authenticated.Credential.Session == authenticated.ID {
			actor.Act = &model.ActorAct{
				Session:       authenticated.ID,
				SessionProven: true,
				Scopes:        ActScopes(authenticated.Credential),
			}
		}
		return actor, nil
	}
	if supplied == nil || supplied.Kind != "session" || strings.TrimSpace(supplied.ID) == "" {
		return model.Actor{}, Errorf(apicode.ActorKind, "bearer callers require actor.kind session")
	}
	if err := refuseSessionOfAnotherPerson(ctx, q, authenticated.Owner, supplied.ID); err != nil {
		return model.Actor{}, err
	}
	return model.Actor{
		Kind:    "session",
		ID:      supplied.ID,
		Origin:  supplied.Origin,
		Owner:   authenticated.Owner,
		Service: authenticated.Service,
	}, nil
}

func refuseSessionOfAnotherPerson(ctx context.Context, q Queryer, person *string, session string) error {
	if refused, ok := q.(RefusedQueryer); ok && refused.Authority != nil {
		q = refused.Authority
	}
	if person == nil {
		return nil
	}
	login, named := model.CanonicalLogin(*person), strings.TrimSpace(session)
	if login == "" || named == "" {
		return nil
	}
	if NamesDaemonSession(named) {
		return Errorf(apicode.ActorSessionMismatch,
			"the session this request names is a Legion daemon's, which no person's token may name as its own; GET /api/v1/whoami names the person this request's credential acts for")
	}
	defer AuthTimeOf(ctx).Span()()
	another, err := access.SessionOfAnotherPerson(ctx, q, named, login)
	if err != nil {
		return err
	}
	if another {
		return Errorf(apicode.ActorSessionMismatch,
			"the session this request names acts for another person, whose credential proved it; GET /api/v1/whoami names the person this request's credential acts for")
	}
	return nil
}

// NamesDaemonSession is whether session is a Legion daemon's. Its name holds the key of a project
// that the caller may not see, so a route asks it before it asks whether the caller sees the session:
// every such name gets one answer, whether or not its project or its daemon exists.
func NamesDaemonSession(session string) bool {
	return strings.HasPrefix(strings.TrimSpace(session), LegionDaemonSessionPrefix)
}

func PathSessionPersonRefusal(ctx context.Context, q Queryer, acting model.Actor, session string) error {
	if acting.Act == nil {
		return nil
	}
	return refuseSessionOfAnotherPerson(ctx, q, &acting.ID, session)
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
// so a service-account token's issuer outage (ServiceTokenActor's OIDC_ISSUER_UNAVAILABLE) never
// reads as the sign-in issuer's.
func (s *Server) WriteAuthenticationError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, identity.ErrNoIdentity) || errors.Is(err, identity.ErrSignInUnavailable) {
		accesslog.ClosedByClient(w, err)
		code, message := identity.Refusal(err)
		WriteError(w, r, code, message)
		return
	}
	s.WriteHandlerError(w, r, err)
}

// WriteSignInRefusal answers a request whose signed-in person could not be read, in form. A failure of the server is
// logged with its cause, unless the request's own client left.
func WriteSignInRefusal(w http.ResponseWriter, r *http.Request, form refusalform.Form, err error) {
	if !accesslog.ClosedByClient(w, err) {
		if code, _ := identity.Refusal(err); code.V1Status() >= http.StatusInternalServerError {
			slog.Warn("dispatch: caller lookup failed", append([]any{"route", accesslog.RouteOf(r.Context()), "code", code.V1Name()}, apirefusal.LogFields(err)...)...)
		}
	}
	identity.WriteError(w, r, form, err)
}

func writeSignInUnavailable(w http.ResponseWriter, r *http.Request, err error) bool {
	if !errors.Is(err, identity.ErrSignInUnavailable) {
		return false
	}
	code, message := identity.Refusal(err)
	WriteError(w, r, code, message)
	return true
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
// because what it reads is known only once a row is loaded (the kind of an ask, for its answer).
// writeHandlerError writes the challenge header from the error's scope, so such a refusal is the
// gate's own answer in every part a caller can see.
func MissingScopeError(scope, message string) *apicode.Refused {
	return &apicode.Refused{Code: apicode.OAuthScopeRequired, Message: message, Scope: scope}
}

func RouteScopeRefusal(credential *model.Credential, scopes routing.Scopes) error {
	for _, scope := range scopes {
		if !credential.Holds(scope) {
			return MissingScopeError(scope, fmt.Sprintf(
				"this request's credential does not hold the %s scope, which this route requires", scope))
		}
	}
	return nil
}

func (s *Server) RefuseLimitedToken(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	facts := LimitedTokenFactsOf(&route)
	// A client may percent-encode a value that a pattern's wildcard takes, so only a pattern with none holds a path to its literal form.
	literalPath := !strings.Contains(route.Pattern, "{")
	return func(w http.ResponseWriter, r *http.Request) {
		timed := AuthTimeOf(r.Context())
		timed.Start()
		r = s.resolvePersonalToken(r)
		// Before any answer, so a refusal here or by any layer behind carries it too.
		w = nameTokenExpiry(w, r)
		var err error
		if actor, decided := resolvedActor(r.Context()); decided {
			asked := facts
			asked.escapedPath = literalPath && r.URL.EscapedPath() != r.URL.Path
			err = LimitedCallerRefusal(actor, asked, s.LimitedTokenMessages(), r.Method, r)
		}
		timed.Stop()
		if err != nil {
			NoteLimitedCaller(r)
			s.WriteHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func LimitedCallerRefusal(actor model.Actor, facts limitedTokenFacts, messages limitedTokenMessages, method string, values PathValues) error {
	if err := DeploysScopeRefusal(actor.Credential, facts.deploysScope || facts.introspection, messages.deploys); err != nil {
		return err
	}
	if err := LimitedServiceRefusal(actor, facts, messages.publisher, method, values); err != nil {
		return err
	}
	return limitedTokenRefusal(actor.Credential, facts, messages)
}

func LimitedServiceRefusal(actor model.Actor, facts limitedTokenFacts, publisherRefusal, method string, values PathValues) error {
	if isDispatchJudge(actor) && (!hasDispatchJudgeShape(actor.Credential) ||
		(!facts.introspection && !judgeAdmits(facts.judge, method, values))) {
		return JudgeRefusal()
	}
	if LegionPublisher(actor) && (actor.Credential == nil || !actor.Credential.ReadOnly ||
		(!facts.introspection && (method != http.MethodGet || facts.escapedPath || !facts.publisherReads))) {
		return &apicode.Refused{Code: apicode.ReadOnlyToken, Message: publisherRefusal}
	}
	return nil
}

// The broker verifies the service name before this gate. A session name or an
// HTTP header cannot give a caller the Legion publisher's permission.
func LegionPublisher(actor model.Actor) bool {
	return actor.Service != nil && *actor.Service == LegionPublisherService
}

const LegionPublisherService = "legion-full-suite-publisher"

type limitedTokenFacts struct {
	name                                                        string
	judge                                                       *routing.JudgeAdmission
	read, refusesACut, refuseReadOnly, publisherReads           bool
	resultsScope, approveOnly, createsCredential, introspection bool
	delegationAdmitted, deploysScope                            bool
	escapedPath                                                 bool
}

func LimitedTokenFactsOf(route *ApiRoute) limitedTokenFacts {
	facts := PolicyTokenFacts(route.Policy(), route.Method)
	method, pattern := route.CalledAddress()
	facts.name = method + " " + pattern
	return facts
}

func PolicyTokenFacts(p routing.Policy, method string) limitedTokenFacts {
	read := p.Read.Writes == routing.ReadWritesNothing
	return limitedTokenFacts{
		judge: p.Judge, publisherReads: p.PublisherReads,
		read: read, refuseReadOnly: p.Read.RefuseReadOnly,
		// A cut holds no answer on a route that refuses it, either socket's, nor on a read that holds no
		// history (asOfNoHistory). whoami and GET /api/v2/me (asOfCaller) name the cut, and a row of
		// kind answers answers at it. The reads of several records (asOfMemberReads) leave each single
		// read to answer that token.
		refusesACut:  p.RefusesCut || (read && p.Read.AsOf == routing.AsOfNoHistory),
		resultsScope: p.ResultsScope, approveOnly: p.ApproveOnly, deploysScope: p.DeploysScope,
		createsCredential: p.CreatesCredential, introspection: p.CallerIntrospection,
		delegationAdmitted: AdmitsDelegation(p, method),
	}
}

type limitedTokenMessages struct {
	results, approve, readOnly, deploys, publisher string
}

func (s *Server) LimitedTokenMessages() limitedTokenMessages {
	return limitedTokenMessages{
		results: s.ResultsRefusal, approve: s.ApproveRefusal, readOnly: s.ReadOnlyRefusal,
		deploys: s.DeploysRefusal, publisher: s.PublisherRefusal,
	}
}

func limitedTokenRefusal(credential *model.Credential, facts limitedTokenFacts, messages limitedTokenMessages) error {
	if facts.introspection || credential == nil {
		return nil
	}
	if !facts.resultsScope && credential.ResultsOnly {
		return &apicode.Refused{Code: apicode.ResultsOnlyToken, Message: messages.results}
	}
	if !facts.approveOnly && credential.ApproveOnly {
		return &apicode.Refused{Code: apicode.ApproveOnlyToken, Message: messages.approve}
	}
	if !facts.delegationAdmitted && credential.Delegated {
		return DelegationRefusal("this route is not a session read or a permitted text answer operation")
	}
	if facts.createsCredential && credential.SignInApprove {
		return CredentialNeedsBrowserError()
	}
	if !credential.ReadOnly {
		return nil
	}
	if facts.refusesACut && !credential.Cut.IsZero() {
		return &apicode.Refused{Code: apicode.AsOfTokenNotServed, Message: "this token reads Dispatch as of " + CutText(credential.Cut) + "; " + facts.name + " holds no past answer"}
	}
	if !facts.read || facts.refuseReadOnly {
		return &apicode.Refused{Code: apicode.ReadOnlyToken, Message: messages.readOnly}
	}
	return nil
}

// CredentialNeedsBrowserRefusal is the message of the refusal shared by the whole-route gate
// (RefuseLimitedToken) and the state gate (CredentialNeedsBrowserError).
const CredentialNeedsBrowserRefusal = "this request presents a box sign-in token with approve; sign in to Dispatch in a browser to use this credential route"

func CredentialNeedsBrowserError() *apicode.Refused {
	return Errorf(apicode.BrowserSignInRequired, CredentialNeedsBrowserRefusal)
}

func DeploysScopeRefusal(credential *model.Credential, deploysScope bool, message string) error {
	if credential != nil && credential.DeploysOnly && !deploysScope {
		return &apicode.Refused{Code: apicode.DeploysOnlyToken, Message: message}
	}
	return nil
}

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
// (PresentedCredential); any other r is answered as it is. optionalActor answers a later call with what
// this carried, so the token is looked up once a request, as a DPoP proof is presented once. A
// server with no store holds no personal token, so it resolves none here, and a row that takes no
// credential answers as it did before the gate rather than reach for a store it lacks.
//
// It resolves no other credential, though optionalActor would resolve any: none other can be
// read-only and undecided here, and resolving one would change the rows that take no credential
// (GET /api/v1, GET /api/v2, GET /api/v2/block-schema), which never
// resolve their caller. A sign-in is read from the store, and some sign-ins record their person
// (Deps.Identity); the shared token and a service-account token name their caller on the
// access-log line, and the second is verified.
func (s *Server) resolvePersonalToken(r *http.Request) *http.Request {
	if _, decided := r.Context().Value(ResolvedCallerKey{}).(ResolvedCaller); decided || s.Deps.Store == nil {
		return r
	}
	if presented, _ := PresentedCredential(&s.Deps, r); presented != CredentialPersonalToken {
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
	person, err := s.PersonOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return person, err == nil
}

func (s *Server) ActingPersonFrom(r *http.Request, actor model.Actor) (model.Actor, error) {
	sent := RequestSessionSent(r)
	if actor.Credential.TokenID != "" || actor.Credential.Session != "" {
		apiform.WarnLoneCR(r.Context(), "session", sent)
	}
	person, err := ActingPersonOf(r.Context(), s.Database(), actor, sent)
	if err != nil {
		return model.Actor{}, err
	}
	if named := strings.TrimSpace(sent); person.Act != nil && named != "" {
		if err := s.ActThroughSession(r, named); err != nil {
			return model.Actor{}, err
		}
	}
	if GoingMutation(r.Context()) != nil && actor.Act != nil && actor.Act.Agent == model.ActAgentCommandBar {
		person.Act = actor.Act
	}
	person.Credential = actor.Credential
	return person, nil
}

func ActingPersonOf(ctx context.Context, q Queryer, actor model.Actor, sent string) (model.Actor, error) {
	session := actor.Credential.Session
	if actor.Credential.TokenID != "" || session != "" {
		named := strings.TrimSpace(sent)
		if named != "" {
			if session != "" && named != session {
				return model.Actor{}, AnotherSessionError()
			}
			if session == "" {
				person, _ := apiform.PersonLogin(actor)
				if err := refuseSessionOfAnotherPerson(ctx, q, &person, named); err != nil {
					return model.Actor{}, err
				}
			}
			session = named
		}
	}
	return personActor(actor, session), nil
}

// AnotherSessionError refuses a request whose session parameter names a session other than the one
// its credential acts for.
func AnotherSessionError() *apicode.Refused {
	return Errorf(apicode.ActorSessionMismatch,
		"this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session")
}

// PersonOf is the person whom the request's admitted caller acts for, with the credential that proved them, or the
// error that refuses the request, which ActingPersonWithCredential writes.
func (s *Server) PersonOf(r *http.Request) (model.Actor, error) {
	actor, _, ok := AdmittedCallerOf(r)
	if !ok {
		return model.Actor{}, ErrNoAdmittedCaller
	}
	if err := RouteScopeRefusal(actor.Credential, routing.Scopes{model.ScopePerson}); err != nil {
		return model.Actor{}, err
	}
	return s.ActingPersonFrom(r, actor)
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
			Scopes:        ActScopes(credential),
		}
	}
	// Proven: every credential that holds the person scope proves its person - the cookie its
	// login, a personal or broker-issued token the owner it names.
	return model.Actor{Kind: "user", ID: model.CanonicalLogin(person), Act: act, Proven: true}
}

func (s *Server) ActSessionFromBody(w http.ResponseWriter, r *http.Request, actor model.Actor, supplied *model.Actor) (model.Actor, bool) {
	acting, session, err := apiform.ActingSession(r.Context(), actor, supplied, MayNameSessionIn(s.Database()))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Actor{}, false
	}
	if session != "" {
		if err := s.ActThroughSession(r, session); err != nil {
			s.WriteHandlerError(w, r, err)
			return model.Actor{}, false
		}
	}
	return acting, true
}

func MayNameSessionIn(q Queryer) func(ctx context.Context, person model.Actor, session string) error {
	return func(ctx context.Context, person model.Actor, session string) error {
		return PathSessionPersonRefusal(ctx, q, person, session)
	}
}

func (s *Server) CallerHoldsScope(r *http.Request, scope string) bool {
	actor, _, ok := AdmittedCallerOf(r)
	return ok && actor.Credential.Holds(scope)
}

// blockBoundError is what a route answers an itemblocks.Check with: nil where the body broke no
// rule, else the refusal the typed error words, under the code that rule is refused by. A bound
// broken (itemblocks.CapExceeded names the block, itemblocks.CountExceeded the count) carries
// CAP_EXCEEDED, the code every cap refusal carries; a body holding an ask block
// (itemblocks.DecisionBlock) carries DECISION_BLOCK_IN_BODY, since what it is refused for is
// what it holds rather than how long it is. Every route that checks a body calls this one
// helper, so a route added later cannot word the same refusal differently.
func BlockBoundError(err error) *apicode.Refused {
	if err == nil {
		return nil
	}
	var decision *itemblocks.DecisionBlock
	if errors.As(err, &decision) {
		return Errorf(apicode.DecisionBlockInBody, "%s", err)
	}
	return Errorf(apicode.CapExceeded, "%s", err)
}

func CapExceeded(w http.ResponseWriter, r *http.Request, field string, length, limit int) {
	err := apiform.CapExceeded(field, length, limit)
	WriteError(w, r, err.Code, err.Message)
}

// requireUUIDPath rejects a `{id}` path value that is no id with 400 code, the kind's
// <KIND>_ID_INPUT, before it reaches a uuid column (where pgx would surface it as a 500). kind
// names the id in the message: "ask", "comment", "message", and the kinds apiform.IDPathProblem words as
// whole uuids.
//
// The value it reads is the one the prefix layer left (ResolveIDPrefixes): an id written as a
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
		WriteError(w, r, code, apiform.IDPathProblem(kind))
		return false
	}
	return true
}

// maxJSONRequestBytes is the most bytes of a JSON body a route reads when its body has no limit of
// its own (routeRow.BodyLimit): the contract's bound, contracts.JSONRequestMaxBytes, which the dashboard
// holds a write of a priority's text within, as the int64 http.MaxBytesReader takes.
const MaxJSONRequestBytes int64 = contracts.JSONRequestMaxBytes

type MaxBytesDiscarder struct{}

func (MaxBytesDiscarder) Header() http.Header { return nil }

func (MaxBytesDiscarder) Write(value []byte) (int, error) { return len(value), nil }

func (MaxBytesDiscarder) WriteHeader(int) {}

// actorInput is the body of every route whose only input is who acts.
type ActorInput struct {
	Actor *model.Actor `json:"actor"`
}

func DecodeJSON(r *http.Request, value any) error {
	return DecodeJSONWithin(r, value, MaxJSONRequestBytes, ErrJSONTooLarge)
}

// DecodeJSONWithin is DecodeJSON for a route whose body has a limit of its own (routeRow.BodyLimit): a body
// past limit bytes is tooLarge, the 413 that route answers one with.
func DecodeJSONWithin(r *http.Request, value any, limit int64, tooLarge *apicode.Refused) error {
	body, err := ReadJSONBody(r, value, limit, tooLarge)
	if err != nil {
		return err
	}
	LogUndeclaredMembers(r, value, body)
	return nil
}

// DecodeJSONBody is DecodeJSON for a route that reads its body's bytes again for what the decoded
// value cannot say, such as whether a member was there at all (ReplaceFieldsRefusal); it answers
// them. Exported for packages/pi-legion/scripts/skill-scenarios, which finds it by this name.
func DecodeJSONBody(r *http.Request, value any) ([]byte, error) {
	body, err := ReadJSONBody(r, value, MaxJSONRequestBytes, ErrJSONTooLarge)
	if err != nil {
		return nil, err
	}
	LogUndeclaredMembers(r, value, body)
	return body, nil
}

// readJSONBody decodes r's body, at most limit bytes of it, into value and returns the bytes it
// read, for the caller to judge the members value does not declare by. A body past limit is
// tooLarge, the 413 the route answers one with. Once readJSONBodyAllowingNUL has decoded and
// checked the body, an issue write's dependency list included, unstorableJSON refuses a U+0000
// in any string.
func ReadJSONBody(r *http.Request, value any, limit int64, tooLarge *apicode.Refused) ([]byte, error) {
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
// refuses its file part's (DocumentTextRefusal). Each of the four ignores a U+0000 in a member its
// body does not declare. A body that checks its own members (routing.JSONBodyValidator: an issue write's
// dependency list) checks them once its first JSON value decodes and before bytes after that value
// are refused, as the decode's own type faults are.
func ReadJSONBodyAllowingNUL(r *http.Request, value any, limit int64, tooLarge *apicode.Refused) ([]byte, error) {
	if refusal := JsonContentTypeRefusal(r); refusal != nil {
		return nil, refusal
	}
	r.Body = http.MaxBytesReader(MaxBytesDiscarder{}, r.Body, limit)
	body, err := DecodeJSONValue(r.Body, value, tooLarge)
	if err != nil {
		return nil, err
	}
	if err := CheckCommentAfterBody(r); err != nil {
		return nil, err
	}
	return body, nil
}

func DecodeJSONValue(body io.Reader, value any, tooLarge *apicode.Refused) ([]byte, error) {
	read, decoder, err := ReadWholeJSON(body)
	if _, tooLong := errors.AsType[*http.MaxBytesError](err); tooLong {
		return nil, tooLarge
	}
	if err != nil {
		return nil, InvalidJSONBody(err)
	}
	if err := decoder.Decode(value); err != nil {
		if naming, ok := value.(routing.JSONFaultNamer); ok {
			err = naming.FirstJSONFault(read, err)
		}
		return nil, InvalidJSONBody(err)
	}
	if checked, ok := value.(routing.JSONBodyValidator); ok {
		if err := checked.ValidateJSONBody(read); err != nil {
			return nil, err
		}
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, Errorf(apicode.InvalidJSON, "request body must contain one JSON value")
	}
	return read, nil
}

// ReadWholeJSON reads body to its end before any of it is decoded, since a request waits for room
// for a large body at the body's end (LargeBodies). A body past its limit, or one the server refused,
// is not decoded. The decoder of a body that another error cut meets that error where the bytes end.
func ReadWholeJSON(body io.Reader) (read []byte, decoder *json.Decoder, err error) {
	read, err = io.ReadAll(body)
	if _, tooLong := errors.AsType[*http.MaxBytesError](err); tooLong || BodyRefused(err) {
		return nil, nil, err
	}
	return read, json.NewDecoder(io.MultiReader(bytes.NewReader(read), endsWith{err})), nil
}

type endsWith struct{ err error }

func (e endsWith) Read([]byte) (int, error) { return 0, cmp.Or(e.err, io.EOF) }

// RefusedBodyError is the end of a body whose request the server refused while it read that body.
type RefusedBodyError struct{ Refusal error }

func (e RefusedBodyError) Error() string { return e.Refusal.Error() }

func (e RefusedBodyError) Unwrap() error { return e.Refusal }

func BodyRefused(err error) bool {
	_, refused := errors.AsType[RefusedBodyError](err)
	return refused
}

// ReadPastForm reads what follows a form's last boundary, as ReadWholeJSON reads a body to its end.
// A connection that breaks there doesn't fail it, since the form is whole. A body past its limit
// does, and so does a refused one.
func ReadPastForm(body io.Reader) error {
	_, err := io.Copy(io.Discard, body)
	if tooLong, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return tooLong
	}
	if BodyRefused(err) {
		return err
	}
	return nil
}

func InvalidJSONBody(err error) error {
	return Errorf(apicode.InvalidJSON, "invalid JSON body: %s", JSONFaultText(err))
}

// WriteTreesJSON answers r with body, a list whose texts carry display trees where r asked for them.
// With trees the body goes out as it is encoded, since one text can repeat its tree in every row and
// the whole answer is then many times the size of what the server read. It goes out under a 200 that
// is already sent, so a body that fails on the way ends the connection instead of passing for whole.
func WriteTreesJSON(w http.ResponseWriter, r *http.Request, body any) {
	if !texttrees.Wanted(r) {
		routing.WriteJSON(w, http.StatusOK, body)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	err := encodeJSONLine(w, body)
	if err == nil {
		return
	}
	if r.Context().Err() == nil || !accesslog.MarkClosedByClient(w) {
		accesslog.NoteStreamEnd(r.Context(), accesslog.StreamEndWrite)
		slog.Warn("dispatch: an answer with trees ended before its last byte", "error", err)
	}
	panic(http.ErrAbortHandler)
}

func encodeJSONLine(out io.Writer, body any) error {
	if err := jsonv2.MarshalWrite(out, body, json.DefaultOptionsV1()); err != nil {
		return fmt.Errorf("encode JSON: %w", err)
	}
	if _, err := io.WriteString(out, "\n"); err != nil {
		return fmt.Errorf("end the JSON line: %w", err)
	}
	return nil
}

type ErrorBody = refusalform.ErrorBody

// writeError is the error writer of both API versions: it answers code in the refusal form of the
// request's route (RequestRefusalForm), with its v1 name and status on a /api/v1 route and its v2
// ones on a /api/v2 route, as {code, error} or as a problem. A code the
// version does not answer - the zero Code, a code of the other version alone, or a code whose
// status is the call's (writeErrorAt) - is the server's own mistake, answered 500 INTERNAL
// with the site that wrote it logged (apirefusal.RenderCode). So a v2-only code written on a
// /api/v1 route answers 500: a handler or helper both versions share must never return or write a
// v2-only code (one /api/v1 alone answers likewise on /api/v2); a refusal only /api/v2 gives is
// decided on a path only /api/v2 takes. Where the Legion fence refused a transaction of the
// request's write (FenceRefusal), it answers that refusal in place of any other code.
func WriteError(w http.ResponseWriter, r *http.Request, code apicode.Code, message string) {
	if writeFenceRefusal(w, r, code) {
		return
	}
	apirefusal.Write(w, r, RequestRefusalForm(r), code, message)
}

// writeErrorAt is writeError for a code whose status is the call's (apicode.AnswerNotKept takes
// the status of the first answer a keyed write could not keep): it answers that code at status,
// and any other code as writeError answers a code the version does not answer.
func writeErrorAt(w http.ResponseWriter, r *http.Request, code apicode.Code, status int, message string) {
	if writeFenceRefusal(w, r, code) {
		return
	}
	apirefusal.WriteAt(w, r, RequestRefusalForm(r), code, status, message)
}

func WriteBody(w http.ResponseWriter, r *http.Request, code apicode.Code, callStatus int, build func(name string) any) {
	if writeFenceRefusal(w, r, code) {
		return
	}
	apirefusal.WriteBody(w, r, RequestRefusalForm(r), code, callStatus, build)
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
	s.PublishAt(ctx, time.Time{}, committed...)
}

func (s *Server) PublishAt(ctx context.Context, at time.Time, committed ...model.Event) {
	s.publishUnnamedAt(ctx, at, committed)
	events.ObserveCommitted(ctx, committed...)
}

// publishUnnamed is publish for events that the write's answer does not name: write_recipients
// lists neither their ids nor whom they reach. A reply publishes so the receipt of the attempt it
// answers, since its answer names whom the reply itself reaches.
func (s *Server) PublishUnnamed(ctx context.Context, committed ...model.Event) {
	s.publishUnnamedAt(ctx, time.Time{}, committed)
}

func (s *Server) publishUnnamedAt(ctx context.Context, at time.Time, committed []model.Event) {
	s.Deps.Events.PublishAt(at, committed...)
	s.StoreEventDisplayTrees(ctx, committed)
}

// PublishFirst has ledger publish the events of a write before the write gives its owner back
// (docs.Ledger.AfterPublish).
func (s *Server) PublishFirst(ctx context.Context, ledger *docs.Ledger, written ...*model.Event) {
	ledger.AfterPublish(func() { s.PublishAt(ctx, ledger.CommittedAt(), AppendedEvents(written...)...) })
}

// clock is the clock the server's timers run on and the write of a deploy and every route that judges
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

// CheckInClock is the clock check-ins are judged by: Deps.CheckInClock, else Clock.
func (s *Server) CheckInClock() checkins.Clock {
	if s.Deps.CheckInClock != nil {
		return s.Deps.CheckInClock
	}
	return s.Clock()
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

// begin opens a transaction of the shared pool. Under a BoundedTransaction context it sets
// Postgres's limits before it answers (limitToTransactionBound), so they hold from before the
// caller's first lock.
func (s *Server) Begin(ctx context.Context) (pgx.Tx, error) {
	return s.BeginWith(ctx, pgx.TxOptions{})
}

func (s *Server) BeginWith(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return nil, Errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, options)
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	if err := limitToTransactionBound(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		return nil, fmt.Errorf("set the transaction's bound: %w", err)
	}
	return docs.FenceTransactionSchema(ctx, tx), nil
}

// BeginInTurn opens a write's transaction once the write has its turn (store.Pool.BeginInTurn). Under
// WithTransactionBound each transaction that it opens has Postgres's limits from before its first lock.
func (s *Server) BeginInTurn(ctx context.Context, opening func(ctx context.Context, tx pgx.Tx) error) (pgx.Tx, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	bound, bounded := ctx.Value(turnBoundKey{}).(*TransactionBound)
	if !bounded {
		return fencedInTurn(ctx, opening, pool.BeginInTurn)
	}
	tx, err := fencedInTurn(ctx, opening, func(ctx context.Context, opening turnOpening) (pgx.Tx, error) {
		return pool.BeginInTurnWithin(ctx, bound.start, opening)
	})
	if err != nil && bound.passed {
		return nil, fmt.Errorf("%w: %w", ErrTransactionPastBound, err)
	}
	return tx, err
}

// BeginInTurnLoading is BeginInTurn for a write that loads something first
// (store.Pool.BeginInTurnLoading). It sets no bound of WithTransactionBound.
func (s *Server) BeginInTurnLoading(ctx context.Context, load store.TurnLoad, opening func(ctx context.Context, tx pgx.Tx) error) (pgx.Tx, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	return fencedInTurn(ctx, opening, func(ctx context.Context, opening turnOpening) (pgx.Tx, error) {
		return pool.BeginInTurnLoading(ctx, load, opening)
	})
}

type turnOpening = func(ctx context.Context, tx pgx.Tx) error

func fencedInTurn(ctx context.Context, opening turnOpening, begin func(ctx context.Context, opening turnOpening) (pgx.Tx, error)) (pgx.Tx, error) {
	var fenced pgx.Tx
	if _, err := begin(ctx, func(turn context.Context, tx pgx.Tx) error {
		fenced = docs.FenceTransactionSchema(ctx, tx)
		return opening(turn, fenced)
	}); err != nil {
		return nil, err
	}
	return fenced, nil
}

// Database is what a rule reads through: the pool, or, where this server has none, a Queryer whose
// every read answers 503 DATABASE_UNAVAILABLE. A rule that needs a read refuses then, and is never
// left out.
func (s *Server) Database() Queryer {
	pool, err := s.ReadyPool()
	if err != nil {
		return RefusedQueryer{Err: err}
	}
	return pool
}

// BeginProjectWrite opens the transaction of a write on project key once the write has its turn.
func (s *Server) BeginProjectWrite(ctx context.Context, key string) (pgx.Tx, error) {
	return s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.ProjectOwner(key))
	})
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
// the lock RequireOpenOwnerStatus takes, without the closed refusal, for the writes a closed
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
// request's caller does not read (access.HidesIssue) answers pgx.ErrNoRows, as a key no issue has, reading
// nothing.
func IssueStatus(ctx context.Context, key string, read OwnerRead) (string, bool, error) {
	if access.HidesIssue(ctx, key) {
		return "", false, pgx.ErrNoRows
	}
	var status string
	var open bool
	if err := read(ctx, store.IssueOwner(key), issueStatusRead, []any{key}, &status, &open); err != nil {
		return "", false, err
	}
	return status, open, nil
}

// ClosedWrite says, of one write that takes the owner's lock through ownerStatus, whether a
// closed issue takes it. A closed issue still takes a comment that is not a suggestion, a
// message, their deliveries and an agent's reply to one (takenWhenClosed); every other write that
// asks here -- an ask, a suggestion, an upload, a document edit and a named version (before the
// document service is called), a handoff, a review, an action on an existing comment -- is
// refusedWhenClosed. The writes that read the issue row for themselves never reach this and
// refuse on their own: a claim (issue_claim.go), a PATCH outside a closed issue's allow-list
// (issue_patch.go), a check result, which a closed issue takes for an after_merge or
// default_branch check (results.go), and a document rebuild with supplied markdown
// (api/documents/artifact_rebuild.go), which the document service refuses with docs.ErrIssueClosed
// (docs/rebuild.go; writeHandlerError turns it into the same 409 ISSUE_CLOSED).
type ClosedWrite bool

const (
	TakenWhenClosed   ClosedWrite = false
	RefusedWhenClosed ClosedWrite = true
)

// errIssueClosed is the refusal of a write that a closed issue does not take.
var ErrIssueClosed error = Errorf(apicode.IssueClosed, "issue is closed")

// refuseClosed is the one place the writes that take the owner's lock through ownerStatus refuse
// a closed owner: the locked checks (RequireOpenOwnerStatus, lockCommentOwner, lockedComment) and
// the pooled pre-check a comment with mentions and an upload make before their transaction opens
// (refuseOwnerBeforeLocking) all decide here. It is not every closed-issue refusal the API
// makes: ClosedWrite names the writes that decide for themselves. open is what the owner's row
// read (ownerStatus, issueStatus): an issue is open until it closed, and a project document
// always is.
func RefuseClosed(open bool, write ClosedWrite) error {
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

func (s *Server) SettingsWriter(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	if s.CallerHoldsScope(r, model.ScopePerson) {
		return s.ActingPerson(w, r)
	}
	if !ActorNamesWriter(supplied) {
		sent := RequestSessionSent(r)
		apiform.WarnLoneCR(r.Context(), "session", sent)
		if session := strings.TrimSpace(sent); session != "" {
			supplied = &model.Actor{Kind: "session", ID: session}
		}
	}
	return s.RequireActor(w, r, supplied)
}
