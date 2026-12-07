# Each step whose network client can print a server's text, and how it is routed

A client that copies a server's reply into a job's log lets the server write workflow commands there (`\r::warning::…`, `\t::error::…`, `… ##[warning]…`).
`.github/scripts/ci-log-guard.sh` says how the runner reads the log and what a stop-commands block stops.
`.github/scripts/check-log-guard.sh` holds every step to this audit: a network client a step runs, itself or in a script it runs, goes through the guard, or `.github/log-guard-allow.tsv` names it with the reason it prints no server's text.

This audit was read again at commit `28d40f9bf56c` of INFRA-8091's stack, with the check's own reader: for each step, and each script a step runs, every command whose client is one of the check's NETWORK, and how it reaches the log.
It replaces the audit of cybermonklabs/legion#4991, which was read at `main` `e40deb10` and left 47 steps to cybermonklabs/legion#2918; no step here is left to #2918.
The rebase cleanup at `bd38e5dc` removes the deleted image-pull action and routes the shared history step and the notices cache fill described below.

108 command groups: 86 routed through the guard, and 22 that print no server's text, each on the allow list with its reason.
A group combines commands with the same step or script, client and routing; repeated commands and loop iterations count once.
The guarded `go-release-notices.sh` invocation is one routed group here; the reader does not descend into guarded scripts, so its 107 visible client groups comprise 85 routed and 22 allowed.

## What routed means

- `ci_log_guard CMD`: CMD's stdout and stderr go to stderr inside a block of their own.
- `ci_log_guard_stderr CMD`: CMD's stderr goes inside a block, and its stdout where the caller sends it (a variable, a file, or stderr).
- `{ …; } 2>&1 | ci_log_guard cat`: a whole pipeline in one block, as ci-results.yaml's reporting line runs it (`|| status=1` after it records a failure).
- gh-read.sh's `gh_wait_reset` and `gh_read`: every run's stderr goes inside a block of its own, and stdout too where the caller sent stdout to stderr; the helper's own `::warning::` and `::error::` lines stay outside every block, so each still annotates the step.
  `gh_wait_reset --stderr <file>` writes the words of the run it ends on bare to the file, so such a call is a row of the allow list that says how the file is printed.
- An inline `ci_log_guard_stderr`: a step that cannot source the library defines the same block itself (release.yaml's publish job and worker_image_release, release-envoy-listener.yaml, image-candidate.yaml, browser-image-publish.yaml, and worker-image.yaml's `contract_order` and `pins`); `.github/scripts/ci-log-guard.test.sh` drives each one.
- A Bazel step: `bazel-shards run` and every other Bazel command of a step runs inside `ci_log_guard`, so the output of every target the `shard`, `browser` and `lint` jobs run, a test's log and a repository fetch's reply among it, is text (`.github/ci-notes/ci.md`, "Every Bazel step's output is text, not workflow commands").
  The steps' own annotations, bazel-shards' `::error::` summary among them, are written to a file and printed after the block.
- ci.yaml's `&git_history`, shared by `shard`, `browser` and `lint`: both the unshallowing `git fetch` and `fetch-depth-if-shallow.sh` run under `ci_log_guard`.
  `scripts/daemon-contract-order.sh` and the step's own `::error::` remain outside those blocks.
- ci-caches.yaml's `notices` job: the `go-sdk` step captures Bazel's stdout in `goroot` while `ci_log_guard_stderr` holds stderr, and the notices-writing step runs `go-release-notices.sh` under `ci_log_guard`, including its child commands.

## The commands

`File:line` is the step's line in its workflow or action file at `28d40f9bf56c`, or the script that runs the command.
The shared history and notices rows use `bd38e5dc` with this cleanup.

