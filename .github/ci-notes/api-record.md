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
No token, request body, response body or arbitrary header belongs in a row or a log line.
The recorder reads neither the run attempt's creation time nor the job's start time through GitHub.
The reading can fill unknown times from its independent inventory and states that source.

Authenticated calls spend the repository's shared `actions_repository` budget, not a separate allowance for each job token.
The retained anonymous compare reads use `budget_owner_kind: unknown` with `budget_owner_label: anonymous` until shared egress ownership is independently established.
They are not charged to the repository token.

## The job log, the only transport

The owner declined a table and every other store outside GitHub, so each job writes its records to its own job log, as they are made, and the reading reads them back from GitHub.
The recorder action takes only `matrix`, `job-workflow` and `github-token`; it has no uploader, settings input, secret or identity grant, and no job gains `id-token: write` for it.
The census does not freeze OIDC grants or add a permission gate; existing CI security checks still apply.
The two cancel jobs keep their grants and permissions unchanged, as do the credentialed release jobs and the isolated listener.

Each `api-record: <canonical JSON>` line is written as its record is made to the runner's pipe for the step's output.
The recorder finds the step's top-level process, the child of the nearest `Runner.Worker`, by the parent walk of `.github/scripts/gh-read.sh#_gh_read_deadline`.
A container job's steps cannot see `Runner.Worker`: the runner starts each step's process from outside the container's PID namespace, so inside it that process's parent pid reads 0.
Where no `Runner.Worker` is a parent, the walk takes that process as the step's top-level process, never PID 1, the container's own init.
The walk reads only `/proc/<pid>/stat`, never an argv or an environment.
The container route waits on its real-run probe, `.github/workflows/api-record-container-probe.yaml`; until that probe holds, a container job's records are not claimed to reach the log as they are made.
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
A close never excuses an earlier failed write.
Printing a job's records only at its end is a normal route only where INFRA-8063 has approved that departure for the job.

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

The named `temporary-api-record-proofs` exclusion applies only to the two proof workflows, `.github/workflows/api-record-container-probe.yaml` and `.github/workflows/api-record-proof.yaml`, and to their `.github/scripts/api-record-proof*` helpers, composite action and Go caller.
Those files are the temporary real-run proofs, deleted before the implementation completes, and are not production census rows.
No other proof workflow or script is excluded by that name.
Test files and test helpers are not production callers.
The e2e reachability walk includes only the `hosted` entries in `.github/e2e-scripts.json`, not its `local` or `elsewhere` entries.

## Job classes and routes

| Job class | Jobs | Recorder |
| --- | --- | --- |
| Own commit checked out at `.` first | Covered jobs not named below | The local recorder action immediately after that checkout |
| Checkout recovery | None: the two two-build jobs that retried their checkout went with their job workflow, which this layout replaced with Bazel targets | `.github/scripts/api_caller_steps.py#recorder_after_checkout` still admits their exact recovery sequence, until their rows leave the census |
| CI cancel | `.github/workflows/ci.yaml#cancel-started` and `.github/workflows/merge-group-removed.yaml#cancel-removed-group` | The same action, with the cancel grants unchanged under R4 |
| Container | None: the browser suite's container shard and alone jobs went with the jobs this layout replaced; `.github/workflows/dispatch-browser.yaml#shard` runs on the host | The same action; the channel's container route, its real-run probe pending; no anchor, null offsets and a null job start |
| Pull-request head checked out first | `.github/workflows/worker-image.yaml#build`, which checks out `BUILT_SHA` first | Not yet placed: the census refuses its recorder after that checkout, and admits a copied checkout condition only in `.github/workflows/browser-image.yaml#build`, which now checks out its own commit first |
| `pull_request_target` | `.github/workflows/private-names.yaml#private-names` | The recorder from `./trusted/.github/actions/api-record`, never the candidate head's code |
| No checkout at present, outside release credential rules | `.github/workflows/docs-pages.yaml#deploy` and `.github/workflows/worker-image.yaml#attest` | A sparse own-commit checkout of the recorder, then the action |
| Credentialed release | Release `publish` and `worker_image_release`; release-envoy-listener `release_publish`, `attest` and `merge_window_attest`; release-envoy-infra `publish` | `release-push.sh api-record-open` after checkout and `api-record-close` last |
| Isolated image candidate | `.github/workflows/image-candidate.yaml#listener` | Inline calls and their own close; no checkout, recorder action or changed permission |
| Release builds and listener image push/index | Jobs with only `none` rows today | No recorder until they send an API request; build restrictions still forbid new grants |
| Not GitHub | The offline SDK proof's fault-proxy curl, `.github/ci/jobs/proof-sdk-offline.test.sh` | No request reaches GitHub and no recorder is needed for that stand-in |

