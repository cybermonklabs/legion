# Recording CI's GitHub API requests

`.github/api-callers.yaml` lists the GitHub API callers and token grants that CI runs.
The census starts from `github.token`, `secrets.GITHUB_TOKEN` and the pinned actions whose inputs default to the job token, not from a search for an API hostname.
Each entry under `callers` is one row after YAML merges expand its workflow and client templates.
A row identifies the workflow file, job key and outer workflow step, including a caller inside a composite action.
It also states the client, recorder route, events, budget owner, writer context, proof route and source evidence.
A row is an inventory entry, not evidence that the recorder has already measured that caller.

## What a record contains

The recorder observes requests to `api.github.com` and `uploads.github.com`.
It writes a start before the upstream connection and a response with the same request sequence number when the response arrives, or an error when no response arrives.
A retry, page or redirect to an API host is a separate request.
All processes of one job share its sequence and job instance identity.
The job's open and close observations let the reading check counts, missing responses, the final sequence and the observation digest.
The reading joins an independent Actions job inventory, so a missing job, close or final suffix is incomplete coverage, not zero requests.

Records hold the method, normalized route without query values, timestamps and offsets, HTTP status, budget ownership and the five `x-ratelimit-*` fields.
A missing header stays null.
A GraphQL cost is recorded when available; a documented upper bound or an unknown charge remains separate from an observed cost.
No token, request body, response body, arbitrary header or private writer setting belongs in a row or a log line.
The recorder reads neither the run attempt's creation time nor the job's start time through GitHub.
The reading can fill unknown times from its independent inventory and states that source.

Authenticated calls spend the repository's shared `actions_repository` budget, not a separate allowance for each job token.
The retained anonymous compare reads use `budget_owner_kind: unknown` with `budget_owner_label: anonymous` until shared egress ownership is independently established.
They are not charged to the repository token.

## Modes and the output channel

**Log mode is Stage A.**
Every census row has `writer_context: log`.
No job gains `id-token: write` or the `provider`, `service-account` and `table` settings for recording.
Existing OIDC grants for attestations and Pages deployments are retained in the census's explicit baseline; they are not writer grants.
The two cancel jobs keep their grants and permissions unchanged, as do the credentialed release jobs and the isolated listener.

In log mode each `api-record: <canonical JSON>` line is written as its record is made to the step's output pipe.
The recorder finds the step's top-level process, the child of the nearest `Runner.Worker`, by the parent walk of `.github/scripts/gh-read.sh#_gh_read_deadline`.
It opens `/proc/<pid>/fd/1` and checks with `fstat` before every write that the descriptor is still a pipe.
A caller's command substitution, stderr file or `--stderr` option therefore does not capture the record line.
A container job cannot see that runner process, and a descriptor that is no longer a pipe or a failed write leaves that record in the journal for the post part.
The post part prints only the log-mode records the channel did not print, then the close.
Each record line, including its newline, must be fewer than 4,096 bytes and is sent in one write; a short write fails.
A longer record is never written to the pipe or printed: a small `collection_error` with reason `record_too_long`, the refused `observation_id` and its line's `bytes` takes its place.
In log mode the close lists that refused id in `unacknowledged_ids`, so the job reads incomplete.
The post part follows the same size and one-write rules; in log mode an oversized close is not written, a `close_too_long` error stands for it, and the job reads incomplete.
The channel passed its real-run proof on 2026-12-06 (run 47649752299): a call inside `$(…)` with its stderr sent to a file, a force-cancel after a known response, and a forged record line printed from a response body.
A force-cancel before the job writes its close leaves its coverage incomplete in either mode.
The isolated listener writes its own `api-inline:` observations as each call is made, with a contract close from its EXIT trap.

**Table mode is Stage B.**
It starts only after the observation table and its scoped writer identity have been deployed and the access decision permits the connection.
An eligible job then receives `id-token: write` and the three recorder inputs from the `API_RECORD_PROVIDER`, `API_RECORD_SERVICE_ACCOUNT` and `API_RECORD_TABLE` secrets.
No private setting value is checked into this public repository or read from a repository variable.
The writer sends observations through `tabledata.insertAll` as they are made and acknowledges each row only after checking the service's per-row result.
The post part prints a log copy in table mode.
A row too long for one pipe write still goes to the table and is acknowledged as any row; only its log copy is left out, with its `record_too_long` or `close_too_long` error in the copy.
Jobs whose rules forbid secrets or writer grants remain in log mode.
Stage A does not implement or authorize the Stage B grants.

