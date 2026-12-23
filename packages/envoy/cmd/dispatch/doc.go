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
// discovery and null if its issuer is not configured.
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
// passed. It is false while on standby, after lease loss or when NATS is disabled.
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
// Without an App configuration, github is null. Otherwise it lists webhook_redelivery,
// architecture_import, delivery_reconcile and ci_reconcile in that order. Each entry has state, at
// and cause.
//
// state is succeeded for a recorded attempt that sent GitHub requests and noted no failure. It is
// failed for a recorded failure, no_attempt if the record is empty, unknown before the first
// successful read, and off if the process does not run the loop.
//
// All four loops are off without the App private key. Webhook redelivery and CI reconcile also
// require NATS.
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
// one import of every enabled source, one delivery reconcile or one CI reconcile.
//
// The attempt starts in the background pass, not in the reusable read. The redeliver-webhooks
// command, the architecture source Refresh action and dispatch architecture-sync do not record
// attempts.
//
// When a pass finishes, it replaces the previous recorded attempt of that read.
//
// A pass interrupted by process shutdown records nothing. A pass that sends no GitHub request and
// notes no failure also records nothing. Examples are a sweep before NATS connects, a CI pass
// that cannot bind a CI record writer or has no repositories to read, or an import without enabled sources.
// This also includes delivery reconcile with no work in its head refresh or optional close step
// and no settings. Any noted failure records failed. A sent request with no noted failure records succeeded.
//
// A separate context bounded by githubreads.recordTimeout writes the result.
// A pass that meets its own deadline can still record its result.
// A failed record write logs at ERROR and does not change the pass.
//
// A CI pass can be complete in ci_reconcile_passes and failed in github_read_attempts. The first
// says how the pass ended. The second says whether its GitHub read failed.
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
// The CI reconcile pass reads heads from the database. It uses REST to read their check runs and check suites.
// It also reads commit statuses over REST if the repository token grants Commit statuses access.
//
// A failed status read reports this note: ci reconcile read no commit status of <owner>/<repo>#<n> at <sha>: <error>
// The error is from the REST read. The pass can still record the check runs and suites.
//
// A merged pull request search names the page cursor and the first GitHub error if a 200 carries
// errors.
// The note includes page after "<cursor>": <message>.
// It does not include the answer data.
//
// The loop can report a failure when it abandons part of the configured read, including a database
// error that makes it abandon that work. It uses the loop’s own error and includes the repository
// if known.
//
// Redelivery reports a failed delivery listing, a refused redelivery request or a rate limit that
// stops the sweep.
//
// CI reports a token lookup failure or a head that it cannot read, including an oversized response.
// A malformed repository name is stamped read without a failure note.
// The App coverage check logs missing project defaults in repositories_without_app and notes a failure.
// That check does not include repositories named only by an issue.
// After a completed coverage check, it waits at least cireconcile.AppCheckInterval before checking again.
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
// envoy_dispatch_search_degraded_total{reason, cause} counts each search answer that carried a
// degraded mark once: reason is embedder_unavailable, meaning_timeout, indexes_building or
// meaning_partial, and cause the first in order of graph_missing, graph_cold, reach_failed,
// graph_held or filter_budget beside meaning_partial, slots_busy or the fallback reason
// (no_embedder, embed_timeout, embed_cancelled or embed_failed) beside embedder_unavailable, and
// empty where the reason has none. The search's request line and its search record name the same
// pair; a search abandoned while embedding has no answer and is not counted.
//
// envoy_dispatch_meaning_vector_repeat_queue_rows is the rows of meaning_vectors_repeat_queue the
// last repeat pass of this process left for a later pass (store.MarkMeaningVectorRepeats), with no
// sample before that process's first pass.
//
// envoy_dispatch_meaning_graph_misses{graph} is, for each meaning graph the prewarm records warm,
// the blocks of the graph read from outside shared buffers between the prewarm's last two readings,
// a pass apart (api.RegisterMeaningGraphMisses). A graph that keeps missing is one shared buffers
// no longer hold.
//
// envoy_dispatch_meaning_prewarm_bytes_total{session, scope, read},
// envoy_dispatch_meaning_prewarm_read_seconds_total{session, scope} and
// envoy_dispatch_meaning_prewarm_passes_total{session, scope} count each prewarm session's
// sequential and row-read bytes, backend I/O time and passes. session is the zero-based ordinal its
// pass line names; a missing backend reading adds no time.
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
// [Operating limits]: https://cybermonklabs.github.io/legion/dispatch/reference/limits/
package main
