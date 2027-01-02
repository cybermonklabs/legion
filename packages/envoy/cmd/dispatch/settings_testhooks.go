//go:build testhooks

package main

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/redact"
)

func refusedTestSettings([]string) []string { return nil }

type bootTestSettings struct {
	BlockIndexTestWake       bool
	ApplicationName          *string
	ExtraLeaseCaller         string
	MigrateTestRetryBudget   time.Duration
	DeliveryShortHolds       bool
	IntakeTakeDeadline       clock.Deadline
	CIRepairPassLimit        time.Duration
	DeliveryStandbyReports   bool
	CIOverdueAfter           time.Duration
	SafeDeleteHooks          *safedeletehooks.Switches
	CoverageStatementTimeout time.Duration
	OIDCGiveUp               clock.Deadline
	BrokerTokenGiveUp        clock.Deadline
	CreateStaged             bool
	DeliveryCommit           string
	GoingFrozenSearch        *core.GoingFrozenSearch
	RoomFaults               roombus.FaultSettings
	RouteHooks               core.TestRouteHooks
	EmbedderOff              bool
	PoolBudget               int
	PoolIdle                 time.Duration
	MigrateWaitOnce          bool
	SearchIndexBackground    bool
	ReconcileAtStart         bool
	CIReconcileAtStart       bool
	MergeBotFast             bool
	SearchFillShortHold      bool
	ListenerRosterUncached   bool
	IndexBuildJobOff         bool
	OpenAPIOnFirstRequest    bool
	RoomOutageRenewalPeriod  time.Duration
	LargeTableBytes          int64
	SmallIndexBuildBudget    time.Duration
	ExtraMigrations          string
	RetiredIndexes           []string
}

