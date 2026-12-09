# CI log routing and its audit boundaries

The guard keeps a server's reply from acting as a workflow command in the runner's log.
The guarantee is local to each helper call and its immediate consumer, not to every later use of a retained variable or file.
This audit covers reusable workflows, composite actions and their shell-script callers.

## Routes and their data contracts

| Route | Log streams | Data and status |
| --- | --- | --- |
| `ci_log_guard CMD` | Both streams go to stderr inside one stop-commands block. | The command runs only after token/open success. A normal close returns its status; a marker failure returns 1. Use only where stdout is log text. |
| `ci_log_guard_stderr CMD` | Stderr is blocked on stderr. | Stdout retains its original destination and bytes; its immediate consumer must retain it or use a guarded log route. Token/open failure prevents execution; close failure returns 1. |
| `gh_wait_reset` and `gh_read` | Saved stderr is replayed through `_gh_read_block`; stdout sent to stderr is blocked there too. | Successful data stdout, stdin, retry limits, rate-limit budgets and cleanup keep the helper's existing contract. |
| `gh_wait_reset --stderr FILE` | The final attempt's stderr stays bare in FILE, not in the log. | Its caller owns any later replay; every live replay named below is guarded or reduced to a safe first-line annotation. |
| `{ …; } 2>&1 \| ci_log_guard cat` | One merged log stream is blocked after data has been retained. | `pipefail`, existing pipeline failure handling and `tee`'s original event files remain in place. |
| Canonical executable Bash adapter | The queued program's whole log is blocked after the real library is sourced successfully. | The pool still receives a program, not a shell function; cwd, argv and the queued child's status are unchanged. |
| Verified inline template | Markers and payload share stderr in order. | Credentialed, no-checkout and selected-checkout jobs need no branch library for logging. |

Every open marker starts with `\n::stop-commands::<token>\n`.
Every close starts with a newline too.
An unterminated preceding stderr line therefore cannot swallow either marker.
Step annotations beside a guard stay outside its blocks on stderr.
The results action's `add-mask` line stays on stdout in its separate report step, after the build step's blocks have ended.

The canonical queued form is exactly:

```bash
.github/scripts/harness-pool.sh start NAME bash -c '. "$GITHUB_WORKSPACE/.github/scripts/ci-log-guard.sh" && ci_log_guard "$@"' _ CMD ARG...
```

`&&` prevents the client from running after a failed source.
The `_` occupies Bash's `$0`; every client argument remains in `"$@"`.
The checker preserves the complete outer identity and reads through its trailing argv, rather than treating an arbitrary shell body as guarded.
The inventory recognizes only that exact adapter when looking through its trailing argv.
A different body, wrong `$0` or an extra command is not the transparent form.
The harness pool itself remains unchanged: raw recorder files, cancellation behavior, timings and first-party annotations keep their original handling.

The visual runner uses the existing token/open/close primitives explicitly.
It validates the token before Docker can run, and tests the real open rather than a preliminary write.
If that open fails, stderr becomes `/dev/null` before the one Docker invocation; no client text is retried unguarded.
The shell catches PIPE for marker writes and cleanup, while `env --default-signal=PIPE` restores Docker's default.
A failed close cannot replace Docker's status.

## The exception tables

`.github/log-guard-allow.tsv` has five tab-separated fields: file, job, step, command/routing identity, reason.
A script uses `-` for job and step; a composite action uses `-` for job.
The identity is exactly what `check-log-guard.sh list` writes, including quoted argv, ordered redirections, capture consumers and pipelines.
A row for a quiet `npm view` cannot allow `npm publish`, or the same view sent to another destination.
Missing, duplicate, empty-reason and stale rows fail.

The table distinguishes these source-backed cases:

- A response is discarded or retained in a file or capture, with every live replay accounted for below.
- A command reads only local metadata, a no-requirement fixture module or a `file://` fixture repository.
- A shell harness supplies a specific fake client, or never enters the parsed live-only function.
- A client executes behind the exact queued Bash adapter, or behind a later guarded replay that the simple-command inventory cannot collapse into the command itself.
- A local actionlint or ShellCheck container runs with `--pull=never` after a guarded pull; the check's own annotations must remain commands.