## Coverage categories

- **Recorded:** an API request made after its job's recorder opens, through the client route in the census, or through the listener's inline route.

- **Runner setup before the recorder, unobserved:** runner-owned work and any request before instrumentation are not assumed to be zero.
  Checkout uses git at the current inputs, but its pinned source also has rare stale-merge telemetry on a pull-request synchronize event, before the recorder can run.
  A missing git or changed non-SHA checkout input can introduce other API paths and requires a census review.

- **Log mode:** observations are available from the job log rather than the table.
  A container job or a failed output-channel write relies on the post part and can lose its final records on force-cancel.
  Missing records or a close remain incomplete in either mode.

- **Not a GitHub request:** `none` rows retain grants that reach only ghcr.io, setup actions that make no API call at the pinned inputs, artifact-runtime reads and the fault-proxy stand-in.
  Git transport, release assets on `github.com`, cache/results services and OIDC exchanges are not requests to the two recorded API hosts.
  A `gh --version` command sends no request.

The named `temporary-log-channel-probe` exclusion applies only to `.github/workflows/api-record-proof.yaml` and its `.github/scripts/api-record-channel-*.cjs` and `.py` helpers.
Those files are the throwaway log-channel probe, deleted before the implementation completes, and are not production census rows.
No other proof workflow or script is excluded by that name.
Test files and test helpers are not production callers.
The e2e reachability walk includes only the `hosted` entries in `.github/e2e-scripts.json`, not its `local` or `elsewhere` entries.

## Job classes and routes

| Job class | Jobs | Recorder and mode |
| --- | --- | --- |
| Own commit checked out at `.` first | Covered jobs not named below | The local recorder action immediately after that checkout; log now, eligible for table later |
| Checkout recovery | `.github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds` and `.github/workflows/ci-job-dispatch-two-builds.yaml#dispatch-two-builds-same` | After their unchanged first checkout, cleanup and conditional retry; both checkouts are unobserved runner setup |
| CI cancel | `.github/workflows/ci.yaml#cancel-started` and `.github/workflows/merge-group-removed.yaml#cancel-removed-group` | The same action; log, with the cancel grants unchanged under R4 |
| Container | `.github/workflows/dispatch-browser.yaml#shard` and `.github/workflows/dispatch-browser.yaml#alone` | The same action; job start may be null and log lines may need the post part |
| Pull-request head checked out first | `.github/workflows/browser-image.yaml#build` and `.github/workflows/worker-image.yaml#build` | After the own-commit `.github` checkout, with exactly its condition, before `ci-ok-report` |
| `pull_request_target` | `.github/workflows/private-names.yaml#private-names` | The recorder from `./trusted/.github/actions/api-record`, never the candidate head's code |
| No checkout at present, outside release credential rules | `.github/workflows/docs-pages.yaml#deploy`; `.github/workflows/browser-image.yaml#attest` and `.github/workflows/worker-image.yaml#attest` | A sparse own-commit checkout of the recorder, then the action |
| Credentialed release | Release `publish` and `worker_image_release`; release-envoy-listener `release_publish`, `attest` and `merge_window_attest`; release-envoy-infra `publish` | `release-push.sh api-record-open` after checkout and `api-record-close` last; log |
| Isolated image candidate | `.github/workflows/image-candidate.yaml#listener` | Inline calls and their own close; no checkout, recorder action or changed permission |
| Release builds and listener image push/index | Jobs with only `none` rows today | No recorder until they send an API request; build restrictions still forbid writer grants |
| Not GitHub | Proof SDK offline's fault-proxy curl | No request reaches GitHub and no recorder is needed for that stand-in |

