# Recording CI's GitHub API requests

`.github/api-callers.yaml` lists the GitHub API callers and token grants that CI runs.
The census starts from `github.token`, `secrets.GITHUB_TOKEN` and the pinned actions whose inputs default to the job token, not from a search for an API hostname.
Each entry under `callers` is one row after YAML merges expand its workflow and client templates.
A row identifies the workflow file, job key and outer workflow step, including a caller inside a composite action.
It also states the client, recorder route, events, budget owner, proof route and source evidence.
A row is an inventory entry, not evidence that the recorder has already measured that caller.

## What a record contains

The recorder observes requests to `api.github.com` and `uploads.github.com`.
It writes a start before the upstream connection and a response with the same request sequence number when the response arrives, or an error when no response arrives.
GitHub's pagination Links can use `/repositories/<numeric id>/...` after an owner/name first page.
The normalizer maps that identity prefix through the same known endpoint templates, never exposing the numeric id or treating an unknown path as known.
The sanitized `artifact-pages` stand-in follows the path switch witnessed by the independent tap in run 47687637530, with synthetic repository and run ids.
Its real plain-gh regression requires exactly three peer requests, exactly three tap witnesses and matching recognized recorder starts/responses.
The proof compares those independent witnesses rather than trusting the recorder's route-filtered count alone.
A retry, page or redirect to an API host is a separate request.
All processes of one job share its sequence and job instance identity.
The job's open and close observations let the reading check counts, missing responses, the final sequence and the observation digest.
The reading joins an independent Actions job inventory, so a missing job, close or final suffix is incomplete coverage, not zero requests.

Records hold the method, normalized route without query values, timestamps and offsets, HTTP status, budget ownership and the five `x-ratelimit-*` fields.
A record line carries no `written_at`: the job log is the only transport, and GitHub's own log-line timestamp and prefix are transport metadata, never logical content.
A missing header stays null.
A GraphQL cost is recorded when available; a documented upper bound or an unknown charge remains separate from an observed cost.
The queries in check-pr-text.sh (PrText and ThreadComments), find-pr-payload.sh (QueuedPull), priority-conflicts.sh (PriorityPulls) and release-push.sh (the release lookup) request `rateLimit { cost }`.
Each script's harness checks the actual query seen by its stand-in and passes that answer through the real recorder, then asserts the response record's `graphql_cost`.
The scripts continue to read only their original result fields.
The captured REST 200, REST 304, GraphQL 200 and artifact 302 response headers are in `.github/actions/api-record/testdata/headers/`, with the capture command in each file's header.
The uploads.github.com 201 and runner curl-wire captures still require real proof runs; `.github/actions/api-record/testdata/curl-wire/` states that boundary and contains no invented bytes.
No token, request body, response body or arbitrary header belongs in a row or a log line.
The recorder reads neither the run attempt's creation time nor the job's start time through GitHub.
The reading can fill unknown times from its independent inventory and states that source.

Authenticated calls spend the repository's shared `actions_repository` budget, not a separate allowance for each job token.
The retained anonymous compare reads use `budget_owner_kind: unknown` with `budget_owner_label: anonymous` until shared egress ownership is independently established.
They are not charged to the repository token.

## The job log, the only transport

The owner declined a table and every other store outside GitHub, so each job writes its records to its own job log, as they are made, and the reading reads them back from GitHub.
The recorder action takes six inputs: `matrix`, `job-workflow` and `github-token`, and for its check before an upload (below) `mode`, `upload-path` and `artifact-name`; it has no uploader, settings input, secret or identity grant, and no job gains `id-token: write` for it.
The census does not freeze OIDC grants or add a permission gate; existing CI security checks still apply.
The two cancel jobs keep their grants and permissions unchanged, as do the credentialed release jobs and the isolated listener.

Each `api-record: <canonical JSON>` line is written as its record is made to the runner's pipe for the step's output.
The recorder finds the step's top-level process, the child of the nearest `Runner.Worker`, by the parent walk of `.github/scripts/gh-read.sh#_gh_read_deadline`.
A container job's steps cannot see `Runner.Worker`: the runner starts each step's process from outside the container's PID namespace, so inside it that process's parent pid reads 0.
Where no `Runner.Worker` is a parent, the walk takes that process as the step's top-level process, never PID 1, the container's own init.
The walk reads only `/proc/<pid>/stat`, never an argv or an environment.
The container route waits on a real-run probe, which a proof branch carries; until that probe holds, a container job's records are not claimed to reach the log as they are made.
Bash applies the redirect of a function call, a `while` loop or a `{ …; }` group to its own process, so while such a command runs the step process's fd 1 can be `/dev/null` or a file, and bash keeps the runner's pipe on a saved fd.
The proof's composite step ran `gh_read … > /dev/null` that way in host runs 47687637530, 47700877337 and 47710403333, and its records failed their writes to fd 1.
So before every write the recorder lists the `pipe:[<inode>]` links of the nearest `Runner.Worker`'s fds and opens the step process's first fd, in the order 1, 2, then the rest ascending, that links to one of those pipes.
It reads only those `/proc/<pid>/fd` links, never what a file holds, and checks with `fstat` that the opened descriptor is a pipe.
Where the worker's fds can be read and no fd of the step links to one of its pipes, the write fails, so a redirect's `/dev/null` or file never receives a record.
Only where the worker's fds cannot be read, or no `Runner.Worker` is a parent, does the recorder write to fd 1, and only when it is a pipe.
A caller's command substitution, stderr file or `--stderr` option therefore does not capture the record line.

A record is acknowledged only when the channel took its whole line as the record was made; an append to the job's local journal acknowledges nothing, and the reading counts a record as stored only when it reads the line back.
A channel write that fails or finds no pipe leaves its record unacknowledged.
The job's first such failure writes one `collection_error` with reason `channel_write_failed` and the record's `observation_id`, and one `::warning::` line; later failures add no row, which bounds them.
The post part prints each unacknowledged record before the close, as raw evidence for the reading, but that late print acknowledges nothing: the close lists every such id in `unacknowledged_ids` and its digest covers the acknowledged records alone, so the job reads incomplete.
The release harness case "api-record-close keeps failed streaming ids unacknowledged with a writable final pipe" exercises a redirected start followed by a piped response and the real release close.
The close's digest includes only successful streaming writes, not the failed start or its collection error.
A close never excuses an earlier failed write.
Printing a job's records only at its end is a normal route only where an approved departure names the job.