Browser-image's attest job moved to `.github/workflows/browser-image-publish.yaml#attest`, which still runs the provenance composite and records no request.
`.github/scripts/check-release-credentials.sh` reads that file, so its credentialed attest job takes the release route, not the action.

The action route supplies `matrix: ${{ toJSON(matrix) }}` and a literal `job-workflow` equal to the file defining the job.
It has no `continue-on-error`; checkout and recorder are unconditional, and the census admits a copied checkout condition only in `.github/workflows/browser-image.yaml#build`.
A local action whose checkout a condition skipped has no `action.yml` to load, so a recorder step that ran then would fail its job.
The job `.github/workflows/ci-caches.yaml#refill-superseded` therefore keeps its existing sparse checkout but runs it unconditionally before the unconditional recorder; the two other fill-delete jobs that did the same went with the fills they deleted for.
Each delete/caller step keeps its original condition: a leg with no replacement still makes no delete call, but writes its open and zero-request close.
The extra checkout is instrumentation/setup overhead, explicitly unobserved before the recorder, not zero traffic.
The census refuses a guarded checkout or recorder outside that image exception, including a matching pair that would omit zero-call jobs from coverage.
A checkout whose `ref` is `${{ env.<name> }}` counts as the run's own commit only where the step's, job's or workflow's `env` sets that name to `${{ github.sha }}`.
`.github/workflows/worker-image.yaml#build` checks out `BUILT_SHA` first, which its job sets to the pull request's head where there is one, so that checkout is not the run's own commit and the census refuses the recorder step that follows it until the job's recorder moves after its own-commit checkout.
A YAML alias of a file's anchored recorder step is allowed.
A Node action that makes API calls gets the preload in that step's own `NODE_OPTIONS`, preserving its other options.
The attest composite replaces `NODE_OPTIONS`, so its pinned `actions/attest` child replaces it and keeps `--max-http-header-size=32768` beside the preload.
A container Node caller is refused until its census row supplies the container's preload path, not the host workspace path.

CodeQL's init, analyze and four SARIF upload steps also load `.github/scripts/api-trace-preload.cjs` through its absolute workspace path beside the recorder preload.
That Node trace is independent of the recorder and records no body.
The CodeQL recorder step sets `API_RECORD_TRACE: '1'`, so its post part prints `$RUNNER_TEMP/api-trace.tsv` after its close, including action-post requests.
The pull request's existing CodeQL run can then compare the bundled clients' requests without another job or pipeline.
This proof uses neither `GH_DEBUG` nor an extra upload.