The action route supplies `matrix: ${{ toJSON(matrix) }}` and a literal `job-workflow` equal to the file defining the job.
It has no `continue-on-error` and no condition except the two image build jobs' copied checkout condition.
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
The image build jobs anchor their `uses` and `with` values instead, so attest jobs can reuse them without inheriting the builds' checkout conditions.
The CI cancel job reuses the action and inputs the same way to add its own trace environment without changing other jobs.
These forms use YAML aliases, not merge keys, which GitHub Actions does not support.
Those attest jobs check out `.github/actions/api-record/` alone, with sparse cone mode disabled.
The image-trigger check lists this Node action as non-building because it records requests and builds no image.

CodeQL and the two cancel jobs, `.github/workflows/ci.yaml#cancel-started` and `.github/workflows/merge-group-removed.yaml#cancel-removed-group`, set `API_RECORD_TRACE: '1'` on their recorder step.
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
The actions' own bundled clients (CodeQL's steps, `actions/attest`, `actions/configure-pages`, `actions/download-artifact` with a token, `dorny/paths-filter`) are proven only on real runs, by `c-records` of the plan task `proof-runs`.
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
Response status, header-arrival time and the five rate headers come from the raw header list, not a formatted trace.

Responses are written at the answer's end so a GraphQL cost can be read in memory, with a 4 MiB limit and gzip support.
The HTTP response capture does not add a `data` listener or resume the client's stream.
An interrupted answer retains any status and headers already received, with no cost; a transport failure before headers has null status and response time.
An answer the client leaves unread is recorded on normal process exit.
SIGKILL and force-cancel can still leave a start without its response, which remains incomplete coverage.
At undici request creation, only a string or Buffer body can justify the recorder's connection-free GraphQL bound.
Fetch supplies a stream, so its query's charge is unknown unless the answer supplies its actual cost.
Neither request nor response bodies are persisted.

Go reads neither `NODE_OPTIONS` nor the recorder action's step-local `API_RECORD_TRACE` switch.
The filter engine therefore admits both names in `ENV_ALLOWED`, including when it reads an action step's environment around a script's Go command.
The named `check-ci-filters.test.sh` case holds that command to its reduced closure.

Run `node --test '.github/actions/api-record/test/*.test.cjs'` for the recorder and preload checks.
The preload tests start child Node processes against a local TLS stand-in, generate its certificate with `openssl`, and trust it only in those children through `NODE_EXTRA_CA_CERTS`.
Only with `API_RECORD_TEST=1` may `API_RECORD_TEST_HOSTS` name comma-separated `host:port` stand-ins, recorded as `api.github.com`.
The test channel names its own pipe-owning process and never walks up to CI's real `Runner.Worker`.


## gh and the shared Unix-socket forwarder

The action copies `bin/gh` and saves the executable on its current `PATH` in `real-gh`.
`gh-read.sh` supplies its own real executable through `API_RECORD_REAL_GH`, so a test's stand-in stays the executable that runs.
The wrapper execs that executable unchanged before `ready` exists, for a non-`github.com` `GH_HOST`, or when an upper- or lower-case `HTTP_PROXY` or `HTTPS_PROXY` is nonempty.
Those stand-ins and proxied requests are not recorded as this job's GitHub budget.
Otherwise it runs `recorder.cjs gh -- <args>` with the action's saved Node.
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
The test job queues this harness under `api_record_gh_test`, whose gate includes the recorder, fixtures, helper and stand-in.
`gh-read.test.sh` retains its existing cases and adds recorder-enabled draft-release, forged-marker and bounded `rate_limit` cases; its gate includes the recorder too.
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

The browser artifact reader keeps its list's `--retry 3 --retry-all-errors`, `--max-time 30` and ten-second connect timeout.
Its worst case remains four 30-second attempts plus backoffs of 1, 2 and 4 seconds: 127 seconds against the existing two-minute step.
Each archive attempt reads the API's 302 with the token, then reads its Location with plain curl and no credential.
The blob read keeps `--continue-at -`, the low-speed limits and digest verification; no blob byte enters the recorder.
The two e2e compare callers use `gh_read_curl '' -- …` and remain anonymous.