| Step | File:line | Client | How |
| --- | --- | --- | --- |
| Build agent-secrets and ci-report | `actions/dispatch-results/action.yml`:58 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| Build and collect the CI cache helpers with Bazel | `actions/setup-bazel/action.yml`:321 | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| Put the Go SDK Bazel fetched on PATH | `actions/setup-bazel/action.yml`:287 | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/browser-image.sh` | docker | allow row |
| (the script) | `scripts/build-envoy-command.sh` | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/cache-superseded.sh` | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/cancel-started-act.sh` | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/cancel-started-act.sh` | git | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/cancel-started-act.sh` | gh | allow row |
| (the script) | `scripts/check-pr-text.sh` | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/check-pr-text.sh` | gh | allow row |
| (the script) | `scripts/check-pr-text.sh` | git | allow row |
| (the script) | `scripts/ci-ok-hold.sh` | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/ci-ok-hold.sh` | git | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/ci-ok-reconcile.sh` | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/ci-ok-report.sh` | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/ci-tools.sh` | curl | allow row |
| (the script) | `scripts/dispatch-worker-image.sh` | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/find-pr-payload.sh` | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/gh-read.sh` | gh | allow row |
| (the script) | `scripts/jj-pin-attestation.sh` | git | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/jj-pin-attestation.sh` | gh | allow row |
| (the script) | `scripts/large-pr-lanes.sh` | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/mirror-ci-images.sh` | crane | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/mirror-ci-images.sh` | crane | allow row |
| (the script) | `scripts/mirror-ci-images.sh` | gh | allow row |
| (the script) | `scripts/mirror-ci-tools.sh` | curl | allow row |
| (the script) | `scripts/post-check-run.sh` | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/priority-conflicts.sh` | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/priority-conflicts.sh` | git | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/release-build-legion.sh` | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/release-build-legion.sh` | go | allow row |
| (the script) | `scripts/release-push.sh` | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/release-push.sh` | git | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| (the script) | `scripts/release-push.sh` | curl | allow row |
| (the script) | `scripts/release-push.sh` | gh | allow row |
| (the script) | `scripts/release-push.sh` | npm | allow row |
| (the script) | `scripts/runner-shutdown.sh` | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| push: Push the image and check the digest the registry serves | `workflows/browser-image-publish.yaml`:62 | skopeo | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| sweep: Build bazel-sweep from main's checkout | `workflows/cache-sweep.yaml`:46 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| upload: Build bazel-cache from main's checkout | `workflows/cache-upload.yaml`:82 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| bun-cache: Install the root bun.lock and each pinned release's into the cache | `workflows/ci-caches.yaml`:476 | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| envoy: Build the listener and natsd of the envoy module | `workflows/ci-caches.yaml`:89 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| envoy-test: Build agent-secrets as cmd/cipher's tests build it | `workflows/ci-caches.yaml`:186 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| envoy-test: Build and start the test binary of every package of the envoy module, running no test | `workflows/ci-caches.yaml`:173 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| envoy-test: Build the listener and natsd of the envoy module | `workflows/ci-caches.yaml`:89 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| go-modules: Download the modules each host go and release build reads | `workflows/ci-caches.yaml`:392 | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| go-modules: Download the modules each host go and release build reads | `workflows/ci-caches.yaml`:392 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| notices: Put the Go SDK Bazel fetched on PATH, and the entry's caches in GOMODCACHE and GOCACHE | `workflows/ci-caches.yaml`:73 | bazel | routed: `ci_log_guard_stderr`, stdout captured in `goroot` |
| notices: Write every Go release archive's third-party notices and cross-build the commands | `workflows/ci-caches.yaml`:107 | go | routed: the whole `go-release-notices.sh` invocation under `ci_log_guard` |
| formal-models: Build the models command for selection | `workflows/ci-job-formal-models.yaml`:43 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| formal-models-legs: Build the models command | `workflows/ci-job-formal-models.yaml`:43 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| formal-models: select | `workflows/ci-results.yaml` | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| go-checks: checks | `workflows/ci-results.yaml` | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| go-checks: tests | `workflows/ci-results.yaml` | go | routed: the guarded group `{ …; } 2>&1 \| ci_log_guard cat` |
| browser: Fetch the git history this entry's configurations read, and read the worker image's stamp | `workflows/ci.yaml`:347 | git | routed: `ci_log_guard` for both fetch commands in `&git_history` |
| browser: Run this entry's configuration groups | `workflows/ci.yaml`:350 | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| browser-report: Count the database skips of the arm64 shards' Go tests | `workflows/ci.yaml`:770 | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| browser-report: Merge the browser targets' blob reports and read them | `workflows/ci.yaml`:739 | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| changes: Plan the required targets for this run into shard, browser and lint jobs | `workflows/ci.yaml`:166 | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| lint: Build the quality report | `workflows/ci.yaml`:612 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| lint: Fetch the git history this entry's configurations read, and read the worker image's stamp | `workflows/ci.yaml`:347 | git | routed: `ci_log_guard` for both fetch commands in `&git_history` |
| lint: Run this entry's configuration groups | `workflows/ci.yaml`:350 | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| shard: Fetch the git history this entry's configurations read, and read the worker image's stamp | `workflows/ci.yaml`:347 | git | routed: `ci_log_guard` for both fetch commands in `&git_history` |
| shard: Run this entry's configuration groups | `workflows/ci.yaml`:350 | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| shard: Start a Postgres that preloads pg_stat_statements | `workflows/ci.yaml`:317 | docker | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| analyze: Extract the Go code for CodeQL | `workflows/codeql.yaml`:103 | go | allow row |
| re-record: Build the Dispatch server | `workflows/dispatch-browser-nightly.yaml`:165 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| re-record: Install Playwright Chromium | `workflows/dispatch-browser-nightly.yaml`:174 | playwright | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| merge: Merge the legs' blob reports and read them | `workflows/dispatch-browser.yaml`:115 | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| repeat: Install zsh | `workflows/dispatch-unit-repeat.yaml`:191 | apt-get | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| build: Typecheck and build the docs site with Bazel for the caller's deploy | `workflows/docs-site.yaml`:112 | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| proof: Install this proof's packages | `workflows/e2e.yaml`:181 | apt-get | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| listener: Look for the run's archives | `workflows/image-candidate.yaml`:57 | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| listener: Push the candidate | `workflows/image-candidate.yaml`:97 | docker | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| listener: Push the candidate | `workflows/image-candidate.yaml`:97 | skopeo | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| bypass-check: Start ci.yaml when this push's head was never tested | `workflows/main-bypass-check.yaml`:82 | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| build: Build pulumi-resource-envoy-infra and envoy-infra | `workflows/release-envoy-infra.yaml`:212 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| build: Determine next version | `workflows/release-envoy-infra.yaml`:102 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| build: Unit test envoy-infra | `workflows/release-envoy-infra.yaml`:174 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| build: Vet envoy-infra, its live-test tags included | `workflows/release-envoy-infra.yaml`:169 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| build: Build envoy binary | `workflows/release-envoy-listener.yaml`:148 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| docker: Container smoke test (testcontainers) | `workflows/release-envoy-listener.yaml`:247 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| docker_push: Push the archive by its digest | `workflows/release-envoy-listener.yaml`:352 | skopeo | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| image_index: Create the image index | `workflows/release-envoy-listener.yaml`:473 | docker | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| merge_window_index: Create the image index | `workflows/release-envoy-listener.yaml`:473 | docker | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| merge_window_push: Push the archive by its digest | `workflows/release-envoy-listener.yaml`:352 | skopeo | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| release_build: Build agent-secrets binaries | `workflows/release-envoy-listener.yaml`:618 | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| release_publish: Advance latest image | `workflows/release-envoy-listener.yaml`:881 | docker | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| release_publish: Determine latest | `workflows/release-envoy-listener.yaml`:743 | docker | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| release_publish: Determine latest | `workflows/release-envoy-listener.yaml`:743 | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| release_publish: Determine latest | `workflows/release-envoy-listener.yaml`:743 | git | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| release_publish: Determine latest | `workflows/release-envoy-listener.yaml`:743 | docker | allow row |
| release_publish: Pin this release as the two-build tests' previous build | `workflows/release-envoy-listener.yaml`:1041 | curl | allow row |
| release_publish: Run the two-build job at this release, beside the release before it | `workflows/release-envoy-listener.yaml`:1089 | gh | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| publish: claude-envoy: Publish to npm | `workflows/release.yaml`:951 | npm | routed: the step's inline guard |
| publish: claude-envoy: Publish to npm | `workflows/release.yaml`:951 | npm | allow row |
| publish: codex-envoy: Publish to npm | `workflows/release.yaml`:1047 | npm | routed: the step's inline guard |
| publish: codex-envoy: Publish to npm | `workflows/release.yaml`:1047 | npm | allow row |
| publish: pi-envoy: Publish to npm | `workflows/release.yaml`:758 | npm | routed: the step's inline guard |
| publish: pi-envoy: Publish to npm | `workflows/release.yaml`:758 | npm | allow row |
| publish: pi-legion: Publish to npm | `workflows/release.yaml`:855 | npm | routed: the step's inline guard |
| publish: pi-legion: Publish to npm | `workflows/release.yaml`:855 | npm | allow row |
| worker_image_release: Tag the worker image with the legion version | `workflows/release.yaml`:1306 | docker | routed: the step's inline guard |
| build: Read the contract entries' merge order | `workflows/worker-image.yaml`:213 | git | routed: the step's inline guard |
| build: Read the pins the image shares with CI | `workflows/worker-image.yaml`:253 | go | routed: the step's inline guard |
| workflow-files: Check every workflow file with actionlint | `workflows/workflow-files.yaml`:53 | docker | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| workflow-files: Check every workflow file with actionlint | `workflows/workflow-files.yaml`:53 | docker | allow row |