var testSettingRows = []setting{
	{Name: "DISPATCH_TEST_HOOKS", Required: "no",
		Description: "Taken and ignored: `dispatchd-test`, the build with `-tags testhooks`, mounts the end-to-end tests' hook routes and takes every other `DISPATCH_TEST_*` setting whatever this says. A launcher still sets it to `1` for an older build, which mounts the hooks and takes those settings only with it, also where it has that tag. The production build refuses it, as it refuses every `DISPATCH_TEST_*` setting this table lists." +
			" Each process with test hooks uses a separate PostgreSQL connection to receive test requests from " +
			"its peers. A hook has a v1 path and a v2 path. For v2, remove `/api/v1` and `/_test` from its v1 " +
			"path, then prefix `/api/v2/_test`."},
	{Name: "DISPATCH_TEST_APPLICATION_NAME", Default: "the supplied DSN, service and PostgreSQL environment", Required: "no",
		Description: "Root PostgreSQL application name for a test process, selected after connection settings expand without rewriting `DATABASE_URL` or `options`. A present empty value clears the root name; unset preserves the supplied configuration. Each separate pool puts the root name before its own (`<name>/dispatch-rooms`), and goes by its own name alone when the root name is empty; direct connections and transactions that name themselves keep their names, and a server's sessions end each name with its process identity. Never set it in a deployment."},
	{Name: "DISPATCH_TEST_EXTRA_LEASE_CALLER", Required: "no",
		Description: "Reserve one more lease caller with this name to test that startup refuses an undeclared caller."},
	{Name: "DISPATCH_TEST_SETTLE_DELAY", Default: "`2s`", Required: "no",
		Description: "Document settlement delay for an end-to-end test process; a positive Go duration."},
	{Name: "DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD", Default: "`1m`", Required: "no",
		Description: "Time between passes to resume owed document settlements. It does not change the minimum age of an owed settlement or its deadline. Accepts a positive Go duration."},
	{Name: "DISPATCH_TEST_STREAM_KEEP_PERIOD", Default: "`30s`", Required: "no",
		Description: "Time between stream keeper passes if the connection has a keeper. It does not give the Dispatch publisher stream ownership. Accepts a positive Go duration."},
	{Name: "DISPATCH_TEST_MARK_WAIT", Default: "`1s`", Required: "no",
		Description: "How long a mark a browser says it wrote is waited for before the server answers that the document does not hold it, for an end-to-end test process; a positive Go duration."},
	{Name: "DISPATCH_TEST_UNRECORDED_MARK_TTL", Default: "`1m0s`", Required: "no",
		Description: "How long a mark no comment, ask or suggestion records is kept before the settlement sweep expires it, for an end-to-end test process; a positive Go duration."},
	{Name: "DISPATCH_TEST_ROOM_QUERY_DEADLINE", Default: "the room queries' `500ms` budget from each query's start", Required: "no",
		Description: "When each document room query a test process asks ends, instead of 500 ms after its start. The check of a published write for a lost edit keeps its own deadline. Accepts an RFC 3339 moment or `none` for no end. A test that checks what an answer holds sets its own give-up moment, so a loaded machine does not run out the latency budget a deployment keeps. For an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_ROOM_REREAD", Default: "`on`", Required: "no",
		Description: "`off` stops every check of a test process's live document rooms against the store, so an edit whose room message is lost stays unread and a test can show what the checks repair. `on` or `off`; any other value refuses startup."},
	{Name: "DISPATCH_TEST_ROOM_OUTAGE_RENEWAL", Default: "`on`", Required: "no",
		Description: "`off` stops periodic awareness outage marks in a test process. Initial disconnect announcements, direct awareness queries and reconnect announcements stay active. `on` or `off`; any other value refuses startup."},
	{Name: "DISPATCH_TEST_ROOM_OUTAGE_RENEWAL_PERIOD", Default: "`15s`", Required: "no",
		Description: "Time between two awareness outage marks of a test process whose room bus is down. How long the process answers the mark of another one changes in the same proportion, 25s at the default. A positive Go duration."},
	{Name: "DISPATCH_TEST_ROOM_DROP_LEGACY", Required: "no",
		Description: "Set to `dispatch_doc_awareness`, the one PostgreSQL channel of the document rooms, so a test process ignores its notifications from its start and a test can show what the room bus carries. It serves a process without the `api` role, which has no route to set this. Any other name refuses startup."},
	{Name: "DISPATCH_TEST_STORE_DELIVERY_LIMIT", Default: "`10s`", Required: "no",
		Description: "How long a test process's document room waits for the store to hold an edit before the room fails and closes its connections; a positive Go duration. A test that checks something else sets the time it has left, so a slow save does not close its connections."},
	{Name: "DISPATCH_TEST_ROUTE_ROSTER_TTL", Default: "`5s`", Required: "no",
		Description: "How long a test process's stored listener answer serves issue reads' `route_status` and `GET /api/v1/agents`; a positive Go duration."},
	{Name: "DISPATCH_TEST_CREDENTIAL_CHECK", Default: "`1s`", Required: "no",
		Description: "How often a test process's document sockets and live sockets resolve their caller again, each closing at the first check that refuses it, in place of the one second a deployment checks at; a positive Go duration, for a test that shows what a longer check leaves open."},
	{Name: "DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW", Default: "`12s`", Required: "no",
		Description: "How long a test process's sender keeps trying a listener that is being replaced before a send to a session that is gone settles failed; a positive Go duration."},
	{Name: "DISPATCH_TEST_DEFINE_BOUND", Default: "`2m30s`", Required: "no",
		Description: "Shortens the 150-second bound from starting a Define to finishing it, including any recovered attempt; a positive Go duration of at most `2m30s`."},
	{Name: "DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE", Required: "no",
		Description: "Path of a file of frozen answers of production's search, one JSON line a question (`project`, `words` and `reads`, each read's `answer` the whole JSON `GET /api/v1/search/results` answered), for the card harness (`packages/envoy/scripts/card-questions.sh`) alone and never a real deployment. A card's seeding search, its first search with the question's own words, of a question the file holds takes the question's next read in turn, the n-th such search taking read ((n - 1) mod the question's reads) + 1, answers only after that read's `took_ms`, and logs which read it served the run; a seeding search of a question it does not hold fails the run, and every other search, a later one with the same words included, is the local one. A line with no words or no read, a degraded read, a read whose `took_ms` is below zero and a question named twice are refused at boot."},
	{Name: "DISPATCH_TEST_HORIZON_STALL_AFTER", Default: "`5s`", Required: "no",
		Description: "How long a test process's pending event-horizon observation waits before the process logs its stall warning, in place of the five seconds a deployment waits; a positive Go duration, for an end-to-end test whose wait names the horizon's holder when it gives up."},
	{Name: "DISPATCH_TEST_HORIZON_WARN_EVERY", Default: "`30s`", Required: "no",
		Description: "How often a test process repeats each of its three event-horizon warnings (the stall warning while the stall stands, the failed-observation warning and the failed-persist warning), in place of the thirty seconds a deployment repeats them at; a positive Go duration, for an end-to-end test whose wait names the horizon's holder when it gives up."},
	{Name: "DISPATCH_TEST_EDIT_NOTICE_QUIET", Default: "`30s`", Required: "no",
		Description: "How long a document stays quiet after a person's last settled version before its `artifact.human_edited` notice goes, for an end-to-end test process; a positive Go duration."},
	{Name: blockIndexWakeSetting, Required: "no",
		Description: "Set to `1` to let a test wake the real block-index pass when it releases a held worker lease."},
	{Name: migrateTestRetryBudgetSetting, Required: "no",
		Description: "Set the retry budget for a test of `envoy-dispatch migrate` giving up on a held lock. The production lock timeout is unchanged."},
	{Name: "DISPATCH_TEST_ROSTER_UNCACHED", Required: "no",
		Description: "Set to `1` so every read of the listener's session list (an issue's `route_status`, `GET /api/v1/agents`) asks the listener rather than Dispatch's five-second copy, for an end-to-end test process whose fake listener changes between reads."},
	{Name: "DISPATCH_TEST_EMBEDDER_OFF", Required: "no",
		Description: "Set to `1` so the server builds no embedder whatever `DISPATCH_EMBEDDER` and the AWS SDK's own variables would have built: meaning search answers keyword-only and says so, and the embedding queue does nothing, for an end-to-end test process whose AWS variables address a file store rather than a model service."},
	{Name: "DISPATCH_TEST_CREATE_STAGED", Required: "no",
		Description: "Set to `1` so a test process creates each element its manifest stages for the next version."},
	{Name: "DISPATCH_TEST_RECONCILE_AT_START", Required: "no",
		Description: "Set to `1` so a test process runs the delivery reconcile's first pass as it starts, rather than at a random moment within its first 5 minutes, for an end-to-end test that must see a pass inside its window."},
	{Name: "DISPATCH_TEST_MIGRATE_WAIT_ONCE", Required: "no",
		Description: "Set to `1` to make `migrate wait` report the result of its first database check without applying `--timeout`. The test that starts the command must bound the process."},
	{Name: "DISPATCH_TEST_VERSION_PASS_INTERVAL", Default: "`30s`", Required: "no",
		Description: "Wait before the version pass's first call and after each call in a test process, instead of the 30 seconds before the first call and the 2 or 30 seconds after each that a deployment waits; a positive Go duration."},
	{Name: "DISPATCH_TEST_TABLE_COPY_INTERVAL", Default: "`30s`", Required: "no",
		Description: "Every wait of a job that copies an old table into a new one in a test process: before its first step, after a step that met a lock, failed or found a difference, and between two looks at the open transactions, instead of the 30 seconds, 2 seconds, 1 minute, 1 hour and 5 seconds that a deployment waits; a positive Go duration."},
	{Name: "DISPATCH_TEST_MERGE_BOT_FAST", Required: "no",
		Description: "Set to `1` so a test process's merge bot ticks every second, claims its staging step every 2 seconds and cancels a staging whose run has not started after 10 seconds, in place of a deployment's minute, 2 minutes and 10 minutes, for an end-to-end test whose holds, verdicts and recoveries need repeated polls."},
	{Name: "DISPATCH_TEST_OPENAPI_ON_FIRST_REQUEST", Required: "no",
		Description: "Set to `1` so a test process renders each of its OpenAPI documents (`/api/v2` and `/api/internal`) on the first request for it, rather than during startup before it serves its application routes, for an end-to-end test that starts many processes and never reads them. Such a process starts when a render would fail, and the request answers the failure."},
	{Name: "DISPATCH_TEST_CI_RECONCILE_INTERVAL", Default: "`5m`", Required: "no",
		Description: "How often the legacy CI reconcile runs in a test process; a positive Go duration."},
	{Name: "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE", Default: "the CI reconcile interval after the pass starts", Required: "no",
		Description: "When a legacy CI reconcile pass ends in a test process. Accepts an RFC 3339 moment or `none` for no end."},
	{Name: "DISPATCH_TEST_DB_SAMPLE_INTERVAL", Default: "`1m`", Required: "no",
		Description: "How often a test process's database sampler reads the transaction ids, the WAL position and the CI reconcile's oldest owed head that `/metrics` serves, in place of the minute a deployment reads them at; a positive Go duration, for an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_DB_SIZE_INTERVAL", Default: "`24h`", Required: "no",
		Description: "How often a test process reads the size of each table and index of its schema that `/metrics` serves, in place of the day a deployment reads them at; a positive Go duration, for an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_DB_SIZE_RETRY", Default: "`1m`", Required: "no",
		Description: "How long a test process waits after a failed or incomplete table/index size read. A positive Go duration of at most `1m`, capped at the normal read interval. It shortens a lock-recovery test without changing the daily interval after a complete read. For an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_DELIVERY_SHORT_HOLDS", Required: "no",
		Description: "Set to `1` to halve the lease expiry, renewal and standby poll intervals of the delivery intake in a test process, and to deliver an event whose write was not stored again after 1 second instead of 10. The loss margin does not change."},
	{Name: "DISPATCH_TEST_DELIVERY_STANDBY_REPORTS", Required: "no",
		Description: "Set to `1` to report each standby decision of a test process's delivery intake without changing its lease or timers."},
	{Name: "DISPATCH_TEST_INTAKE_TAKE_DEADLINE", Default: "5 seconds after each try's start", Required: "no",
		Description: "When each try of a test process's delivery and Legion state intakes to take their durables' holds ends, instead of 5 seconds after the try's start. Accepts an RFC 3339 moment or `none` for no end. A test whose processes must log no failed try sets its own give-up moment, so a try a loaded machine makes slow is answered rather than logged as failed. For an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_ENVOY_CALL_DEADLINE", Default: "each call's window: `5s` after the call starts", Required: "no",
		Description: "When each call a test process makes to the Envoy listener ends, instead of 5 seconds after it starts. Accepts an RFC 3339 moment or `none` for no end. A test that holds a call at its stand-in listener until a fact it waits on sets its own give-up moment, so a slow machine does not end the call first. A call whose own context ends sooner still ends then. For an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_REDELIVERY_INTERVAL", Default: "`2m`", Required: "no",
		Description: "How often a test process's webhook redelivery sweep runs, in place of the two minutes a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL", Default: "`5m`", Required: "no",
		Description: "How often a test process's delivery reconcile pass runs, in place of the five minutes a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_CI_OVERDUE_AFTER", Default: "`10m` for the quiet wait, `2m` for each grace", Required: "no",
		Description: "Shortens each wait of a test process's CI repair to this: the quiet a head keeps before its quiet-head read, the least wait between two reads of one object, and the grace after a proof and after a completed job before the owed object is read; a positive Go duration, for an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_CI_REPAIR_PASS_LIMIT", Default: "the delivery reconcile interval", Required: "no",
		Description: "How long one CI repair pass of a test process may take; a positive Go duration, for an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_LEASE_INTERVAL", Required: "no",
		Description: "Paces leased background loops in a test process, including their first tick and lease retries, except loops with their own interval setting. A positive Go duration."},
	{Name: "DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY", Default: "`1h`", Required: "no",
		Description: "How long a test process's delivery reconcile leaves an open pull request of a fork's parent, which Dispatch learned from the fork's commit and no event reaches, after its last read before it reads it again, in place of the hour a deployment leaves it; a positive Go duration, for an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL", Default: "`1m`", Required: "no",
		Description: "How often a test process runs the maintenance sweep and the separate delivery resume loop, in place of the production interval of one minute. A positive Go duration."},
	{Name: "DISPATCH_TEST_SUGGESTION_OUTCOME_PERIOD", Default: "`1m`", Required: "no",
		Description: "How long a test process's suggestion outcome sweep leaves an event or a suggestion to settle, and the least time between two of its passes, in place of the minute a deployment uses for each. A positive Go duration."},
	{Name: "DISPATCH_TEST_HNSW_FREEZE_THRESHOLD", Default: "the server's `autovacuum_freeze_max_age` minus 50000000", Required: "no",
		Integer:     &integerRule{Min: 1, Max: math.MaxInt64, Expected: "a positive int64 age"},
		Description: "Absolute transaction-ID age above which a test process freezes an HNSW heap. A positive int64, never in a deployment."},
	{Name: "DISPATCH_TEST_HNSW_FREEZE_INTERVAL", Default: "`1h`", Required: "no",
		Description: "Fixed cadence of a test process's HNSW freeze pass, with its first tick at startup. A positive Go duration at most `1h`, never in a deployment."},
	{Name: "DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT", Default: "`" + hnswfreeze.LockTimeout.String() + "`", Required: "no",
		Description: "The lock timeout of a test process's HNSW freeze VACUUM: how long it waits behind another session's lock on a heap before it logs `lock_not_taken`, in place of the 30 seconds a deployment waits. A positive Go duration in whole milliseconds, at most `30s`, never in a deployment."},
	{Name: "DISPATCH_TEST_PROCESS_HEARTBEAT", Default: "`" + processes.HeartbeatInterval.String() + "`", Required: "no",
		Description: "How often a test process stamps its row in the registry of live server processes, in place of the heartbeat a deployment runs it at. The live window stays three heartbeat intervals long. A process refused at boot waits that window and one heartbeat for the process that refused it to stop counting as live. A positive Go duration, for an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT", Default: "`10s`", Required: "no",
		Description: "The statement_timeout of a test process's `GET /api/v2/search-coverage` read, in place of the 10 seconds a deployment holds it to; a positive Go duration, for an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT", Default: "`5s`", Required: "no",
		Description: "The lock timeout of each read a test process booted with `DISPATCH_SEARCH_FILL=off` makes of the tables the keyword fill writes, in place of the five seconds a deployment waits; the statement timeout stays one second past it and the client's deadline four seconds past that, unless `DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT` sets the deadline, so a lock wait still ends with Postgres's lock timeout and a read that runs on with its statement timeout. A Go duration of at least `1ms`, since the reads send it to Postgres in whole milliseconds and Postgres reads `0ms` as no lock timeout, for an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT", Default: "`10s`, four seconds past the statement timeout", Required: "no",
		Description: "How long a test process booted with `DISPATCH_SEARCH_FILL=off` waits on its own deadline for each read of whether a table the keyword fill writes holds a row, in place of the four seconds past the statement timeout a deployment waits (ten seconds in all at a deployment's lock timeout); Postgres's own lock timeout (`DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT`) and statement timeout still end the read at the server. A Go duration longer than the statement timeout, for an end-to-end test that stages it past its run so that only Postgres ends the read, and never a real deployment."},
	{Name: "DISPATCH_TEST_BOOT_REPAIR_RETRY", Default: "`1m`", Required: "no",
		Description: "How long a test process waits between attempts at unfinished leased boot repairs, in place of one minute; a positive Go duration. Between rounds of the one-shot repairs this is the first wait, and the wait doubles after each round up to 64 times it."},
	{Name: "DISPATCH_TEST_HTTP_DRAIN", Default: "`11s`", Required: "no",
		Description: "How long a test process's shutdown waits for the requests in flight before its document service settles the documents owed with requests still running, in place of what the stop grace leaves after the document service's fourteen-second budget and a five-second reserve: the default `11s` is that drain at a deployment's thirty-second stop grace, and `DISPATCH_TEST_STOP_GRACE` makes it shorter. A positive Go duration of at most that drain, for an end-to-end test whose request holds the drain."},
	{Name: "DISPATCH_TEST_HTTP_WHOLE_ANSWER_BOUND", Default: "`25s`", Required: "no",
		Description: "The write budget of a test process's whole HTTP answer, measured from its response header, in place of 25 seconds. Accepts a positive Go duration of at most `25s`. Downloads, event frames and upgraded sockets keep their own bounds."},
	{Name: "DISPATCH_TEST_DELIVERY_COMMIT", Default: "every delivery write commits", Required: "no",
		Description: "What a test process does inside the transaction of every write that makes a delivery - a comment with a mention, the edit that adds one, a message to a target, a broadcast, either Retry - after its write batch and before its commit: `hold` logs one line `test hold: delivery write held before commit` naming the post and blocks until the request ends, so an end-to-end run can kill the process between its delivery intents and its commit; `rollback` fails there, so the write rolls back. Unset, every such write commits. For an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_ROUTE_DELAY", Required: "no",
		Description: "`<METHOD> <pattern>=<Go duration>`: every request of that route of the API table waits the duration before the route's handler runs, inside the time its request line and `envoy_dispatch_http_request_duration_seconds` record, for a load test that must see a slow route fail its judge. A positive Go duration and a route the table mounts, or the server refuses to start. For a load test only and never a real deployment."},
	{Name: "DISPATCH_TEST_PLANT_ITEM", Required: "no",
		Description: "`<METHOD> <pattern>=<issue key>`: every 2xx JSON answer of that route of the API table holds one item more, the issue as the server itself reads it, as a member `planted` of an object answer or one element more of an array answer, whoever asked, for a load test's access probe that must count it as a leak. A route the table mounts and an issue key, or the server refuses to start. For a load test only and never a real deployment."},
	{Name: "DISPATCH_TEST_POOL_BUDGET", Required: "no",
		Integer:     &integerRule{Min: int64(store.MinBudget()), Max: math.MaxInt, Expected: fmt.Sprintf("a whole number of connections, at least store.MinBudget's %d", store.MinBudget())},
		Description: fmt.Sprintf("How many connections a test process may open to Postgres in all, the test hooks' own listener among them: its pools are scaled to fit, each scaled down toward, never below, its minimum (the smallest size that still serves its callers, and one connection more for the lease pool), so the processes a test suite starts fit a test server too small for production's pool sizes. A whole number, at least %d, the budget with every pool at its smallest; unset keeps production's sizes, which a deployment never changes.", store.MinBudget())},
	{Name: "DISPATCH_TEST_POOL_IDLE", Default: "`DATABASE_URL`'s, else pgxpool's `30m` idle and `1m` health check", Required: "no",
		Description: "How long a test process keeps an idle Postgres connection open before its pool closes it, applied to the shared pool and every separate pool copied from its configuration (`MaxConnIdleTime`), with `HealthCheckPeriod` set to the larger of a fifth of it and `1s`. A positive Go duration, for an end-to-end test process only and never a real deployment; unset keeps `DATABASE_URL`'s idle time and health-check period, else pgxpool's `30m` and `1m`."},
	{Name: "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT", Default: "`2s`", Required: "no",
		Description: "How long each health probe a test process's shutdown runs to learn whether its database has stopped answering may take, in place of the two seconds a deployment's probe takes at most, with an eighth of it between two probes (a deployment's 250 ms at `2s`); a positive Go duration of at most `2s`, the store's own bound on a health probe, which bounds every probe whatever the value, so a longer one is refused at boot; for an end-to-end test whose database stops answering at shutdown, which waits three failed probes out before the process exits."},
	{Name: "DISPATCH_TEST_BOOT_PROBE_TIMEOUT", Default: "`30s`", Required: "no",
		Description: "How long the first probe of the database at a test process's start may take before the process says that it retries, in place of the thirty seconds a deployment allows; a positive Go duration of at most `30s`, so a longer one is refused at boot; for an end-to-end test whose database does not answer that probe."},
	{Name: "DISPATCH_TEST_STOP_GRACE", Default: "`30s`", Required: "no",
		Description: "The stop grace a test process's shutdown fits in, in place of the thirty seconds a deployment's runtime allows between SIGTERM and SIGKILL. It sets two things: the exit deadline, five seconds before the grace ends, that the shutdown work which takes one is given (the NATS exit, the lease exit, the events outbox wait and the access log drain), and, unless `DISPATCH_TEST_HTTP_DRAIN` is set, how long the process waits for the requests in flight: what the grace leaves after the document service's fourteen-second budget and that reserve. Nothing in the process stops it when the grace ends; that is the runtime's SIGKILL, which a test process does not get. A positive Go duration longer than `19s` and at most `30s`, so a longer one, or one that leaves the drain no time, is refused at boot; for an end-to-end test that holds a write through the shutdown, which waits the grace out."},
	{Name: "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT", Default: "`5s` for the keyword fill, `2s` for search upkeep and the embedding queue", Required: "no",
		Description: "How long a test process's search holds may each take to be released as the process stops: the keyword fill's, in place of the five seconds (the hold's renewal interval) a deployment allows, and search upkeep's and the embedding queue's, in place of the two seconds a deployment allows each, a longer value being cut to two seconds for them; a positive Go duration of at most `5s`, so a longer one is refused at boot. The renewal interval of the keyword fill's hold bounds each release of it whatever the value, and `DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD` shortens that interval below five seconds; for an end-to-end test whose database stops answering at shutdown, which waits the releases out."},
	{Name: "DISPATCH_TEST_CI_RECONCILE_AT_START", Required: "no",
		Description: "Set to `1` to run the first legacy CI reconcile pass at startup."},
	{Name: "DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY", Default: "`10s`", Required: "no",
		Description: "How often a test process's keyword fill, standing by, tries for the fill's hold with no wake, in place of the ten seconds a deployment waits; a positive Go duration of at most `10s`, so a test shortens the retry and never lengthens it, for an end-to-end test that watches a process over several retries."},
	{Name: "DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD", Required: "no",
		Description: "Set to `1` to use a shorter keyword-fill hold in failover tests. The processes still take, renew, and lose the hold in PostgreSQL."},
	{Name: "DISPATCH_TEST_SEARCH_INDEX_BACKGROUND", Required: "no",
		Description: "Set to `1` to have a test process's step-off boot and `envoy-dispatch migrate` read `search_items` as larger than the size up to which they build the search indexes, whatever the table's size, so they build none and the serving process builds them in the background once it serves, as on a deployment's large table. For an end-to-end test only, and never a real deployment."},
	{Name: "DISPATCH_TEST_SEARCH_INDEX_RETRY", Default: "`1m0s`", Required: "no",
		Description: "How long a test process's background build of the search indexes waits before it tries again after a try another session's advisory lock held off or that failed, in place of the minute a deployment waits; a positive Go duration of at most `1m0s`, so a test shortens the retry and never lengthens it."},
	{Name: "DISPATCH_TEST_LARGE_TABLE_BYTES", Default: fmt.Sprintf("`%d`", store.LargeTableBytes), Required: "no", Integer: positiveInteger,
		Description: "The size in bytes of the largest table on which a test process builds an index in the release path, in place of a deployment's bound: its migration runner records a marked index build of a larger table as owed instead of building it, and its boot leaves the search indexes of a larger `search_items` to the background. A positive integer, so a test's table of a few rows reads as large, for an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_SMALL_INDEX_BUILD_BUDGET", Default: "`" + store.SmallIndexBuildBudget.String() + "`", Required: "no",
		Description: fmt.Sprintf("The wall time one migration run of a test process's server start or `envoy-dispatch migrate` gives all its marked index builds of tables at or below the large-table bound, in place of the `%s` a deployment gives them; the operator's commands keep `%s`. A small build still running at its end is cancelled and recorded as owed, and each later small build of the run is recorded as owed at once. A positive Go duration of at most `%s`, so a test shortens the budget and never lengthens it, for an end-to-end test whose stalled small build spends it in seconds.", store.SmallIndexBuildBudget, store.SmallIndexBuildBudget, store.SmallIndexBuildBudget)},
	{Name: "DISPATCH_TEST_MIGRATIONS", Required: "no",
		Description: "A directory of migrations a test process applies beside the ones its binary embeds, each named as theirs are (`<version>_<name>.up.sql`, and a `.down.sql` beside it where it has one) with a version none of theirs carries, so a test process applies, and owes, marked index builds of its own. A directory, for an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_INDEX_BUILD_JOB_OFF", Required: "no",
		Description: "Set to `1` so a test process starts no background job that builds the indexes its migration runner recorded as owed, for an end-to-end test that holds an index owed while the process serves."},
	{Name: "DISPATCH_TEST_INDEX_BUILD_RETRY", Default: "`" + platform.OwedIndexBuildRetry.String() + "`", Required: "no",
		Description: fmt.Sprintf("How long a test process's background job that builds the indexes its migration runner recorded as owed waits after a round before its next one, in place of the minute a deployment waits; a positive Go duration of at most `%s`, so a test shortens the wait and never lengthens it, for an end-to-end test whose held key or lock keeps a round off.", platform.OwedIndexBuildRetry)},
	{Name: "DISPATCH_TEST_INDEX_BUILD_OVERDUE", Default: "`" + platform.IndexBuildOverdueAfter.String() + "`", Required: "no",
		Description: fmt.Sprintf("How long an index may be owed before a test process's overdue check writes `dispatch: an index build is overdue` for it at each read, in place of the six hours a deployment allows; a positive Go duration of at most `%s`, so a test shortens the age and never lengthens it, for an end-to-end test whose index is owed for seconds.", platform.IndexBuildOverdueAfter)},
	{Name: "DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY", Default: "`" + platform.IndexBuildOverdueEvery.String() + "`", Required: "no",
		Description: fmt.Sprintf("How often a test process's overdue check reads the owed index builds, in place of a deployment's interval, whose default is 1 hour; a positive Go duration of at most `%s`, so a test shortens the interval and never lengthens it, for an end-to-end test that waits for several reads.", platform.IndexBuildOverdueEvery)},
	{Name: "DISPATCH_TEST_RETIRED_INDEXES", Required: "no",
		Description: "Indexes a test process retires beside the ones its binary retires, comma-separated `schema.table.index` entries such as `public.my_table.my_index`: the process neither builds nor reports such an index, and once it serves it drops the index and deletes its declaration, as it does for a retired index. For an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_RATE_READING_BEFORE_RESET", Default: "`45s`", Required: "no",
		Description: "How long before a counter's reset a test process's GitHub rate reading takes its before-reset pass, in place of the forty-five seconds a deployment leads by; a positive Go duration of at most `60s`, the last minute before a reset, since a pass due earlier than that marks no reset tried and the process would read GitHub again at once, for an end-to-end test that waits for the before-reset reading."},
	{Name: "DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD", Default: "`1m`", Required: "no",
		Description: "How often a test process publishes its GitHub API use. Accepts a positive Go duration up to one minute."},
	{Name: "DISPATCH_TEST_OIDC_DISCOVERY_RETRY", Default: "`1s` first wait, `5s` spacing", Required: "no",
		Description: "The first background wait and the minimum time between failed OIDC discovery attempts for both issuers, in place of a deployment's one-second wait and five-second spacing; a positive Go duration of at most `1s`, so an end-to-end test can watch discovery recover without lengthening either wait."},
	{Name: "DISPATCH_TEST_OIDC_GIVE_UP", Default: "each read's own bound: `10s` after it starts; a lapsed sign-in's membership refresh: `15s` after it starts", Required: "no",
		Description: "When each read a test process makes of an OIDC issuer ends, instead of 10 seconds after it starts: each discovery attempt of the sign-in issuer and of the service-account token issuers, each read of their key sets and of Identity-Aware Proxy's, and each code exchange, refresh and revocation at the sign-in issuer. The same moment bounds each refresh of a lapsed sign-in's membership instead of its 15 seconds. Accepts an RFC 3339 moment or `none` for no end. A test whose own stand-in issuer a loaded machine makes slow sets its own give-up moment, so the process waits for the issuer's answer rather than ending the read first. An OIDC read whose own context ends sooner still ends then; a shared membership refresh does not inherit a single request's cancellation or deadline."},
	{Name: "DISPATCH_TEST_BROKER_TOKEN_GIVE_UP", Default: "each wait's own bound: `5s` for the broker's introspection, `2s` for the proof's spend", Required: "no",
		Description: "When each wait of a test process's broker-token check ends: the introspection the broker answers, instead of 5 seconds after it starts, and the spend of the token's DPoP proof in its database, instead of 2 seconds after it starts. Accepts an RFC 3339 moment, or `none` for no end of its own: PostgreSQL's 30-second role statement timeout still ends the spend. A test whose loaded machine makes its own stand-in broker or database slow sets its own give-up moment, so the process checks the token rather than answering `503 BROKER_UNAVAILABLE` or `503 PROOF_STORE_UNAVAILABLE` first. A wait whose own context ends sooner still ends then. For an end-to-end test only and never a real deployment."},
	{Name: "DISPATCH_TEST_RUM_INTAKE_ORIGIN", Required: "no",
		Description: "Loopback HTTP origin of a local test's RUM capture. Do not include credentials, a path other than `/`, a query or a fragment. Dispatch accepts this setting only with a loopback listener and either trusted-header identity or fenced dev sign-in. A valid override applies only when all four RUM settings are present and the site is supported: Dispatch then sends the batches to this origin instead of Datadog, and the browser still posts them to Dispatch's `/api/v2/rum/forward` and never receives the override. Ordinary cookie mode, OIDC included, refuses the setting at boot."},
	{Name: "DISPATCH_TEST_MODEL_URL", Required: "no",
		Description: "The base URL of a stand-in model, for an end-to-end test process: an absolute http or https URL with a host and no query or fragment, answering Anthropic Messages (`/v1/messages`) and OpenAI Chat Completions (`/chat/completions`). Every model group's calls go to it carrying the placeholder credential `stand-in` rather than a real one, each still naming its group's `_DEPLOYMENT` as its model, so that a test can tell the callers apart, and so do the test models' (`DISPATCH_TEST_MODELS`), each naming its own id; a group beside it takes its `_KIND`, `_DEPLOYMENT`, `_TOKENS_PER_MINUTE` and, for `azure`, `_API_VERSION`, refuses its `_ENDPOINT`, `_KEY_FILE` and `_SCOPE`, and needs no Azure sign-in. A credential in the URL refuses startup."},
	{Name: "DISPATCH_TEST_MODELS", Required: "no",
		Description: "The models a test request may name in its `Dispatch-Test-Model` header, for a test process that scores candidate models: a comma list of `name=kind`, each name once, kind `azure` or `anthropic`. A name is a model's id, or `<id>:<effort>`, which asks that model for that reasoning effort: `off`, `minimal`, `low`, `medium` or `high`; any other effort refuses startup. A name of the id alone asks for its kind's own, as a model group does: no thinking on `anthropic`, no reasoning effort at all on `azure`. A person's Rewrite of an ask and a person's Define that name one call it in place of Rewrite and Define's model group; the name's id is the deployment each request names. A request that names a model this list does not hold is refused 400 `TEST_MODEL_REFUSED`, and the production build refuses every request that names one. The models of each kind are called as that kind's `DISPATCH_TEST_MODELS_<KIND>_*` settings say."},
	{Name: "DISPATCH_TEST_MODELS_AZURE_ENDPOINT", Required: "when `DISPATCH_TEST_MODELS` names an `azure` model and `DISPATCH_TEST_MODEL_URL` is unset",
		Description: "The base URL `/chat/completions` is appended to for each `azure` test model, an absolute https URL with a host and no query or fragment; the models sign in with the shared Azure sign-in. Refused beside `DISPATCH_TEST_MODEL_URL`, whose stand-in every test model then calls."},
	{Name: "DISPATCH_TEST_MODELS_AZURE_API_VERSION", Required: "no",
		Description: "The `api-version` query value of each `azure` test model's requests; unset, a request sends none."},
	{Name: "DISPATCH_TEST_MODELS_AZURE_SCOPE", Default: "`" + embed.DefaultEntraScope + "`, the scope the embedder asks for", Required: "no",
		Description: "The token scope the `azure` test models' sign-in asks for. Refused beside `DISPATCH_TEST_MODEL_URL`."},
	{Name: "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE", Required: "when `DISPATCH_TEST_MODELS` names an `azure` model", Integer: positiveInteger,
		Description: "Each `azure` test model's ceiling on its share of its deployment's quota, a positive integer, as a model group's `_TOKENS_PER_MINUTE` is. The test models serve Rewrite and Define's rewrites and definitions, so a ceiling not more than the least any of those calls is charged (" + testModelsLeastCharge + " tokens under the default rule sets) refuses startup, and so does a quota not more than it that `DISPATCH_MODEL_DEPLOYMENT_QUOTAS` names for a test model's deployment."},
	{Name: "DISPATCH_TEST_MODELS_ANTHROPIC_ENDPOINT", Required: "when `DISPATCH_TEST_MODELS` names an `anthropic` model and `DISPATCH_TEST_MODEL_URL` is unset",
		Description: "The base URL `/v1/messages` is appended to for each `anthropic` test model, such as the model gateway's: an absolute https URL with a host and no query or fragment, or an http one to a host inside the cluster, as `DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT` says. Refused beside `DISPATCH_TEST_MODEL_URL`, whose stand-in every test model then calls."},
	{Name: "DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE", Required: "when `DISPATCH_TEST_MODELS` names an `anthropic` model and `DISPATCH_TEST_MODEL_URL` is unset",
		Description: "The file holding the key the `anthropic` test models present, read on each call. Refused beside `DISPATCH_TEST_MODEL_URL`."},
	{Name: "DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE", Required: "when `DISPATCH_TEST_MODELS` names an `anthropic` model", Integer: positiveInteger,
		Description: "Each `anthropic` test model's ceiling on its share of its deployment's quota, a positive integer, as a model group's `_TOKENS_PER_MINUTE` is, with the floor `DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE` says for the `azure` test models."},
	{Name: "DISPATCH_TEST_BROKER_IAM_URL", Required: "no",
		Description: "Origin of a stand-in for Google's IAM Credentials, where a test process mints its purpose account's identity token for the broker in place of `https://iamcredentials.googleapis.com`, for an end-to-end test only and never a real deployment: an absolute http(s) URL with a host and no query or fragment. Read only beside `DISPATCH_BROKER_URL`."},
}

