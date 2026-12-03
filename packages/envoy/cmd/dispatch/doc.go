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
// Postgres alone determines readiness. If it answers within store.healthProbeTimeout, the response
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
// NATS pings detect a silent disconnect after the client exceeds its unanswered-ping allowance.
// Then nats reports false.
//
// If DISPATCH_FILE_STORE_BUCKET is set, files reports whether the bucket answers its bounded
// probe. S3 uses HeadBucket. Cloud Storage reads the metadata of a reserved object and treats a
// missing object as healthy. Otherwise files is null. A bucket outage affects file transfers but
// does not make the server unready.
//
// signin and service_tokens report discovery of their respective issuers. Each is false before
// discovery and null if its issuer is not configured.
//
// The process checks the database and file store in parallel. Their deadlines leave time for the
// Compose, deployment-script and load-balancer probes to receive a response.
//
// commit is the Legion commit stamped into the image with LEGION_COMMIT. It is null if the build
// did not stamp a commit.
//
// fleet_commit is the commit of the latest server.started announcement that all live processes
// serve one build. It is null before the first announcement or the process’s first read. It may
// lag by one announcer pass.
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
// without work, an import without enabled sources or delivery reconcile with no work in its head
// refresh or optional close step and no settings. Any noted failure records failed. A sent request
// with no noted failure records succeeded.
//
// A separate bounded context writes the result. A pass that meets its own deadline can still
// record its result. A failed record write logs at ERROR and does not change the pass.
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
// Client failures include a transport error, a client request timeout while the caller is still
// running, an unreadable or oversized body, a 5xx, a 401, and a rate limit.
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
// A client cause names the method and URL. It includes the HTTP status and refusal text, a
// transport or body-read error, or the rate-limit status and wait. A stored rate limit names its
// scope and record time.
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
// health cause. If CI falls back from a non-200 GraphQL response, it logs the query error and
// records the REST listing’s outcome.
//
// For a GraphQL 200 that indicates a limit, the cause uses only top-level secondary-limit text and
// relevant errors joined by semicolon and space. An error is relevant if its type is RATE_LIMITED
// or its message names the secondary limit. Without that wording, the cause shows the limit
// headers GitHub provided. It omits other errors and response data, including any private pull
// requests and checks.
//
// RateLimitError itself omits the response body for every 2xx status. This also keeps the data out
// if a loop records that error before a client note.
//
// The CI and delivery loops can also report selected GitHub errors from a 200. They do not include
// the answer data.
//
// A CI head without readable commit statuses reports the repository, pull request, SHA and error.
// For GraphQL it includes each error at or below the head’s status field, with type and message
// joined by semicolon and space. For REST it includes the status read error.
//
// A merged pull request search names the page cursor and the first GitHub error if a 200 carries
// errors.
//
// The loop can report a failure when it abandons part of the configured read, including a database
// error that makes it abandon that work. It uses the loop’s own error and includes the repository
// if known.
//
// Redelivery reports a failed delivery listing, a refused redelivery request or a rate limit that
// stops the sweep.
//
// CI reports a missing token, an unreadable or malformed repository identity, a failed open pull
// request listing or missing App installation on a project’s default repository. It reports an
// unreadable head or one whose commit statuses cannot be read. GraphQL errors at or below the
// status field count. REST status refusals, transport or decode errors and page bounds count. A
// rate limit that stops the pass counts, even at its start. A read cut short by the pass deadline
// does not count.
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
//
// Both the client and loop can note the same failure. The first note supplies the cause.
//
// The following outcomes do not fail a pass. If the pass sent a request and met only those
// outcomes, it records succeeded.
//
// Responses treated as data do not count. This includes an expired webhook delivery, a missing or
// unfetchable pull request or workflow run, and a head the App cannot read. A row with stored
// attribution inputs retains them when a new read cannot find the object. A missing architecture
// directory is an empty model. A CI repository named only by an issue and missing the App is
// counted separately, not failed. HTTP 304 also does not count.
//
// Delivery retries a page after 502, 504 or a timeout, up to githubPageAttempts. When a retry
// succeeds, the recorder discards earlier notes. If retries fail, it keeps the final one. CI
// likewise discards GraphQL notes when its fallback REST listing succeeds.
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
// without a version guard. Dispatch accepts them during the client transition. Each logs the
// artifact and document at INFO, not the caller. Use the upload path and time to match the access
// log, which carries the caller and User-Agent.
//
// envoy_dispatch_file_replacements_unguarded_total counts the same unguarded replacements of files
// and pictures, including dashboard uploads. It logs the artifact and file at INFO without the
// caller.
//
// envoy_dispatch_search_record_failures_total counts failed search record writes without changing
// the search response. A warning names the record ID and source, not the search text, caller or
// client.
//
// The process serves metrics before the dashboard router. Anyone who can reach the HTTP port can
// read them.
//
// None of the deployment configurations in this repository scrapes Dispatch's /metrics endpoint.
//
// [Operating limits]: https://cybermonklabs.github.io/legion/dispatch/reference/limits/
package main
