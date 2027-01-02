package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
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

// Deps are the API's application dependencies. A module's new field goes in its part, in
// deps_<module>.go.
//
// JoinOpenAPI is the served /api/v2 document with the modules' operations in it, given the one of
// the server's own rows; nil serves the rows' alone.
type Deps struct {
	ProcessRoles roles.Set

	// Store runs its statements as the tables' owner, whom no row policy holds.
	Store *store.Store
	// Requests runs a caller's statement on the request pool, and takes the caller from the statement's
	// context (store.WithViewer). The row policies hold that statement where row security is on or a
	// person is limited, and it runs as the tables' owner in every other state. Requests is Store where
	// the process opened no request pool.
	Requests *store.Store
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
	JoinOpenAPI         func(rendered []byte) ([]byte, error)
	// Embedder embeds a search request's query for meaning search (LEGION-549), and its Identity
	// is the only one search compares queries with (INFRA-393); nil means Dispatch has no
	// embedder, and search answers keyword-only on every request, always setting
	// SearchResponse.Degraded.
	Embedder embed.Embedder
	// RewriteDefine is a person's Rewrite and Define (rewrite_define.go); nil is
	// a deployment that sets no model group for them (cmd/dispatch:
	// DISPATCH_REWRITE_DEFINE_MODEL_*), whose Rewrite and Define routes answer 503.
	RewriteDefine            *RewriteDefine
	AskCompare               *AskCompare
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
	GoingClaimClock      clock.Clock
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
	CheckInClockHook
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
// that ends while work still runs. It reports false, and runs nothing, once a stop began.
func (s *Server) GoReadWorker(ctx context.Context, work func()) bool {
	ended := store.RoomAttemptFrom(ctx).StartRead()
	if !s.Hooks.aroundReadWorker(func() {
		defer ended()
		work()
	}, func(work func()) bool { return s.ReadWork.Go(work) }) {
		ended()
		return false
	}
	return true
}

//carry:part meaning_slots.go

// liveSocketPattern is the path of the live socket, which register mounts beside the table: the
// route whose request line reads the page's build off the query (accesslog.LiveSocketRoute).
const LiveSocketPattern = accesslog.LiveSocketRoute

//carry:part caller_identity.go

var ErrShuttingDown = Errorf(apicode.ShuttingDown, "the server is shutting down")

func InputErrorf(input string, code apicode.Code, format string, args ...any) *apicode.Refused {
	return apicode.RefuseInput(input, code, format, args...)
}

//carry:part caller_identity.go

//carry:part json_bodies.go

//carry:part limited_tokens.go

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

//carry:part caller_identity.go

// asOfParameter is the query parameter that asks a read for what existed at a past time.
const AsOfParameter = "as_of"

//carry:part acting_person.go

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
// (CanonicalizeUUIDPath), so this parse only decides whether the value is an id at all.
func RequireUUIDPath(w http.ResponseWriter, r *http.Request, kind string, code apicode.Code) bool {
	if _, err := uuid.Parse(r.PathValue("id")); err != nil {
		WriteError(w, r, code, apiform.IDPathProblem(kind))
		return false
	}
	return true
}

//carry:part json_bodies.go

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

// CheckInClock judges check-ins: their due times, next due times, marks and the now a check-in
// answer gives. It gives the time alone (checkins.Clock): no check-in waits on a timer or a deadline
// of its own.
func (s *Server) CheckInClock() checkins.Clock { return s.Deps.checkInClock(s.Clock()) }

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

// Begin opens a transaction of the store that the request's statements use (StoreOf). Under a BoundedTransaction context it sets
// Postgres's limits before it answers (limitToTransactionBound), so they hold from before the
// caller's first lock.
func (s *Server) Begin(ctx context.Context) (pgx.Tx, error) {
	return s.BeginWith(ctx, pgx.TxOptions{})
}

func (s *Server) BeginWith(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	held := s.StoreOf(ctx)
	if held == nil || held.Pool == nil {
		return nil, Errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	tx, err := held.Pool.BeginTx(ctx, options)
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	if err := limitToTransactionBound(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		return nil, fmt.Errorf("set the transaction's bound: %w", err)
	}
	return docs.FenceTransactionSchema(ctx, tx), nil
}

// BeginInTurn opens a write's transaction once the write has its turn (store.Pool.BeginInTurn), on the store that the
// request's statements use (StoreOf). Under WithTransactionBound each transaction that it opens has Postgres's limits from
// before its first lock.
func (s *Server) BeginInTurn(ctx context.Context, opening func(ctx context.Context, tx pgx.Tx) error) (pgx.Tx, error) {
	pool, err := s.openingPool(ctx)
	if err != nil {
		return nil, err
	}
	bound, bounded := ctx.Value(turnBoundKey{}).(*TransactionBound)
	if !bounded {
		return fencedInTurn(ctx, opening, pool.BeginInTurn)
	}
	tx, err := fencedInTurn(ctx, opening, func(ctx context.Context, opening turnOpening) (pgx.Tx, error) {
		return pool.BeginInTurnWithin(ctx, bound.Start, opening)
	})
	if err != nil && bound.Passed {
		return nil, fmt.Errorf("%w: %w", ErrTransactionPastBound, err)
	}
	return tx, err
}

// BeginInTurnLoading is BeginInTurn for a write that loads something first
// (store.Pool.BeginInTurnLoading). It sets no bound of WithTransactionBound.
func (s *Server) BeginInTurnLoading(ctx context.Context, load store.TurnLoad, opening func(ctx context.Context, tx pgx.Tx) error) (pgx.Tx, error) {
	pool, err := s.openingPool(ctx)
	if err != nil {
		return nil, err
	}
	return fencedInTurn(ctx, opening, func(ctx context.Context, opening turnOpening) (pgx.Tx, error) {
		return pool.BeginInTurnLoading(ctx, load, opening)
	})
}

// BeginInTurnAt is BeginInTurn at one isolation level (store.Pool.BeginInTurnAt). It sets no bound of
// WithTransactionBound.
func (s *Server) BeginInTurnAt(
	ctx context.Context, level pgx.TxIsoLevel, opening func(ctx context.Context, tx pgx.Tx) error,
) (pgx.Tx, error) {
	pool, err := s.openingPool(ctx)
	if err != nil {
		return nil, err
	}
	return fencedInTurn(ctx, opening, func(ctx context.Context, opening turnOpening) (pgx.Tx, error) {
		return pool.BeginInTurnAt(ctx, level, opening)
	})
}

func (s *Server) openingPool(ctx context.Context) (*store.Pool, error) {
	if _, err := s.ReadyPool(); err != nil {
		return nil, err
	}
	return s.StoreOf(ctx).Pool, nil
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

const (
	TakenWhenClosed ClosedWrite = false
)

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

//carry:part acting_person.go