var _ = declareSettingGroup(settingGroup{Order: 130, Settings: testSettingRows})

const oidcDiscoveryRetryBound = time.Second

const searchFillTableLockTimeoutFloor = time.Millisecond

func collectBootTestSettings(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.SafeDeleteHooks = &safedeletehooks.Switches{}
	boot.ExtraLeaseCaller = env.get("DISPATCH_TEST_EXTRA_LEASE_CALLER")
	if application, set := env.lookup("DISPATCH_TEST_APPLICATION_NAME"); set {
		boot.ApplicationName = &application
	}
	for _, setting := range []struct {
		name   string
		target *time.Duration
	}{
		{"DISPATCH_TEST_SETTLE_DELAY", &boot.SettleDelay},
		{"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD", &boot.SettlementResumePeriod},
		{"DISPATCH_TEST_STREAM_KEEP_PERIOD", &boot.StreamKeepPeriod},
		{"DISPATCH_TEST_MARK_WAIT", &boot.MarkWait},
		{"DISPATCH_TEST_UNRECORDED_MARK_TTL", &boot.UnrecordedMarkTTL},
		{"DISPATCH_TEST_STORE_DELIVERY_LIMIT", &boot.StoreDeliveryLimit},
		{"DISPATCH_TEST_ROOM_OUTAGE_RENEWAL_PERIOD", &boot.RoomOutageRenewalPeriod},
		{"DISPATCH_TEST_ROUTE_ROSTER_TTL", &boot.RouteRosterTTL},
		{"DISPATCH_TEST_CREDENTIAL_CHECK", &boot.CredentialCheck},
		{"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW", &boot.ListenerTakeoverWindow},
		{"DISPATCH_TEST_DEFINE_BOUND", &boot.DefineBound},
		{"DISPATCH_TEST_HORIZON_STALL_AFTER", &boot.HorizonStallAfter},
		{"DISPATCH_TEST_HORIZON_WARN_EVERY", &boot.HorizonWarnEvery},
		{"DISPATCH_TEST_EDIT_NOTICE_QUIET", &boot.EditNoticeQuiet},
		{"DISPATCH_TEST_DB_SAMPLE_INTERVAL", &boot.DBSampleInterval},
		{"DISPATCH_TEST_DB_SIZE_INTERVAL", &boot.DBSizeInterval},
		{"DISPATCH_TEST_DB_SIZE_RETRY", &boot.DBSizeRetry},
		{migrateTestRetryBudgetSetting, &boot.MigrateTestRetryBudget},
		{"DISPATCH_TEST_VERSION_PASS_INTERVAL", &boot.VersionPassInterval},
		{"DISPATCH_TEST_TABLE_COPY_INTERVAL", &boot.TableCopyInterval},
		{"DISPATCH_TEST_REDELIVERY_INTERVAL", &boot.RedeliveryInterval},
		{"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL", &boot.DeliveryReconcileInterval},
		{"DISPATCH_TEST_CI_RECONCILE_INTERVAL", &boot.CIReconcileInterval},
		{"DISPATCH_TEST_CI_OVERDUE_AFTER", &boot.CIOverdueAfter},
		{"DISPATCH_TEST_CI_REPAIR_PASS_LIMIT", &boot.CIRepairPassLimit},
		{"DISPATCH_TEST_LEASE_INTERVAL", &boot.LeaseInterval},
		{"DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY", &boot.ParentPullRequestReadEvery},
		{"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL", &boot.MaintenanceSweepInterval},
		{"DISPATCH_TEST_SUGGESTION_OUTCOME_PERIOD", &boot.SuggestionOutcomePeriod},
		{"DISPATCH_TEST_HNSW_FREEZE_INTERVAL", &boot.HNSWFreezeInterval},
		{"DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT", &boot.HNSWFreezeLockTimeout},
		{"DISPATCH_TEST_PROCESS_HEARTBEAT", &boot.ProcessHeartbeat},
		{"DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT", &boot.CoverageStatementTimeout},
		{"DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT", &boot.SearchFillLockTimeout},
		{"DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT", &boot.SearchFillReadTimeout},
		{"DISPATCH_TEST_BOOT_REPAIR_RETRY", &boot.BootRepairRetry},
		{"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY", &boot.SearchFillStandbyRetry},
		{"DISPATCH_TEST_SEARCH_INDEX_RETRY", &boot.SearchIndexRetry},
		{"DISPATCH_TEST_SMALL_INDEX_BUILD_BUDGET", &boot.SmallIndexBuildBudget},
		{"DISPATCH_TEST_INDEX_BUILD_RETRY", &boot.IndexBuildRetry},
		{"DISPATCH_TEST_INDEX_BUILD_OVERDUE", &boot.IndexBuildOverdue},
		{"DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY", &boot.IndexBuildOverdueEvery},
		{"DISPATCH_TEST_HTTP_DRAIN", &boot.HTTPDrain},
		{"DISPATCH_TEST_HTTP_WHOLE_ANSWER_BOUND", &boot.HTTPWholeAnswerBound},
		{"DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT", &boot.ShutdownProbe},
		{"DISPATCH_TEST_BOOT_PROBE_TIMEOUT", &boot.BootProbe},
		{"DISPATCH_TEST_STOP_GRACE", &boot.StopGrace},
		{"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT", &boot.SearchFillReleaseTimeout},
		{"DISPATCH_TEST_RATE_READING_BEFORE_RESET", &boot.RateReadingBeforeReset},
		{"DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD", &boot.GitHubRatePublishPeriod},
		{"DISPATCH_TEST_OIDC_DISCOVERY_RETRY", &boot.OIDCDiscoveryRetry},
		{"DISPATCH_TEST_POOL_IDLE", &boot.PoolIdle},
	} {
		problems.invalid(setting.name, testHookDuration(env, setting.name, setting.target))
	}
	if boot.DBSizeRetry > time.Minute {
		problems.invalid("DISPATCH_TEST_DB_SIZE_RETRY", fmt.Errorf("DISPATCH_TEST_DB_SIZE_RETRY=%q (expected at most 1m0s: a test shortens the retry without changing the daily size interval)",
			strings.TrimSpace(env.get("DISPATCH_TEST_DB_SIZE_RETRY"))))
	}
	if boot.HNSWFreezeInterval > time.Hour {
		problems.invalid("DISPATCH_TEST_HNSW_FREEZE_INTERVAL", fmt.Errorf("DISPATCH_TEST_HNSW_FREEZE_INTERVAL=%q (expected at most 1h)",
			strings.TrimSpace(env.get("DISPATCH_TEST_HNSW_FREEZE_INTERVAL"))))
	}
	if lock := boot.HNSWFreezeLockTimeout; lock > hnswfreeze.LockTimeout || (lock > 0 && lock%time.Millisecond != 0) {
		problems.invalid("DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT", fmt.Errorf("DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT=%q (expected whole milliseconds, at most %s: the freeze sends its lock timeout to Postgres in whole milliseconds, and the setting may only shorten production's wait)",
			strings.TrimSpace(env.get("DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT")), hnswfreeze.LockTimeout))
	}
	threshold, _, err := integerSetting(env, "DISPATCH_TEST_HNSW_FREEZE_THRESHOLD")
	problems.invalid("DISPATCH_TEST_HNSW_FREEZE_THRESHOLD", err)
	boot.HNSWFreezeThreshold = threshold
	problems.invalid("DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE", &boot.CIReconcilePassDeadline))
	problems.invalid("DISPATCH_TEST_INTAKE_TAKE_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_INTAKE_TAKE_DEADLINE", &boot.IntakeTakeDeadline))
	problems.invalid("DISPATCH_TEST_ROOM_QUERY_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_ROOM_QUERY_DEADLINE", &boot.RoomQueryDeadline))
	boot.RoomFaults.RereadOff, err = fillOff(env, "DISPATCH_TEST_ROOM_REREAD")
	problems.invalid("DISPATCH_TEST_ROOM_REREAD", err)
	boot.RoomFaults.OutageRenewalOff, err = fillOff(env, "DISPATCH_TEST_ROOM_OUTAGE_RENEWAL")
	problems.invalid("DISPATCH_TEST_ROOM_OUTAGE_RENEWAL", err)
	problems.invalid("DISPATCH_TEST_ROOM_DROP_LEGACY", testHookLegacyRoomChannels(env, &boot.RoomFaults.DropLegacy))
	problems.invalid("DISPATCH_TEST_ENVOY_CALL_DEADLINE", testHookDeadline(env, "DISPATCH_TEST_ENVOY_CALL_DEADLINE", &boot.EnvoyCallDeadline))
	problems.invalid("DISPATCH_TEST_OIDC_GIVE_UP", testHookDeadline(env, "DISPATCH_TEST_OIDC_GIVE_UP", &boot.OIDCGiveUp))
	problems.invalid("DISPATCH_TEST_BROKER_TOKEN_GIVE_UP", testHookDeadline(env, "DISPATCH_TEST_BROKER_TOKEN_GIVE_UP", &boot.BrokerTokenGiveUp))
	problems.invalid("DISPATCH_TEST_DELIVERY_COMMIT", testHookDeliveryCommit(env, &boot.DeliveryCommit))
	problems.invalid(routeDelaySetting, testRouteDelay(env, &boot.RouteHooks))
	problems.invalid(plantItemSetting, testPlantItem(env, &boot.RouteHooks))
	if lock := boot.SearchFillLockTimeout; lock > 0 && lock < searchFillTableLockTimeoutFloor {
		problems.invalid("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT", fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT=%q (expected at least %s: the reads send their lock timeout to Postgres in whole milliseconds, and Postgres reads 0ms as no lock timeout)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT")), searchFillTableLockTimeoutFloor))
	}
	statement, against := searchFillBounds(boot.SearchFillLockTimeout).statement, "the reads' statement timeout"
	if problems.has("DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT") {
		statement, against = searchFillBounds(searchFillTableLockTimeoutFloor).statement, "the shortest statement timeout any lock timeout gives"
	}
	if read := boot.SearchFillReadTimeout; read > 0 && read <= statement {
		problems.invalid("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT", fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT=%q (expected longer than %s, %s, so that Postgres's own timeouts still end a read before the client's deadline)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT")), statement, against))
	}
	if boot.SearchFillStandbyRetry > textversions.StandbyRetryBound {
		problems.invalid("DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY", fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY=%q (expected at most %s, a deployment's standby retry: a test shortens it, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY")), textversions.StandbyRetryBound))
	}
	if boot.SearchIndexRetry > apisearch.SearchIndexBuildRetry {
		problems.invalid("DISPATCH_TEST_SEARCH_INDEX_RETRY", fmt.Errorf("DISPATCH_TEST_SEARCH_INDEX_RETRY=%q (expected at most %s, a deployment's retry of the background search index build: a test shortens it, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_INDEX_RETRY")), apisearch.SearchIndexBuildRetry))
	}
	for _, bound := range []struct {
		name        string
		value, most time.Duration
		what        string
	}{
		{"DISPATCH_TEST_SMALL_INDEX_BUILD_BUDGET", boot.SmallIndexBuildBudget, store.SmallIndexBuildBudget, "a deployment's budget for the small index builds of one migration run"},
		{"DISPATCH_TEST_INDEX_BUILD_RETRY", boot.IndexBuildRetry, platform.OwedIndexBuildRetry, "a deployment's pause between two rounds of the owed index build"},
		{"DISPATCH_TEST_INDEX_BUILD_OVERDUE", boot.IndexBuildOverdue, platform.IndexBuildOverdueAfter, "the age past which a deployment's overdue check reports an owed index"},
		{"DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY", boot.IndexBuildOverdueEvery, platform.IndexBuildOverdueEvery, "a deployment's interval between two reads of the overdue check"},
	} {
		if bound.value > bound.most {
			problems.invalid(bound.name, fmt.Errorf("%s=%q (expected at most %s, %s: a test shortens it, never lengthens it)",
				bound.name, strings.TrimSpace(env.get(bound.name)), bound.most, bound.what))
		}
	}
	boot.LargeTableBytes, _, err = integerSetting(env, "DISPATCH_TEST_LARGE_TABLE_BYTES")
	problems.invalid("DISPATCH_TEST_LARGE_TABLE_BYTES", err)
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_MIGRATIONS")); raw != "" {
		if info, err := os.Stat(raw); err != nil {
			problems.invalid("DISPATCH_TEST_MIGRATIONS", fmt.Errorf("DISPATCH_TEST_MIGRATIONS=%q (expected a directory of migrations): %w", raw, err))
		} else if !info.IsDir() {
			problems.invalid("DISPATCH_TEST_MIGRATIONS", fmt.Errorf("DISPATCH_TEST_MIGRATIONS=%q (expected a directory of migrations): not a directory", raw))
		} else {
			boot.ExtraMigrations = raw
		}
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_RETIRED_INDEXES")); raw != "" {
		entries := strings.Split(raw, ",")
		for i, entry := range entries {
			entries[i] = strings.TrimSpace(entry)
		}
		if err := store.CheckRetiredIndexes(entries...); err != nil {
			problems.invalid("DISPATCH_TEST_RETIRED_INDEXES", fmt.Errorf("DISPATCH_TEST_RETIRED_INDEXES=%q (expected schema.table.index): %w", raw, err))
		} else {
			boot.RetiredIndexes = entries
		}
	}
	grace := shutdownGrace(boot.StopGrace)
	if grace > stopGrace || grace <= shutdownAfterDrain {
		problems.invalid("DISPATCH_TEST_STOP_GRACE", fmt.Errorf("DISPATCH_TEST_STOP_GRACE=%q (expected more than %s, the document service's %s budget and the %s exit reserve, and at most %s, a deployment's stop grace)",
			strings.TrimSpace(env.get("DISPATCH_TEST_STOP_GRACE")), shutdownAfterDrain, documentShutdownTimeout, shutdownExitReserve, stopGrace))
		grace = stopGrace
	}
	if drain := httpDrainWithin(grace); boot.HTTPDrain > drain {
		problems.invalid("DISPATCH_TEST_HTTP_DRAIN", fmt.Errorf("DISPATCH_TEST_HTTP_DRAIN=%q (expected at most %s, the drain: what the %s stop grace leaves after the document service's %s budget and a 5s reserve)",
			strings.TrimSpace(env.get("DISPATCH_TEST_HTTP_DRAIN")), drain, grace, documentShutdownTimeout))
	}
	if boot.HTTPWholeAnswerBound > httpanswer.WholeBound {
		problems.invalid("DISPATCH_TEST_HTTP_WHOLE_ANSWER_BOUND", fmt.Errorf("DISPATCH_TEST_HTTP_WHOLE_ANSWER_BOUND=%q (expected at most %s)",
			strings.TrimSpace(env.get("DISPATCH_TEST_HTTP_WHOLE_ANSWER_BOUND")), httpanswer.WholeBound))
	}
	if boot.DefineBound > graphkit.DefineBound {
		problems.invalid("DISPATCH_TEST_DEFINE_BOUND", fmt.Errorf("DISPATCH_TEST_DEFINE_BOUND=%q (expected at most %s, a deployment's bound on one Define: a test shortens it, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_DEFINE_BOUND")), graphkit.DefineBound))
	}
	if boot.ShutdownProbe > store.HealthProbeTimeout {
		problems.invalid("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT", fmt.Errorf("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT=%q (expected at most %s, a deployment's probe: the store's own bound on a health probe, which bounds every probe whatever the setting)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT")), store.HealthProbeTimeout))
	}
	if boot.BootProbe > bootProbeTimeout {
		problems.invalid("DISPATCH_TEST_BOOT_PROBE_TIMEOUT", fmt.Errorf("DISPATCH_TEST_BOOT_PROBE_TIMEOUT=%q (expected at most %s, a deployment's probe: a test shortens it, never lengthens it)",
			strings.TrimSpace(env.get("DISPATCH_TEST_BOOT_PROBE_TIMEOUT")), bootProbeTimeout))
	}
	if boot.SearchFillReleaseTimeout > textversions.MaxReleaseTimeout {
		problems.invalid("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT", fmt.Errorf("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=%q (expected at most %s, a deployment's release: the keyword fill's hold renewal interval, which bounds every release whatever the setting)",
			strings.TrimSpace(env.get("DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT")), textversions.MaxReleaseTimeout))
	}
	if boot.RateReadingBeforeReset > githubrate.LastMinute {
		problems.invalid("DISPATCH_TEST_RATE_READING_BEFORE_RESET", fmt.Errorf("DISPATCH_TEST_RATE_READING_BEFORE_RESET=%q (expected at most %s, the last-minute reading window)",
			strings.TrimSpace(env.get("DISPATCH_TEST_RATE_READING_BEFORE_RESET")), githubrate.LastMinute))
	}
	if boot.GitHubRatePublishPeriod > githubrateevents.Interval {
		const name = "DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD"
		problems.invalid(name, fmt.Errorf("%s=%q (expected at most %s)", name, env.get(name), githubrateevents.Interval))
	}
	if boot.OIDCDiscoveryRetry > oidcDiscoveryRetryBound {
		problems.invalid("DISPATCH_TEST_OIDC_DISCOVERY_RETRY", fmt.Errorf("DISPATCH_TEST_OIDC_DISCOVERY_RETRY=%q (expected at most %s, the default first discovery retry wait)",
			strings.TrimSpace(env.get("DISPATCH_TEST_OIDC_DISCOVERY_RETRY")), oidcDiscoveryRetryBound))
	}
	budget, _, err := integerSetting(env, "DISPATCH_TEST_POOL_BUDGET")
	problems.invalid("DISPATCH_TEST_POOL_BUDGET", err)
	boot.PoolBudget = int(budget)
	if raw := strings.TrimSpace(env.get("DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE")); raw != "" {
		if search, err := requestkit.LoadGoingFrozenSearch(raw); err != nil {
			problems.invalid("DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE", fmt.Errorf("DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE=%q: %w", raw, err))
		} else {
			boot.GoingFrozenSearch = search
		}
	}
	for _, setting := range []struct {
		name   string
		target *bool
	}{
		{"DISPATCH_TEST_ROSTER_UNCACHED", &boot.ListenerRosterUncached},
		{"DISPATCH_TEST_EMBEDDER_OFF", &boot.EmbedderOff},
		{"DISPATCH_TEST_CREATE_STAGED", &boot.CreateStaged},
		{"DISPATCH_TEST_RECONCILE_AT_START", &boot.ReconcileAtStart},
		{"DISPATCH_TEST_MIGRATE_WAIT_ONCE", &boot.MigrateWaitOnce},
		{"DISPATCH_TEST_CI_RECONCILE_AT_START", &boot.CIReconcileAtStart},
		{"DISPATCH_TEST_MERGE_BOT_FAST", &boot.MergeBotFast},
		{"DISPATCH_TEST_OPENAPI_ON_FIRST_REQUEST", &boot.OpenAPIOnFirstRequest},
		{"DISPATCH_TEST_DELIVERY_SHORT_HOLDS", &boot.DeliveryShortHolds},
		{"DISPATCH_TEST_DELIVERY_STANDBY_REPORTS", &boot.DeliveryStandbyReports},
		{"DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD", &boot.SearchFillShortHold},
		{"DISPATCH_TEST_SEARCH_INDEX_BACKGROUND", &boot.SearchIndexBackground},
		{"DISPATCH_TEST_INDEX_BUILD_JOB_OFF", &boot.IndexBuildJobOff},
		{blockIndexWakeSetting, &boot.BlockIndexTestWake},
	} {
		testHookBool(env, setting.name, setting.target)
	}
	return boot
}