Fixture reasons are tied to the current callers, not to all uses of those production scripts.
For example, the loadtest cluster harness fakes cloud and cluster clients, but its fresh chart render may run real Helm or Go.
The pinned Helm path fetches nothing.
Similarly, the deploy harnesses delegate only Compose version/config resolution to the local plugin and intercept starts, pulls and remote requests.
A new live caller invalidates those caller-bound reasons and needs a new audit even if its command words are unchanged.

The curl download exceptions discard or retain response bodies with `-o`, and status/header readers retain `-w` output before inspecting it.
`ci-tools.sh` reduces redirect diagnostics to the URL's scheme, host and port with `ci_tools__redirect_target`; `mirror-ci-tools.sh` reads one header field and removes CR.
These exceptions depend on curl's non-body diagnostic format as well as their redirections.

`.github/log-guard-unread.tsv` has three fields: source file, unresolved script word, reason.
Its rows name trusted-checkout paths and generated fixture scripts.
Their rows explain why the path is outside the source tree or which fixture construction supplies it.
They are not exemptions for the clients those scripts might run.
Generated harness-script rows name their fixture construction and the committed scripts read separately; no harness filename exempts other unresolved script words.
The private-name workflow executes main's trusted checkout, never candidate scripts.

## Live later-use audit

| Producer and retained data | Later log use and route |
| --- | --- |
| `gh-read.sh` saved stderr and stdout | `_gh_read_block` keeps raw replay on the marker stream; the rate-limit probe's first line goes through `ci_log_first_line` inside the helper's own error. Empty ordinary files print no block. |
| `cancel-started-act.sh` force-cancel `words` | Nonempty words are printed with `ci_log_guard cat`; the annotation uses `ci_log_first_line`. `report_read` removes marker lines and CR before selecting its last diagnostic line. |
| `check-pr-text.sh` API and history errors | Its six first-line error quotes use `ci_log_first_line`; API data, tag refs and git diagnostics otherwise remain in work files. |
| `release-push.sh` npm and asset-read files | Refused npm replies and `answers/read` are replayed with `ci_log_guard cat`; successful version/draft values remain captured data. The discard-only release lookups remain separate exact identities. |
| `priority-conflicts.sh` merge-group entries log | The retained log is replayed to stderr so the nested fetch blocks remain ordered with their own marker stream, rather than copied to stdout. |
| `check-go-work-sum.sh` and `check-legion-release-paths.sh` | Go and script diagnostics are retained first, then replayed through the guard after the caller's own error. Successful checksum summary output keeps its exact pre-guard text. |
| `dispatch-browser-fetch-artifact.sh` metrics, error and metadata | Attempt text and archive extraction are guarded; metadata log lines are guarded too. Error annotations use safe first-line id/size text. Artifact bytes remain in the zip file and data output directory. |
| `mirror-ci-images.sh` config version and digest | A mismatch's raw value is printed through `ci_log_guard printf`; the caller's own error quotes only `ci_log_first_line`. The initial quiet digest is retained only for equality. |
| `release.yaml` npm `read_name` | The original capture stays intact. Only the failed read is replayed, through the step's inline guard; the separate existence probes discard both streams. |
| `release.yaml` worker-image `$tagged` | A digest-form check precedes the comparison and error quote; raw registry stderr is guarded. |
| `release-envoy-listener.yaml` latest image | `image_digest` retains inspect stdout and stderr separately and guards only the refusal replay, preserving its exact successful and missing-tag outputs. Revision annotations are filtered to commit-SHA form; a remaining raw revision log uses the inline guard. |
| `ci-image-build.yaml` labels and image publication | Registry-label reads retain stdout with guarded stderr; tag and index creation use the verified inline template because the selected checkout can predate the library. |
| `worker-image.yaml` contract-order fetch | The inline guard covers fetch output; the job's own stamp error stays outside it. `check-image-trigger-paths.sh` mirrors the same new-protocol template and guarded fetch. |
| `dispatch-grant-backfill.yaml` `gh-error` | Each API failure replays the retained file through the self-contained inline guard. Render and download clients use that guard too; the job never sources candidate logging code. |
| Browser/two-build connection-count captures | The count still must be a positive whole number. Failure annotations quote `ci_log_first_line`; successful values go to `GITHUB_OUTPUT`. The read-model pin has the same error text. |
| File-store readiness and `one-collection.sh` request/server logs | The readiness script guards `weed.log` replays. The embedded collection script has a self-contained copy for its no-checkout SeaweedFS container, and guards retained request files and log tails while leaving its own error outside. |
| Local Envoy end-to-end, refill and callout acceptance | Their workflow callers guard the complete log-only scripts, including later response-file and server-log prints. These scripts emit plain PASS/FAIL/ERR text, not first-party workflow annotations. The end-to-end refusal harness is guarded too because its first-run witness runs the real acceptance driver. |
| Role-takeover smoke | The pool entry uses the exact executable adapter around the whole smoke, so retained listener health/metrics notes and helper response bodies cannot become commands in the pool's replay. |
| `packages/dispatch/web/scripts/clone-gate.ts` `said()` | `oneLine` collapses whitespace and every caller embeds the diagnostic in `annotation`, which escapes CR, LF and percent before logging it. The guarded migration reader's markers may appear as quoted diagnostic text; they are not replayed as independent runner lines. |
| `database-skips.sh`, `backend-count.sh`, `forced-order.sh` and infra `race-unit.sh` | Raw events, counts and retained logs keep their data files. Log replay is guarded after capture or `tee`; Bazel targets declare the logging library as an input. The deleted infra `natslive.sh` stays deleted. |
| `database-skips.test.sh` package-name lookup | It runs real `go list` over repository packages, not a fake client. Its workflow caller guards the whole plain-PASS/FAIL harness log, including dependency diagnostics, while leaving the test at its base text. |
| `ci-ok-reconcile.sh` check-run `external_id` | The retained marker is printed through `ci_log_guard printf`, not interpolated into a bare log line. |
| `ci-ok-hold.sh` creation time and `release-push.sh` npm error code | Own failure annotations quote `ci_log_first_line`; the raw values still drive the original date/E404 decisions. |
| `ci-results.yaml` service read-back | An inline-guarded prefetch makes an old script's bare fetch unnecessary. The selected script then runs outside a block so its own setting errors annotate CI; failed prefetch never falls through to an old bare retry. |
| `go_legs.py` producer and its xargs consumers | Raw Go stderr from both listing sites has a separate block. Producer stdout is retained to completion, including partial output on failure, before guarded xargs starts; the producer's own annotations are never inside consumer blocks. Consumer failure retains pipeline precedence. |
| `visual-run.sh` Docker output | Both client streams share the explicitly opened stderr block, or `/dev/null` when that real open fails. Token failure is closed; Docker runs once, retains its default PIPE, and its status and stack cleanup survive failed marker writes. |

