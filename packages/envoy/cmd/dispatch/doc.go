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
// serve one build. It is null before the first announcement or the process’s first read. It may
// lag by one announcer pass (startup.Interval).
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
// envoy_dispatch_mention_sends_held and envoy_dispatch_mention_send_held_oldest_seconds report the
// count and oldest wait of mention sends behind an earlier event.
// envoy_dispatch_outbox_fallback_copies_held and
// envoy_dispatch_outbox_fallback_copy_held_oldest_seconds do the same for fallback copies. These
// gauges omit owner labels because owner keys are private and unbounded.
//
// A held mention copy has no wait deadline. At MentionCopyHeldWarnAfter it logs one warning with
// its owner, the earlier event and its publish_error. Each failed attempt to publish that earlier
// event logs dispatch outbox: publish event at ERROR.
//
// envoy_dispatch_document_replacements_unguarded_total counts full-document replacements made
// without a version guard. Dispatch accepts them until every deployed dispatch client sends a
// version token. Each logs the artifact and document at INFO, not the caller.
// Use the upload path and time to match the access log, which carries the caller and User-Agent.
//
// envoy_dispatch_file_replacements_unguarded_total counts the same unguarded replacements of files
// and pictures, including dashboard uploads. It logs the artifact and file at INFO without the
// caller.
//
// envoy_dispatch_search_record_failures_total counts failed search record writes without changing
// the search response. A warning names the record ID and source, not the search text, caller or
// client.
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
// It also serves the four series of the load test and production's reads of the server
// (README.md, "The load test's series").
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
// that got no answer. The GitHub calls by installation that GitHub charges are sum by
// (installation) (envoy_dispatch_github_requests_total{status_class!="error"}).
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
// The series below are each process's own. No label holds an issue key, a session id, a person
// or a role, so the count of series grows with the code, never with the data. A figure of the
// database itself is the same on every replica: read it with max, never sum.
//
// envoy_dispatch_db_statement_seconds{module, statement} is each SQL statement's time, from its
// send to its end, on every pool of the store, the statements of store.Open's boot included. A
// batch's statements are observed one each, from the batch's start or the previous statement's
// result to its own result and the last to the batch's end, so they add up to the batch's time;
// a statement pgx read no result for, after a failed result callback, takes an equal share of
// the time left at the batch's end. A copy, and a text of several statements sent in one call,
// is one statement. The owner is the function that sent the statement, or for a statement queued
// into a store.Batch the function that queued it; the store's types and helpers that only pass on
// their caller's SQL or transaction are never the owner. module is the owner's package below
// internal/dispatch/ (api, legion/metrics), or below the module root for any other package
// (cmd/dispatch, internal/pgmigrate). statement is <function>/<fingerprint>: the function with
// its receiver, a closure folded into the function that holds it, and the first 8 hex digits of
// the SHA-256 of the normalized text (store.StatementFingerprint), which keeps every value, every
// double-quoted name and each repetition of a term out of it.
//
// envoy_dispatch_horizon_lag_seconds is the age in whole seconds of the oldest observation the
// API server's safe event horizon has not passed, 0 when none waits, observed every 5 s.
//
// envoy_dispatch_db_xid_next, envoy_dispatch_db_xid_age, envoy_dispatch_db_wal_bytes and
// envoy_dispatch_db_sampled_at_seconds come from one read-only statement each process runs every
// 60 s: pg_current_xact_id(), age(datfrozenxid) of Dispatch's database,
// pg_wal_lsn_diff(pg_current_wal_lsn(), '0/0') and the database's clock. They leave together,
// and none has a sample before the first read or once the last is more than 3 minutes old. The
// transaction ids of the hour that ends at T are max(envoy_dispatch_db_xid_next) less the same
// with offset 1h (testdata/xid-per-hour.rules.yaml), never delta().
//
// envoy_dispatch_db_table_bytes{table} is each table's bytes with its TOAST and its indexes
// (pg_total_relation_size), and envoy_dispatch_db_index_bytes{index} each index's
// (pg_relation_size), read at the process's start and then every 24 h, off the request path,
// each relation in a statement of its own under a 5 s lock_timeout. A partition is counted under
// its partitioned table, a partition's index under its parent index, and a partition's index
// with no parent under <table>_<pg_am.amname>. A relation the read cannot size keeps its last
// size. envoy_dispatch_db_sizes_read_at_seconds is the database's time at which the last complete
// read began; an incomplete read is read again a minute later.
//
// envoy_dispatch_events_committed_total{type} counts each event a write of the process committed,
// at its commit, by its type (any type Dispatch does not write is other). Issue creates are
// type="issue.created".
//
// envoy_dispatch_outbox_send_seconds{destination} is the time from an event's commit to the
// bus's answer to each send of it that reached its destination, by destination (owner_topic,
// session, role_forward, role_kept); a send that failed is not observed, so its _count is the
// outbox's sends that reached each destination. A send whose commit stamp has not come within
// 60 s is observed in +Inf. envoy_dispatch_outbox_events_published_total counts each
// event the outbox closed, once, at the statement that set its published_at.
//
// envoy_dispatch_webhook_projection_seconds{event, projection} is the time from the listener's
// store of a GitHub webhook in its stream to the commit of each write the delivery intake made of
// it that committed something: event is the envelope's kind (pr, workflow, push, review, checks or
// merge_group, and other for any other kind), projection the write
// (delivery.WebhookProjectionMetric).
//
// envoy_dispatch_room_round_trip_seconds{outcome} is the server's part of an editor's round trip
// for each update of a document socket, from the moment the socket handed the message's last
// frame to the websocket reader to the return of the room's update hook; outcome is applied or
// refused. envoy_dispatch_rooms is the rooms the process holds, envoy_dispatch_sockets{kind} its
// open live and document sockets, envoy_dispatch_document_editors its writable document sockets,
// envoy_dispatch_room_resident_bytes the encoded bytes of the loaded rooms' histories (not the Go
// heap they take), envoy_dispatch_room_append_queue_max_updates the most updates one room waits
// to store, and envoy_dispatch_room_sync_sends_total{channel} each notification a room sends to
// the other processes, by channel.
//
// envoy_dispatch_db_pool_connections{pool, state} is each open pool's connections from
// pgxpool.Stat(), state acquired, idle, constructing or max.
//
// envoy_dispatch_ci_oldest_unread_head_seconds and envoy_dispatch_ci_unread_undated_heads come
// from the newest CI reconcile pass that read the heads owed a CI read: the age of the oldest
// owed head, and the count of owed heads with no event time. Neither has a sample where no pass
// read its heads in the 15 minutes before the read.
//
// envoy_dispatch_access_lines_total{outcome} counts each access line by its writer's outcome:
// written, dropped (the queue was full or closed), failed (the output's write failed) and
// abandoned (still queued, or in a write that had not returned, when the shutdown's bound ran
// out).
//
// The process serves metrics before the dashboard router. Anyone who can reach the HTTP port can
// read them.
//
// None of the deployment configurations in this repository scrapes Dispatch's /metrics endpoint.
//
// [Operating limits]: https://cybermonklabs.github.io/legion/dispatch/reference/limits/
package main