Each workflow defines the recorder's action and inputs once, with `github-token: ${{ github.token }}`.
Jobs that share the whole step use `*api-record`; matrix expressions are evaluated for the job using the alias.
`.github/workflows/worker-image.yaml` anchors its build's `uses` and `with` values instead, so its attest job reuses them without a build step's checkout condition.
The CI cancel job reuses the action and inputs the same way to add its own trace environment without changing other jobs.
CodeQL's `gomod-superseded` job, which reused the analyze job's action and inputs the same way, went with the Go module cache it deleted entries of.
These forms use YAML aliases, not merge keys, which GitHub Actions does not support.
That attest job checks out `.github/actions/api-record/` alone, with sparse cone mode disabled.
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
The browser suite's artifact fallbacks, which passed `STEP_TIMEOUT_MINUTES: '2'` to this helper, went with the browser jobs this layout replaced with Bazel targets.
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
The actions' own bundled clients (CodeQL's steps, `actions/attest`, `actions/configure-pages`, `actions/download-artifact` with a token) are proven only on real runs, by `c-records` of the plan task `proof-runs`.
`undici:request:create` writes the start synchronously before undici queues the request.
Node publishes `http.client.request.created` at the constructor's end, before attaching the request's socket on the next tick.
The preload uses that event to install a one-call hook on that request's `_send`, the common path of `write`, `end` and `flushHeaders`.
The hook writes the start synchronously before Node sends or queues any bytes, on a new connection and a reused keep-alive socket alike.
It reads the final Authorization header then, including a header the caller set after construction, and removes itself before forwarding the original receiver, arguments and return value.
An `Expect: 100-continue` head already queued by the constructor is recorded at `created`, before the socket can flush that queue.
Array-form headers are read from the stored head because `getHeader` does not expose them.
The later `http.client.request.start` event does not allocate another sequence for a request already started.
The keep-alive boundary test holds and releases the recorder's sequence lock while a child sends on a reused connection.
An independent TCP relay sees no client bytes while the start is blocked, and the TLS stand-in reads the start from the journal when the request arrives.
The same test fails when the pre-send hook is removed and recording waits for `http.client.request.start`.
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
The path-filter engine that admitted both names in its allowed environment went with the path filters; no check of this layout reads a step's environment for them.

Run `node --test '.github/actions/api-record/test/*.test.cjs'` for the recorder and preload checks.
The preload tests start child Node processes against a local TLS stand-in, generate its certificate with `openssl`, and trust it only in those children through `NODE_EXTRA_CA_CERTS`.
Only with `API_RECORD_TEST=1` may `API_RECORD_TEST_HOSTS` name comma-separated `host:port` stand-ins, recorded as `api.github.com`.
The test channel names its own pipe-owning process and never walks up to CI's real `Runner.Worker`.


## gh and the shared Unix-socket forwarder

The action copies `bin/gh` and saves the executable on its current `PATH` in `real-gh`.
`gh-read.sh` supplies its own real executable through `API_RECORD_REAL_GH`, so a test's stand-in stays the executable that runs.
The wrapper execs that executable unchanged before `ready` exists, for a non-`github.com` `GH_HOST`, or when an upper- or lower-case `HTTP_PROXY` or `HTTPS_PROXY` is nonempty.
Those stand-ins and proxied requests are not recorded as this job's GitHub budget.
Otherwise it runs `cli.cjs gh -- <args>` with the action's saved Node.
`cli.cjs` explicitly calls the recorder module, even when an inherited `NODE_OPTIONS` preload has already cached that module.
The same entry point serves Go observers, curl and mise; it does not remove or rewrite the real client's `NODE_OPTIONS`.
The helper's free `GET /rate_limit` probe takes this route too, still bounded by `timeout 30`.

Each gh command gets a mode-0700 directory containing its socket, a one-line `http_unix_socket` config and a mode-0600 copy of the caller's `hosts.yml`, when present.
The config source is `GH_CONFIG_DIR`, then `XDG_CONFIG_HOME/gh`, then `~/.config/gh`.
The real gh inherits its arguments and standard input, output and error; only its config directory and `GH_TELEMETRY=false` change.
TERM, INT and HUP reach the child.
After gh exits, the forwarder drains connections for at most five seconds, removes the directory and returns gh's status, or 128 plus its signal.
A listen failure writes a `forward_listen_failed` collection error and runs gh with its original configuration.