func aroundRUMConfig(env settingValues, localFixture bool, config *routes.RUMConfig) (*routes.RUMConfig, error) {
	override, err := rumIntakeOverride(env, localFixture)
	if err != nil {
		return nil, err
	}
	if config != nil && override.Host != "" {
		config.IntakeOrigin = override
	}
	return config, nil
}

func rumIntakeOverride(env settingValues, localFixture bool) (url.URL, error) {
	const overrideSetting = "DISPATCH_TEST_RUM_INTAKE_ORIGIN"
	override := env.get(overrideSetting)
	if override == "" {
		return url.URL{}, nil
	}
	if !localFixture {
		return url.URL{}, errors.New(overrideSetting + " requires a loopback listener with trusted-header identity or fenced dev sign-in")
	}
	origin, err := url.Parse(strings.TrimSpace(override))
	if err != nil || origin.Scheme != "http" || !routes.LoopbackName(origin.Hostname()) ||
		origin.User != nil || origin.RawQuery != "" || origin.ForceQuery || strings.Contains(override, "#") ||
		(origin.EscapedPath() != "" && origin.EscapedPath() != "/") {
		return url.URL{}, errors.New(overrideSetting + " must be a loopback HTTP origin, with no credentials, path other than /, query or fragment")
	}
	return url.URL{Scheme: origin.Scheme, Host: origin.Host}, nil
}