An `allow row` is a command group that prints no server's text: its row of `.github/log-guard-allow.tsv` says why, for each of the 22.
Each is one of these:
- the client's reply goes to a file or a variable, and the log gets no line of it, or one line inside the step's own `::error::` line with every carriage return taken out;
- the client fetches nothing;
- the command runs only where a person runs it, or only under a Bazel target whose step prints it inside a block.

## The probes the rows rest on

- `curl -sS` and `curl -fsSL -o <file>`: with `-f`, a refused fetch writes no body, and curl prints only its own one-line error and its retry notices (#4991's probe against a server that answered with a planted body).
- A redirect's address: `ci_tools__curl_held` hands its `-w '%{redirect_url}'` to `ci_tools__redirect_target`, which keeps the scheme, host and port for an `::error::` line.
  Probed on 2026-12-07 with curl 8.14.1 against a local server whose `Location` held `\r::warning::…` in the host, the path, and a relative path: each time, curl ended the address at the carriage return (`http://h/`, `http://ok.example:81/p`, `http://127.0.0.1:<port>/rel`).
  The runner's curl was not probed.
- bun 1.4.4's `bun install` and `bunx` against a server answering 504 with a planted body printed the status code and never the body, so bun and bunx are no clients of the check; a `bunx` that runs Playwright's installer is read as `playwright`, and routed.

## What the check's reader does not see, and how each such site is held

- A command a variable names: `scripts/go-third-party-notices.sh` runs go as `"$go_cmd"`.
  Every step that runs that script runs it under `ci_log_guard` (release-envoy-infra.yaml's and release-envoy-listener.yaml's build steps, and release-build-legion.sh's build).
- A shell function that runs its arguments: the check names one, `for_target` of `.github/scripts/release-build-legion.sh` (its FUNCTION_RUNNERS), and reads the command after it.
- A program in another language: this audit did not read such programs step by step.
  The one #4991's audit named, check-ci-images.sh's read of the package (Python's urllib), runs only in a shard's Bazel target now (mirror-ci-images.sh's header), and that step prints its output inside a block.
