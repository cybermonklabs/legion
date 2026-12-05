# W6: the image pulls

## Target

Plan item W6 (plan-v13.md, "W6. The image pulls"), with section 4.2's `pull-test-images.sh` row and section 4.4's `pull-test-images` inputs row.
Files in scope: new `.github/scripts/pull-test-images.sh` and the `pull-test-images` action, the four direct `docker pull` steps of `dispatch-browser.yaml` (now through the action with `images:`), `ci_job_reads.py`'s browser job reads, the fixtures under `.github/scripts/testdata/setup-fetch/` (the four `Error response from daemon:` lines from job logs, and the scratch-run captures), `setup-fetch.test.sh`'s W6 cases, `step-limits.py`'s `fetches` and `BOUNDS` rows (`pull-test-images.sh`: waits 5, 10, 20, 40 s within 120 s, other work).

## Facts you need

- The job logs are at `/legion/scratch/tmp/infra7846-impl.NH1miS/fixtures/job-<id>.log` (command in `CAPTURES.md`); the scratch-run captures (`docker-pull-*.stderr`, with the digest-mismatch answers) are in the same directory.
- Keep the action's inputs and its behaviour on a permanent answer; add the digest-mismatch answer to the permanent list from the captured text, never a guess.

## Acceptance

- The four W6 cases of `setup-fetch.test.sh` pass by name, and the negative control at `c49a397a` (the 60-s case fails after 2 pulls, the digest case makes 2 pulls) is pasted.
- `step-limits.py fetches` lists no `docker pull` line.
- The shared context's checks pass.

# W7: zsh and tmux from pinned packages

## Target

Plan item W7 (plan-v13.md, "W7. zsh and tmux from pinned packages").
Files in scope: new `.github/scripts/install-noble-packages.sh`, the `install-zsh` and `install-tmux` actions, `dispatch-unit-repeat.yaml`'s "Install zsh", `e2e.yaml`'s apt step and a new step using `install-tmux`, `setup-fetch.test.sh`'s W7 cases with a local pool server through `ci-tools.sh`'s address seam (`ci_tools__seamed_url`, `CI_TOOLS_URL_BASE`) and stand-in `dpkg` and `sudo`, the gates whose subjects change, `step-limits.py`'s `BOUNDS` rows (`install-noble-packages.sh`: 22 s for each package under `install-zsh`, the `ci_tools_curl` ladder of each package under `install-tmux`).

## Facts you need

- The pins are in dispatch://INFRA-7429/artifact/noble-installers-patch v1: read it with `dispatch doc-read --issue INFRA-7429 --artifact noble-installers-patch`. Take each pin whole from it; the zsh arm64 pins must equal #6900's in the `install-zsh` action.
- `.github/e2e-scripts.json` and `select-e2e-proofs.sh` do not change.

## Acceptance

- The W7 cases of `setup-fetch.test.sh` pass by name.
- `git grep -n -E 'apt-get (update|install)' -- .github/workflows .github/actions` lists no line in a zsh or tmux step (paste it).
- The shared context's checks pass.

# W8: every frozen `bun install` in bounded attempts

## Target

Plan item W8 (plan-v13.md, "W8. Every frozen `bun install` in bounded attempts"), with section 4.4's rows for the wrapper's arguments and the converted steps' display names.
Files in scope: `.github/scripts/install-frozen-bun.sh` (extra arguments pass to `bun install --frozen-lockfile`; runs in the directory it is started in), each workflow step that runs a bare `bun install --frozen-lockfile`, `ci-filters-generate.sh`, `packages/envoy/scripts/build-dispatch-build.sh`, `scripts/e2e/lib/live-rig.sh`, `ci.yaml#changes` (no `continue-on-error` on its Go install, Setup Bun and Install dependencies; the install through the wrapper), `ci_job_reads.py#bun_job` and the gates of the jobs that run those three scripts, `setup-fetch.test.sh`'s W8 cases (fixtures `/legion/scratch/tmp/infra7846-impl.NH1miS/fixtures/bun-install-404.stderr` and `-503.stderr`, commands in `CAPTURES.md`), `step-limits.py`'s `BOUNDS` and `bun-installs` tables, and `.github/ci-notes/ci.md#the-claude-envoy-frozen-bun-install-budget` where its text names the sites.
Not in scope: each step's `timeout-minutes` (W9 sets them from the reading); the value of `B` at each site stays 90 s unless the reading's 99th percentile asks more (W9 reads it; use 90 now, and #6900's 90 and 105 stay).

## Facts you need

- Each converted step keeps the display name it has today: an unnamed step gets `name: Run bun install --frozen-lockfile`.
- `ci.yaml` takes only the script call (decision D10).

## Acceptance

- `python3 .github/scripts/step-limits.py bun-installs` exits 0 (paste it).
- The W8 cases of `setup-fetch.test.sh` pass by name.
- The `changes` job's install and filter steps, run in the pod from a copy of the head under `$TMPDIR` with a stand-in `bun` first on `PATH` that stalls its first call, retry and write computed filters (paste the command and the filters file's first lines).
- The shared context's checks pass.

# State when you start (all three items)

- W1 to W5 are committed. `.github/scripts/setup-fetch.test.sh`, `.github/scripts/setup-fetch-stand-in.py` and `.github/scripts/testdata/setup-fetch/` exist (W5): add your cases there, and add each new script you make (`pull-test-images.sh`, `install-noble-packages.sh`) and `install-frozen-bun.sh` to the subjects of `.github/ci-gates/test.setup_fetch_test.py` (`check-ci-filters.sh` refuses a subject that does not exist, so add each as you make it).
- `ci_tools_curl` (W5) follows R1: one request on a permanent 4xx (exit 22), curl's own retries of a drop, a timeout, a 408, a 429 or a 500/502/503/504 within a 120-s window (curl 8.14.1 starts its last attempt at about 127 s on instant failures), and the helper's own retry of any other 5xx within the window. `install-zsh` exports it with `export -f ci_tools_curl`; keep its 22-s cap on each package fetch (decision D1).
- The Docker texts are in `testdata/setup-fetch/` already where W5 copied them, and all are in `/legion/scratch/tmp/infra7846-impl.NH1miS/fixtures/` with `CAPTURES.md`: `docker-pull-manifest-unknown.stderr`, `docker-pull-no-package.stderr` (a denial), `docker-pull-badlogin.stderr`, `docker-pull-manifest-mismatch.stderr` (`manifest verification failed for digest sha256:…`), `docker-pull-layer-mismatch.stderr` (`filesystem layer verification failed for digest sha256:…`), and the four `Error response from daemon:` lines of the window's job logs `job-<id>.log` (each a fault of the network: a client timeout or an EOF).
- Add each new bounded command to `step-limits.py`'s `BOUNDS` (with its `match_bound` pattern) and each converted fetch line to the `fetches` tables, and keep `.github/scripts/step-limits.test.sh` passing.
- No job's `timeout-minutes` or `JOB_TIMEOUT_MINUTES` rises (decision D11).
