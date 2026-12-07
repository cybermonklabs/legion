# Each step whose network client can print a server's text, and how it is routed

A client that copies a server's reply into a job's log lets the server write workflow commands there (`\r::warning::…`, `\t::error::…`, `… ##[warning]…`).
`.github/scripts/ci-log-guard.sh` says how the runner reads the log and what a stop-commands block stops.
`.github/scripts/check-log-guard.sh` holds every step to this audit: a network client a step runs, itself or in a script it runs, goes through the guard, or `.github/log-guard-allow.tsv` names it with the reason it prints no server's text.

This audit was read again at the tip of INFRA-8091's stack, with the check's own reader: for each step, and each script a step runs, every command whose client is one of the check's NETWORK, and how it reaches the log.
It replaces the audit of cybermonklabs/legion#4991, which was read at `main` `e40deb10` and left 47 steps to cybermonklabs/legion#2918; no step here is left to #2918.

109 command groups: 86 routed through the guard, and 23 that print no server's text, each on the allow list with its reason.
Of the 86, 45 run under `ci_log_guard` or `ci_log_guard_stderr`, 17 under gh-read.sh's helpers, 23 under a step's inline guard and 1 in the guarded pipeline group.
A group combines commands with the same file, job, step (or script), client and routing; repeated commands and loop iterations count once.
The reader does not descend into a script a step or a script runs under the guard, so such a script's commands are in its caller's group and no row of their own.

## What routed means

- `ci_log_guard CMD`: CMD's stdout and stderr go to stderr inside a block of their own.
- `ci_log_guard_stderr CMD`: CMD's stderr goes inside a block, and its stdout where the caller sends it (a variable, a file, or stderr).
- `{ …; } 2>&1 | ci_log_guard cat`: a whole pipeline in one block, as ci-results.yaml's reporting line runs it (`|| status=1` after it records a failure).
- gh-read.sh's `gh_wait_reset` and `gh_read`: every run's stderr goes inside a block of its own, and stdout too where the caller sent stdout to stderr; the helper's own `::warning::` and `::error::` lines stay outside every block, so each still annotates the step.
  `gh_wait_reset --stderr <file>` writes the words of the run it ends on bare to the file, so such a call is a row of the allow list that says how the file is printed.