All processes share the job's sequence lock and journal.
Stale-lock removal is serialized by the exclusive `sequence.reclaim` marker; the reclaimer reads the holder from the lock file it opened, and unlinks that file only while the path still names it, by inode and device, with an mtime older than 10 seconds, so a lock released and published again meanwhile stays.
Each acquirer writes its holder to a private file and links that file to the lock path, so a lock is published whole and the path never names an empty or partial lock.
If a process dies in reclamation, the marker remains: later observers refuse within the existing 11-second lock bound rather than reclaiming it recursively.
Warnings use fixed reason strings, and no close can make that stranded collection appear complete.
Request and collection-error counters are replaced by writing a complete sibling file and renaming it under the lock.
A process killed before rename leaves the old counter intact; one killed after rename may leave a sequence gap, never reuse a published id.

Each record line, including its newline, must be fewer than 4,096 bytes and is sent in one write; a short write fails.
A longer record is never written to the pipe or printed: a small `collection_error` with reason `record_too_long`, the refused `observation_id` and its line's `bytes` takes its place.
The close lists that refused id in `unacknowledged_ids`, so the job reads incomplete.
The post part follows the same size and one-write rules; an oversized close is not written, a `close_too_long` error stands for it, and the job reads incomplete.
An earlier host-only channel probe passed on 2026-12-06 (run 47649752299): a call inside `$(…)` with its stderr sent to a file, a force-cancel after a known response, and a forged record line printed from a response body.
That probe is not runtime proof of this producer or of the container route.
A force-cancel before the job writes its close leaves its coverage incomplete.
The isolated listener writes its own `api-inline:` observations as each call is made, with a contract close from its EXIT trap.
It builds each line from a variable, `marker=api-inline`: GitHub prints every step's `run:` text in the job log, and a literal `api-inline: ` or `api-record: ` there reads as a record that does not parse, which makes the job unreadable.
Rule 20 of `.github/scripts/check-workflow-files.sh` therefore refuses either literal in the `run:` text of a job the census records, or of a composite action such a job runs.

## The check before an upload

The action's `mode` input is `record` by default, and its main and post parts both read an unset or empty `INPUT_MODE` as `record`, so `release-push.sh api-record-open` and `api-record-close`, which run those parts directly, keep recording.
Record mode opens and closes the job's recorder as the sections above describe, and its failures only warn.
`mode: check-upload` opens no recorder, and its post part writes no close: a check step's post runs before the record step's post, so it cannot close the job early, and a check cannot open a recorder late.
Any other mode fails both parts with the one line `::error::API recorder: unknown_mode`.