`forwardSocket(recorder, { listen, client, connectTimeoutMs, apiHost })` is the one forwarder reused by socket clients and the mise command.
`listen` is a Unix socket path, or `{host: '127.0.0.1', port: 0}` for a command-local loopback listener.
It returns `{close, address}`; `close` retains its five-second drain default.
Only the mise listener sets `apiHost: 'api.github.com'`, replacing its loopback Host before connecting and recording.
Its connect timeout defaults to 300 seconds and covers TLS setup.
It records the request head before connecting upstream, forces `Connection: close`, skips informational response heads and timestamps the final response head.
Only the two API hosts consume a request number; other hosts are relayed without observations.
A TLS hello sent directly to the socket is refused with `forward_tls_refused`, and a malformed head or one above 64 KiB with `forward_head_refused`, each without a start.
It reads GraphQL request and answer bytes only in memory for the existing bound and cost rules, including chunk framing and gzip answers.
`API_RECORD_TEST_UPSTREAM=<host:port>` selects a plain local upstream with the original Host only under `API_RECORD_TEST=1`.
`API_RECORD_TEST_UPSTREAM_TLS=1` makes that test upstream use real TLS instead, so an independent silent server can prove curl's connect timeout covers TLS setup.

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
`.github/scripts/BUILD.bazel#api_record_gh_test` runs this harness with the pinned Node, the recorder, its fixtures, the proof helpers and the stand-in in its data.
`gh-read.test.sh` retains its existing cases and adds recorder-enabled draft-release, forged-marker and bounded `rate_limit` cases; `.github/scripts/BUILD.bazel#gh_read_test` holds the recorder in its data too.
Tests use isolated job directories and disable the real runner output channel.
The Actions run at the final tested head remains the evidence for the runner's gh; a local run on gh 2.98.0 cannot replace it.

## curl, native Go and mise clients

`gh_read_curl <header file> -- <curl arguments> <URL>` adds `-H @<header file>`; an empty file name adds no credential.
Without `$RUNNER_TEMP/api-record/ready` it runs curl alone.
An API URL uses the shared Unix-socket forwarder with `https://` rewritten to `http://`, retaining curl's own arguments and retry loop.
The upstream connect uses curl's `--connect-timeout`, including TLS setup.
Refused, reset and timed-out connects produce a start and a null-status error response for every attempt.
The forwarder gives curl an empty reply for these failures, so a caller with `--retry` must also use `--retry-all-errors`.
`--location` and `-L` are refused before any request, because a followed HTTPS redirect would start TLS on the plain socket.
Non-API hosts pass through curl unchanged with no observation.

The browser suite's artifact reader, whose list and archive reads took this route with their own retries and step limits, went with the browser jobs that ran it.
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
The existing module is `tools/go.mod`, the module `github.com/sjawhar/legion/tools`, with its own `tools/go.work`; quality is not a separate module.

`cli.cjs forward --listen-env API_RECORD_FORWARD_URL -- <cmd>` opens one loopback listener for that command and relays signals and standard input, output, error and exit status.
The jj step's own `env:` holds `MISE_GITHUB_TOKEN` and the template `MISE_URL_REPLACEMENTS='{"https://api.github.com":"${API_RECORD_FORWARD_URL}"}'`.
The forward command expands that one template using its runtime URL only in the child environment, never in job env or `$GITHUB_ENV`.
Both `mise install "$jj_tool"` and `mise x "$jj_tool" -- …` take this route.
Without ready the template is removed for the child, so mise uses its normal URLs.
`JJ_TOOL`, the default `api_url`, the job token, attestation verification and `ci_tools_verify` stay unchanged.
Only `https://api.github.com` is replaced; assets on other hosts go directly to those hosts.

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
The browser artifact reader's harness, with its recorder-enabled clean, resumed and 503-then-200 reads, went with that reader.
`node --test .github/actions/api-record/test/*.test.cjs` also drives the loopback command with real HTTP requests, two API paths and a separate unrecorded asset.
Run `go -C tools test -count=1 -run '^(TestEachRequestThroughTheTransportIsRecorded|TestTransportFailuresKeepTheirStartAndAnErrorResponse|TestNonAPIHostsAndAnUnreadyRecorderPassThrough|TestACancelledRequestReturnsWithoutWaitingForTheRecorderLock|TestTheTransportsOwnClockReadingsAreMappedThroughTheJobsAnchor|TestWithNoAnchorTheResponseTimeIsTheHeadersArrivalAndOffsetsStayNull)$' ./internal/apirecord` and `go -C tools test -count=1 -run '^TestEachPageReadReadsIsARequest$' ./quality/internal/busy` for the native client, its clock readings and pagination.
The transport is `tools/internal/apirecord`, so every program of the tools module can use it; the quality report is its first user.
`TestHTTP1ReusedConnectionReplayRecordsEachWireAttempt` and `TestHTTP2RefusedStreamReplayRecordsEachWireAttempt` compare two caller write witnesses with two independent peer requests, and require each start before the peer receives its attempt.
Their first attempts fail without answers, so the first terminal record must retain an unknown charge.
The temporary Go proof likewise counts composed `httptrace.WroteHeaders` events, not calls around `RoundTrip`.
`.github/scripts/BUILD.bazel#api_record_curl_test` runs the curl harness with the pinned Node, and the Go tests of `tools/internal/apirecord/BUILD.bazel` and `tools/quality/internal/busy/BUILD.bazel` hold the recorder in their data and the pinned Node on their PATH.