This table records actual known consumers rather than excusing them under the general later-use limit.
It is not a proof of every diagnostic a downstream executable might construct from its arguments.

## Actual inline copies

The workflow/action inventory is derived from the merged tree rather than a fixed copy count.
The checker verifies every workflow/action copy it reads, and the library harness extracts and executes all of them without a fixed count.
All use the same leading-newline protocol.

| Workflow | Job | Step |
| --- | --- | --- |
| `ci-image-build.yaml` | `prepare` | Decide whether to publish |
| `ci-image-build.yaml` | `publish` | Tag and record the image this run leaves |
| `ci-results.yaml` | `go-checks` | Read the service's settings back |
| `ci-results.yaml` | `go-checks` | checks |
| `ci-results.yaml` | `go-checks` | tests |
| `ci-results.yaml` | `formal-models` | select |
| `dispatch-grant-backfill.yaml` | `render` | List the releases that lack the document |
| `dispatch-grant-backfill.yaml` | `render` | Render each release's document at its own commit |
| `dispatch-grant-backfill.yaml` | `upload` | Put each document on its release |
| `image-candidate.yaml` | `listener` | Look for the run's archives |
| `image-candidate.yaml` | `listener` | Push the candidate |
| `release-envoy-listener.yaml` | `docker_push`, `merge_window_push` | Push the archive by its digest (one definition, two uses) |
| `release-envoy-listener.yaml` | `image_index`, `merge_window_index` | Create the image index (one definition, two uses) |
| `release-envoy-listener.yaml` | `release_publish` | Determine latest |
| `release-envoy-listener.yaml` | `release_publish` | Advance latest image |
| `release-envoy-listener.yaml` | `release_publish` | Fill the cache of the earlier Dispatch builds with this release |
| `release-envoy-listener.yaml` | `release_publish` | Run the two-build job at this release, beside the release before it |
| `release.yaml` | `publish` | pi-envoy: Publish to npm |
| `release.yaml` | `publish` | pi-legion: Publish to npm |
| `release.yaml` | `publish` | claude-envoy: Publish to npm |
| `release.yaml` | `publish` | codex-envoy: Publish to npm |
| `release.yaml` | `worker_image_release` | Tag the worker image with the legion version |
| `worker-image.yaml` | `build` | Read the contract entries' merge order |

