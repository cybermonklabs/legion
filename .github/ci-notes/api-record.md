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
The recorder finds the step's top-level process, the child of the nearest `Runner.Worker`, by the parent walk used by `gh-read.sh`'s `_gh_read_deadline`.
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
| CI cancel | `ci.yaml`'s `cancel-started` and `merge-group-removed.yaml`'s `cancel-removed-group` | The same action; log, with the cancel grants unchanged under R4 |
| Container | `dispatch-browser.yaml`'s `shard` and `alone` | The same action; job start may be null and log lines may need the post part |
| Pull-request head checked out first | `browser-image.yaml` and `worker-image.yaml`'s `build` | After the own-commit `.github` checkout, with exactly its condition, before `ci-ok-report` |
| `pull_request_target` | `private-names.yaml`'s `private-names` | The recorder from `./trusted/.github/actions/api-record`, never the candidate head's code |
| No checkout at present, outside release credential rules | `docs-pages.yaml`'s `deploy`; browser and worker image `attest` | A sparse own-commit checkout of the recorder, then the action |
| Credentialed release | Release `publish` and `worker_image_release`; release-envoy-listener `release_publish`, `attest` and `merge_window_attest`; release-envoy-infra `publish` | `release-push.sh api-record-open` after checkout and `api-record-close` last; log |
| Isolated image candidate | `image-candidate.yaml`'s `listener` | Inline calls and their own close; no checkout, recorder action or changed permission |
| Release builds and listener image push/index | Jobs with only `none` rows today | No recorder until they send an API request; build restrictions still forbid writer grants |
| Not GitHub | Proof SDK offline's fault-proxy curl | No request reaches GitHub and no recorder is needed for that stand-in |

The action route supplies `matrix: ${{ toJSON(matrix) }}` and a literal `job-workflow` equal to the file defining the job.
It has no `continue-on-error` and no condition except the two image build jobs' copied checkout condition.
A YAML alias of a file's anchored recorder step is allowed.
A Node action that makes API calls gets the preload in that step's own `NODE_OPTIONS`, preserving its other options.
The attest composite replaces `NODE_OPTIONS`, so its pinned `actions/attest` child replaces it and keeps `--max-http-header-size=32768` beside the preload.
A container Node caller is refused until its census row supplies the container's preload path, not the host workspace path.

`gh_read` and `gh_wait_reset` reach the recorder's unix-socket forwarder through `gh-read.sh`.
A direct gh wrapper may use `$RUNNER_TEMP/api-record/bin/gh` outside credentialed release jobs.
A credentialed release job invokes only `"$GITHUB_WORKSPACE/.github/scripts/release-push.sh" gh` for its direct gh commands.
Its open step sets `GH_TOKEN`, `API_RECORD_MATRIX` and the literal `API_RECORD_JOB_WORKFLOW`; its final close step uses `if: ${{ always() }}`.
The curl route is `gh_read_curl` through the socket forwarder, with `--unix-socket` and the URL scheme rewritten from `https://` to `http://`.
Curl retains its retries, backoff, `Retry-After` handling and timeout arguments, and the forwarder's upstream connect uses curl's `--connect-timeout`.
A non-API host passes through unrecorded, and a test's `-D` file counts only answered attempts.
Go uses the quality report's recording transport, and mise uses the GitHub backend's forwarded `api_url` for both install and `mise x`.

## Research corrections retained in the census

The research's 49 endpoint groups expand to workflow-step rows, so the two row counts are not comparable.
At `dd5508d2` the API callers covered 93 job definitions: 45 with normal callers and 48 whose only caller is `ci-ok-report`.
Install-jj's API install is at `action.yml` line 74 and its `mise x` at line 81, not the earlier line cited in the research.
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
For a new default-token action, update `DEFAULT_ACTIONS` in `api_caller_steps.py` after checking the pinned source.
When a workflow or step moves, migrate its rows rather than leaving aliases for the old path.
Run `bash .github/scripts/check-workflow-files.test.sh` and `bash .github/scripts/check-workflow-files.sh`.
The rule's fixtures cover the action, release and isolated inline routes, missing rows and each refusal from (a) through (f).
A source-check pass does not replace the row's real-run proof or turn unobserved setup into measured requests.