The native Go adapter invokes the saved Node and `recorder.cjs start` synchronously before each API send, with its descriptor and Authorization on stdin.
After the real transport returns it invokes `response` with the status, header-arrival time and five rate fields, or `error` for a transport failure.
It never reads a body, clones a request or response, changes headers or replaces the transport's error.
Before ready, or for a non-API host, it starts no process.
The existing module is `tools/go.mod`, the module `github.com/sjawhar/legion/tools`, with its own `tools/go.work`; quality is not a separate module.

`recorder.cjs forward --listen-env API_RECORD_FORWARD_URL -- <cmd>` opens one loopback listener for that command and relays signals and standard input, output, error and exit status.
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
`bash .github/scripts/dispatch-browser-fetch-binaries.test.sh` retains its original cases and adds recorder-enabled clean, resumed and 503-then-200 reads against the server's own API/blob trace.
`node --test .github/actions/api-record/test/*.test.cjs` also drives the loopback command with real HTTP requests, two API paths and a separate unrecorded asset.
Run `go -C tools test -count=1 -run '^(TestEachRequestThroughTheTransportIsRecorded|TestTransportFailuresKeepTheirStartAndAnErrorResponse|TestNonAPIHostsAndAnUnreadyRecorderPassThrough|TestACancelledRequestReturnsWithoutWaitingForTheRecorderLock)$' ./quality/internal/apirecord` and `go -C tools test -count=1 -run '^TestEachPageReadReadsIsARequest$' ./quality/internal/busy` for the native client and pagination.
The test job's curl gate uses the existing harness pool; text-checks already runs the tools module and now also selects on its runtime recorder files.

## Research corrections retained in the census

The research's 49 endpoint groups expand to workflow-step rows, so the two row counts are not comparable.
At `dd5508d2` the API callers covered 93 job definitions: 45 with normal callers and 48 whose only caller is `ci-ok-report`.
Install-jj sends its API requests from the step `.github/actions/install-jj/action.yml#Install the worker image's jj`, by its `mise install` of the jj tool and by the `mise x` after it; the research's line citation for the install points elsewhere and does not count the `mise x`.
Browser-image's attest job can run on a pull request when its build publishes.
Setup-go is a `none` row because the enforced custom Go download base and empty token avoid the manifest API.
The tree has ten docker/login-action grants after aliases expand, not the seven in the research's first table.
Together with mirror-ci-tools, eleven grants reach only ghcr.io.
The additional login grants are release-envoy-listener's `merge_window_push`, `image_index` and `merge_window_index`, also listed in the research's pinned-action section.
The worker image release reads its token from job-level env, and its release-section call needs a row even though that step repeats no token expression.
The offline SDK probe sends no GitHub request, and both anonymous compare scripts remain caller rows.
The expanded census also includes each no-call checkout, setup-node, setup-bun, setup-go, buildx, path-context Docker build and tokenless artifact download with its pinned-source evidence.

## Adding or changing a caller

Start with the token grant, action input default and actual pinned source, including a composite action's child steps and any inherited job token.
Add a `callers` row with the defining workflow path, job key, stable step selector, client and recorder route.
A selector uses a step id first, otherwise its unpinned uses value with an occurrence number, otherwise its name or first non-comment run line.
Give the row its effective events, shared budget owner, `writer_context: log`, proof route and `file:line` evidence.
Use `proof_push` for the temporary proof workflow of the proof-runs task, `pull_request` for the change's own runs, or `after_merge: <reason>` when only the production route can prove it.
A `none` row needs evidence for why its current pin and inputs make no API call; a changed pin, input or runner tool cache requires checking that claim again.
Give an anonymous row the explicit anonymous label rather than inventing a per-runner allowance.

Place the recorder and the step-local client hook by the job class above, without changing the job's access.
Keep an existing Node option when adding the preload.
For a new default-token action, update `.github/scripts/api_caller_steps.py#DEFAULT_ACTIONS` after checking the pinned source.
When a workflow or step moves, migrate its rows rather than leaving aliases for the old path.
Run `bash .github/scripts/check-workflow-files.test.sh` and `bash .github/scripts/check-workflow-files.sh`.
The rule's fixtures cover the action, release and isolated inline routes, missing rows and each refusal from (a) through (f).
A source-check pass does not replace the row's real-run proof or turn unobserved setup into measured requests.