## Temporary real-run proofs

`.github/workflows/api-record-proof.yaml` runs only when a push to `legion/INFRA-8193` changes that workflow.
Its helpers, `.github/scripts/api-record-proof*`, the local proof composite and `tools/quality/cmd/apirecord-proof` use the production recorder.
They retain the gh, pagination, GraphQL, curl, native Go, anonymous, synthetic-credential, safe event-form, JavaScript, composite, arm64, sparse Pages, mise and release-push cases.
At the start of the safe-forms job, after its recorder and trace open, `draft-target` snapshots the full SHA returned for `commits/main`.
The owned scratch draft uses that already-main commit, never the implementation branch's head; it stays unpublished and creates no tag.
Create, upload, view, section edit and delete still use their real gh/release-push client paths, with no new scope, secret or credential.
A draft has no tag, so GitHub answers 404 on the tags route for it.
After the create, one `gh release view --json databaseId,isDraft,targetCommitish,body` reads the draft: gh finds it through its GraphQL `RepositoryReleaseByTag` lookup and reads it by id, as `gh release delete` does.
The proof takes the release id from `databaseId` and requires `isDraft` and the snapshotted main commit as `targetCommitish`.
Host run 47700877337 read the id from the tags route instead, which answered 404 four times; its draft step failed, and `gh release delete` still deleted the draft by id with 204.
`bash .github/scripts/api-record-gh.test.sh` runs the draft case with the runner's plain gh against a stand-in that keeps the draft as GitHub does.
The proof prints the non-secret release id and requires the independent tap's unique HTTP 204 deletion answer for that id.
The superseded host run's draft creation answered 403 despite effective Contents/Actions/Checks write grants; the cause is not proven, and that run is not a pass.
The concurrency case sends 200 calls beside an unfinished plain-output writer; the size case sends a near-PIPE_BUF record and refuses an oversized one.
The body-forgery case prints a returned forged record under the job's own identity with its copied open summary cleared.
The masked-value case masks an invented step-key value: the stored record lines must no longer match the close digest, and the reader must mark that job invalid or incomplete.
The release-push job is the sole attestation proof job and keeps the scopes actions/attest needs; none serves a record writer.
The host force-cancel job depends on every other job and runs last, with a known response and an unanswered request before it cancels only its own run.
Its direct recorder-gh calls use `API_TRACE_ECHO=events`, scoped to the tap and removed from the real gh child's environment.
Events mode echoes everything mode 1 echoes, plus an early `api-trace-start: ` head witness.
Mode 0 remains silent, mode 1 still echoes only terminal TSV rows, and the terminal TSV file is unchanged.
The tap writes the early line synchronously after parsing a complete request head and before forwarding its completing bytes upstream.
The witness uses the existing 13-column TSV order, with response time, status and rate fields empty and the note `request_start` followed by any head diagnostic.
It contains only the observed request time, kind, host, method, query-free path and note, never a body byte, header value or credential.
The existing `awaitStart` producer-journal gate remains the condition for sending the cancel, not a substitute for the independent witness.

