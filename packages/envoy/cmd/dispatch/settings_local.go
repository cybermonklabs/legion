package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareSettingGroup(settingGroup{
	Order: 120,
	Settings: []setting{
		{Name: "DISPATCH_WEB_DIST", Default: "the `packages/dispatch/web/dist` directory found from the binary's location", Required: "no",
			Description: "Directory of the built dashboard the server serves."},
		{Name: "DISPATCH_RUM_APPLICATION_ID", Required: "when enabling browser RUM",
			Description: "Application ID for Datadog Browser RUM. Set all four `DISPATCH_RUM_*` settings to enable RUM. Dispatch warns at startup and disables RUM if the set is incomplete or the site is unsupported. Leave all four settings and the test override empty to disable RUM without a warning."},
		{Name: "DISPATCH_RUM_CLIENT_TOKEN", Required: "when enabling browser RUM",
			Description: "Browser client token for the RUM application, served only in the dashboard shell. Do not use a Datadog API or application key here."},
		{Name: "DISPATCH_RUM_SITE", Required: "when enabling browser RUM",
			Description: "Supported Datadog site that hosts the RUM application. Dispatch uses this site to choose the fixed intake origin."},
		{Name: "DISPATCH_RUM_ENV", Required: "when enabling browser RUM",
			Description: "Datadog environment name the dashboard reports."},
		{Name: "DISPATCH_API_V1_END", Default: "`/api/v1` has no end", Required: "no",
			Description: "The instant `/api/v1` ends, an RFC 3339 time with its offset such as `2027-01-01T00:00:00Z`, which the `gcp:Dispatch` component's `apiV1End` input sets: while it is ahead an `/api/v1` answer carries a `Sunset` header naming it, and once it has passed a path under `/api/v1` answers `410 API_V1_ENDED`, pointing to `GET /api/v2`. The clock is read on each request, so the end needs no restart. A value that is not an RFC 3339 time refuses startup; empty is unset." +
				" Before the cutoff, v1 responses send `Sunset` with `Deprecation` and `Link`. After the cutoff, the " +
				"router refuses every v1 path, including unknown paths and test hooks. It returns `410 API_V1_ENDED`, " +
				"gives the cutoff in `error`, and points to `GET /api/v2` in `hint` and the successor `Link`. Set the " +
				"cutoff only after all deployment clients stop calling v1."},
		{Name: "DISPATCH_DEV_SIGNIN", Required: "no",
			Description: "Set to `1` on a loopback-only local server to sign anyone in by email at `/auth/_dev/signin` without the sign-in issuer; refused alongside any `DISPATCH_SIGNIN_*` setting, `DISPATCH_SIGNIN_DOMAIN` included." +
				" The local sign-in route is `GET /auth/_dev/signin`. The `login` parameter gives the email. The " +
				"optional `next` parameter gives the return path on the same origin. " +
				"Dispatch exits with status 1 if any of these startup requirements are not met. " +
				"`DISPATCH_IDENTITY` must be `cookie` and all `DISPATCH_SIGNIN_*` settings must be unset. " +
				"The listen address from `DISPATCH_LISTEN_HOST` or `DISPATCH_LISTEN_FD` must use a loopback IP literal. " +
				"The dashboard origin (`DISPATCH_SERVER_URL` or `dispatch.serverUrl`) must name `localhost` or a loopback IP literal such as `127.0.0.1` or `[::1]`. " +
				"Every `DATABASE_URL` host must be loopback or a Unix socket. `DISPATCH_SIGNING_KEY` must be unset. " +
				"`ENVOY_ALLOW_REMOTE_NATS=1` is not allowed while NATS is enabled. `ENVOY_URL` must name a loopback host. " +
				"If set, `DISPATCH_AGENT_SECRETS_URL` must also name a loopback host. An App private key cannot come " +
				"from `app.json`, even with a loopback GitHub base. If an App private key is configured, it " +
				"must come from `DISPATCH_APP_PEM_B64` and `DISPATCH_GITHUB_API_BASE` must name a loopback host. " +
				"A local signed-in " +
				"caller can ask Dispatch to probe or import repositories and to read GitHub as the configured App. " +
				"Use a throwaway App private key. Each App call sends a signed App JWT to the configured GitHub API. " +
				"The dashboard router returns `421 HOST_MISMATCH` when `Host` does not match the configured dashboard " +
				"origin. Each process generates a new session signing key at startup unless " +
				"`DISPATCH_DEV_SIGNIN_SHARED_KEY` gives the local harness a common key. Database writes still " +
				"persist. A local test session can mint a personal agent token with the `" + api.PersonalAgentTokenPrefix + "` prefix. " +
				"Signing out advances the person's session generation in the database. Every server on that database honors those rows. " +
				"Use a dedicated test database. A loopback address can reach a " +
				"shared database through a tunnel or another local process can use it. A process refuses to serve " +
				"beside a live peer with a different signing key. Processes in a local harness can serve together " +
				"when they use the same shared key. After a kill, a restart can wait for the previous process's " +
				"database row to expire. See the operating limits at " +
				"https://cybermonklabs.github.io/legion/dispatch/reference/limits/. Dispatch accepts `1` or an empty " +
				"value. It rejects other values at startup."},
		{Name: "DISPATCH_DEV_SIGNIN_SHARED_KEY", Default: "a key generated for each process", Required: "no",
			Description: "With `DISPATCH_DEV_SIGNIN=1`, a secret every process of one local harness is given, so a session cookie one of them mints is accepted by the others; each signs with HMAC-SHA256 of it under a dev-only label, never with the value itself, so no value placed here signs a cookie a production server accepts. Refused without `DISPATCH_DEV_SIGNIN=1`." +
				" The browser test harness gives both servers a fresh shared value for each two-process dev sign-in " +
				"run. Dispatch encodes the HMAC-SHA256 of the fixed label `dispatch dev sign-in` in base64url. The " +
				"setting is the HMAC key. Production and dev sign-in do not accept each other's cookies or " +
				"refresh-token seals. Dispatch refuses startup if `DISPATCH_SIGNING_KEY` is set."},
		{Name: "DISPATCH_DEV_EMBEDDER", Required: "no",
			Description: "Set to `1` on a local harness to embed meaning search's text by hashing its words, in the process and calling no model service, so searching by meaning works with no AWS or Azure account. Its vectors say only how many words two texts share, and the identity it records (`dev:…`) keeps them apart from a model's. Refused without `DISPATCH_DEV_SIGNIN=1`, and refused alongside `DISPATCH_EMBEDDER` and the `DISPATCH_AZURE_*` settings."},
		{Name: "DISPATCH_TEST_HOOKS", Required: "no",
			Description: "Set to `1` to mount the end-to-end tests' hook routes; never in a real deployment." +
				" Each process with test hooks uses a separate PostgreSQL connection to receive test requests from " +
				"its peers. A hook has a v1 path and a v2 path. For v2, remove `/api/v1` and `/_test` from its v1 " +
				"path, then prefix `/api/v2/_test`. The v1 path stops serving when v1 ends."},
		{Name: "DISPATCH_TEST_CUTOVER_HOLD_DIR", Required: "no",
			Description: "Absolute directory for the delivery-rank proof's pre-commit hold. The announcer writes `arrived` after making the cutover and waits for `release` before commit. Requires a testhooks build and `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_EXTRA_LEASE_CALLER", Required: "no",
			Description: "Reserve one more lease caller with this name to test that startup refuses an undeclared caller. Refused without `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_RUM_INTAKE_ORIGIN", Required: "no",
			Description: "Loopback HTTP origin of a local test's RUM capture. Do not include credentials, a path other than `/`, a query or a fragment. Dispatch accepts this setting only with a loopback listener and either trusted-header identity or fenced dev sign-in. A valid override applies only when all four RUM settings are present and the site is supported: Dispatch then sends the batches to this origin instead of Datadog, and the browser still posts them to Dispatch's `/api/v2/rum/forward` and never receives the override. Ordinary cookie mode, OIDC included, refuses the setting at boot."},
		{Name: "DISPATCH_TEST_SETTLE_DELAY", Default: "`2s`", Required: "no",
			Description: "Document settlement delay for an end-to-end test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD", Default: "`1m`", Required: "no",
			Description: "Time between passes to resume owed document settlements. It does not change the minimum age of an owed settlement or its deadline. Accepts a positive Go duration; requires `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_STREAM_KEEP_PERIOD", Default: "`30s`", Required: "no",
			Description: "Time between stream keeper passes if the connection has a keeper. It does not give the Dispatch publisher stream ownership. Accepts a positive Go duration; requires `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_MARK_WAIT", Default: "`1s`", Required: "no",
			Description: "How long a mark a browser says it wrote is waited for before the server answers that the document does not hold it, for an end-to-end test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_UNRECORDED_MARK_TTL", Default: "`1m0s`", Required: "no",
			Description: "How long a mark no comment, ask or suggestion records is kept before the settlement sweep expires it, for an end-to-end test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_ROOM_QUERY_DEADLINE", Default: "the room queries' `500ms` budget from each query's start", Required: "no",
			Description: "When each document room query a test process asks ends, and each flush of another process's it answers, instead of 500 ms after its start. The send of an answer and the check of a published write for a lost edit also run until then, where that is later than their own 2 s and 10 s. Accepts an RFC 3339 moment or `none` for no end. A test that checks what an answer holds sets its own give-up moment, so a loaded machine does not run out the latency budget a deployment keeps. Set only with `DISPATCH_TEST_HOOKS=1`, never in a real deployment."},
		{Name: "DISPATCH_TEST_STORE_DELIVERY_LIMIT", Default: "`10s`", Required: "no",
			Description: "How long a test process's document room waits for the store to hold an edit before the room fails and closes its connections; a positive Go duration. A test that checks something else sets the time it has left, so a slow save does not close its connections. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_ROUTE_ROSTER_TTL", Default: "`5s`", Required: "no",
			Description: "How long a test process's stored listener answer serves issue reads' `route_status` and `GET /api/v1/agents`; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_CREDENTIAL_CHECK", Default: "`1s`", Required: "no",
			Description: "How often a test process's document sockets and live sockets resolve their caller again, each closing at the first check that refuses it, in place of the one second a deployment checks at; a positive Go duration, for a test that shows what a longer check leaves open. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW", Default: "`12s`", Required: "no",
			Description: "How long a test process's sender keeps trying a listener that is being replaced before a send to a session that is gone settles failed; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_DEFINE_BOUND", Default: "`2m30s`", Required: "no",
			Description: "Shortens the 150-second bound from starting a Define to finishing it, including any recovered attempt; a positive Go duration of at most `2m30s`. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_GOING_FROZEN_SEARCH", Required: "no",
			Description: "Path of a file of frozen answers of production's search, one JSON line a question (`project`, `words` and `reads`, each read's `answer` the whole JSON `GET /api/v1/search/results` answered), for the card harness (`packages/envoy/scripts/card-questions.sh`) alone and never a real deployment. A card's seeding search, its first search with the question's own words, of a question the file holds takes the question's next read in turn, the n-th such search taking read ((n - 1) mod the question's reads) + 1, answers only after that read's `took_ms`, and logs which read it served the run; a seeding search of a question it does not hold fails the run, and every other search, a later one with the same words included, is the local one. A line with no words or no read, a degraded read, a read whose `took_ms` is below zero and a question named twice are refused at boot. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_HORIZON_STALL_AFTER", Default: "`5s`", Required: "no",
			Description: "How long a test process's pending event-horizon observation waits before the process logs its stall warning, in place of the five seconds a deployment waits; a positive Go duration, for an end-to-end test whose wait names the horizon's holder when it gives up. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_HORIZON_WARN_EVERY", Default: "`30s`", Required: "no",
			Description: "How often a test process repeats each of its three event-horizon warnings (the stall warning while the stall stands, the failed-observation warning and the failed-persist warning), in place of the thirty seconds a deployment repeats them at; a positive Go duration, for an end-to-end test whose wait names the horizon's holder when it gives up. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_EDIT_NOTICE_QUIET", Default: "`30s`", Required: "no",
			Description: "How long a document stays quiet after a person's last settled version before its `artifact.human_edited` notice goes, for an end-to-end test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: blockIndexWakeSetting, Required: "no",
			Description: "Set to `1` to let a test wake the real block-index pass when it releases a held worker lease. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: migrateTestRetryBudgetSetting, Required: "no",
			Description: "Set the retry budget for a test of `envoy-dispatch migrate` giving up on a held lock. The production lock timeout is unchanged. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_ROSTER_UNCACHED", Required: "no",
			Description: "Set to `1` so every read of the listener's session list (an issue's `route_status`, `GET /api/v1/agents`) asks the listener rather than Dispatch's five-second copy, for an end-to-end test process whose fake listener changes between reads. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_EMBEDDER_OFF", Required: "no",
			Description: "Set to `1` so the server builds no embedder whatever `DISPATCH_EMBEDDER` and the AWS SDK's own variables would have built: meaning search answers keyword-only and says so, and the embedding queue does nothing, for an end-to-end test process whose AWS variables address a file store rather than a model service. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_CREATE_STAGED", Required: "no",
			Description: "Set to `1` so a test process creates each element its manifest stages for the next version. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_RECONCILE_AT_START", Required: "no",
			Description: "Set to `1` so a test process runs the delivery reconcile's first pass as it starts, rather than at a random moment within its first 5 minutes, for an end-to-end test that must see a pass inside its window. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_MIGRATE_WAIT_ONCE", Required: "no",
			Description: "Set to `1` to make `migrate wait` report the result of its first database check without applying `--timeout`. The test that starts the command must bound the process. Set only with `DISPATCH_TEST_HOOKS=1`."},
		// kept for one release: decisions-step
		{Name: "DISPATCH_TEST_HOLD_DECISIONS_STEP", Required: "no",
			Description: "Set to `1` to skip both phases of the decisions step in a test: the backfill in `migrate` or step-off boot and the serving process's catch-up tick. This lets the test driver use `envoy-dispatch backfill-graph-store` to make the first change. Set only with `DISPATCH_TEST_HOOKS=1`."},
		// kept for one release: decisions-step
		{Name: "DISPATCH_TEST_DECISIONS_STEP_INTERVAL", Default: "`30s`", Required: "no",
			Description: "Pause between decisions step ticks in a test process, instead of the 30 seconds a deployment waits; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START", Required: "no",
			Description: "Set to `1` so a test process runs the architecture import's first pass as it starts, rather than at a random moment within its first 5 minutes, for an end-to-end test that must see a pass inside its window. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_MERGE_BOT_FAST", Required: "no",
			Description: "Set to `1` so a test process's merge bot ticks every second, claims its staging step every 2 seconds and cancels a staging whose run has not started after 10 seconds, in place of a deployment's minute, 2 minutes and 10 minutes, for an end-to-end test whose holds, verdicts and recoveries need repeated polls. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_CI_RECONCILE_AT_START", Required: "no",
			Description: "Set to `1` to run the first legacy CI reconcile pass at startup. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_CI_RECONCILE_INTERVAL", Default: "`5m`", Required: "no",
			Description: "How often the legacy CI reconcile runs in a test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE", Default: "the CI reconcile interval after the pass starts", Required: "no",
			Description: "When a legacy CI reconcile pass ends in a test process. Accepts an RFC 3339 moment or `none` for no end. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_DB_SAMPLE_INTERVAL", Default: "`1m`", Required: "no",
			Description: "How often a test process's database sampler reads the transaction ids, the WAL position and the CI reconcile's oldest owed head that `/metrics` serves, in place of the minute a deployment reads them at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_DB_SIZE_INTERVAL", Default: "`24h`", Required: "no",
			Description: "How often a test process reads the size of each table and index of its schema that `/metrics` serves, in place of the day a deployment reads them at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_DB_SIZE_RETRY", Default: "`1m`", Required: "no",
			Description: "How long a test process waits after a failed or incomplete table/index size read. A positive Go duration of at most `1m`, capped at the normal read interval. It shortens a lock-recovery test without changing the daily interval after a complete read. Set only with `DISPATCH_TEST_HOOKS=1`, never in a real deployment."},
		{Name: "DISPATCH_TEST_DELIVERY_SHORT_HOLDS", Required: "no",
			Description: "Set to `1` to halve the lease expiry, renewal and standby poll intervals of the two delivery intakes in a test process, and to deliver an event whose write was not stored again after 1 second instead of 10. The loss margin does not change. Requires `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_DELIVERY_STANDBY_REPORTS", Required: "no",
			Description: "Set to `1` to report each standby decision of a test process's delivery intake without changing its lease or timers. Requires `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_INTAKE_TAKE_DEADLINE", Default: "5 seconds after each try's start", Required: "no",
			Description: "When each try of a test process's delivery and Legion state intakes to take their durables' holds ends, instead of 5 seconds after the try's start. Accepts an RFC 3339 moment or `none` for no end. A test whose processes must log no failed try sets its own give-up moment, so a try a loaded machine makes slow is answered rather than logged as failed. Set only with `DISPATCH_TEST_HOOKS=1`, never in a real deployment."},
		{Name: "DISPATCH_TEST_ENVOY_CALL_DEADLINE", Default: "each call's window: `5s` after the call starts", Required: "no",
			Description: "When each call a test process makes to the Envoy listener ends, instead of 5 seconds after it starts. Accepts an RFC 3339 moment or `none` for no end. A test that holds a call at its stand-in listener until a fact it waits on sets its own give-up moment, so a slow machine does not end the call first. A call whose own context ends sooner still ends then. Set only with `DISPATCH_TEST_HOOKS=1`, never in a real deployment."},
		{Name: "DISPATCH_TEST_REDELIVERY_INTERVAL", Default: "`2m`", Required: "no",
			Description: "How often a test process's webhook redelivery sweep runs, in place of the two minutes a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL", Default: "`5m`", Required: "no",
			Description: "How often a test process's delivery reconcile pass runs, in place of the five minutes a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_LEASE_INTERVAL", Required: "no",
			Description: "Paces leased background loops in a test process, including their first tick and lease retries, except loops with their own interval setting. A positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY", Default: "`1h`", Required: "no",
			Description: "How long a test process's delivery reconcile leaves an open pull request of a fork's parent, which Dispatch learned from the fork's commit and no event reaches, after its last read before it reads it again, in place of the hour a deployment leaves it; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_DELIVERY_RECONCILE_PASS_DEADLINE", Default: "the delivery reconcile's interval after each pass's start: `5m`, or `DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL`", Required: "no",
			Description: "When each delivery reconcile pass of a test process ends, instead of the interval after its start; the CI-results repair keeps a fifth of the interval measured from the pass's start. Accepts an RFC 3339 moment or `none` for no end. A test that waits for a complete pass sets its own give-up moment, so a short interval does not interrupt the pass. The interval stays the loop's period. Set only with `DISPATCH_TEST_HOOKS=1`, never in a real deployment."},
		{Name: "DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL", Default: "`1m`", Required: "no",
			Description: "How often a test process runs the maintenance sweep and the separate delivery resume loop, in place of the production interval of one minute. A positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SUGGESTION_OUTCOME_PERIOD", Default: "`1m`", Required: "no",
			Description: "How long a test process's suggestion outcome sweep leaves an event or a suggestion to settle, and the least time between two of its passes, in place of the minute a deployment uses for each. A positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_HNSW_FREEZE_THRESHOLD", Default: "the server's `autovacuum_freeze_max_age` minus 50000000", Required: "no",
			Description: "Absolute transaction-ID age above which a test process freezes an HNSW heap. A positive int64, only with `DISPATCH_TEST_HOOKS=1`, never in a deployment."},
		{Name: "DISPATCH_TEST_HNSW_FREEZE_INTERVAL", Default: "`1h`", Required: "no",
			Description: "Fixed cadence of a test process's HNSW freeze pass, with its first tick at startup. A positive Go duration at most `1h`, only with `DISPATCH_TEST_HOOKS=1`, never in a deployment."},
		{Name: "DISPATCH_TEST_PROCESS_HEARTBEAT", Default: "`" + processes.HeartbeatInterval.String() + "`", Required: "no",
			Description: "How often a test process stamps its row in the registry of live server processes, in place of the heartbeat a deployment runs it at. The live window stays three heartbeat intervals long. A process refused at boot waits that window and one heartbeat for the process that refused it to stop counting as live. A positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT", Default: "`10s`", Required: "no",
			Description: "The statement_timeout of a test process's `GET /api/v1/search/coverage` read, in place of the 10 seconds a deployment holds it to; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT", Default: "`5s`", Required: "no",
			Description: "The lock timeout of each read a test process booted with `DISPATCH_SEARCH_FILL=off` makes of the tables the keyword fill writes, in place of the five seconds a deployment waits; the statement timeout stays one second past it and the client's deadline four seconds past that, unless `DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT` sets the deadline, so a lock wait still ends with Postgres's lock timeout and a read that runs on with its statement timeout. A Go duration of at least `1ms`, since the reads send it to Postgres in whole milliseconds and Postgres reads `0ms` as no lock timeout, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT", Default: "`10s`, four seconds past the statement timeout", Required: "no",
			Description: "How long a test process booted with `DISPATCH_SEARCH_FILL=off` waits on its own deadline for each read of whether a table the keyword fill writes holds a row, in place of the four seconds past the statement timeout a deployment waits (ten seconds in all at a deployment's lock timeout); Postgres's own lock timeout (`DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT`) and statement timeout still end the read at the server. A Go duration longer than the statement timeout, for an end-to-end test that stages it past its run so that only Postgres ends the read, and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_BOOT_REPAIR_RETRY", Default: "`1m`", Required: "no",
			Description: "How long a test process waits between attempts at unfinished leased boot repairs, in place of one minute; a positive Go duration. Between rounds of the one-shot repairs this is the first wait, and the wait doubles after each round up to 64 times it. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY", Default: "`10s`", Required: "no",
			Description: "How often a test process's keyword fill, standing by, tries for the fill's hold with no wake, in place of the ten seconds a deployment waits; a positive Go duration of at most `10s`, so a test shortens the retry and never lengthens it, for an end-to-end test that watches a process over several retries. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD", Required: "no",
			Description: "Set to `1` to use a shorter keyword-fill hold in failover tests. The processes still take, renew, and lose the hold in PostgreSQL. Requires `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SEARCH_INDEX_BACKGROUND", Required: "no",
			Description: "Set to `1` to have a test process's step-off boot and `envoy-dispatch migrate` read `search_items` as larger than the size up to which they build the search indexes, whatever the table's size, so they build none and the serving process builds them in the background once it serves, as on a deployment's large table. For an end-to-end test only, and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SEARCH_INDEX_RETRY", Default: "`1m0s`", Required: "no",
			Description: "How long a test process's background build of the search indexes waits before it tries again after a try another session's advisory lock held off or that failed, in place of the minute a deployment waits; a positive Go duration of at most `1m0s`, so a test shortens the retry and never lengthens it. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_LARGE_TABLE_BYTES", Default: fmt.Sprintf("`%d`", store.LargeTableBytes), Required: "no",
			Description: "The size in bytes of the largest table on which a test process builds an index in the release path, in place of a deployment's bound: its migration runner records a marked index build of a larger table as owed instead of building it, and its boot leaves the search indexes of a larger `search_items` to the background. A positive integer, so a test's table of a few rows reads as large, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SMALL_INDEX_BUILD_BUDGET", Default: "`" + store.SmallIndexBuildBudget.String() + "`", Required: "no",
			Description: fmt.Sprintf("The wall time one migration run of a test process's server start or `envoy-dispatch migrate` gives all its marked index builds of tables at or below the large-table bound, in place of the `%s` a deployment gives them; the operator's commands keep `%s`. A small build still running at its end is cancelled and recorded as owed, and each later small build of the run is recorded as owed at once. A positive Go duration of at most `%s`, so a test shortens the budget and never lengthens it, for an end-to-end test whose stalled small build spends it in seconds. Set only with `DISPATCH_TEST_HOOKS=1`.", store.SmallIndexBuildBudget, store.SmallIndexBuildBudget, store.SmallIndexBuildBudget)},
		{Name: "DISPATCH_TEST_MIGRATIONS", Required: "no",
			Description: "A directory of migrations a test process applies beside the ones its binary embeds, each named as theirs are (`<version>_<name>.up.sql`, and a `.down.sql` beside it where it has one) with a version none of theirs carries, so a test process applies, and owes, marked index builds of its own. A directory, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_INDEX_BUILD_JOB_OFF", Required: "no",
			Description: "Set to `1` so a test process starts no background job that builds the indexes its migration runner recorded as owed, for an end-to-end test that holds an index owed while the process serves. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_INDEX_BUILD_RETRY", Default: "`" + api.OwedIndexBuildRetry.String() + "`", Required: "no",
			Description: fmt.Sprintf("How long a test process's background job that builds the indexes its migration runner recorded as owed waits after a round before its next one, in place of the minute a deployment waits; a positive Go duration of at most `%s`, so a test shortens the wait and never lengthens it, for an end-to-end test whose held key or lock keeps a round off. Set only with `DISPATCH_TEST_HOOKS=1`.", api.OwedIndexBuildRetry)},
		{Name: "DISPATCH_TEST_INDEX_BUILD_OVERDUE", Default: "`" + api.IndexBuildOverdueAfter.String() + "`", Required: "no",
			Description: fmt.Sprintf("How long an index may be owed before a test process's overdue check writes `dispatch: an index build is overdue` for it at each read, in place of the six hours a deployment allows; a positive Go duration of at most `%s`, so a test shortens the age and never lengthens it, for an end-to-end test whose index is owed for seconds. Set only with `DISPATCH_TEST_HOOKS=1`.", api.IndexBuildOverdueAfter)},
		{Name: "DISPATCH_TEST_INDEX_BUILD_OVERDUE_EVERY", Default: "`" + api.IndexBuildOverdueEvery.String() + "`", Required: "no",
			Description: fmt.Sprintf("How often a test process's overdue check reads the owed index builds, in place of a deployment's interval, whose default is 1 hour; a positive Go duration of at most `%s`, so a test shortens the interval and never lengthens it, for an end-to-end test that waits for several reads. Set only with `DISPATCH_TEST_HOOKS=1`.", api.IndexBuildOverdueEvery)},
		{Name: "DISPATCH_TEST_RETIRED_INDEXES", Required: "no",
			Description: "Indexes a test process retires beside the ones its binary retires, comma-separated `schema.table.index` entries such as `public.my_table.my_index`: the process neither builds nor reports such an index, and once it serves it drops the index and deletes its declaration, as it does for a retired index. For an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_HTTP_DRAIN", Default: "`11s`", Required: "no",
			Description: "How long a test process's shutdown waits for the requests in flight before its document service settles the documents owed with requests still running, in place of the eleven seconds a deployment waits; a positive Go duration of at most `11s`, so the document service's budget after it still ends at least five seconds inside the thirty-second stop grace, for an end-to-end test whose request holds the drain. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_DELIVERY_COMMIT", Default: "every delivery write commits", Required: "no",
			Description: "What a test process does inside the transaction of every write that makes a delivery - a comment with a mention, the edit that adds one, a message to a target, a broadcast, either Retry - after its write batch and before its commit: `hold` logs one line `test hold: delivery write held before commit` naming the post and blocks until the request ends, so an end-to-end run can kill the process between its delivery intents and its commit; `rollback` fails there, so the write rolls back. Unset, every such write commits. For an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_POOL_BUDGET", Required: "no",
			Description: fmt.Sprintf("How many connections a test process may open to Postgres in all, the test hooks' own listener among them: its pools are scaled to fit, each scaled down toward, never below, the smallest size that still serves its callers, so the processes a test suite starts fit a test server too small for production's pool sizes. A whole number, at least %d, the budget with every pool at its smallest; unset keeps production's sizes, which a deployment never changes. Set only with `DISPATCH_TEST_HOOKS=1`.", store.MinBudget())},
		{Name: "DISPATCH_TEST_POOL_IDLE", Default: "`DATABASE_URL`'s, else pgxpool's `30m` idle and `1m` health check", Required: "no",
			Description: "How long a test process keeps an idle Postgres connection open before its pool closes it, applied to the shared pool and every separate pool copied from its configuration (`MaxConnIdleTime`), with `HealthCheckPeriod` set to the larger of a fifth of it and `1s`. A positive Go duration, for an end-to-end test process only and never a real deployment; unset keeps `DATABASE_URL`'s idle time and health-check period, else pgxpool's `30m` and `1m`. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT", Default: "`2s`", Required: "no",
			Description: "How long each health probe a test process's shutdown runs to learn whether its database has stopped answering may take, in place of the two seconds a deployment's probe takes at most, with an eighth of it between two probes (a deployment's 250 ms at `2s`); a positive Go duration of at most `2s`, the store's own bound on a health probe, which bounds every probe whatever the value, so a longer one is refused at boot; for an end-to-end test whose database stops answering at shutdown, which waits three failed probes out before the process exits. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT", Default: "`5s`", Required: "no",
			Description: "How long a test process's keyword fill may take to release its hold as the process stops, in place of the five seconds (the hold's renewal interval) a deployment allows; a positive Go duration of at most `5s`, the renewal interval, which bounds every release whatever the value, so a longer one is refused at boot; for an end-to-end test whose database stops answering at shutdown, which waits the release out. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_RATE_READING_BEFORE_RESET", Default: "`45s`", Required: "no",
			Description: "How long before a counter's reset a test process's GitHub rate reading takes its before-reset pass, in place of the forty-five seconds a deployment leads by; a positive Go duration of at most `60s`, the last minute before a reset, since a pass due earlier than that marks no reset tried and the process would read GitHub again at once, for an end-to-end test that waits for the before-reset reading. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD", Default: "`1m`", Required: "no",
			Description: "How often a test process publishes its GitHub API use. Accepts a positive Go duration up to one minute. Requires `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_OIDC_DISCOVERY_RETRY", Default: "`1s` first wait, `5s` spacing", Required: "no",
			Description: "The first background wait and the minimum time between failed OIDC discovery attempts for both issuers, in place of a deployment's one-second wait and five-second spacing; a positive Go duration of at most `1s`, so an end-to-end test can watch discovery recover without lengthening either wait. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_OIDC_GIVE_UP", Default: "each read's own bound: `10s` after it starts; a lapsed sign-in's membership refresh: `15s` after it starts", Required: "no",
			Description: "When each read a test process makes of an OIDC issuer ends, instead of 10 seconds after it starts: each discovery attempt of the sign-in issuer and of the service-account token issuers, each read of their key sets and of Identity-Aware Proxy's, and each code exchange, refresh and revocation at the sign-in issuer. The same moment bounds each refresh of a lapsed sign-in's membership instead of its 15 seconds. Accepts an RFC 3339 moment or `none` for no end. A test whose own stand-in issuer a loaded machine makes slow sets its own give-up moment, so the process waits for the issuer's answer rather than ending the read first. An OIDC read whose own context ends sooner still ends then; a shared membership refresh does not inherit a single request's cancellation or deadline. Set only with `DISPATCH_TEST_HOOKS=1`, never in a real deployment."},
	},
})
