// Command dispatch serves the Dispatch dashboard and API, signs people in through a Cognito
// sign-in pool or with Google directly, and reads GitHub for the web app as the GitHub App.
//
// # Removed settings
//
// If a variable in removedSettings has a nonempty value, Dispatch refuses startup and names the
// variable and its replacement.
//
// # Readiness, liveness and metrics
//
// `GET /healthz`, `GET /livez` and `GET /metrics` run before the application router. They do not
// resolve the caller address or return `400 FORWARDED_FOR_INVALID`.
//
// GET /healthz is the readiness probe. It needs no credential.
//
// Postgres alone determines readiness. If it answers within store.HealthProbeTimeout, the response
// is 200 and ok is true.
//
// The probe uses the dedicated health pool, not the shared pool.
//
// If Postgres does not answer within the probe deadline, the response is 503 with db and ok false.
// Dispatch logs the reason.
//
// Use /livez for liveness. A liveness probe on /healthz would restart processes during a database
// outage.
//
// No other field changes ok or the status. A deploy check that needs NATS, file storage or sign-in
// must check nats, files or signin separately.
//
// nats reports whether the publisher is connected. With DISPATCH_NATS_DISABLED=1 it is null. An
// outage reports false without changing readiness. The outbox waits for the bus.
//
// The NATS client pings at bus.silentCutPingInterval. It declares the connection lost when
// the next tick would exceed bus.silentCutMaxPingsOut. A silent cut makes nats report false
// in about two to three seconds at the defaults.
//
// If DISPATCH_FILE_STORE_BUCKET is set, files reports whether the bucket answers within files.HealthTimeout.
// S3 uses HeadBucket. Cloud Storage reads the metadata of a reserved object and treats a
// missing object as healthy. Otherwise files is null. A bucket outage affects file transfers but
// does not make the server unready.
//
// signin and service_tokens report discovery of their respective issuers. Each is false before
// discovery, and null if its issuer is not configured or the process does not run `api`.
//
// The process checks the database and file store in parallel. Each check has its own deadline:
// store.HealthProbeTimeout or files.HealthTimeout. Both leave time for the three-second
// Compose health check and auto-deployer probe, and the five-second default for an
// Application Load Balancer with IP or instance targets.
//
// commit is the Legion commit stamped into the image with LEGION_COMMIT. It is null if the build
// did not stamp a commit.
//
// fleet_commit is the commit of the latest server.started announcement that all live processes
// serve one build. It is null before the first announcement or the process’s first read. Each
// announcement's insert wakes every process's announcer, which reads it then.
//
// schema_version is the highest applied migration in schema_migrations. The same database probe
// reads it. It is null when db is false.
//
// outbox_publisher is true while this process holds the publisher lease and its deadline has not
// passed. It is false while on standby, after lease loss, when NATS is disabled, or where the
// process does not run `worker`.
//
// One process publishes the outbox at a time. A healthy standby can report false without changing
// readiness.
//
// GET /livez needs no credential.
//
// It returns 204 with no body and reads no dependency. It checks only whether the process answers.
//
// Use /livez for liveness or startup so an outage of Postgres, NATS or file storage does not
// restart the process or add load on each probe.
//
// See the [Operating limits] reference for the health pool size, live window and other declared
// operating limits.
//
// # GitHub read attempts in readiness
//
// github reports the latest attempt of each GitHub read that runs under a lease. It never changes
// readiness. A GitHub outage does not stop Dispatch from serving its other work.
//
// Dispatch reads the App configuration from the DISPATCH_APP_* settings or app.json.
// Without an App configuration, or where the process does not run `worker`, github is null.
// Otherwise it lists webhook_redelivery, architecture_import, delivery_reconcile and ci_reconcile
// in that order. Each entry has state, at and cause.
//
// state is succeeded for a recorded attempt that sent GitHub requests and noted no failure. It is
// failed for a recorded failure, no_attempt if the record is empty, unknown before the first
// successful read, and off if the process does not run the loop.
//
// All four loops are off without the App private key. Webhook redelivery and CI reconcile also
// require NATS. CI reconcile is off when the CI lane serves the event-fed record.
//
// For succeeded or failed, at is the database time when the attempt finished recording, in RFC
// 3339 UTC. Otherwise at is null.
//
// cause is the first failure. Dispatch replaces text that Postgres cannot store. It shortens the
// text on a character boundary to fit CauseLimit. A shortened result ends with … (cut from <n>
// bytes), where n is the byte count before truncation.
//
// cause is null except for a failed attempt. at and cause are null when their state does not
// supply them.
//
// The health request reads a process-local copy of github_read_attempts, without database work or
// waiting for GitHub. The copy loads at startup and refreshes after writes. A failed refresh keeps
// the previous copy.
//
// A missing attempt table or failed refresh does not change db, ok or the HTTP status.
//
// During a rolling upgrade from a build that did not record attempts, an older process can run a
// pass without updating its entry. Use at to tell when the entry was last recorded.
//
// A cause can include a GitHub request URL and identify a repository. The health endpoint does not
// authenticate callers. Keep the HTTP port on a private network if that information is private.
//
// Delivery webhook intakes fetch pull requests, workflow runs and jobs but do not create a
// separate attempt entry.
//
// Use delivery_reconcile to see whether an independent read of the same pull requests and runs
// with the same App fails.
//
// One attempt covers one pass of the loop on the process that owns its lease. It covers one sweep,
// one import of every enabled source or one delivery reconcile.
//
// The attempt starts in the background pass, not in the reusable read. The redeliver-webhooks
// command, the architecture source Refresh action and dispatch architecture-sync do not record
// attempts.
//
// When a pass finishes, it replaces the previous recorded attempt of that read.
//
// A pass interrupted by process shutdown records nothing. A pass that sends no GitHub request and
// notes no failure also records nothing. Examples are a sweep before NATS connects or an import
// without enabled sources.
// This also includes delivery reconcile with no work in its head refresh or optional close step
// and no settings. Any noted failure records failed. A sent request with no noted failure records succeeded.
//
// A separate context bounded by githubreads.recordTimeout writes the result.
// A pass that meets its own deadline can still record its result.
// A failed record write logs at ERROR and does not change the pass.
//
// # What counts as a GitHub read failure
//
// The GitHub client and the loop can each report a failure.
//
// The client notes a failure for a request that no caller can take as data. The REST send and
// GraphQL paths share this rule.
//
// Client failures include a transport error, a timeout at githubapp.RequestTimeout while the caller
// is still running, a body the client cannot read, and a body over the size limit.
// HTTP 401, 408, 5xx and rate limits also count as client failures.
//
// A rate limit can be HTTP 429, HTTP 403 with limit evidence, a GraphQL rate-limit response, or a
// stored github_rate_limits entry that prevents the request.
//
// Other 403 responses and 404, 409 or 422 are not client-level failures. The loop decides whether
// each is part of its data or a failed read.
//
// The client does not record a failure when the caller’s context has ended, either at the pass
// deadline or because the process shuts down.
//
// Most client causes name the method and URL.
// A stored rate limit instead names its scope and record time.
// The client uses these forms:
//
//   - HTTP 401, 408 or 5xx: <METHOD> <URL>: status <n>: <body>
//   - Transport error or oversized body: <METHOD> <URL>: <error>
//   - Body read error: read <METHOD> <URL> response: <error>
//   - Rate limit GitHub returned: <METHOD> <URL>: rate-limited by GitHub (status <n>), next request in <wait>: <body>
//
// With an empty body, status and rate-limit errors end with the status or wait and no colon. This
// applies to client notes, installation lookup and token errors, Ref, Dir, DirFiles, Deliveries,
// Redeliver, StatusError and RateLimitError.
//
// StatusText omits all 2xx response bodies. A 2xx rate-limit error can show GitHub’s limit
// wording, but never the response body. A success body can contain the data requested, such as an
// installation token.
//
// CheckSource and Branch errors apply the same formatting, but those API calls do not record a
// health cause.
//
// For a GraphQL 200 that indicates a limit, the cause uses only top-level secondary-limit text and
// relevant errors joined by "; ". An error is relevant if its type is RATE_LIMITED
// or its message names the secondary limit. An error with both fields prints as <type>: <message>.
// Without that wording, the cause shows X-RateLimit-Remaining, X-RateLimit-Reset and Retry-After
// as <name>: <value> for each header GitHub sent. It omits other errors and all response data,
// including any private pull requests and checks.
//
// RateLimitError itself omits the response body for every 2xx status. This also keeps the data out
// if a loop records that error before a client note.
//
// The loop can report a failure when it abandons part of the configured read, including a database
// error that makes it abandon that work. It uses the loop’s own error and includes the repository
// if known.
//
// Redelivery reports a failed delivery listing, a refused redelivery request or a rate limit that
// stops the sweep.
//
// The delivery reconcile's CI-results repair reports a token lookup failure, a run listing or read
// it cannot complete, including an oversized response. The App coverage check logs missing project
// defaults in repositories_without_app and notes a failure on the delivery reconcile's attempt.
// That check does not include repositories named only by an issue.
// After a completed coverage check, it waits at least delivery.AppCheckInterval before checking again.
//
// A failed REST status read counts, including HTTP 403, 404, 422 and 5xx, a transport or decode error,
// or a listing beyond its page bound. A rate limit that stops the pass counts separately, even at
// its start. A read cut short by the pass deadline does not count.
//
// Architecture import reports a failure during token resolution, Ref, Dir or DirFiles. Examples
// are a missing installation, missing Contents permission or a missing branch. A note rejected for
// size does not count.
//
// Delivery reports a deploy repository permission failure or a failed read of merged, partial or
// head pull requests, the close step, workflow runs or stored attribution inputs. It reports a head
// it cannot reread or attribute with its commit messages. It also reports an unreadable partial
// pull request or unreadable stored attribution inputs when those responses cannot be treated as
// missing data.
// This includes a 403 that prevents completion of a partial pull request.
//
// Both the client and loop can note the same failure. The first note supplies the cause.
//
// The following outcomes do not fail a pass. If the pass sent a request and met only those
// outcomes, it records succeeded.
//
// Responses treated as data do not count. Redelivery marks a request that returns 404 as Expired.
// Delivery marks a partial pull request as unfetchable on 404, 410 or ErrNoInstallation.
// It marks a workflow run's jobs as unfetchable on 404 or ErrNoInstallation.
// If a pull request is gone or its repository has no installation, delivery keeps its stored
// attribution inputs. If there are none, delivery marks the row as unfetchable.
// Delivery stamps a head as read if it is missing or the App cannot access it.
// Architecture treats a directory that returns 404 as an empty model.
// HTTP 304 also does not count.
//
// Delivery retries a page after 502, 504 or a timeout, up to githubPageAttempts. When a retry
// succeeds, the recorder discards earlier notes. If retries fail, it keeps the final one.
//
// A superseded architecture import try is discarded when a later try reaches GitHub. A stored rate
// limit that blocks a request also counts as reaching GitHub. If retries end before reaching
// GitHub again, the last try that reached it supplies the notes.
//
// Other errors do not count. Examples are NATS or database failures outside the read, attributing
// stored pull requests, recording issue.deployed, an oversized note, invalid note text or a
// refused projection. Architecture file errors go to architecture_sources.last_error.
//
// A delivery workflow backfill does not fail its reconciliation pass. The GitHub client still
// records its own request failures.
//
// # Prometheus metrics
//
// GET /metrics needs no credential.
//
// The endpoint returns the process’s metrics in Prometheus text format.
//
// envoy_dispatch_outbox_publish_failures_total{reason} counts one failure for each destination an
// outbox attempt did not reach. denied is a connection publish permission refusal. refused is a
// permanent NATS envelope or subject refusal. unanswered means NATS took a forward but the stream
// did not acknowledge the copy. failed covers other failures.
//
// envoy_dispatch_outbox_role_forwards_held_total{holder_state} counts a role forward that waits
// for its holder without sending. unresponsive means the holder is past the live window. undated
// means the holder has no date. unresolved means the role claim or the holder’s session could not
// be read.
//
// A role hold waits for a session. It does not count as a publish failure.
//
// envoy_dispatch_outbox_fallback_copies_held and
// envoy_dispatch_outbox_fallback_copy_held_oldest_seconds report the count and oldest wait of
// fallback copies behind an earlier event. These
// gauges omit owner labels because owner keys are private and unbounded.
//
// A held mention copy has no wait deadline. At MentionCopyHeldWarnAfter it logs one warning with
// its owner, the earlier event and its publish_error. Each failed attempt to publish that earlier
// event logs dispatch outbox: publish event at ERROR.
//
// envoy_dispatch_document_replacements_unguarded_total counts full-document replacements of
// readable documents made without a version guard. Dispatch accepts them until every deployed
// dispatch client sends a version token. Each logs kind=replacement, the artifact and document
// at INFO, not the caller. Use the upload path and time to match the access log, which carries
// the caller and User-Agent.
//
// envoy_dispatch_file_replacements_unguarded_total counts the same unguarded replacements of files
// and pictures, including dashboard uploads. It logs the artifact and file at INFO without the
// caller.
//
// envoy_dispatch_document_repairs_total separately counts full-document uploads that repair a
// document outside the Proof schema. Such a document has no version token to supply. Each repair
// logs kind=repair, the artifact and document at INFO, not the caller. Repairs do not increase
// envoy_dispatch_document_replacements_unguarded_total.
//
// Both document counters start at zero when the process starts. A scrape window that includes a
// restart therefore counts each process's first replacement and first repair.
//
// envoy_dispatch_auth_duration_seconds{credential} is a histogram of the time each request, and
// each socket upgrade, spent deciding who it comes from: every resolution of its credential (a
// broker-issued token's introspection and its DPoP proof's spend among them) and the limited-token
// and scope gates, never its handler's work between them. It is observed once per request on the
// API route table, on the /auth routes that resolve a caller (GET /auth/whoami, POST
// /auth/logout), on the RUM forward (POST /api/v2/rum/forward) and on the GitHub proxy
// (/api/github/rest/) as its access-log line is written, and once per socket upgrade as the
// upgrade's resolution returns. It observes no socket's check of its caller each second, and no
// request whose route resolves no caller and runs no access gate (/healthz, /livez, /readyz,
// /metrics, /auth/start, /auth/callback, /auth/_dev/signin, POST /api/csp-reports, GET /api/v1)
// (api/auth_series.go). credential is cookie, iap, header, personal_token, broker_token,
// shared_token, service_token or none (a request that presented no credential its route reads),
// and the buckets are 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5 and 1 second.
//
// envoy_dispatch_search_record_failures_total counts failed search record writes without changing
// the search response. A warning names the record ID and source, not the search text, caller or
// client.
//
// envoy_dispatch_caller_database_seconds_total{caller_kind} counts each request's database time,
// charged by caller kind: person, session, token or address. It has no series for an individual
// caller.
// Caller share of database time, below, says which caller a request's time is charged to and
// describes the per-minute caller-share log.
//
// dispatch_db_pool_in_use_conns, dispatch_db_pool_open_conns and dispatch_db_pool_max_conns report
// each opened pool's acquired, open and maximum connections, labeled by pool (store.Pool.Stats).
// A scrape opens no pool.
//
// envoy_dispatch_result_roles_named_total{held} counts committed result writes whose body named a
// role: held is yes where the named role is the role Dispatch stored, and no where it is not. Each
// logs "dispatch: a result write named its role" at INFO with the issue, the session and held.
//
// envoy_dispatch_csp_reports_total{directive, format} counts reports accepted by POST
// /api/csp-reports. The directive is lowercased and restricted to CSP Level 3 names or other;
// format is csp-report or reports+json. The labels are bounded even though anyone reaching the
// route can submit reports.
//
// envoy_dispatch_csp_reports_refused_total{reason} counts requests whose reports were all refused.
// reason is too_large, not_a_report, content_type or rate.
//
// envoy_dispatch_question_blocks_cache_entries and envoy_dispatch_question_blocks_cache_bytes,
// with no label, are the process's cache of parsed question blocks: the document versions it holds
// and an estimate of their bytes (refs.QuestionBlocksCache.Stats, read at each scrape).
//
// envoy_dispatch_broker_token_live_peak and envoy_dispatch_broker_token_cache_capacity, with no
// label, are the broker token check's: the most distinct tokens whose introspection answers were
// live at once since the process started, counted whether or not its answer cache had room for
// them (ciphertoken.Verifier.LivePeak), and the answers that cache holds at most
// (ciphertoken.CacheCapacity, 44,000). The capacity must stay at least twice the peak. A Dispatch
// with no DISPATCH_AGENT_SECRETS_URL takes no broker token and writes no sample of either.
//
// Three series count the process's calls to GitHub. Every GitHub client counts on the process's
// one githubrate.Counter. The process sets its recorder once when it creates the metrics registry,
// before it builds any GitHub client or starts any loop that calls GitHub, so the series hold
// every call from the process's start (api.RegisterGitHubCalls).
//
// envoy_dispatch_github_requests_total{installation, resource, caller, status_class} counts each
// call. installation is the installation id of the token the call carried, app-<id> for a call an
// App's JWT signs (the signing App's numeric id, or its client ID when the numeric id is unset),
// or none. resource is the budget GitHub's X-RateLimit-Resource named (core, graphql, search or
// any other), or none where the answer named none or there was no answer. caller is the caller
// kind the rate reading's own counts use. status_class is 2xx, 3xx, 4xx, 5xx, or error for a call
// that got no answer.
//
// envoy_dispatch_github_request_seconds{resource, caller} is the seconds from each call to its
// answer's headers or its error, in buckets up to 20 s, githubapp.RequestTimeout, the client's own
// bound on a call.
//
// envoy_dispatch_github_graphql_points_total{installation, caller} is the GraphQL points the calls
// with an installation's token cost, as the reading's graphql_points_own counts them
// (runRateReading in ratereading.go). It can include points another holder spent, since GitHub's
// used count covers the whole installation.
//
// An answer of 304 Not Modified and a call to GET /rate_limit cost nothing and are in none of the
// three series. No label holds a repository, a path or a token.
//
// The github_api_rate_limit_used, remaining, limit, reset_timestamp_seconds, utilization_ratio
// and observed_timestamp_seconds gauges describe one upstream response: the highest used/limit
// fraction seen for that exact reset. Each gauge name starts with github_api_rate_limit_.
// latest_response_timestamp_seconds advances on a valid response even when the peak stays put.
// The labels are installation (numeric), resource, source="response", and window_slot. Slots are
// local to this process. Pair them with the reset value and the scrape target, never with a slot
// from another process. Each reset stays for five minutes after it ends. window_overflow is 1
// by installation, resource and source when a reset did not fit; the observed peak is then only
// a lower bound. A 304 or GET /rate_limit does not update a slot. A GitHub idle reply (used zero)
// cannot open a slot. An unrecognized installation, unknown resource, or incomplete set of rate
// headers supplies no budget measurement.
//
// last_refusal_timestamp_seconds records only actual upstream refusals, by installation,
// resource, source and class (primary or secondary), independent of the window slots. The
// installation label is omitted when unknown, and an unknown resource is labelled unknown.
// Each refusal also writes a github_quota_refusal record without request or response contents.
// A GraphQL HTTP 200 needs a typed error or affirmative wording in the complete error
// envelope. A GraphQL HTTP 403 or 429 can carry that envelope or a REST error message.
// A successful reply or an existing hold is not a refusal.
// github_quota_inspection_gap records response identity and time when the body cannot be
// classified. The observation still retains independently valid header evidence.
// A new process has no refusal timestamp until it sees one, not a zero series.
//
// envoy_dispatch_github_rate_publications_total{result} counts each github_rate message the
// process publishes (githubRatePass in githubrate_events.go): result stored (the notification
// stream took it), duplicate (the stream held a message under its id already) or failed (no stream
// confirmed a copy; the message's seq is then a gap a reader sees).
//
// envoy_dispatch_http_request_duration_seconds{method, route, code} is the server's time for each
// request a route's line is written for (accesslog.Observer): from the route taking the request to
// the end of its reply's last write, or, for a response that streams (an upgrade's 101, an event
// stream, an attachment), to its first byte. method is a method the router mounts, HEAD beside GET,
// or other for any other; route is the mounted pattern the request's line names, or unmatched or
// refused; code is the status class, 1xx to 5xx (a status of 600 or more is 5xx), where a request
// its client closed (the line's 499) is 4xx and one whose handler panicked is 5xx. Those two read
// the request as its handler left it, so they reach a reply, and a response that streams keeps the
// class it was observed under at its first byte. The buckets are metrics.LimitBuckets: 26 bounds
// from 0.005 s to 60 s, among them each response-time limit Dispatch is judged by (0.3, 0.5, 1, 2
// and 2.5 s), so the count at or below a limit is exact. A series appears at its first request.
// The probes, /metrics and the web app's pages and files write no request line, so they and a
// scrape are not timed.
//
// The process serves metrics before the dashboard router. Anyone who can reach the HTTP port can
// read them.
//
// None of the deployment configurations in this repository scrapes Dispatch's /metrics endpoint.
//
// # Connection budget
//
// DISPATCH_CONNECTION_BUDGET and DISPATCH_CONNECTION_PROCESSES (connection_budget.go) check a role
// entry's connection ceiling before the process opens any connection. The budget is the most
// connections that the processes of one role entry may hold together. The processes value is the
// most of those processes that hold connections at one time: while a release rolls, the new
// replicas, the surge pods and the old pods still in their grace period, and with the migrate step,
// in the entry that runs `api` or the single app, the migrate processes beside them.
//
// The server multiplies the processes by store.ConnectionsFor, the connection demand of this
// process's roles (DISPATCH_ROLES) at its configured pool sizes: every pool those roles open plus
// their listener and fixed connections, store.HNSWFreezeConnections and
// store.HealthRetirementConnections (healthRetirementAllowance) among them (see the
// [Operating limits] reference for their values). store.ConnectionsPerProcess is that demand
// for `all` at the default sizes. It refuses to
// start when the product is above the budget, and names the budget, the processes, the connections
// of one process, the product and how to fix it. It checks the configured worst case, not the
// connections open now, because the worst case is what reaches the database's max_connections
// while a release rolls. One connection is not in it: while a process applies a migration, other
// than a deferred index build, the migration's lock watch dials a connection of its own outside
// every pool (store.ConnectionsPerProcess, pgmigrate's Locking.watchExec), so a budget set by hand
// leaves one more connection for each process that migrates at a time; under gcp:Dispatch the
// operator declares it in connectionBudget.otherProcesses (kind migration-lock-watch).
//
// At or below the budget it starts and logs one INFO line, msg="dispatch: connection budget", with
// budget, processes, connections_per_process and connections (the product). The two settings are
// set together: either one alone, or a value that is not a positive integer, refuses startup and
// names the setting. With neither set, nothing is checked and the server logs
// msg="dispatch: no connection budget is set" once.
//
// Under envoy-infra's gcp:Dispatch, the component's connectionBudget input sets both settings for
// each Deployment, counting the processes from that Deployment's replica count, its update rule,
// its old pods at previousReplicas where more, and, in the entry that runs `api` or the single app
// with the migrate step, the two migrate Jobs (packages/envoy/infra/docs/gcp-dispatch-inputs.md,
// "Connection budget"). The dispatch_db_pool_* series (Prometheus metrics, above) show the pools'
// use.
//
// # Default statement timeout
//
// Every session of the server's database role starts with a 30-second statement_timeout
// (store.RoleStatementTimeout), except a connection that sends its own at startup: the display
// tree fill's pool (store.TextTreeStatementTimeout, 1 min) and dispatch-seed's (0, below).
// Migration 20261224031500_role_statement_timeout sets this default
// for the role the server runs as, in the database it runs in (alter role … in database … set). It
// reaches every session of that role in that database, in every process, that starts after the
// migration. A statement that runs or waits past it ends with SQLSTATE 57014 and fails its caller.
//
// The boot that applies the migration keeps serving on the connections it opened before, with no
// bound, until pgx closes them at the end of their lifetime. To undo the default, run the .down.sql
// beside the migration by hand, as the same role in the same database, and run an image from
// before the migration: the .down.sql also deletes the migration's version row, so the next boot
// with the migrate step off, or the next migrate run, of a release that carries the migration
// applies it again. A rollback of the image alone leaves the setting. A copy of a database keeps
// none of its role settings, so storetest
// gives each database it makes the same default, and each test that takes its store there runs
// under it.
//
// The operator passes envoy-dispatch census --store and envoy-dispatch delivery-audit run their
// read-only transactions with set local statement_timeout = 0. With a store present, the census
// closes its graph-store snapshot before reading the decisions census in a separate snapshot.
// dispatch-seed opens every connection with statement_timeout=0, a startup parameter on the URL
// it gives store.Open (openSeedStore), so its bulk writes and its vacuum (analyze), on a dedicated
// connection that closes after it, run with no bound; the command's context still cancels them.
//
// # Migration statement timeouts
//
// A transactional migration runs under the runner's five-minute bound
// (pgmigrate.MigrationStatementTimeout) unless it declares a bound of its own, on a line of its own
// before its first statement. The first line below is the form and the second is an example:
//
//	-- pgmigrate:statement-timeout <Go duration>
//	-- pgmigrate:statement-timeout 20m
//
// pgmigrate.Migration.StatementTimeout holds the declared bound. pgmigrate.Exec sets it
// transaction-local, after the migration's first lock, for the migration's own statements only. It
// restores the runner's five-minute bound before the runner's statements that follow, including its
// insert of the version.
//
// The loader refuses the whole set, and names the file and the line, for any of these: a comment
// that reads as a declaration but is not alone on its line with one Go duration; a duration that is
// not a whole number of milliseconds from 1 ms to 2147483647 ms (500us would be 0, which turns the
// bound off); a second declaration.
// A migration can also set SET LOCAL statement_timeout in its SQL, where lint and review see it.
//
// A non-transactional migration's concurrent index drop uses the migration's declared bound, else
// pgmigrate.IndexBuildStatementTimeout, twice pgmigrate.IndexBuildLockTimeout (ten minutes).
// buildStatementTimeout in internal/pgmigrate/nontransactional.go selects this bound. It is set
// session-local beside lock_timeout and restored on return. A drop that outlasts it fails with
// SQLSTATE 57014, prefixed with the migration's file name. A concurrent index build, and the drop
// of a build's leftover before it, run with statement_timeout and transaction_timeout at 0
// (indexBuildSettings in internal/pgmigrate/lock.go): a bound that ends a build before it commits
// leaves the index INVALID, so the role's default does not end it, and the loader and the runner
// refuse a build migration that declares a bound, naming it, before anything of it runs.
// pgmigrate.IndexBuildLockTimeout bounds each of a build's lock waits, except in the deferred index
// builds (deferredIndexVersion in internal/dispatch/store/store.go), which a migrate run, or a
// step-off server as it starts serving, applies: they wait for the build's own locks with no
// lock_timeout (pgmigrate.Locking.ExecNonTransactionalWaiting), while the drop of a leftover before
// it keeps pgmigrate.IndexBuildLockTimeout, and the lock watch reports the holders.
//
// Nothing stops a build or drop at the Deployment's 600-second progress deadline: the deploy's
// apply reports a roll whose build or drop runs past it as failed, but a drop continues until its
// statement_timeout, and a build until it ends. With the migrate step off, where that is longer
// than what is left of the app container's 30-minute startup probe (dispatchAppStartupPeriodSeconds
// × dispatchAppStartupFailures in infra/gcp/dispatch_kube.go), the probe may end the container
// first: its stop ends the boot's context, and pgx sends a cancel when the statement's read breaks
// (pgconn's asyncClose), so the build or drop is cancelled unless the process exits first, and a
// cancelled build leaves its index INVALID. With the step on, the app container's probe (2 s × 30)
// runs no migration, and the migrate Job's activeDeadlineSeconds (migrateDeadlineSeconds, 1800 s
// by default) may end the Job first; envoy-dispatch migrate runs on a context no signal ends, so
// the Job's end sends no cancel and the backend runs the statement on.
//
// # Statements with bounds of their own
//
// Each statement that Query Insights named past 30 s, or in its band of 16.8 to 67 s, and that the
// server still sends keeps a bound of its own, other than a statement whose only work is to take a
// lock (Lock waits, below). A statement before it sets the bound and one after it gives the
// earlier bound back (store.QueueStatementTimeout, store.WriteBatch.QueueStatementTimeout), or the
// bound holds for its transaction or pipeline alone (store.StatementTimeoutSetting,
// store.QueueBoundedRead). The bound is twice the statement's longest measurement, rounded up to
// 10 s, or 140 s where only the band is known. Each path below is under internal/dispatch:
//
//   - 340 s, objectReadStatementTimeout: the object pass's reads (graphcensus/projects_backfill.go,
//     objectRead).
//   - 170 s, backlinkCountStatementTimeout: the backlink counts (refs/backlink_counts.go,
//     BacklinkCounts and QueueBacklinkCounts), and the ask's count, whose read holds the live count
//     wherever no stored count is exact (refs/kept_counts.go, QueueAskBacklinkCounts). The
//     kept-count worker's reads keep its own transaction's bounds (refs/kept_counts_worker.go,
//     keptCountBegin).
//   - 150 s, windowsStatementTimeout: the block windows' write (refs/blocks.go, writeWindows).
//   - 150 s, versionInsertStatementTimeout: a document version's insert (docs/mutation.go,
//     versionInsert).
//   - 140 s, appendStatementTimeout: each statement of the graph tuple append
//     (graphstore/append.go, queueAppend).
//   - 140 s, suggestionPageStatementTimeout: the suggestion outcomes sweep's page
//     (api/suggestion_outcomes.go).
//   - 140 s, searchTermRefreshStatementTimeout: the search terms refresh (api/related_terms.go).
//   - 140 s, issueReadAtCutStatementTimeout: an issue's read at a cut, ?as_of=
//     (api/issue_queries.go, readIssueParts).
//   - 140 s, versionEventStatementTimeout: the version's event read (docs/block_index.go,
//     versionEventID).
//   - 140 s, ownersStatementTimeout: the whole-text owners read (docs/block_index.go, ownersRead).
//   - 140 s, scanStatementTimeout: the embedding queue's scan (embedqueue/queue.go, scanPending).
//   - 120 s, edgesStatementTimeout: the references' edge read (refs/graph.go, readEdgeRows).
//   - 110 s, commitStatementTimeout: the embedding queue's commit (embedqueue/queue.go,
//     commitEmbeddings).
//   - 70 s, priorityReadStatementTimeout: the full priorities read (api/priority_queries.go),
//     priorityReadQuery.
//
// Statements that no Query Insights row names keep a bound of their own as well:
//
//   - 10 min, textTreeDropStatementTimeout: the guarded drop of a detached partition of text_trees
//     (store/text_tree_partitions.go, guardedDropTextTreePartition), whose time is the unlink of
//     its files.
//   - 5 min, walkedColumnsAnalysisTimeout: the census backfill's analyze of the columns its walks
//     read their rows by (graphcensus/backfill.go, analyzeWalkedColumns), the migration runner's
//     bound for a transactional migration's statements (pgmigrate.MigrationStatementTimeout).
//     Nothing has measured it at production's size, and a backfill that fails costs more than a
//     slow analysis.
//   - 55 s, textTreeDetachStatementTimeout: a detach of a partition of text_trees and its
//     FINALIZE (store/text_tree_partitions.go, withDetachTimeouts), and the repair's attach of a
//     detach-pending partition again (attachPendingTextTreePartitionAgain). The boot repairs on the
//     shared pool, whose sessions opened after the role-default migration start at the role's
//     default, and the fill pass on the display tree pool, at TextTreeStatementTimeout.
//
// The index of a whole version of a document runs under a bound of its own, since its reads and
// writes grow with the version's blocks: a 150,000-block version's settlement measured its
// graph_nodes insert at 17.8 s and its document_blocks insert at 23.1 s alone on a build runner,
// and past 30 s under load.
//
//   - 150 s, wholeVersionStatementTimeout, for every statement of the transaction, its reads and
//     its write phase (docs/reference_excerpts.go, wholeVersionBeginQuery), where no wait of the
//     transaction must stay unbounded: a document settlement's (docs/settlement.go,
//     settleRoomWithin) and the block-index reconciliation's pass over an owed document
//     (docs/block_index.go, indexOwedDocument), which indexes each document whose write left its
//     blocks to it. A statement in it that keeps a bound of its own (the version insert at 150 s,
//     the tuple append and the version event's read at 140 s) gives this one back after it, and
//     its lock waits keep this one (Lock waits, below).
//   - 150 s, wholeVersionStatementTimeout, for the index's reads and every write it queues alone
//     (docs/reference_excerpts.go, boundWholeVersionIndex), in every other transaction that
//     indexes a version: a request's version write (an edit's, a named version's, a rebuild's, the
//     anchor of an ask's or a comment's, a comment's delete), an upload's and an issue creation's
//     (indexRenderedVersion; for a version of more than deferBlockIndexBlocks blocks
//     indexDeferredVersion's typed-node pass and references; for a version with no rendering
//     indexUnrenderedVersion's references), and the decisions step's restore. The index gives the
//     transaction back the bound it had, kept in settings of its own, so the transaction's other
//     statements and its lock waits keep theirs. The one lock wait of an index's references, the
//     excerpt clear a version owes while a process of an older build serves (refs.ClearExcerpts),
//     runs after the index gives its bound back.
//   - 150 s, blockRefsStampStatementTimeout, for a document's block_refs stamp after its event
//     (refs/refs.go, queueStamp), which names every block_refs row the index wrote, so it grows
//     with the version's mentions, on every path that stamps a document, set before it and given
//     back after it.
//   - 150 s, excerptWriteStatementTimeout, for the two statements outside a version's index that
//     write every mention row of one document (refs/excerpts.go): the reconciliation's record
//     (RecordExcerpts) and the marking's owe of each stale document (MarkStaleExcerpts), set before
//     them and given back after them. At 150,000 mention rows of one document they took up to
//     20.6 s and 12.0 s, past a third of the default.
//
// Not every statement that production measured past 20 s keeps a bound of its own. Twelve rows of
// production's pg_stat_statements measured at 30 to 64 s, and its row of 4,809,105 calls with a
// longest of 141 s and a mean of 8 ms, are statements that no Query Insights row names. They run
// under the role's 30 s default.
//
// # Lock waits
//
// Each statement whose only work is to take a lock (a row lock, a table lock or an advisory lock)
// lifts only the session's default statement_timeout, for that statement alone. It keeps a bound
// that its transaction set of its own, and gives the bound in force before it back after it
// (store.LiftDefaultStatementTimeout, store.ExecLockWait, store.ExecLockWaitTag,
// store.QueueLockWait on a store.LockBatch, whose only send is store.SendBatch,
// store.WriteBatch.QueueLockWait, and store.ExecSessionLockWait for a session-level lock). The
// holder may rightly hold the lock past the default: a block-index pass over a large document holds
// its owner's lock for tens of seconds.
//
// On the cached batch path, pgx prepares every new statement before running the part that holds it. Parse
// analysis can wait for a table lock through a relation reference, a composite type's descriptor
// or function resolution. store.SendBatch and store.WriteBatch.Send therefore end a part after a
// lift when the part began without a lift and the following lock's SQL is not known to be
// relation-free.
// A part that begins lifted needs no further lift end, even if a restore runs inside it: all its
// prepares already ran under the initial lift. Argument-size ends still apply and preserve the
// lift for the next part. Recognized advisory-only waits need no extra part. A statement after
// a restore runs under the restored bound even where its prepare ran under a lift.
//
// Recognition proves a closed scalar expression or a complete reviewed owner-lock template.
// The three owner-lock modes pin the reviewed five-argument signature. Other production lock
// statements retain their search-path resolution and take the conservative preparation split,
// including pull-request heads and the write-phase owner-lock retake. The store README's
// "Lock-wait preparation" section defines the boundary.
// The timeout-setting statements also qualify their catalog functions and operators.
//
// A session-level lock's wait sends the lift and the lock in one unprepared extended-protocol
// batch on a connection that holds no transaction. It executes the lift before parsing the lock.
// One Sync keeps the lift in force through their implicit transaction, including cold preparation,
// then restores the session's bound. Arguments remain bound parameters. The helper accepts the
// reviewed room, decision-step and GraphQL-slot inputs; unknown SQL and query rewriters refuse
// before sending and leave the session usable. The store README's "Lock-wait preparation"
// section defines this execution boundary separately from safe preparation.
//
// Each connection that a Dispatch pool or store.ConnConfig opens records its session's default
// statement_timeout once, in dispatch.default_statement_timeout, when it connects. The lift compares
// current_setting('statement_timeout') with that recorded value in the same statement, without
// reading pg_settings. It falls back to pg_settings (setting = reset_val) only where the recorded
// value is absent, such as after discard all or reset all. So a transaction that set a bound of its
// own, other than the session's default, keeps that bound on its lock waits too; a bound equal to
// the default reads as none and is lifted. For example, the Inbox's mark-all, dismissal and marks
// transactions bound every statement at 10 s (boundInboxStatements), and so their waits for their
// projects' owner locks end at 10 s too. A document settlement's and the block-index reconciliation's waits for
// their document's locks end at their transaction's 150 s (wholeVersionStatementTimeout), more
// than three times the longest hold of a document's owner lock measured, 44 s, by a block-index
// pass.
//
// The wait still ends when its caller's context ends, and under any lock_timeout in force. A caller
// that runs cut off from its request keeps waiting after the request ends: a keyed write's run until
// the keyed run's limit, and a lapsed sign-in's shared membership refresh until 15 s after the
// refresh starts (identity.Membership), among others. The statements after the wait run under the
// bound in force before it. Each helper waits this way for every caller: a request writer, a
// background pass and a boot path alike. These waits use the helpers,
// and lockwaits.HelperSites names the site of each one's lock SQL: the function, or the
// package-level value that holds it:
//
//   - The owner lock (store.LockOwner, LockOwners, LockOwnersShared, LockOwnerAndRead,
//     LockOwnersAndRead, QueueLockOwner and QueueLockOwners, which events.Broker.LockOwners and
//     QueueLockOwners call), and so docs' lockArtifactOwner and api's lockIssueOwners. A try
//     (TryLockOwners) waits for nothing.
//   - The decision step's boot lock (docs/decision_step.go), a room's append lock (appendRoomTx,
//     docs/room_appends.go) and lockRoom's waiting room lock (docs/persistence.go, for
//     withRoomLock writers and a failed room's eviction through passRoomLock or writeCompaction),
//     all session-level (store.ExecSessionLockWait). Their tries (store.TrySessionLock) wait for
//     nothing. A session-level lock's statement that fails closes its connection, so the pool
//     destroys the connection and the session's end frees any lock the server granted to it.
//   - In docs: a document's room (lockDocumentRoom), a project's documents (LockProjectArtifacts), a
//     project's copied asks (lockProjectCopies), a document's conditional edit queue
//     (lockConditionalEditQueue) and a settlement's take of the document's revision fence row
//     (lockSettlementFence).
//   - In api: a conversation's artifacts (lockAgentArtifacts), a project's and the deployment's
//     issue dependencies (lockProjectIssueDependencies, lockDeploymentIssueDependencies), a root's
//     spec terms (lockSpecTerms), a person's marks (lockPersonMarks), a command run's plan writes
//     (lockGoingWrites), an issue patch's GitHub issue links, in sorted order (lockGitHubIssueLinks),
//     the row of the message a delivery is accepted on (lockDeliveredMessage), the rows of the
//     messages a stop withdraws (lockWithdrawnMessages), the row of the parent a reply names a block
//     of (queueReplyParentMessageLock), the root of the Agent thread a person's own reply marks read
//     (queueOwnAgentReplyRootLock), a session's moves (lockSessionMoves), and the row of the attempt
//     the delivery relay checks its claim on, a message's (lockMessageAttemptTx) or a mention's
//     (lockCommentAttemptTx). Also the Inbox's rows, under its own 10 s: the Agent threads' roots
//     (lockInboxAgentRoots), the caller's dismissals of them (lockInboxAgentThreads) and the
//     caller's threads (lockInboxThreads).
//   - In boardrank: a project's board rank (Lock) and a contended rank key a move waits for alone
//     (WaitKey's lockKey).
//   - In access: a group's name (LockGroupName), the Slack channels (lockSlackChannels) and an
//     owner's groups (roomForAGroup). Also a person's
//     machine-login approvals (store.LockMachineLoginApprovals), the per-person session-owner
//     locks of accessrule.RecordReachedProjects, and the person's people row, which a change of
//     their kind takes (SetMemberKind) and an owner write holds for share (OwnerAllowed) through
//     its own lock waits.
//   - In delivery: a program's deploys (lockDeployProgram), the session groups
//     (lockSessionGroups), the change log's lock (queueLockChanges), a merged head's kept CI runs
//     (lockMergedHeadCI), the heads of the stored pull requests a pass writes
//     (lockStoredPullRequestHeads), a pull request's head, which a link read and a head write
//     take (lockHeadLinkReadOf, through LockPullRequestHead), the heads of a repository's link
//     reads that the merge window parks (lockParkableLinkReadsOf), a pull request's facts row,
//     which a settlement holding its approval check ask holds to its commit (lockWindowFacts), a
//     repository's merge-window base, which a base move's mark holds to its commit
//     (lockWindowBase), a commit's GitHub readiness check runs (lockReadinessChecks), and a
//     repository's readiness policy, which a policy write holds exclusive and a readiness write
//     holds shared (lockReadinessPolicy, lockReadinessPolicyShared). In mergebotstore: a
//     repository's staging starts (lockStagingStarts) and a staging half's pull requests
//     (lockStagingPullRequests). In prioritystore: the priority order's rank allocation
//     (lockRankAllocation). In pushstore: the push waits' lock,
//     which the sender's comparison and a subscription write take (LockWaits), and the
//     subscription write's lock on its person's row (lockPerson). In peoplestore: a person's
//     people row, which a sign-in, a confirmation, an end of a sign-in and a boot's retirement of
//     a refresh token stored in plain text take (lockPersonRow), and which a request's record of
//     its person takes where its last request is an hour old or more (lockStaleRequestRow).
//   - In store: the search items lock, which the worker, the BM25 counts fill, the search word
//     counts fill and its recount take (lockSearchItems); the share lock that the BM25 counts
//     fill's batch takes on the rows it writes (lockBM25CountsFillRows); the snippet cache's
//     publication (lockSnippetCachePublication); a
//     pending GitHub link's row, which a completion holds to its commit (lockPendingLink); and a
//     GitHub GraphQL lane's slot, a session-level lock on the lane's own connection
//     (Pool.TakeGraphQLSlot).
//   - In refs: an item's block state row (ItemIndexing.queueStateLock) and a document's mention rows
//     that an owe of its excerpts takes (ClearExcerpts). In graphstore: the nodes a scope fill fills
//     (lockScopeNodes), a run's interaction node (LockInteraction), the node whose pointer a
//     retarget moves (planRetarget), the lenses whose kind a write states (lockLenses) and a lens
//     kind's id (AddLensKind). In graphcensus: the backfill's document block index rows and owed
//     asks (lockBlockIndexRow, lockOwedAsks).
//   - In dashboard: the boot's publish and prune (lockAssetsShared, lockAssets). In processes: the
//     registry, which a process's registration and renewal, the dashboard prune and the live run
//     capability's read take (LockRegistry). In embedqueue: the coverage counts' lock,
//     under the counts transaction's own bound (lockCounts). In legion: the observations' lock
//     (QueueLockObservations). In legionfacts: the cursors' table lock (lockCursors). In
//     textversions: the keyword restore's cursor row lock, under the restore transaction's own 10 s
//     statement_timeout and 1 s lock_timeout (lockCursorRow). In cmd/dispatch-seed: the release
//     before's term statistics row lock (lockSearchTermTotalsBeforeSnapshots).
//   - In mergewindow: an installation's post budget (lockPostBudget). In goingrun: an instance's
//     working runs and a person's runs, which claims, creates and renewals take
//     (lockInstanceRuns, lockPersonRuns). In cievents: the rows of the check runs, check suites,
//     workflow runs, workflow jobs and commit statuses a batch applies, each in key order
//     (lockCheckRunRows, lockCheckSuiteRows, lockWorkflowRunRows, lockWorkflowJobRows,
//     lockStatusRows), the lane controls (lockLaneControls) and a repair receipt's object
//     (lockReceiptObject).
//
// A statement that takes a row lock and also does other work stays under the default: a for update
// read whose answer its caller reads, and a lock inside a larger statement, such as a with … for no
// key update ahead of the update or the delete it guards. A try (pg_try_advisory_lock, for update
// skip locked) waits for nothing. The shutdown settlement's room lock keeps its own 100 ms
// lock_timeout, the meaning vectors partition attach its own 500 ms lock_timeout
// (attachMeaningVectorPartitionInTx), the text trees' partition key its own 500 ms lock_timeout
// (withTextTreePartitionKey), their guarded drop its own 1 s lock_timeout
// (guardedDropTextTreePartition) and the write counts' triggers install its own 500 ms
// lock_timeout (store.InstallEmbeddingsWriteCountsTriggers). A transactional migration's lock waits
// run under pgmigrate.LockTimeout, its first locks under pgmigrate.FirstLockTimeout; a concurrent
// index build's or drop's under pgmigrate.IndexBuildLockTimeout, and the deferred index builds' own
// statements, whoever applies them, with none. The write phase's owner lock (store.QueueLockOwner)
// waits past the default like every lock-only statement, and returns at once where the read phase
// holds it.
//
// Tests hold each rule. TestTheGraphAppendRunsUnderItsOwnBoundAndGivesTheEarlierOneBack and its kind
// read each bound inside its statement's transaction. TestTheOwnerLocksWaitPastTheRolesDefault and
// its kind hold each lock wait past a role default of 200 ms. TestALockWaitsPrepareRunsUnderItsLift
// holds that a lock wait's prepare, which a table lock can hold up, waits under its lift.
// TestALockWaitKeepsATransactionsOwnBound and TestTheInboxsLockWaitsKeepItsOwnBound hold that a
// transaction's own bound still ends its lock waits.
//
// The code-rule analyzer lockwaits (internal/lint/lockwaits), which //packages/envoy:code_rules_vet
// runs, holds the server's source to this section. A statement that it reads as taking a lock that
// waits must reach Postgres through one of the helpers above, which it checks at the calls that
// carry the lock, or stand on its named list of exemptions (lockwaits.Exemptions) under an entry
// that names that statement with its reason, such as the reasons this section gives. A new lock
// that does neither fails the vet, in an exempt function as anywhere else. Each package that holds
// a helper site (lockwaits.HelperSites) declares, in a test file of its own, a test whose name ends
// in PastTheRolesDefault; the analyzer judges that in the pass that holds the package's test files,
// so review holds a helper-site package with no test file of its own to it.
//
// The analyzer reads a lock spelled in a literal, in a chain of literals, constants and
// package-level string variables, in a fmt.Sprintf, or in a chain that concatenates a local that
// its function declares once and sets only from literals or constants, once for each value the
// local can take. It also reads a statement whose only work is to call a function of the server's
// migrations whose body does nothing but take a lock that waits, such as
// public.priority_members_lock(): the analyzer reads no file but its package's Go files, so it
// reads those functions from lockwaits.LockFunctions, which
// TestTheLockFunctionsAreTheLockWaitsAnalyzersList (internal/dispatch/api/lock_wait_functions_test.go)
// holds to the migrations. It misses these forms:
//
//   - A bare lock and a name, with no mode, no table and no semicolon (or after another statement,
//     with no mode and no table): `lock issues` reads the same as English such as `lock owners`.
//   - `"lock table " + name` with no mode: it renders as `lock table` and a gap, which reads the same
//     as internal/pgmigrate's own statement-kind text `lock table`.
//   - A lock clause held in a variable that the analyzer cannot fold (one set from a call, a
//     parameter, a range variable, or +=, or passed to fmt.Sprintf), or split across calls such as
//     strings.Builder or strings.Join rather than concatenation: it renders as a gap or as separate
//     literals, because its text is known only at run time.
//   - An advisory or row lock written without select or perform (such as
//     `values (pg_advisory_xact_lock(…))` or `table t for update`), an owner_lock call whose mode is
//     not a literal 'exclusive' or 'shared', or a lock in a Go string literal broken by a SQL
//     comment: the analyzer requires select or perform beside those clauses, matches only literal
//     owner_lock modes, and does not strip SQL comments from Go strings.
//   - A lock in a file whose build constraints leave it out of the default build, which go_vet_linux
//     vets, and of every tag set that code_rules_vet vets on linux and go_vet_darwin on
//     darwin_arm64: no vetted compile of the package holds that file.
//   - A lock-only function in a schema other than public or none, or with a double-quoted name or
//     a $ in its name: the migration scan reads only unquoted names in schema public or with no
//     schema.
//   - A lock-only function whose body is not dollar-quoted (such as a single-quoted body, a begin
//     atomic body or a return body), or whose language is neither plpgsql nor sql: the scan reads
//     only a dollar-quoted body in plpgsql or sql.
//   - A plpgsql or sql lock-only body with anything beside begin, end, table locks, and bare select
//     or perform calls of waiting advisory locks or known lock functions (such as a declare
//     section, a trailing return;, control flow, a row lock, or an advisory lock with a from
//     clause): the body check admits only those statements and cannot prove that a declare or
//     other statement does no work.
//   - A lock-only function whose name a later migration defines again with different argument
//     types (such as lock-only f(int) followed by non-lock-only f(text)): the scan keys functions
//     by name alone and deletes the name on the later definition.
//   - A lock-only function renamed or moved with alter function (such as alter function … rename
//     to): the scan reads only create or create or replace function statements.
//   - A procedure (create procedure and call): the scan reads only create function and select or
//     perform.
//   - A lock-only function whose body calls another lock function defined in a later statement or
//     migration: the scan reads migrations in one forward pass in version order.
//   - A lock-only function defined anywhere outside internal/dispatch/store/migrations/*.up.sql, or
//     dynamically inside a do block: the scan reads only top-level create function statements in
//     those forward migrations.
//   - A call to a lock function in any form other than one bare select f(…) or perform f(…) in
//     schema public or none (such as select * from f(), select f(); select 1, select f(), g(),
//     select pg_catalog.f(), a quoted name, or a call inside with or do): the scan checks only a
//     single bare select or perform of an unquoted name in schema public or none.
//
// The server's migrations hold one of these forms: priority_members_lock_shared()
// (20261206010100_priority_members_fields.up.sql) has a lock-only body with control flow
// (if … else). Only trigger functions call it, directly or through priority_members_trigger_lock,
// so no statement that the server's Go code sends takes its lock past the helpers. The server's code
// holds one of these forms: api/going_grant.go's goingTokenCaller takes its token row's lock clause
// as a parameter (lock, which goingGrantCallerChecked sets to for share where its caller holds the
// grant, as goingGrantCallerOn's storing calls do, and passes from its token case), so the analyzer
// does not see that row lock, and no lockwaits.Exemptions entry can name it. It reads its answer
// (the token's owner, name, scopes, revocation and expiry, in a materialized with) under the role's
// default, as the exempt row locks do; goingGrantCallerChecked's own lock of the grant row, folded
// from its local, stands in lockwaits.Exemptions. Review, not this analyzer, holds that form and
// any new one to the rule.
//
// # Caller share of database time
//
// Each request's database time is charged to its caller (accesslog.Shares) as its access-log line is
// written; the line's db_ms is that time cut to the millisecond.
// The time is counted by caller kind in envoy_dispatch_caller_database_seconds_total (Prometheus
// metrics, above). Once a minute, each caller that held more than a tenth of it is logged. The
// caller is the first of these that applies:
//
//   - person: a signed-in person, by the login the line names, and the person whose run an agent
//     call's read, approved command-bar write or routed reversal serves (accesslog.WithCaller),
//     by that person's login.
//   - session: a session, by the id the line names, whether the request named it or a
//     broker-issued token proved it; for a delegated broker token, the session that acts for the
//     token's subject. A personal token's request that names its session, in its session parameter
//     or its body's actor, on a route that acts for the token's person is charged to that session,
//     not to the token.
//   - token: a personal token or a service-account token, by the token's own id (agent_tokens.id or
//     agent_read_tokens.id, or the verified jti, else the bound pod's uid), never its owner or
//     subject.
//   - address: the line's address. This takes the shared token with no session, a request with no
//     credential, a broker-issued token that proved no session, and a personal or service-account
//     token whose own id is empty.
//
// The key is cut to 256 bytes, as the line cuts its text. A charge sends no statement and refuses
// no request.
//
// A broker-issued token that proves a session is logged as that session on every route the token
// reaches, a read included, and a delegated one as the session that acts for its subject:
// caller_kind=session, caller=<session> and
// credential=broker-token:<writer>. A line with caller_kind=broker-token is for a broker-issued
// token that proved no session. Its caller is the person the token acts for, or service:<service>
// for a token that names no person. A personal token's request that names its session on a route
// that acts for the token's person is logged as that session with credential=token:<owner>
// (accesslog.NoteActingSession), and so is an unchanged repeat of such an answer or decline. The
// replay of a keyed request by a credential of the kind that ran it is logged as the session its
// first run was logged as in place of its credential, which the key stores when the run commits a
// write and when it stores its answer (request_keys.charged_session); a key with no stored session
// replays logged as the repeat's own caller: its credential or, on a definition's recovered
// replay, which resolves its caller again, the session that repeat's ?session= names. A
// direct-conversation read by the shared token, or by a personal or service-account token without
// the person scope, is logged as the session it reads the conversation as.
//
// accesslog.Caller supplies each search record's caller_kind and caller_id, and a command run's
// origin, which its answerer's search records carry. They match the access-log line's caller
// except where accesslog.NoteBrokerToken noted a broker token that proves a session, or
// accesslog.NoteActingSession the session a personal token's request named, and no later note
// replaced it. The line then names the session with credential=broker-token:<writer> or
// credential=token:<owner>, while the record keeps the token's kind and its writer or owner.
//
// At each UTC minute boundary the server logs, at INFO, one line for each caller whose time in the
// minute that ended is more than a tenth of the time charged in that minute, largest first:
//
//	time=2026-10-25T05:56:00.003Z level=INFO msg="dispatch: caller share" minute=2026-10-25T05:55:00Z caller_kind=person caller=alice@example.com db_ms=4210 share=0.412 process_db_ms=10218
//
// minute is the minute's start. caller_kind and caller are the caller as charged. db_ms is the
// caller's time in that minute and process_db_ms the process's, each cut to the millisecond. share
// is the caller's time over the process's, divided before the cut and rounded to three places. A
// caller at exactly a tenth is not logged, and a minute with no charge logs nothing.
//
// The ledger holds the current minute and the one before. When a boundary passed while the process
// could not run, each held minute that has ended is logged once, oldest first. A stopping process
// logs no more lines; the counter holds the time of the minute it did not report. Each process
// keeps its own ledger, so a caller's share is a share of the process that served it.
//
// [Operating limits]: https://cybermonklabs.github.io/legion/dispatch/reference/limits/
package main
