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
		{Name: "DISPATCH_TEST_RUM_INTAKE_ORIGIN", Required: "no",
			Description: "Loopback HTTP origin of a local test's RUM capture. Do not include credentials, a path other than `/`, a query or a fragment. Dispatch accepts this setting only with a loopback listener and either trusted-header identity or fenced dev sign-in. A valid override applies only when all four RUM settings are present and the site is supported: Dispatch then sends the batches to this origin instead of Datadog, and the browser still posts them to Dispatch's `/api/v2/rum/forward` and never receives the override. Ordinary cookie mode, OIDC included, refuses the setting at boot."},
		{Name: "DISPATCH_TEST_SETTLE_DELAY", Default: "`2s`", Required: "no",
			Description: "Document settlement delay for an end-to-end test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_MARK_WAIT", Default: "`1s`", Required: "no",
			Description: "How long a mark a browser says it wrote is waited for before the server answers that the document does not hold it, for an end-to-end test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_UNRECORDED_MARK_TTL", Default: "`1m0s`", Required: "no",
			Description: "How long a mark no comment, ask or suggestion records is kept before the settlement sweep expires it, for an end-to-end test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_ROUTE_ROSTER_TTL", Default: "`5s`", Required: "no",
			Description: "How long a test process's stored listener answer serves issue reads' `route_status` and `GET /api/v1/agents`; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW", Default: "`12s`", Required: "no",
			Description: "How long a test process's sender keeps trying a listener that is being replaced before a send to a session that is gone settles failed; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_DEFINE_BOUND", Default: "`2m30s`", Required: "no",
			Description: "How long a test process lets one Define run before it ends the Define and the statement its database holds, in place of the 150 seconds a deployment allows; a positive Go duration of at most `2m30s`. Set only with `DISPATCH_TEST_HOOKS=1`. The browser harness sets `30s` where its server calls the stand-in model; `packages/dispatch/e2e/run-server.sh` sets it and says why."},
		{Name: "DISPATCH_TEST_HORIZON_STALL_AFTER", Default: "`5s`", Required: "no",
			Description: "How long a test process's pending event-horizon observation waits before the process logs its stall warning, in place of the five seconds a deployment waits; a positive Go duration, for an end-to-end test whose own wait keys on that warning. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_HORIZON_WARN_EVERY", Default: "`30s`", Required: "no",
			Description: "How often a test process repeats each of its three event-horizon warnings (the stall warning while the stall stands, the failed-observation warning and the failed-persist warning), in place of the thirty seconds a deployment repeats them at; a positive Go duration, for an end-to-end test whose own wait keys on the stall warning. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_EDIT_NOTICE_QUIET", Default: "`30s`", Required: "no",
			Description: "How long a document stays quiet after a person's last settled version before its `artifact.human_edited` notice goes, for an end-to-end test process; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_ROSTER_UNCACHED", Required: "no",
			Description: "Set to `1` so every read of the listener's session list (an issue's `route_status`, `GET /api/v1/agents`) asks the listener rather than Dispatch's five-second copy, for an end-to-end test process whose fake listener changes between reads. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_EMBEDDER_OFF", Required: "no",
			Description: "Set to `1` so the server builds no embedder whatever `DISPATCH_EMBEDDER` and the AWS SDK's own variables would have built: meaning search answers keyword-only and says so, and the embedding queue does nothing, for an end-to-end test process whose AWS variables address a file store rather than a model service. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_CREATE_STAGED", Required: "no",
			Description: "Set to `1` so a test process creates each element its manifest stages for the next version. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_RECONCILE_AT_START", Required: "no",
			Description: "Set to `1` so a test process runs the delivery reconcile's first pass as it starts, rather than at a random moment within its first 5 minutes, for an end-to-end test that must see a pass inside its window. Set only with `DISPATCH_TEST_HOOKS=1`."},
		// kept for one release: decisions-step
		{Name: "DISPATCH_TEST_HOLD_DECISIONS_STEP", Required: "no",
			Description: "Set to `1` so a test process runs no phase of the decisions step - the backfill of the asks and ask followers the release before wrote, and the catch-up of what a process of another build writes - at boot or on its tick, so a test driver's own command (`envoy-dispatch backfill-graph-store`) makes the first move. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START", Required: "no",
			Description: "Set to `1` so a test process runs the architecture import's first pass as it starts, rather than at a random moment within its first 5 minutes, for an end-to-end test that must see a pass inside its window. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_CI_RECONCILE_AT_START", Required: "no",
			Description: "Set to `1` so a test process makes its first CI reconcile tick at startup rather than waiting the five minutes a deployment waits. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_CI_RECONCILE_INTERVAL", Default: "`5m`", Required: "no",
			Description: "How often a test process's CI reconcile pass runs, in place of the five minutes a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE", Default: "the CI reconcile's interval after each pass's start: `5m`, or `DISPATCH_TEST_CI_RECONCILE_INTERVAL`", Required: "no",
			Description: "When each CI reconcile pass of a test process ends, instead of the interval after its start. Accepts an RFC 3339 moment or `none` for no end. A test that waits for a complete pass sets its own give-up moment, so a short interval does not interrupt the pass. The interval stays the loop's period. Set only with `DISPATCH_TEST_HOOKS=1`, never in a real deployment."},
		{Name: "DISPATCH_TEST_REDELIVERY_INTERVAL", Default: "`2m`", Required: "no",
			Description: "How often a test process's webhook redelivery sweep runs, in place of the two minutes a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL", Default: "`5m`", Required: "no",
			Description: "How often a test process's delivery reconcile pass runs, in place of the five minutes a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL", Default: "`1m`", Required: "no",
			Description: "How often a test process's maintenance sweep runs - the Idempotency-Keys and spent DPoP proofs past their windows, and the deliveries a process that died left owed - in place of the minute a deployment runs it at; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_PROCESS_HEARTBEAT", Default: "`" + processes.HeartbeatInterval.String() + "`", Required: "no",
			Description: "How often a test process stamps its row in the registry of live server processes, in place of the heartbeat a deployment runs it at. The live window stays three heartbeat intervals long. A process refused at boot waits that window and one heartbeat for the process that refused it to stop counting as live. A positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_COVERAGE_FILL_TIMEOUT", Required: "no",
			Description: "How long a test process's fill of the search coverage counts may run before it is a failed fill, in place of the bound a deployment runs it under; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_COVERAGE_FILL_BACKOFF", Default: "`10s`", Required: "no",
			Description: "The first bound of a test process's wait after a failed fill or recount of the search coverage counts, in place of the ten seconds a deployment draws its first retry within; each later bound still doubles, up to ten minutes, and each wait is still a random moment inside its bound. A positive Go duration of at most `10s`, so a test shortens the wait and never lengthens it, for an end-to-end test that waits out a failed fill. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_COVERAGE_STATEMENT_TIMEOUT", Default: "`10s`", Required: "no",
			Description: "The statement_timeout of a test process's `GET /api/v1/search/coverage` read, in place of the 10 seconds a deployment holds it to; a positive Go duration, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_COVERAGE_FILL_FAILURES", Required: "no",
			Description: "How many of a test process's fills of the search coverage counts fail before their first statement, each logged and tried again as a failed fill is; a whole number of 1 or more, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT", Default: "`5s`", Required: "no",
			Description: "The lock timeout of each read a test process booted with `DISPATCH_SEARCH_FILL=off` makes of the tables the keyword fill writes, in place of the five seconds a deployment waits; the statement timeout stays one second past it and the client's deadline four seconds past that, unless `DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT` sets the deadline, so a lock wait still ends with Postgres's lock timeout and a read that runs on with its statement timeout. A Go duration of at least `1ms`, since the reads send it to Postgres in whole milliseconds and Postgres reads `0ms` as no lock timeout, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT", Default: "`10s`, four seconds past the statement timeout", Required: "no",
			Description: "How long a test process booted with `DISPATCH_SEARCH_FILL=off` waits on its own deadline for each read of whether a table the keyword fill writes holds a row, in place of the four seconds past the statement timeout a deployment waits (ten seconds in all at a deployment's lock timeout); Postgres's own lock timeout (`DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT`) and statement timeout still end the read at the server. A Go duration longer than the statement timeout, for an end-to-end test that stages it past its run so that only Postgres ends the read, and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY", Default: "`10s`", Required: "no",
			Description: "How often a test process's keyword fill, standing by, tries for the fill's hold with no wake, in place of the ten seconds a deployment waits; a positive Go duration of at most `10s`, so a test shortens the retry and never lengthens it, for an end-to-end test that watches a process over several retries. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SEARCH_INDEX_BACKGROUND", Required: "no",
			Description: "Set to `1` to have a test process's boot read `search_items` as larger than the size up to which it builds the search indexes before it serves, whatever the table's size, so it builds them in the background once it serves, as on a deployment's large table. For an end-to-end test only, and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SEARCH_INDEX_RETRY", Default: "`1m0s`", Required: "no",
			Description: "How long a test process's background build of the search indexes waits before it tries again after a try another session's advisory lock held off or that failed, in place of the minute a deployment waits; a positive Go duration of at most `1m0s`, so a test shortens the retry and never lengthens it. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_HTTP_DRAIN", Default: "`11s`", Required: "no",
			Description: "How long a test process's shutdown waits for the requests in flight before its document service settles the documents owed with requests still running, in place of the eleven seconds a deployment waits; a positive Go duration of at most `11s`, so the document service's budget after it still ends at least five seconds inside the thirty-second stop grace, for an end-to-end test whose request holds the drain. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_POOL_BUDGET", Required: "no",
			Description: fmt.Sprintf("How many connections a test process may open to Postgres in all, the test hooks' own listener among them: its pools are scaled to fit, each scaled down toward, never below, the smallest size that still serves its callers, so the processes a test suite starts fit a test server too small for production's pool sizes. A whole number, at least %d, the budget with every pool at its smallest; unset keeps production's sizes, which a deployment never changes. Set only with `DISPATCH_TEST_HOOKS=1`.", store.MinBudget())},
		{Name: "DISPATCH_TEST_POOL_IDLE", Default: "`DATABASE_URL`'s, else pgxpool's `30m` idle and `1m` health check", Required: "no",
			Description: "How long a test process keeps an idle Postgres connection open before its pool closes it, applied to the shared pool and every separate pool copied from its configuration (`MaxConnIdleTime`), with `HealthCheckPeriod` set to the larger of a fifth of it and `1s`. A positive Go duration, for an end-to-end test process only and never a real deployment; unset keeps `DATABASE_URL`'s idle time and health-check period, else pgxpool's `30m` and `1m`. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT", Default: "`2s`", Required: "no",
			Description: "How long each health probe a test process's shutdown runs to learn whether its database has stopped answering may take, in place of the two seconds a deployment's probe takes at most, with an eighth of it between two probes (a deployment's 250 ms at `2s`); a positive Go duration of at most `2s`, the store's own bound on a health probe, which bounds every probe whatever the value, so a longer one is refused at boot; for an end-to-end test whose database stops answering at shutdown, which waits three failed probes out before the process exits. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT", Default: "`5s`", Required: "no",
			Description: "How long a test process's keyword fill may take to release its hold as the process stops, in place of the five seconds (the hold's renewal interval) a deployment allows; a positive Go duration of at most `5s`, the renewal interval, which bounds every release whatever the value, so a longer one is refused at boot; for an end-to-end test whose database stops answering at shutdown, which waits the release out. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_AGENT_CEILING", Default: "the ceiling the container's memory limit gives: the smaller of 4 GiB and a sixth of it", Required: "no",
			Description: "The resident memory, in bytes, above which a test process kills its agent process (`envoy-dispatch agent`), in place of the ceiling a deployment's container gives; a positive whole number, for an end-to-end test of the kill only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_AGENT_GOMEMLIMIT", Default: "75% of the agent's ceiling", Required: "no",
			Description: "The `GOMEMLIMIT`, in bytes, a test process starts its agent process with, in place of the one its ceiling gives; a positive whole number, for an end-to-end test of the agent's claim gate, which takes no run above 70% of it, and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_AGENT_HOOKS", Required: "no",
			Description: "Set to `1` so a test process starts its agent process with the agent's test hooks on: tools that hang, panic, panic past every recover, and work the agent at its soft limit until the run ends, and a reply whose words hang the stream, which an end-to-end test's fake chat model asks for; a collection of the agent's heap at each `SIGUSR1`, whose live heap and goroutines the agent logs; and, at each `SIGUSR2`, the agent's runtime figures as they stand, which it logs with no collection. Set only with `DISPATCH_TEST_HOOKS=1`; the agent reads it as its server hands it on."},
		{Name: "DISPATCH_TEST_AGENT_CALL_HOOK", Required: "no",
			Description: "Rules on the calls a test process makes for its agent, apart by `;`, each on a route every such call of which panics in it (`panic GET /api/v1/search`), or is held for a Go duration or until the call's own 60 s end, before its route answers (`hold 20s GET /api/v1/search`) or once its route answered and before the call hears it (`after 20s PATCH /api/v1/issues/A-1`), for an end-to-end test of the recover around such a call, of the 16 calls at once, of a call's 60 s, of a second try of its key and of a killed agent or server; never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_AGENT_SLOTS", Default: "8", Required: "no",
			Description: "How many runs a test process's agent works at once, from 1 to 64, in place of the slots its limits give, for an end-to-end test whose runs make more calls at once than 8 runs can; never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_AGENT_PROCS", Default: "as many CPUs as the process schedules on, 4 at the most", Required: "no",
			Description: "The `GOMAXPROCS`, from 1 to 4, a test process starts its agent process with, in place of the CPUs it gives it, so an end-to-end test on a runner of few CPUs gives the agent production's share of them (4 of a container's 16); never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_AGENT_GROW_AFTER", Required: "no",
			Description: "How long after each start a test process's agent process (`envoy-dispatch agent`) waits before it allocates memory as fast as it can, on as many goroutines as its `GOMAXPROCS`, writing each page so it is resident, until its server kills it for memory; a positive Go duration, for the end-to-end test of the agent's memory in a container and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`; the agent reads it as its server hands it on."},
		{Name: "DISPATCH_TEST_AGENT_NOW", Required: "no",
			Description: "An RFC 3339 time a test process's agent process (`envoy-dispatch agent`) tells each run's model as the time now, in place of the clock's at the run's turn, and from which it writes each time it gives the model relative to now, so an eval whose seeded times are written for one day reads them as of that day. The server's leases, timeouts and stored times stay on the clock. For an end-to-end test or an eval only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`; the agent reads it as its server hands it on."},
		{Name: "DISPATCH_TEST_SERVER_HEAP", Required: "no",
			Description: "Bytes a test process allocates on its own heap as it boots, before it starts its agent process, writing each page so it is resident, and holds until it exits, so the end-to-end test of the agent's memory in a container holds the server near its peak beside the agent; a positive whole number, never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_KEEP_CLOSED_ROOMS", Required: "no",
			Description: "Set to `1` so a test process keeps, until it exits, a copy of the document of each room a document socket leaves, decoded with ygo from the room's stored state as a room's load decodes it: a leak of the rooms' heap that `dispatch_rooms` does not count once the room has gone, for the negative control of the comparison of production's heap and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_KEEP_REQUEST_MEGABYTES", Required: "no",
			Description: "Set to `1` so a test process stores 1 MB for each request its HTTP port serves, in a package-level map that nothing prunes: a leak outside the rooms and the read cache, for the negative control of the comparison of production's heap and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_RATE_READING_BEFORE_RESET", Default: "`45s`", Required: "no",
			Description: "How long before a counter's reset a test process's GitHub rate reading takes its before-reset pass, in place of the forty-five seconds a deployment leads by; a positive Go duration of at most `60s`, the last minute before a reset, since a pass due earlier than that marks no reset tried and the process would read GitHub again at once, for an end-to-end test that waits for the before-reset reading. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_OIDC_DISCOVERY_RETRY", Default: "`1s` first wait, `5s` spacing", Required: "no",
			Description: "The first background wait and the minimum time between failed OIDC discovery attempts for both issuers, in place of a deployment's one-second wait and five-second spacing; a positive Go duration of at most `1s`, so an end-to-end test can watch discovery recover without lengthening either wait. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