A check step names the upload's exact `upload-path` and `artifact-name`.
`.github/actions/api-record/check.cjs#checkUpload` fails the step before any child starts when either is empty or the path does not exist, since the reader reads a missing path as an artifact with no bytes.
Otherwise it runs `python3 tools/ci-reading/ci-reading.py --check-upload PATH --artifact-name NAME` from the action's own checkout once, through `node:child_process` with no shell, and discards the child's output.
The child's environment is closed: `PATH`, `HOME`, the `github-token` input as `GH_TOKEN`, and `GITHUB_TOKEN`, `ACTIONS_RUNTIME_TOKEN` and `ACTIONS_ID_TOKEN_REQUEST_TOKEN` where the step's environment holds them.
The action deletes `INPUT_GITHUB-TOKEN` from its own environment before the child starts, and puts no credential in an argument, a file or a line it prints.
Any failure, a refusal by the reader among them, prints only `::error::API recorder: upload_check_failed` and exits 1, outside the record mode's warning-only handling.
[The reading's notes](ci-reading.md#held-credentials-stay-out-of-artifacts) describe the reader's check: its names, its credential values with the job token's Basic form, and its refusal of every symbolic link.
The check sends no request, adds no permission, and installs or builds nothing; the action still loads only `node:` modules.

Rule 20 keeps two predicates apart: `.github/scripts/api_caller_steps.py#is_recorder` matches every `api-record` step, and `.github/scripts/api_caller_steps.py#is_recording` only one with no mode or `mode: record`.
Only a recording step needs no census row and counts as the action route's one recorder, so a check step is never evidence that recording is active.
The release and listener routes still refuse every `api-record` step, a check step among them.
A check step needs its own `client: none`, `recorder: none` row whose route is `one local python3 checker subprocess; no network request`.
The step right after it must be its upload, `actions/upload-artifact` pinned by a full commit SHA, whose `path` and `name` equal the check's `upload-path` and `artifact-name` as written.
That upload's `if:` must hold `steps.<check id>.outcome == 'success'` as a term of its top-level `&&` chain, with no `||` at that level and no `!` or parentheses around the term; `always()` may stand beside it.
`.github/scripts/api_caller_steps.py#requires_success` reads that form with the router's tokenizer and evaluates nothing, so any other form is refused, not read as a requirement.
Each of these refusals, and that of an unknown mode, is case (h).

## The shared clock

Contract v8's `clock_anchor` maps the job's one monotonic clock to UTC.
The job's open, `.github/actions/api-record/recorder.cjs#openJob`, which `release-push.sh api-record-open` runs too, samples it once: the monotonic sample M (`process.hrtime.bigint()`, `CLOCK_MONOTONIC`), then the UTC sample W (`Date.now()`, integer milliseconds times 1,000,000), then a closing monotonic sample.
Its common zero O is an estimate of the nearest `Runner.Worker`'s start on that clock, from its `/proc` start ticks and uptime.
The recorder walks parents and runs `getconf CLK_TCK` before sampling monotonic time immediately before and after reading `/proc/uptime`; it uses the midpoint, never a monotonic reading from before that work.
`job_open.summary.origin_estimate` reports `start_tick_ns`, `uptime_resolution_ns` (from the number of printed fractional digits) and the measured `sample_gap_ns` bracketing that uptime read.
The process-start tick, uptime quantization and sample separation all limit the origin estimate; they do not establish one-tick accuracy or bound clock skew or suspend-related differences between the kernel clocks.
The anchor's seven fields go in the `job_open`'s `summary` and the job's shared `context.json`; every later process loads that one anchor and samples none of its own.
`utc_resolution_ns` is `1000000`, Date.now's resolution; `sample_gap_ns` is the measured separation of M and the closing sample, not an accuracy or a tolerance, and no drift tolerance or UTC accuracy is claimed.
For an event with monotonic reading E, the raw offset is m = E − O and the UTC field is floor-to-microsecond of W + (O − M) + m, in integer arithmetic, flooring a negative epoch toward the earlier microsecond.
Offsets 123 ns and 987 ns apart in one microsecond keep their integer separation while sharing that stored microsecond.
`job_started_at` is that UTC of the offset zero, and only where O is the `Runner.Worker` start.
A request's E is read as its start is written, before its first byte leaves, or handed over by the client (the Go transport).
A response's E is read when its headers arrive: the forwarder and the preload take their own `process.hrtime.bigint()` reading then, and the Go transport its own `CLOCK_MONOTONIC` reading.
The forwarder and preload publish at body end with that saved reading; Go publishes when its transport returns the headers, before the body is read.
No offset is made from a UTC time.
An event with no direct monotonic reading keeps a null offset and its own UTC time.
Where no `Runner.Worker` is a parent, in a container job among them, the job has no anchor, its offsets and `job_started_at` are null, and each event's UTC time is its own wall reading at the event, the headers' arrival for a response, never a reading taken when its row is written.
A container channel that holds proves the channel only, not one shared clock for every writer of the job.
The anchored mapping does not detect a later adjustment of the system's wall clock.

## Coverage categories

- **Recorded:** an API request made after its job's recorder opens, through the client route in the census, or through the listener's inline route.

- **Runner setup before the recorder, unobserved:** runner-owned work and any request before instrumentation are not assumed to be zero.
  Checkout uses git at the current inputs, but its pinned source also has rare stale-merge telemetry on a pull-request synchronize event, before the recorder can run.
  A missing git or changed non-SHA checkout input can introduce other API paths and requires a census review.

- **Unacknowledged:** a record the channel did not take as it was made: a failed or refused write, a container job before its channel probe holds, or a job force-cancelled before its close.
  The post part prints such records as raw evidence, but the close lists them, so the job reads incomplete, never complete.

- **Not a GitHub request:** `none` rows retain grants that reach only ghcr.io, setup actions that make no API call at the pinned inputs, artifact-runtime reads and the fault-proxy stand-in.
  Git transport, release assets on `github.com`, cache/results services and OIDC exchanges are not requests to the two recorded API hosts.
  A `gh --version` command sends no request.

This head holds no proof workflow, so the census names no exclusion.
The one exclusion a proof branch may add is `.github/scripts/api_caller_steps.py#PROOF_EXCLUSION`, named `temporary-api-record-proofs`, for its two temporary proof workflows and their helpers, composite action and Go caller.
Those files are not production census rows, and no other workflow or script is excluded by that name.
Test files and test helpers are not production callers.
The e2e reachability walk includes only the `hosted` entries in `.github/e2e-scripts.json`, not its `local` or `elsewhere` entries.

## Job classes and routes

| Job class | Jobs | Recorder |
| --- | --- | --- |
| Own commit checked out at `.` first | Covered jobs not named below | The local recorder action immediately after that checkout |
| Checkout recovery | `.github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds` and `.github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds-same` | After their unchanged first checkout, cleanup and conditional retry; both checkouts are unobserved runner setup |
| CI cancel | `.github/workflows/ci.yaml#cancel-started` and `.github/workflows/merge-group-removed.yaml#cancel-removed-group` | The same action, with the cancel grants unchanged under R4 |
| Container | `.github/workflows/dispatch-browser.yaml#shard` and `.github/workflows/dispatch-browser.yaml#alone` | The same action; the channel's container route, its real-run probe pending; no anchor, null offsets and a null job start |
| Pull-request head checked out first | `.github/workflows/ci-image-build.yaml#prepare`, `.github/workflows/ci-image-build.yaml#build` and `.github/workflows/ci-image-build.yaml#publish` | After the own-commit `.github` checkout, with exactly its condition, before `ci-ok-report` |
| `pull_request_target` | `.github/workflows/private-names.yaml#private-names` | The recorder from `./trusted/.github/actions/api-record`, never the candidate head's code |
| No checkout at present, outside release credential rules | `.github/workflows/docs-pages.yaml#deploy` | A sparse own-commit checkout of the recorder, then the action |
| Standalone image attestation | `.github/workflows/ci-image-build.yaml#attest` and `.github/workflows/worker-image.yaml#attest` | Sparse own-commit checkout of recorder and trusted helpers; `release-push.sh api-record-open` before attesting and `api-record-close` last |
| Credentialed release | Release `publish` and `worker_image_release`; release-envoy-listener `release_publish`, `attest` and `merge_window_attest`; release-envoy-infra `publish`; dispatch-grant-backfill `upload` | `release-push.sh api-record-open` after checkout and `api-record-close` last |
| Isolated image candidate | `.github/workflows/image-candidate.yaml#listener` | Inline calls and their own close; no checkout, recorder action or changed permission |
| Release builds and listener image push/index | Jobs with only `none` rows today | No recorder until they send an API request; build restrictions still forbid new grants |
| Not GitHub | Proof SDK offline's fault-proxy curl | No request reaches GitHub and no recorder is needed for that stand-in |

The action route supplies `matrix: ${{ toJSON(matrix) }}` and a literal `job-workflow` equal to the file defining the job.
It has no `continue-on-error`; checkout and recorder are unconditional except in `.github/workflows/ci-image-build.yaml#prepare`, `.github/workflows/ci-image-build.yaml#build` and `.github/workflows/ci-image-build.yaml#publish`, which copy their own-commit checkout's exact condition.
A local action whose checkout a condition skipped has no `action.yml` to load, so a recorder step that ran then would fail its job.
The jobs `.github/workflows/ci-caches.yaml#refill-superseded`, `.github/workflows/ci-caches.yaml#envoy-infra-superseded` and `.github/workflows/ci-caches.yaml#dispatch-builds-superseded` therefore keep their existing sparse checkout but run it unconditionally before the unconditional recorder.
Each delete/caller step keeps its original condition: a leg with no replacement still makes no delete call, but writes its open and zero-request close.
`.github/workflows/cache-upload.yaml#upload` likewise checks out before its writer's names decide the upload, so a run with no writer opens and closes with no request.
The extra checkout is instrumentation/setup overhead, explicitly unobserved before the recorder, not zero traffic.
The census refuses a guarded checkout or recorder outside that image exception, including a matching pair that would omit zero-call jobs from coverage.
The private-name recorder follows main's checkout at trusted/, before candidate/ is checked out.
Its inputs contain no private term list; [the trusted-recorder note](private-names.md#the-recorder-step-mains-copy) describes its first postmerge proof.
A checkout whose `ref` is `${{ env.<name> }}` counts as the run's own commit only where the step's, job's or workflow's `env` sets that name to `${{ github.sha }}`.
`.github/workflows/worker-image.yaml#build` checks out `BUILT_SHA`, which its job sets to `github.sha`, so its recorder follows that first checkout unconditionally.
A YAML alias of a file's anchored recorder step is allowed.
A Node action that makes API calls gets the preload in that step's own `NODE_OPTIONS`, preserving its other options.
The attest composite, `actions/attest-build-provenance`, sets its child step's `NODE_OPTIONS`, which replaces any the outer step sets.
Each attest step therefore runs that child, `actions/attest@508db95dd578ae2727ebd6217d5ba78e4fbda05d`, directly with the composite's inputs, and keeps `--max-http-header-size=32768` beside the preload.
All seven attestation calls use the trusted helper open/close pair, including the standalone CI-image and worker-image attest jobs.
Their eleven effective inputs and four output names remain those of the pinned composite; the direct step keeps any outer id and condition.
`.github/scripts/check-action-pins.sh#check_attest` refuses a different full inner SHA as well as the ordinary refusal of floating refs.
The release-credential harness compares all seven actual calls with its source-equivalence fixture, including the helper pair, preload and header-size option.
A container Node caller is refused until its census row supplies the container's preload path, not the host workspace path.

CodeQL's init, analyze and four SARIF upload steps also load `.github/scripts/api-trace-preload.cjs` through its absolute workspace path beside the recorder preload.
That Node trace is independent of the recorder and records no body.
The CodeQL recorder step sets `API_RECORD_TRACE: '1'`, so its post part prints `$RUNNER_TEMP/api-trace.tsv` after its close, including action-post requests.
Main's push and scheduled CodeQL runs can then compare the bundled clients' requests without another job or pipeline.
This comparison uses neither `GH_DEBUG` nor an extra upload.

Each workflow defines the recorder's action and inputs once, with `github-token: ${{ github.token }}`.
Jobs that share the whole step use `*api-record`; matrix expressions are evaluated for the job using the alias.
The image workflows anchor their build's recorder action and inputs; their attest jobs use the trusted helper route instead.
The CI cancel job reuses the action and inputs the same way to add its own trace environment without changing other jobs.
CodeQL's `gomod-superseded` job reuses the analyze job's action and inputs the same way, without the analyze job's trace environment.
These forms use YAML aliases, not merge keys, which GitHub Actions does not support.
Those attest jobs sparsely check out the recorder, release-push.sh, gh-read.sh and the independent gh tap, with cone mode disabled.
The image-trigger check lists this Node action as non-building because it records requests and builds no image.

CodeQL's analyze job and the two cancel jobs, `.github/workflows/ci.yaml#cancel-started` and `.github/workflows/merge-group-removed.yaml#cancel-removed-group`, set `API_RECORD_TRACE: '1'` on their recorder step.
The recorder opens their independent gh tap and its post part prints the trace, so those jobs need no trace-printing step.
Their cancel scripts, permissions and conditions stay unchanged.
The Pages recorder does not set this flag: its dedicated final step owns the trace output, so the post part does not print it again.

### Checkout recovery before recording

The two two-build jobs may retry a checkout that reached its budget.
Their cleanup stops git and empties the workspace before the second checkout, so opening the recorder before that cleanup could lose its files or prevent recovery.
The recorder opens immediately after the three-step checkout-recovery sequence, before the history fetch and every API caller.
Both checkouts remain runner setup, unobserved by the recorder.
The census permits this placement only in those two named jobs, with the existing checkout options, cleanup commands, retry condition and step order unchanged.
An API caller before the recorder is still refused.

### The Pages deployment's independent trace

The deployment checks out `.github/actions/api-record/` and `.github/scripts/api-trace-preload.cjs` with sparse cone mode disabled.
Its `configure-pages` and `deploy-pages` steps each load both preloads through absolute `${{ github.workspace }}` paths.
The second preload is an independent head-only trace, not another reader of the recorder's rows.
A final `if: always()` step prints each line of `$RUNNER_TEMP/api-trace.tsv` with the prefix `api-trace: `.
It prints nothing when the trace file is absent.
Neither the checkout nor the trace changes the deployment's permissions or its main-only gate.

### Shell client routes

`gh_read` and `gh_wait_reset` reach the recorder's unix-socket forwarder through `gh-read.sh`.
A direct gh wrapper may use `$RUNNER_TEMP/api-record/bin/gh` outside credentialed release jobs.
A credentialed release job invokes only `"$GITHUB_WORKSPACE/.github/scripts/release-push.sh" gh` for its direct gh commands.
Its open step sets `GH_TOKEN`, `API_RECORD_MATRIX` and the literal `API_RECORD_JOB_WORKFLOW`; its final close step uses `if: ${{ always() }}`.
The curl route is `gh_read_curl` through the socket forwarder, with `--unix-socket` and the URL scheme rewritten from `https://` to `http://`.
Curl retains its retries, backoff, `Retry-After` handling and timeout arguments, and the forwarder's upstream connect uses curl's `--connect-timeout`.
The browser artifact fallbacks pass `STEP_TIMEOUT_MINUTES: '2'` to the helper, matching their existing two-minute step limits without changing curl's retry arguments.
A non-API host passes through unrecorded, and a test's `-D` file counts only answered attempts.
Go uses `apirecord.New(base http.RoundTripper) http.RoundTripper` from the tools module; a nil base means `http.DefaultTransport`.
The quality report passes that transport to `runReport`, and each page `busy.Read` sends is one request.
mise keeps its default `api_url`; only `MISE_URL_REPLACEMENTS` in the jj install step routes its API requests to loopback.

## The Node preload

Each covered JavaScript action loads `.github/actions/api-record/preload.cjs` through `NODE_OPTIONS` in its own step's `env:`, preserving any other Node options.
The checkout holds that file even when the recorder's main part did not run; with no `$RUNNER_TEMP/api-record/ready`, loading it has no effect.
The preload uses the recorder library copied into that directory by the job's main part, so it shares the job's synchronous sequence lock, journal and output channel.
It emits no loaded, exit or per-request diagnostic lines of its own.
Recorder write failures follow the library's collection-error and warning rules and never fail the client.

The preload subscribes to undici's process-wide diagnostics channels, which Node's own undici under `fetch` publishes, and to the `http.client` channels of `node:https`.
The preload tests prove those clients and undici's own dispatcher; they hold no copy of Octokit or of an undici an action bundles.
The actions' own bundled clients (CodeQL's steps, `actions/attest`, `actions/configure-pages`, `actions/download-artifact` with a token) are proven only on real runs.
`undici:request:create` writes the start synchronously before undici queues the request.
Node publishes `http.client.request.created` at the constructor's end, before attaching the request's socket on the next tick.
The preload uses that event to install a one-call hook on that request's `_send`, the common path of `write`, `end` and `flushHeaders`.
The hook writes the start synchronously before Node sends or queues any bytes, on a new connection and a reused keep-alive socket alike.
It reads the final Authorization header then, including a header the caller set after construction, and removes itself before forwarding the original receiver, arguments and return value.
An `Expect: 100-continue` head already queued by the constructor is recorded at `created`, before the socket can flush that queue.
Array-form headers are read from the stored head because `getHeader` does not expose them.
The later `http.client.request.start` event does not allocate another sequence for a request already started.
The keep-alive boundary test loads `.github/actions/api-record/test/socket-write-witness.cjs` after the preload in its child, never in a workflow.
At each request's first `net.Socket.write`, the witness reads the journal and requires that request's start already to exist.
The test sends the node:https heads with `write()` and `flushHeaders()` before `end()`, whose later diagnostics event could otherwise hide a late start.
It also holds the sequence lock while a reused connection sends: an independent TCP relay must see no bytes until the lock is released, and the TLS peer must find the start on arrival.
A copy that removes the pre-send hook and waits for `http.client.request.start` fails at that in-process witness.
Starts and responses share the request's sequence number; pages, retries and API redirect hops get separate numbers.
Only the two API hosts are recorded; a blob-storage or other non-API host passes through unrecorded.
Authorization is passed only to the recorder's in-memory credential hash.
Response status and the five rate headers come from the raw header list, not a formatted trace; the preload's own `process.hrtime.bigint()` reading of their arrival is the response's time.

Responses are written at the answer's end so a GraphQL cost can be read in memory, with a 4 MiB limit and gzip support.
The HTTP response capture does not add a `data` listener or resume the client's stream.
An interrupted answer retains any status and headers already received, with no cost; a transport failure before headers has null status and response time.
An answer the client leaves unread is recorded on normal process exit.
SIGKILL and force-cancel can still leave a start without its response, which remains incomplete coverage.
At undici request creation, only a string or Buffer body can justify the recorder's connection-free GraphQL bound.
Fetch supplies a stream, so its query's charge is unknown unless the answer supplies its actual cost.
Neither request nor response bodies are persisted.

Go reads neither `NODE_OPTIONS` nor the recorder action's step-local `API_RECORD_TRACE` switch.

Run `node --test '.github/actions/api-record/test/*.test.cjs'` for the recorder and preload checks.
The preload tests start child Node processes against a local TLS stand-in, generate its certificate with `openssl`, and trust it only in those children through `NODE_EXTRA_CA_CERTS`.
Only with `API_RECORD_TEST=1` may `API_RECORD_TEST_HOSTS` name comma-separated `host:port` stand-ins, recorded as `api.github.com`.
The test channel names its own pipe-owning process and never walks up to CI's real `Runner.Worker`.


## gh and the shared Unix-socket forwarder

The action copies `bin/gh` and saves the executable on its current `PATH` in `real-gh`.
`gh-read.sh` supplies its own real executable through `API_RECORD_REAL_GH`, so a test's stand-in stays the executable that runs.
For a non-`github.com` `GH_HOST`, the wrapper execs that executable unchanged.
For `github.com`, a missing `ready`, saved Node or CLI permits that fallback only when `API_ALLOCATION` is unset.
If `API_ALLOCATION` is set, including the empty string, the wrapper refuses the unrecorded GitHub command before its child starts.
Collection-only fallbacks and non-API hosts are not recorded as this job's GitHub budget.
Otherwise the wrapper runs `cli.cjs gh -- <args>` with the action's saved Node.
Setting a proxy variable does not bypass this recording route.
`cli.cjs` explicitly calls the recorder module, even when an inherited `NODE_OPTIONS` preload has already cached that module.
The same entry point serves Go observers, curl and mise; it does not remove or rewrite the real client's `NODE_OPTIONS`.
The helper's free `GET /rate_limit` probe takes this route too, still bounded by `timeout 30`.
The bridge also refuses an allocated GitHub command or `rate_limit` probe if the recorder's gh shim is missing or not executable.

Each gh command gets a mode-0700 directory containing its socket, a one-line `http_unix_socket` config and a mode-0600 copy of the caller's `hosts.yml`, when present.
The config source is `GH_CONFIG_DIR`, then `XDG_CONFIG_HOME/gh`, then `~/.config/gh`.
The real gh inherits its arguments and standard input, output and error; only its config directory and `GH_TELEMETRY=false` change.
TERM, INT and HUP reach the child.
After gh exits, the forwarder drains connections for at most five seconds, removes the directory and returns gh's status, or 128 plus its signal.
A listen failure writes a `forward_listen_failed` collection error.
Without `API_ALLOCATION`, gh runs with its original configuration; with that variable set, the child is refused and the step fails.
An unsupported upstream proxy configuration is rejected before listening or starting the recorded child.
It takes that same collection-error path: collection-only callers keep their original client configuration and exit status, while an allocated caller is refused.
Other proxy schemes and proxy userinfo are unsupported.

`forwardSocket(recorder, { listen, client, connectTimeoutMs, apiHost, token })` is the one forwarder reused by socket clients and the mise command.
`listen` is a Unix socket path or `{host: '127.0.0.1', port}`: port 0 for a command-local listener, or the native tool-fallback job's fixed port.
It returns `{close, address}`; `close` retains its five-second drain default.
Only the mise listener sets `apiHost: 'api.github.com'`, replacing its loopback Host before connecting and recording.
Its connect timeout defaults to 300 seconds and covers the proxy connection, CONNECT head and TLS handshake.
It records the request head before connecting upstream, forces `Connection: close`, skips informational response heads and timestamps the final response head.
Only the two API hosts consume a request number; other hosts are relayed without observations.
A TLS hello sent directly to the socket is refused with `forward_tls_refused`, and a malformed head or one above 64 KiB with `forward_head_refused`, each without a start.
It reads GraphQL request and answer bytes only in memory for the existing bound and cost rules, including chunk framing and gzip answers.
`API_RECORD_TEST_UPSTREAM=<host:port>` selects a plain local upstream with the original Host only under `API_RECORD_TEST=1`.
`API_RECORD_TEST_UPSTREAM_TLS=1` makes that test upstream use real TLS instead, so an independent silent server can prove curl's connect timeout covers TLS setup.

For each TLS upstream, the recorder uses the first nonempty `HTTPS_PROXY` or `https_proxy` from its own environment.
`HTTP_PROXY` and `http_proxy` alone do not proxy TLS requests, but their presence does not bypass recording.
The first nonempty `NO_PROXY` or `no_proxy` supplies a comma-separated bypass list.
`localhost` and loopback IPv4 or IPv6 addresses, including IPv4-mapped loopback, always connect directly.
IP addresses and CIDR entries match only literal IP targets, with IPv4-mapped addresses treated as Go treats them.
A plain domain matches itself and its subdomains at a dot boundary.
A leading `.` or `*.` matches subdomains only, not the bare domain.
Matching is case-insensitive, and a port-qualified entry must match the target's port.
An empty port matches any port; malformed entries are ignored as in gh's Go proxy rules.
`*` bypasses every host.
A matched host, or an unset HTTPS proxy, connects directly as before.
Otherwise the same forwarder opens TCP to the HTTP proxy and sends only `CONNECT host:port HTTP/1.1` and its `Host` header, never an Authorization header or token.
A 200 CONNECT answer starts TLS over that socket before the API request is sent.
The proxy head is bounded to 64 KiB, and neither it nor a refused CONNECT is an API response.
Bytes the proxy sends after its 200 answer, before the client's TLS or request bytes, end the exchange as a connect failure.
An API connect failure retains its request start and the existing null-status error observation, with no fabricated HTTP status or rate headers.
A failed non-API hop creates no recorder observation and the client sees its connection failure.

The unreadable-download proof sets proxy variables only for its reader child and keeps both bypass lists exactly `api.github.com,uploads.github.com`.
Those API requests stay direct and recorded, while a redirect's blob-host hop uses the refusing CONNECT proxy.
The Node behavioral tests cover that route, accepted TLS tunnels, NO_PROXY matching, refused, oversized or trailing proxy heads, connect deadlines and unsupported-proxy fallback.
The existing real-gh harness has a runner-only redirect regression using the real fault proxy: an API 302 is recorded and direct, while the synthetic blob-host CONNECT is refused with 504.
Its proxy variables are child-local and both bypass lists stay exactly `api.github.com,uploads.github.com`.
This route-compatibility case does not replace the live unreadable-download proof's required 403 refusal.

### Runner gh version and checks

The forwarder requires gh 1.12.0 or later, which introduced `http_unix_socket`.
Job [146091318457](https://github.com/cybermonklabs/legion/actions/runs/47652441294/job/146091318457), `changelog-fragments`, ran on `ubuntu-24.04-arm` image `20261129.199.1` at head `ca1f2f4db486f45950f9bde69c2d35c81d808b9f`.
Its setup log, read on 2026-12-06, identifies that image and links its [included-software readme](https://github.com/actions/runner-images/blob/ubuntu24-arm64/20261129.199/images/ubuntu/Ubuntu2404-Arm64-Readme.md), which lists **GitHub CLI 2.106.0**.
This is image-version evidence, not a test of the recorder on that job.

Run `node --test .github/actions/api-record/test/*.test.cjs` for the recorder and forwarder checks, including a fake gh speaking the captured HTTP/1.1 bytes.
The wire fixtures under `testdata/gh-wire/` were captured locally with plain gh 2.98.0 and synthetic credentials; their README records each command.
They are not claimed as captures from the runner's gh 2.106.0.
`bash .github/scripts/api-record-gh.test.sh` also runs those Node checks, then drives the actual gh on PATH against `gh-read-stand-in.py`.
It compares pages, retries and command lookups with the stand-in's own request log, checks the GraphQL cost and bound, excludes a proxied stand-in and kills an in-flight recorder to leave its unanswered start.
The test job runs this harness through the harness pool, and `.github/scripts/BUILD.bazel#api_record_gh_test` holds the recorder, fixtures, helper and stand-in in its data.
`gh-read.test.sh` retains its existing cases and adds recorder-enabled draft-release, forged-marker and bounded `rate_limit` cases; its target's data holds the recorder too.
Tests use isolated job directories and disable the real runner output channel.
The Actions run at the final tested head remains the evidence for the runner's gh; a local run on gh 2.98.0 cannot replace it.

## curl, native Go and mise clients

`gh_read_curl <header file> -- <curl arguments> <URL>` adds `-H @<header file>`; an empty file name adds no credential.
Without a ready recorder, saved Node or CLI, it runs curl alone only when `API_ALLOCATION` is unset or the URL is outside the two covered HTTP(S) API hosts.
A set allocation, including the empty string, refuses an unrecorded request to `api.github.com` or `uploads.github.com` before curl starts.
Other hosts retain their arguments, header-file argument, standard input, output, error and exit status.
An API URL uses the shared Unix-socket forwarder with `https://` rewritten to `http://`, retaining curl's own arguments and retry loop.
The upstream connect uses curl's `--connect-timeout`, including TLS setup.
Refused, reset and timed-out connects produce a start and a null-status error response for every attempt.
The forwarder gives curl an empty reply for these failures, so a caller with `--retry` must also use `--retry-all-errors`.
`--location` and `-L` are refused before any request, because a followed HTTPS redirect would start TLS on the plain socket.
Non-API hosts pass through curl unchanged with no observation.

The browser artifact reader keeps its list's `--retry 3 --retry-all-errors`, `--max-time 30` and ten-second connect timeout.
The list alone can take four 30-second attempts plus backoffs of 1, 2 and 4 seconds: 127 seconds, which exceeds the existing two-minute step.
The hard 120-second step timeout can interrupt the fourth list attempt and leave no time for the archive; the retry flags and timeout are unchanged.
Each archive attempt reads the API's 302 with the token, then reads its Location with plain curl and no credential.
The blob read keeps `--continue-at -`, the low-speed limits and digest verification; no blob byte enters the recorder.
The two e2e compare callers use `gh_read_curl '' -- …` and remain anonymous.

The native Go adapter reads `CLOCK_MONOTONIC` itself with `golang.org/x/sys/unix.ClockGettime` (v0.50.0, the version `packages/daemon/go.mod` pins), the clock `process.hrtime.bigint()` reads, just before each API send and again when the real transport returns the answer's headers.
It invokes the saved Node and `cli.cjs start --mono-ns <E>` synchronously before the first attempt, with its descriptor and Authorization on stdin.
Its composed `httptrace.GotConn` hook observes native HTTP/1.1 reused-connection and HTTP/2 stream retries inside one `RoundTrip`.
Before each retry sends, it records the previous attempt's `error` (unknown charge) and a fresh start with a new sequence.
A connection obtained but never written can leave a conservative unknown attempt; neither a start nor a connection proves API receipt.
After the real transport returns it invokes `response --seq <n> --mono-ns <E>` for the last attempt with the status and five rate fields, or `error` for a transport failure.
Only `start` captures child stdout; `response` and `error` discard it, and `error` opens no stdin pipe.
The request's Authorization value goes on stdin, not argv; the observer child otherwise inherits the caller's environment, including any credentials in it.
Each descriptor also carries the adapter's wall time at that moment (`started_at`, `response_at`), which only a job with no anchor uses.
It never reads a body, changes headers, replaces a response or changes the transport's error.
It uses a shallow request copy only to add a composed trace context; caller trace hooks still run and the returned response keeps its original caller request identity.
Before ready, or for a non-API host, it starts no process.
The existing module is `tools/go.mod`, the module `github.com/sjawhar/legion/tools`, one of the root `go.work`'s modules; quality is not a separate module.

`cli.cjs forward --listen-env API_RECORD_FORWARD_URL -- <cmd>` opens one loopback listener for that command and relays signals and standard input, output, error and exit status.
The jj step's own `env:` holds `MISE_GITHUB_TOKEN` and the template `MISE_URL_REPLACEMENTS='{"https://api.github.com":"${API_RECORD_FORWARD_URL}"}'`.
The forward command expands that one template using its runtime URL only in the child environment, never in job env or `$GITHUB_ENV`.
Both `mise install "$jj_tool"` and `mise x "$jj_tool" -- …` take this route.
Without ready and with `API_ALLOCATION` unset, the template is removed for the child, so mise uses its normal URLs.
If that variable is set, including the empty string, the missing-ready branch refuses mise before it starts.
`JJ_TOOL`, the default `api_url`, the job token, attestation verification and `ci_tools_verify` stay unchanged.
Only `https://api.github.com` is replaced; assets on other hosts go directly to those hosts.

### Native tool-fallback forwarding

The native jobs in `.github/workflows/ci-job-tool-fallback.yaml` and `.github/workflows/ci-job-tool-fallback-arm.yaml` set `API_RECORD_FORWARD_LISTEN: 127.0.0.1:14237`.
For their mise commands, install-jj uses `cli.cjs forward --listen <that address> --env API_RECORD_FORWARD_URL -- <command>`.
Each command gets the URL only while its listener is active; the job-level setting is the listen address, not an active URL.
Other install-jj callers retain their command-local listener and their intended credential context.
`ci-tools-proof.sh start-fault` adds only that exact host:port to the fault proxy, so the API forwarder cannot bypass the fault and the origin on another loopback port still works.

The fixed-address mode can take a token through `API_RECORD_TEST_FORWARD_TOKEN`.
It removes that variable from the child's environment and adds Authorization only to a GET/HEAD api.github.com route listed in `.github/actions/api-record/forward-routes.json`, never over a caller's own Authorization.
Other hosts, methods and routes receive no added token.
The forwarder reads that JSON through `node:fs`, with no package dependency or YAML reader.
Rule 20 holds the JSON set equal to the real mise caller rows' `forward_routes` in the census.
Today's native install retains its own `MISE_GITHUB_TOKEN`, so its existing Authorization passes unchanged.

An occupied port or failed listen writes a collection error.
Without `API_ALLOCATION` the child runs without the forward URL or optional token; with it set the child is refused.
The Node forwarder tests cover both outcomes, the active listener's lifetime, Authorization preservation and credential exclusion from records, logs and child environment.
`.github/actions/install-jj/install-jj.test.sh` runs the actual jj step shell for x64 and arm with a stand-in mise and independent loopback peer, uncached then cached.
The native test job runs that harness through the existing harness pool.
It proves today's routing, not the later direct-download/no-API jj cut.
That cut must repeat the native uncached/cached capture, remove unused census/allowlist routes and retain the no-API/no-MISE_GITHUB_TOKEN assertions.

### mise URL-replacement capture

A local Linux x64 capture on 2026-12-06 used mise 2026.8.12, isolated data/cache directories and a loopback relay to `https://api.github.com`:

```sh
MISE_DATA_DIR=<isolated-data> MISE_CACHE_DIR=<isolated-cache> \
MISE_URL_REPLACEMENTS='{"https://api.github.com":"http://127.0.0.1:<port>"}' MISE_TRACE=1 \
mise install 'github:sjawhar/jj@0.46.0-sami.20261128-120945'
# Then mise x with the same environment and tool spec:
mise x 'github:sjawhar/jj@0.46.0-sami.20261128-120945' -- sh -c 'command -v jj'
```

Both commands exited 0; the independent relay captured these four lines:

```text
2026-12-06T13:28:13.347Z request GET host=127.0.0.1:35390 path=/repos/sjawhar/jj/releases/tags/v0.46.0-sami.20261128-120945 auth=true
2026-12-06T13:28:13.665Z response GET /repos/sjawhar/jj/releases/tags/v0.46.0-sami.20261128-120945 status=200 x-ratelimit-remaining=14668
2026-12-06T13:28:14.248Z request GET host=127.0.0.1:35390 path=/repos/sjawhar/jj/attestations/sha256:7de9194d37b14ff2c1dc9271fbfb1f72622653a686feb7f83e80c229d207e565 auth=true
2026-12-06T13:28:14.530Z response GET /repos/sjawhar/jj/attestations/sha256:7de9194d37b14ff2c1dc9271fbfb1f72622653a686feb7f83e80c229d207e565 status=404 x-ratelimit-remaining=14662
```

The trace named the URL replacement in `src/http.rs:1757`; the release asset did not reach this listener.
No token variable was set in that capture: mise found an API credential itself.
This is evidence that the default API URL retains authentication and the attestation request, not a runner proof with `MISE_GITHUB_TOKEN` explicitly set.
The Actions proof must still run the final install with that variable set, compare both API requests with its independent trace and check the installed binary's digest.
The earlier custom-`api_url` route was rejected: it sent no credential and disabled mise's attestation gate.

### Permanent checks

`bash .github/scripts/api-record-curl.test.sh` drives actual curl retries, a held non-listening port, a reset, real stalled TLS setup, `Connection: close`, redirect refusal, non-API bypass and stdio.
Its `-D` file counts answered attempts only; the journal also holds attempts that got no answer.
`bash .github/scripts/dispatch-browser-fetch-binaries.test.sh` retains its original cases and adds recorder-enabled clean, resumed and 503-then-200 reads against the server's own API/blob trace.
`node --test .github/actions/api-record/test/*.test.cjs` also drives the loopback command with real HTTP requests, two API paths and a separate unrecorded asset.
Run `go -C tools test -count=1 -run '^(TestEachRequestThroughTheTransportIsRecorded|TestTransportFailuresKeepTheirStartAndAnErrorResponse|TestNonAPIHostsAndAnUnreadyRecorderPassThrough|TestACancelledRequestReturnsWithoutWaitingForTheRecorderLock|TestTheTransportsOwnClockReadingsAreMappedThroughTheJobsAnchor|TestWithNoAnchorTheResponseTimeIsTheHeadersArrivalAndOffsetsStayNull)$' ./internal/apirecord` and `go -C tools test -count=1 -run '^TestEachPageReadReadsIsARequest$' ./quality/internal/busy` for the native client, its clock readings and pagination.
The transport is `tools/internal/apirecord`, so every program of the tools module can use it; the quality report is its first user.
`TestHTTP1ReusedConnectionReplayRecordsEachWireAttempt` and `TestHTTP2RefusedStreamReplayRecordsEachWireAttempt` compare two caller write witnesses with two independent peer requests, and require each start before the peer receives its attempt.
Their first attempts fail without answers, so the first terminal record must retain an unknown charge.
The bazel-cache upload and the sweep record through the same transport: `tools/bazelci/github`'s `NewClient` builds its client on it.
`TestEachAPIRequestOfTheClientIsRecordedAndTheBlobHopIsNot` in tools/bazelci/github compares each recorded start and response with an independent HTTP peer's request heads.
It covers the run, attempt, artifact-list page and archive 302, with no record for the following blob hop.
The bare-transport negative control must fail that comparison.
The test job runs the curl harness through the harness pool; text-checks runs the tools module's tests through Bazel (`//tools/...`), whose apirecord and busy targets hold the recorder action in their data.

## The independent trace's events mode

`API_TRACE_ECHO=events` on a recorder gh call is scoped to the tap and removed from the real gh child's environment.
Events mode echoes everything mode 1 echoes, plus an early `api-trace-start: ` head witness.
Mode 0 remains silent, mode 1 still echoes only terminal TSV rows, and the terminal TSV file is unchanged.
The tap writes the early line synchronously after parsing a complete request head and before forwarding its completing bytes upstream.
The witness uses the existing 13-column TSV order, with response time, status and rate fields empty and the note `request_start` followed by any head diagnostic.
It contains only the observed request time, kind, host, method, query-free path and note, never a body byte, header value or credential.
`bash .github/scripts/api-trace-tap.test.sh` checks a real unfinished-body head whose early witness is captured before SIGKILL and whose terminal row is never written.
`bash .github/scripts/api-record-gh.test.sh` holds a real plain-gh POST's input open through `bin/gh` with `API_TRACE_ECHO=events`, and requires its early witness on stderr before any answer or close.
It then sends the body and requires exactly one matching terminal echo with the stand-in's status and rate headers, gh's own output and status, and no credential, query or body in the trace.
The tap tests retain the mode-0/1 cases and reject forged start-prefix lines in request and response bodies.

## Real-run proofs

The recorder's real-run proofs are not on this head.
A proof branch carries their two workflows, their helpers, a local composite and a Go caller, with the census's named exclusion, and runs each one push at a time.
Until those runs pass, a row whose proof route is `proof_push` is not a measured caller.

## Research corrections retained in the census

The research's 49 endpoint groups expand to workflow-step rows, so the two row counts are not comparable.
At `dd5508d2` the API callers covered 93 job definitions: 45 with normal callers and 48 whose only caller is `ci-ok-report`.
Install-jj sends its API requests from the step `.github/actions/install-jj/action.yml#Install the worker image's jj`, by its `mise install` of the jj tool and by the `mise x` after it; the research's line citation for the install points elsewhere and does not count the `mise x`.
The public CI text-check caller is `.github/workflows/ci.yaml#pr-title`.
The image build's attest job, `.github/workflows/ci-image-build.yaml#attest`, can run on a pull request when its build publishes.
Setup-go is a `none` row because the enforced custom Go download base and empty token avoid the manifest API.
The tree has ten docker/login-action grants after aliases expand, not the seven in the research's first table.
Together with mirror-ci-tools, eleven grants reach only ghcr.io.
The additional login grants are release-envoy-listener's `merge_window_push`, `image_index` and `merge_window_index`, also listed in the research's pinned-action section.
The worker image release reads its token from job-level env, and its release-section call needs a row even though that step repeats no token expression.
The offline SDK probe sends no GitHub request, and both anonymous compare scripts remain caller rows.
The expanded census also includes each no-call checkout, setup-node, setup-bun, setup-go, buildx, path-context Docker build and tokenless artifact download with its pinned-source evidence.
Main's `1b5ea0a0` moved `.github/workflows/worker-image.yaml#build` from pull requests to merge groups, and its rows' events follow.
It also added `.github/workflows/e2e.yaml#head-worker-image`, whose dispatch caller postdates the research and so names no research row.
Main's `8e961beb` moved airlock-lean's steps into `.github/workflows/ci-job-formal-models.yaml`, whose `formal-models` and `formal-models-legs` jobs each open the recorder after their checkout, and their rows replace airlock-lean's.
It folded the private-name jobs of `.github/workflows/docs-site.yaml` and `.github/workflows/ci-job-claude-envoy.yaml` into their build jobs, so the packed-plugin check's row moved to the `claude-envoy` job, and it dropped the `pull_request` trigger of `.github/workflows/dispatch-unit-repeat.yaml`, whose rows' events follow.
It also added `.github/workflows/codeql.yaml#gomod-superseded`, whose cache-delete caller postdates the research and so names no research row.
Main's `e876087d` replaced browser-image.yaml with `.github/workflows/ci-image-build.yaml`, whose rows replace browser-image's, and `e68b717b` removed the paths filter and each setup-bun step of a job Bazel now runs, so their rows are gone.
Main's newer jobs carry rows of their own: the Bazel cache jobs and their superseded-entry deletes, the cache upload and sweep, the Dispatch grant backfill, and the race, memory and browser jobs split from older ones.

## Adding or changing a caller

Start with the token grant, action input default and actual pinned source, including a composite action's child steps and any inherited job token.
Add a `callers` row with the defining workflow path, job key, stable step selector, client and recorder route.
A selector uses a step id first, otherwise its unpinned uses value with an occurrence number, otherwise its name or first non-comment run line.
Give the row its effective events, shared budget owner, proof route and `file:line` evidence.
Use `proof_push` for a caller a proof branch's temporary proof workflow runs, `pull_request` for the change's own runs, or `after_merge: <reason>` when only the production route can prove it.
A `none` row needs evidence for why its current pin and inputs make no API call; a changed pin, input or runner tool cache requires checking that claim again.
Give an anonymous row the explicit anonymous label rather than inventing a per-runner allowance.

Place the recorder and the step-local client hook by the job class above, without changing the job's access.
Keep an existing Node option when adding the preload.
For a new default-token action, update `.github/scripts/api_caller_steps.py#DEFAULT_ACTIONS` after checking the pinned source.
When a workflow or step moves, migrate its rows rather than leaving aliases for the old path.
Run `bash .github/scripts/check-workflow-files.test.sh` and `bash .github/scripts/check-workflow-files.sh`.
The rule's fixtures cover the action, release and isolated inline routes, missing rows and refusals (a), (b), (c), (e), (f) and (h).
The check-upload cases refuse a missing or wrong row, an unknown mode, a check that stands in for the recorder, a path or name that differs from the upload's, an upload whose `if:` lacks the check's success or reaches it only through `||` or `!`, a step between check and upload, an unpinned or absent upload, and a check step in a helper or listener job.
The same harness reads `.github/workflows/ci-reading.yaml` itself through the router's evaluator: under `always()`, each upload runs only after its check's `success`, never after a failed, skipped, cancelled or missing one, and the read job's sixteen downloads run only for the slice results [the reading's notes](ci-reading.md#the-read-job-and-its-artifacts) name.
A tree containing `.github/actions/api-record/action.yml` must also contain `.github/api-callers.yaml`; deleting the census is a refusal, not a way to disable rule 20.
Fixtures of other rules that contain neither file remain outside that rule.
A source-check pass does not replace the row's real-run proof or turn unobserved setup into measured requests.