func brokerIAMURL(env settingValues, broker bool, problems *settingProblems) (origin string, taken bool) {
	const name = "DISPATCH_TEST_BROKER_IAM_URL"
	if !broker {
		if strings.TrimSpace(env.get(name)) != "" {
			problems.invalid(name, errors.New(name+" is read only beside DISPATCH_BROKER_URL"))
			return "", false
		}
		return "", true
	}
	err := testHookURL(env, name, &origin)
	problems.invalid(name, err)
	return origin, err == nil
}

func testHookDuration(env settingValues, name string, target *time.Duration) error {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return fmt.Errorf("%s=%q (expected a positive Go duration)", name, raw)
	}
	*target = value
	return nil
}

func testHookDeadline(env settingValues, name string, target *clock.Deadline) error {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	deadline, err := clock.ParseDeadline(raw)
	if err != nil {
		return fmt.Errorf("%s=%q (expected an RFC 3339 moment, or none for no end)", name, raw)
	}
	*target = deadline
	return nil
}

func testHookLegacyRoomChannels(env settingValues, target *[]string) error {
	const name = "DISPATCH_TEST_ROOM_DROP_LEGACY"
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	var channels []string
	for channel := range strings.SplitSeq(raw, ",") {
		channels = append(channels, strings.TrimSpace(channel))
	}
	if err := docs.CheckLegacyRoomChannels(channels); err != nil {
		return fmt.Errorf("%s=%q: %w", name, raw, err)
	}
	*target = channels
	return nil
}

func testHookBool(env settingValues, name string, target *bool) {
	if raw := strings.TrimSpace(env.get(name)); raw != "" {
		*target = raw == "1"
	}
}

const (
	deliveryCommitHold     = "hold"
	deliveryCommitRollback = "rollback"
)

func testHookDeliveryCommit(env settingValues, target *string) error {
	const name = "DISPATCH_TEST_DELIVERY_COMMIT"
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	if raw != deliveryCommitHold && raw != deliveryCommitRollback {
		return fmt.Errorf("%s=%q (expected %s, %s or unset)", name, raw, deliveryCommitHold, deliveryCommitRollback)
	}
	*target = raw
	return nil
}

func testHookURL(env settingValues, name string, target *string) error {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return nil
	}
	if err := credentialURLRefusal(name, "a stand-in's URL", raw); err != nil {
		return err
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || strings.ContainsAny(raw, "?#") {
		return fmt.Errorf("%s=%q (expected an absolute http or https URL with a host and no query or fragment)", name, redact.URL(raw))
	}
	*target = raw
	return nil
}