Composite actions source the repository library through their quoted `GITHUB_ACTION_PATH` path; none defines an inline copy.
`packages/envoy/internal/tests3/one-collection.sh` has one additional physical copy because it is embedded and run without a checkout inside the SeaweedFS image.
That copy uses the `local` extension shared by the runner's dash and the image's busybox sh.
`check-image-trigger-paths.sh` keeps a mirrored template as checker data, not another runtime definition.

## CI wiring and read closure

The test job queues the guard library harness beside the release-credential harness.
Their verdict is the existing "Wait for the script harnesses and judge them" step.
The checker runs in `ci-filters` and `workflow-files`.
`workflow-files` keeps all `.github`, `bazel` and `.dispatch` inputs and shell scripts at every depth with non-cone checkout patterns.
The `check_log_guard` Bazel target declares the full tree; `ci_log_guard_test` declares the kept behavior cases and their workflow/action inputs.
The release-credential harness includes `shell_pairs.py`, and kept harnesses and job-step targets declare the logging library they source.
Lint's release-credential check is ungated and already has a full checkout, so it needs no separate lint read gate.

The workflow shape rules remove output guard wrappers while retaining their original command, pipeline and permitted `|| status=1` suffix.
The reporting forms and browser cache-fill comparisons still apply in `ci_workflow_rules.py`.
The reporter-action harness supplies an absolute action directory after removing an inherited `GITHUB_ACTION_PATH`; it checks the commands actually run rather than a `buildLines` source equality.
The kept release and credential-check fixtures keep the library beside the script.
The Python CI selector and expansion engine, their gate files and the owned checker self-tests stay deleted.
Native fallback jobs retain their complete commands; modelled jobs use main's existing Bazel targets.

## Limits and measurements

The checker does not establish safety for arbitrary later printing of retained values/files, downstream programs' own diagnostics, unresolved dynamic bindings, inherited or dynamic tracing, cross-file command shadowing, non-shell programs, unread non-`.sh` repository programs or clients under unnamed wrappers.
Literal xtrace with a stderr-only helper is refused.
Protected guard/helper names must be their library definitions or the verified inline template.
A repository executable named `env` or `time` is not a trusted system runner.
`harness-pool start` and `gotestsum --raw-command --` are traversed as runners, not ignored.

The shared reader's exact-array cap is 32 alternatives.
shell_commands.py records the cap's corpus and adversarial measurements.
Above the cap it conservatively collects every possible value instead of enumerating exponentially many lists.


Changing `ci-image-build.yaml` changes the recipe that `ci_images.recipe_sha256` hashes with each image's Dockerfile and context.
The image package check compares that source hash with the published image's recipe label.
Publication and the matching `.github/ci-images.yaml` built-row digest/tag update must occur before that package check can pass for the changed recipe.