- An inline `ci_log_guard_stderr`: a step that cannot source the library defines the same block itself (release.yaml's publish job and worker_image_release, release-envoy-listener.yaml, image-candidate.yaml, browser-image-publish.yaml, worker-image.yaml's `contract_order` and `pins`, and ci-results.yaml's steps, three of which define `ci_log_guard` over it); `.github/scripts/ci-log-guard.test.sh` drives each one.
- A Bazel step: `bazel-shards run` and every other Bazel command of a step runs inside `ci_log_guard`, so the output of every target the `shard`, `browser` and `lint` jobs run, a test's log and a repository fetch's reply among it, is text (`.github/ci-notes/ci.md`, "Every Bazel step's output is text, not workflow commands").
  The steps' own annotations, bazel-shards' `::error::` summary among them, are written to a file and printed after the block.
- ci.yaml's `&git_history`, shared by `shard`, `browser` and `lint`: both the unshallowing `git fetch` and `fetch-depth-if-shallow.sh` run under `ci_log_guard`.
  `scripts/daemon-contract-order.sh` and the step's own `::error::` remain outside those blocks.
- A script whose own `::error::` lines must stay annotations guards its network commands itself, and its steps run it bare: `edited-migrations-base.sh` and `postgres-service-settings.sh` their fetches, `check-go-work-sum.sh` the output of its go commands, which it prints after its own `::error::` line, and `go-release-notices.sh` its go builds and notices runs.
  ci-results.yaml's read-back runs `postgres-service-settings.sh` whole under its inline `ci_log_guard`, since an older branch's copy guards nothing (`.github/ci-notes/ci.md`, "The inline stop-commands guard of the CI results workflow").

## The commands

`File` is the workflow, action or script under `.github`; a script's row names neither a job nor a step, whichever steps run it.

| File | Job | Step | Client | How |
| --- | --- | --- | --- | --- |
| `actions/dispatch-results/action.yml` | - | Build agent-secrets and ci-report | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `actions/setup-bazel/action.yml` | - | Build and collect the CI cache helpers with Bazel | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `actions/setup-bazel/action.yml` | - | Put the Go SDK Bazel fetched on PATH | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `scripts/browser-image.sh` | - | (the script) | docker | allow row |
| `scripts/build-envoy-command.sh` | - | (the script) | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `scripts/cache-superseded.sh` | - | (the script) | gh | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `scripts/cancel-started-act.sh` | - | (the script) | gh | allow row |
| `scripts/cancel-started-act.sh` | - | (the script) | gh | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `scripts/cancel-started-act.sh` | - | (the script) | git | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `scripts/check-go-work-sum.sh` | - | (the script) | go | allow row |
| `scripts/check-pr-text.sh` | - | (the script) | gh | allow row |
| `scripts/check-pr-text.sh` | - | (the script) | gh | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `scripts/check-pr-text.sh` | - | (the script) | git | allow row |
| `scripts/ci-ok-hold.sh` | - | (the script) | gh | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `scripts/ci-ok-hold.sh` | - | (the script) | git | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `scripts/ci-ok-reconcile.sh` | - | (the script) | gh | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `scripts/ci-ok-report.sh` | - | (the script) | gh | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `scripts/ci-tools.sh` | - | (the script) | curl | allow row |
| `scripts/dispatch-worker-image.sh` | - | (the script) | gh | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `scripts/find-pr-payload.sh` | - | (the script) | gh | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `scripts/gh-read.sh` | - | (the script) | gh | allow row |
| `scripts/go-release-notices.sh` | - | (the script) | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `scripts/jj-pin-attestation.sh` | - | (the script) | gh | allow row |
| `scripts/large-pr-lanes.sh` | - | (the script) | gh | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `scripts/mirror-ci-images.sh` | - | (the script) | crane | allow row |
| `scripts/mirror-ci-images.sh` | - | (the script) | crane | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `scripts/mirror-ci-images.sh` | - | (the script) | gh | allow row |
| `scripts/mirror-ci-tools.sh` | - | (the script) | curl | allow row |
| `scripts/post-check-run.sh` | - | (the script) | gh | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `scripts/priority-conflicts.sh` | - | (the script) | gh | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `scripts/priority-conflicts.sh` | - | (the script) | git | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `scripts/release-build-legion.sh` | - | (the script) | go | allow row |
| `scripts/release-build-legion.sh` | - | (the script) | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `scripts/release-push.sh` | - | (the script) | curl | allow row |
| `scripts/release-push.sh` | - | (the script) | gh | allow row |
| `scripts/release-push.sh` | - | (the script) | gh | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `scripts/release-push.sh` | - | (the script) | git | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `scripts/release-push.sh` | - | (the script) | npm | allow row |
| `scripts/runner-shutdown.sh` | - | (the script) | gh | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `workflows/browser-image-publish.yaml` | push | Push the image and check the digest the registry serves | skopeo | routed: the step's inline guard |
| `workflows/cache-sweep.yaml` | sweep | Build bazel-sweep from main's checkout | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/cache-upload.yaml` | upload | Build bazel-cache from main's checkout | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci-caches.yaml` | bun-cache | Install the root bun.lock and each pinned release's into the cache | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci-caches.yaml` | envoy | Build the listener and natsd of the envoy module | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci-caches.yaml` | envoy-test | Build agent-secrets as cmd/cipher's tests build it | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci-caches.yaml` | envoy-test | Build and start the test binary of every package of the envoy module, running no test | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci-caches.yaml` | envoy-test | Build the listener and natsd of the envoy module | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci-caches.yaml` | go-modules | Download the modules each host go and release build reads | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci-caches.yaml` | go-modules | Download the modules each host go and release build reads | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci-caches.yaml` | notices | Put the Go SDK Bazel fetched on PATH, and the entry's caches in GOMODCACHE and GOCACHE | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci-job-formal-models.yaml` | formal-models | Build the models command for selection | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci-job-formal-models.yaml` | formal-models-legs | Build the models command | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci-results.yaml` | formal-models | select | go | routed: the step's inline guard |
| `workflows/ci-results.yaml` | go-checks | checks | go | routed: the step's inline guard |
| `workflows/ci-results.yaml` | go-checks | tests | go | routed: the guarded group `{ …; } 2>&1 \| ci_log_guard cat` |
| `workflows/ci-results.yaml` | go-checks | tests | go | routed: the step's inline guard |
| `workflows/ci.yaml` | browser | Fetch the git history this entry's configurations read, and read the worker image's stamp | git | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci.yaml` | browser | Run this entry's configuration groups | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci.yaml` | browser-report | Count the database skips of the arm64 shards' Go tests | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci.yaml` | browser-report | Merge the browser targets' blob reports and read them | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci.yaml` | changes | Plan the required targets for this run into shard, browser and lint jobs | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci.yaml` | lint | Build the quality report | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci.yaml` | lint | Fetch the git history this entry's configurations read, and read the worker image's stamp | git | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci.yaml` | lint | Run this entry's configuration groups | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci.yaml` | shard | Fetch the git history this entry's configurations read, and read the worker image's stamp | git | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci.yaml` | shard | Run this entry's configuration groups | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/ci.yaml` | shard | Start a Postgres that preloads pg_stat_statements | docker | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/codeql.yaml` | analyze | Extract the Go code for CodeQL | go | allow row |
| `workflows/dispatch-browser-nightly.yaml` | re-record | Build the Dispatch server | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/dispatch-browser-nightly.yaml` | re-record | Install Playwright Chromium | playwright | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/dispatch-browser.yaml` | merge | Merge the legs' blob reports and read them | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/dispatch-unit-repeat.yaml` | repeat | Install zsh | apt-get | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/docs-site.yaml` | build | Typecheck and build the docs site with Bazel for the caller's deploy | bazel | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/e2e.yaml` | proof | Install this proof's packages | apt-get | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/image-candidate.yaml` | listener | Look for the run's archives | gh | routed: the step's inline guard |
| `workflows/image-candidate.yaml` | listener | Push the candidate | docker | routed: the step's inline guard |
| `workflows/image-candidate.yaml` | listener | Push the candidate | skopeo | routed: the step's inline guard |
| `workflows/main-bypass-check.yaml` | bypass-check | Start ci.yaml when this push's head was never tested | gh | routed: gh-read.sh's `gh_wait_reset` or `gh_read` |
| `workflows/release-envoy-infra.yaml` | build | Build pulumi-resource-envoy-infra and envoy-infra | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/release-envoy-infra.yaml` | build | Determine next version | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/release-envoy-infra.yaml` | build | Unit test envoy-infra | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/release-envoy-infra.yaml` | build | Vet envoy-infra, its live-test tags included | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/release-envoy-listener.yaml` | build | Build envoy binary | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/release-envoy-listener.yaml` | docker | Container smoke test (testcontainers) | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/release-envoy-listener.yaml` | docker_push | Push the archive by its digest | skopeo | routed: the step's inline guard |
| `workflows/release-envoy-listener.yaml` | image_index | Create the image index | docker | routed: the step's inline guard |
| `workflows/release-envoy-listener.yaml` | merge_window_index | Create the image index | docker | routed: the step's inline guard |
| `workflows/release-envoy-listener.yaml` | merge_window_push | Push the archive by its digest | skopeo | routed: the step's inline guard |
| `workflows/release-envoy-listener.yaml` | release_build | Build agent-secrets binaries | go | routed: `ci_log_guard` or `ci_log_guard_stderr` |
| `workflows/release-envoy-listener.yaml` | release_publish | Advance latest image | docker | routed: the step's inline guard |
| `workflows/release-envoy-listener.yaml` | release_publish | Determine latest | docker | allow row |
| `workflows/release-envoy-listener.yaml` | release_publish | Determine latest | docker | routed: the step's inline guard |
| `workflows/release-envoy-listener.yaml` | release_publish | Determine latest | gh | routed: the step's inline guard |
| `workflows/release-envoy-listener.yaml` | release_publish | Determine latest | git | routed: the step's inline guard |
| `workflows/release-envoy-listener.yaml` | release_publish | Pin this release as the two-build tests' previous build | curl | allow row |
| `workflows/release-envoy-listener.yaml` | release_publish | Run the two-build job at this release, beside the release before it | gh | routed: the step's inline guard |
| `workflows/release.yaml` | publish | claude-envoy: Publish to npm | npm | allow row |
| `workflows/release.yaml` | publish | claude-envoy: Publish to npm | npm | routed: the step's inline guard |
| `workflows/release.yaml` | publish | codex-envoy: Publish to npm | npm | allow row |
| `workflows/release.yaml` | publish | codex-envoy: Publish to npm | npm | routed: the step's inline guard |
| `workflows/release.yaml` | publish | pi-envoy: Publish to npm | npm | allow row |
| `workflows/release.yaml` | publish | pi-envoy: Publish to npm | npm | routed: the step's inline guard |
| `workflows/release.yaml` | publish | pi-legion: Publish to npm | npm | allow row |
| `workflows/release.yaml` | publish | pi-legion: Publish to npm | npm | routed: the step's inline guard |
| `workflows/release.yaml` | worker_image_release | Tag the worker image with the legion version | docker | routed: the step's inline guard |
| `workflows/worker-image.yaml` | build | Read the contract entries' merge order | git | routed: the step's inline guard |
| `workflows/worker-image.yaml` | build | Read the pins the image shares with CI | go | routed: the step's inline guard |
| `workflows/workflow-files.yaml` | workflow-files | Check every workflow file with actionlint | docker | allow row |
| `workflows/workflow-files.yaml` | workflow-files | Check every workflow file with actionlint | docker | routed: `ci_log_guard` or `ci_log_guard_stderr` |

An `allow row` is a command group that prints no server's text: its row of `.github/log-guard-allow.tsv` says why, for each of the 23.
Each is one of these:
- the client's reply goes to a file or a variable, and the log gets no line of it, or one line inside the step's own `::error::` line with every carriage return taken out, or the file inside a block of its own after that line;
- the client fetches nothing;
- the command runs only where a person runs it, or only under a Bazel target whose step prints it inside a block.

## The probes the rows rest on

- `curl -sS` and `curl -fsSL -o <file>`: with `-f`, a refused fetch writes no body, and curl prints only its own one-line error and its retry notices (#4991's probe against a server that answered with a planted body).
- A redirect's address: `ci_tools__curl_held` hands its `-w '%{redirect_url}'` to `ci_tools__redirect_target`, which keeps the scheme, host and port for an `::error::` line.
  Probed on 2026-12-07 with curl 8.14.1 against a local server whose `Location` held `\r::warning::…` in the host, the path, and a relative path: each time, curl ended the address at the carriage return (`http://h/`, `http://ok.example:81/p`, `http://127.0.0.1:<port>/rel`).
  The runner's curl was not probed.
- bun 1.4.4's `bun install` and `bunx` against a server answering 504 with a planted body printed the status code and never the body, so bun and bunx are no clients of the check; a `bunx` that runs Playwright's installer is read as `playwright`, and routed.
  npx was not probed, so every `npx` command is a client of the check, whatever it runs.

## What the check's reader does not see, and how each such site is held

- A command a variable names: `scripts/go-third-party-notices.sh` runs go as `"$go_cmd"`.
  Every step and script that runs that script runs it under `ci_log_guard` (release-envoy-infra.yaml's and release-envoy-listener.yaml's build steps, release-build-legion.sh's build, and go-release-notices.sh).
- A script run under the guard: its commands are its caller's group, as `fetch-depth-if-shallow.sh`'s `git fetch` is, which every caller runs under `ci_log_guard` (edited-migrations-base.sh, postgres-service-settings.sh, jj-pin-attestation.sh and ci.yaml's `&git_history`).
- A shell function that runs its arguments: the check names one, `for_target` of `.github/scripts/release-build-legion.sh` (its FUNCTION_RUNNERS), and reads the command after it.
- A program in another language: this audit did not read such programs step by step.
  The one #4991's audit named, check-ci-images.sh's read of the package (Python's urllib), runs only in a shard's Bazel target now (mirror-ci-images.sh's header), and that step prints its output inside a block.