`.github/workflows/api-record-container-probe.yaml` is a separate push-only, own-path-only run on that branch.
Push its trigger file separately only after the host proof has ended, so the two proofs never run together and its self-cancel cannot skip the host case.
It uses the public image and options that the browser suite's container jobs ran with before this layout replaced them.
The image's declared tools include Node and curl, not gh; the probe uses the production `gh_read_curl` helper without installing a client.
Its two jobs exercise command-substituted curl with redirected stderr, an echoed forged body line, and a known response followed by an own-run-only force-cancel.
Every container probe `run:` step explicitly selects `shell: bash`, including the Node acknowledgement step.
The process diagnostic prints only pid, ppid, comm and fd type.
The parent reads the real logs with the final reader, reports a failed container case to INFRA-8063 and does not infer permission for end-of-job-only output.
No live outcome of these new workflows is claimed here.

After each run, `.github/scripts/api-record-proof-read.sh <absolute reader path> <reader options>` invokes that exact reader with `--api-logs --api-inventory all`.
It prints the candidate's SHA-256 and leaves inventory, run-attempt archive reads, per-job fallback, identity, pacing, log validation and coverage verdicts to the reader.
Independent head-only traces are read from the trace step's own archive member, not from a combined job log that a previous caller could forge.
For the host force-cancel job, collect its own known-response and held-request step files from that same archive instead, since cancellation can skip terminal trace printing.
Run `node .github/scripts/api-record-proof.cjs cancel-trace <known-response-step-file> <held-request-step-file>` to compare those files' independent tap evidence with their recorder rows.
Each file, and each `##[group]Run` step of a file, is one source stream, and each matched witness prints its file and line.
Within one stream, the comparison joins an `api-trace-start:` witness and its terminal row by request time, kind, host, method and path, counting one request.
It never joins lines of two streams, so equal times and paths in two streams stay two requests.
Where one stream holds more than one head or terminal row of one such request beside a line of the other kind, no pair is unique: it prints UNKNOWN, counts each line as a request of its own and fails.
It accepts the tap's unchanged bare terminal stderr echo and trusted `api-trace: ` terminal lines.
An early witness without a terminal row still counts one client attempt, with response and charge unknown.
A terminal row without an early witness still counts one request.
A recorder start with neither kind of independent evidence fails the comparison; an independent request without a recorder start fails too.
The comparison does not create a response or a close, and it does not replace the final reader's required incomplete verdict for the cancelled job.
`bash .github/scripts/api-trace-tap.test.sh` checks a real unfinished-body head whose early witness is captured before SIGKILL and whose terminal row is never written.
`bash .github/scripts/api-record-gh.test.sh` holds a real plain-gh POST's input open through `bin/gh` with `API_TRACE_ECHO=events`, and requires its early witness on stderr before any answer or close.
It then sends the body and requires exactly one matching terminal echo with the stand-in's status and rate headers, gh's own output and status, and no credential, query or body in the trace.
Its temporary case, removed with the helper, runs `api-record-proof.cjs cancel` after one known answer, under a caller in mode 1.
The held POST and the force-cancel child keep events mode: the held head precedes the cancel, the force-cancel head precedes its terminal echo, and the helper stays alive until the case ends its process group.
`cancel-trace` then matches that case's three record starts to its own step logs' independent requests.
The tap tests retain the mode-0/1 cases and reject forged start-prefix lines in request and response bodies.
`node --test .github/scripts/api-record-proof.test.cjs` checks joined, early-only, terminal-only, missing-evidence, cross-stream and same-stream ambiguous comparisons.
A named diagnostic reading kept under 20% of that identity's primary limit can satisfy this child's `c-reading` under Verification v10.
The parent's final budget check requires the separate reader App; a diagnostic does not satisfy that check.
The existing PR workflows supply CodeQL and ordinary container observations; no duplicate security workflow is added.
Production deployment, publication, the two cancel callers and the seven-day interval remain live acceptance surfaces.

From the proof head, `.github/scripts/api-record-proof-clock.py --controls <raw log lines>` checks the exact integer mapping and null-clock jobs without deciding coverage.
It prints all seven anchor fields, each step/client path using the anchor and every discrepancy; process ids are not record fields.
Supply `--recorder-commit <commit> --reader <candidate.py> --reader-version <version>` to print those source identities beside the workflow revisions in the records.
The proof's `clock-source` step supplies the runner's clocksource and `clock_getres(CLOCK_MONOTONIC)` evidence.
The clock script must reject its three faulty copies: fresh event `Date.now()` values, conflicting process anchors and response offsets recomputed from UTC.
Its `--self-test` checks exact readings and negative flooring locally, not runner clock accuracy.

Both workflows and their named helpers are temporary and add no scheduled daily runs.
Only a push changing the corresponding workflow starts a proof run; the parent starts them one at a time, records actual costs and outcomes, and removes these files before the cleaned implementation head.

## Research corrections retained in the census

The research's 49 endpoint groups expand to workflow-step rows, so the two row counts are not comparable.
At `dd5508d2` the API callers covered 93 job definitions: 45 with normal callers and 48 whose only caller is `ci-ok-report`.
Install-jj sends its API requests from the step `.github/actions/install-jj/action.yml#Install the worker image's jj`, by its `mise install` of the jj tool and by the `mise x` after it; the research's line citation for the install points elsewhere and does not count the `mise x`.
Browser-image's attest job could run on a pull request when its build published; it is now `.github/workflows/browser-image-publish.yaml#attest`, which runs on a push to main alone.
Setup-go is a `none` row because the enforced custom Go download base and empty token avoid the manifest API.
The tree has ten docker/login-action grants after aliases expand, not the seven in the research's first table.
Together with mirror-ci-tools, eleven grants reach only ghcr.io.
The additional login grants are release-envoy-listener's `merge_window_push`, `image_index` and `merge_window_index`, also listed in the research's pinned-action section.
The worker image release reads its token from job-level env, and its release-section call needs a row even though that step repeats no token expression.
The offline SDK probe sends no GitHub request, and both anonymous compare scripts remain caller rows.
The expanded census also includes each no-call checkout, setup-node, setup-bun, setup-go, buildx, path-context Docker build and tokenless artifact download with its pinned-source evidence.
Main's `1b5ea0a0` moved `.github/workflows/worker-image.yaml#build` from pull requests to merge groups, and its rows' events follow.
It also added e2e.yaml's head-worker-image job, whose dispatch caller postdated the research and named no research row; that job is gone from this layout.
Main's `8e961beb` moved airlock-lean's steps into the formal-models job workflow and folded the private-name jobs of docs-site.yaml and the claude-envoy job workflow into their build jobs, and it dropped the `pull_request` trigger of `.github/workflows/dispatch-unit-repeat.yaml`, whose rows' events follow.
The job workflows went with this layout's Bazel targets, and `.github/workflows/docs-site.yaml#private-names` is again a job of its own.
CodeQL's gomod-superseded job, whose cache-delete caller postdated the research, went with the Go module cache it deleted from.

## Adding or changing a caller

Start with the token grant, action input default and actual pinned source, including a composite action's child steps and any inherited job token.
Add a `callers` row with the defining workflow path, job key, stable step selector, client and recorder route.
A selector uses a step id first, otherwise its unpinned uses value with an occurrence number, otherwise its name or first non-comment run line.
Give the row its effective events, shared budget owner, proof route and `file:line` evidence.
Use `proof_push` for the temporary proof workflow of the proof-runs task, `pull_request` for the change's own runs, or `after_merge: <reason>` when only the production route can prove it.
A `none` row needs evidence for why its current pin and inputs make no API call; a changed pin, input or runner tool cache requires checking that claim again.
Give an anonymous row the explicit anonymous label rather than inventing a per-runner allowance.

Place the recorder and the step-local client hook by the job class above, without changing the job's access.
Keep an existing Node option when adding the preload.
For a new default-token action, update `.github/scripts/api_caller_steps.py#DEFAULT_ACTIONS` after checking the pinned source.
When a workflow or step moves, migrate its rows rather than leaving aliases for the old path.
Run `bash .github/scripts/check-workflow-files.test.sh` and `bash .github/scripts/check-workflow-files.sh`.
The rule's fixtures cover the action, release and isolated inline routes, missing rows and refusals (a), (b), (c), (e) and (f).
A source-check pass does not replace the row's real-run proof or turn unobserved setup into measured requests.
