## For the reviewer

**Outcome:** A CI setup step of cybermonklabs/legion that hangs now fails at a time limit of its own, below its job's, and a fetch outlasts a short fault of the network and stops at once on an answer that a retry cannot change (INFRA-7846).
**Why:** In the 7 days to 2026-12-04T05:00Z, setup faults removed 11 entries from the merge queue: hung `apt-get update` in "Install tmux", failed image reads and downloads, 502 answers to a GitHub read, a stalled `bun install` and a filters fault (INFRA-7846).
**Change:**
- Each install or download step of every workflow has its own `timeout-minutes`, sized from that step's own runs over the 7 days before 2026-12-04T17:00Z (1.5 times its longest successful run), or from the bounds of its own attempts, and always at least 1 minute below its job's limit; no job's limit rises.
- Image pulls, tool and file downloads, registry reads and GitHub reads (`gh_read`, which now carries every git network read of CI) try again on a dropped connection, a timeout or a 5xx for up to 2 minutes, and stop at once on a 404, a denial or a digest that does not match; a registry read right after its own step's write also reads again on `manifest unknown`.
- zsh and tmux install from pinned Ubuntu 24.04 packages with no apt index read, on amd64 and arm64.
- Every frozen `bun install` runs in two bounded attempts; the `changes` job fails on a last failed install instead of writing a fail-open filters file.
- A second checkout or a second artifact read runs only when the runner's own trace says its first step's limit cut it.
**Proven by:** the issue's checks, each recorded at the head below; the hang, stall, pin, second-path and annotation controls ran on scratch pull requests (#7139, #7212) on GitHub runners.
**Size:** 262 files changed, +21,532 −1,284 (167 files, +13,947 −1,284 outside the captured fixtures under `.github/scripts/testdata/`)

## The reading and the step limits

T0 is 2026-12-04T17:00:00Z. Each step's limit comes from its own workflow's runs of the 7 days before T0 (73,563 runs; a pull request's run is read at the merge commit its `referenced_workflows` name), by `.github/scripts/step-limits.py`, which this pull request adds. The data is under `$TMPDIR` and is not committed; the output, each step's row with its samples, its longest successful run and its rule, is dispatch://INFRA-7846/artifact/step-limits-reading-md. `.github/ci-notes/step-limits.md` holds the rule and names each step below.

```sh
python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z"
python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 30 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-30d" --files ci-caches.yaml
python3 .github/scripts/step-limits.py limits --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z" --cache-30 "$TMPDIR/step-limits-2026-12-04T17:00:00Z-30d" > "$TMPDIR/step-limits-2026-12-04T17:00:00Z.tsv"
python3 .github/scripts/step-limits.py check --limits "$TMPDIR/step-limits-2026-12-04T17:00:00Z.tsv"   # PASS: all 730 in-step(s) satisfy step-limit rules
```

Of the 730 install or download steps: 460 take 1.5 times their longest successful run (at least 2 minutes); 45 run a bounded command alone and take its bound; 192 bound their own attempts beside other work and take that bound plus 1.5 times their longest run; 28 `ci-job-tool-fallback.yaml` installs, whose logs show a failure by design, take their ladders alone, and 1 new step (`e2e.yaml#proof` "Install tmux") its bound (D14, dispatch://INFRA-7846/comment/62b73c10-7bac-4397-b01e-dcc2563b2026); 2 second checkouts take the step-kind rule; 2 `ci-caches.yaml` steps take the 30-day reading. 7 are clamped to their job's limit less 1. No job's `timeout-minutes` rises (D11). Each frozen install's bound B is 90 s, but 95 (`ci-caches-changes#fill`), 100 (`release-envoy-listener#docker`) and 105 (`dispatch-browser-nightly#re-record`, and #6900's dashboard).

Steps whose bounds keep no second attempt below their job's limit less 1 minute take 1.5 times their longest successful run plus the bounds of one fetch, at least 2 minutes and at most their job's limit less 1 (spec R2, D15, dispatch://INFRA-7846/comment/963d6675-4fec-45a2-b52e-862aa83d874f):

| Step | Its bounds | Job's limit | Its limit |
| --- | --- | ---: | ---: |
| `browser-image.yaml#build` step 2, install-crane | two ladders, 380 s | 3 min | 2 min (190 s + 1.5 × 2 s, the cap) |
| `ci-job-tool-fallback.yaml#tool-fallback` step 5, stage every row's bytes | 19 ladders, 3,610 s | 22 min | 5 min (190 s + 1.5 × 73 s) |
| `ci-job-ci-images.yaml#ci-images` step 6, `mirror-ci-tools.sh` | 21 ladders, 3,990 s | 25 min | 5 min (190 s + 1.5 × 71 s) |

Steps 4 and 8 of `browser-image.yaml#build` take smaller bounds that fit their 2 minutes: each registry read cuts an attempt at 20 s and starts none past 60 s (step 4) or 40 s (step 8, two reads). The `install-jj` steps of `ci-job-contracts.yaml` and `ci-job-pi-shared.yaml` take a shorter ladder window (`CI_TOOLS_RETRY_WINDOW`, 105 s and 115 s). A step that bounds its own run by design keeps that bound: the filter generation (9 min), the ci-ok hold (174 min), the forced-order tests (`go test -timeout 10m`, 14 to 16 min), the second reads and the leak-engine fetch (`step-limits.md`, "The named steps").

The inventory's other commands at the head:

```
python3 .github/scripts/step-limits.py fetches        # 0 unmapped fetch lines (641 mapped)
python3 .github/scripts/step-limits.py bun-installs   # 0 unwrapped frozen bun installs (67 total)
python3 .github/scripts/step-limits.py retries        # 0 retries around tests (115 retry construct(s) checked)
python3 .github/scripts/step-limits.py pairs          # 9 pair(s) of a first step and a second path to its source, 51 tool-fallback install(s), 0 failure(s)
```

## Setup faults and who carries each fix

The classes of the spec's table "Setup faults", each with its carrier.

| Class | Removals | Carrier | On `main` |
| --- | ---: | --- | --- |
| `apt-get update` hung in "Install tmux" | 2 | cybermonklabs/legion#6900 (`install-tmux` uses the runner's tmux); this pull request replaces its `apt-get` fallback with pinned packages (`.github/scripts/install-noble-packages.sh`) | #6900 merged as 2dcdc1fc; the rest with this pull request |
| `apt-get update` exited 100 in "Install zsh" | 1 | #6900 (arm64 pins); this pull request adds the amd64 pins, for `dispatch-unit-repeat.yaml` | 2dcdc1fc; the rest with this pull request |
| ghcr.io manifest read failed in "Pull … test container images" | 4 | #6900 (`pull-test-images`); this pull request moves its body to `.github/scripts/pull-test-images.sh`, tries for 120 s and stops at once on a permanent answer, and converts the four direct pulls of `dispatch-browser.yaml` | 2dcdc1fc; the rest with this pull request |
| 500 answers to the `install-omp` download | 1 | This pull request (`.github/scripts/install-omp.sh` through `ci_tools_curl`) | with this pull request |
| 502 answers to dispatch-browser/merge's read of the run's jobs | 1 | dispatch://INFRA-7796 moves the report merge; this pull request changes `gh_read` | with this pull request (`gh_read`) |
| The runner received a shutdown signal | 1 | dispatch://INFRA-7845 | not here |
| `bun install --frozen-lockfile` hung | 1 | #6900 for claude-envoy; this pull request for every other frozen install | 2dcdc1fc; the rest with this pull request |
| `ci-filters-generate.sh` could not compute the filters | 1 | This pull request: the bounded install in `changes`, which no longer continues on error | with this pull request |

## Each fetch path

A fault of the network is a dropped connection, a timeout, a 5xx (and a 408 or 429). Each path tries again on one for 120 s from its first attempt (waits 5, 10, 20, 40, 40 s; `gh_read`'s read ladder, curl's `--retry 7 --retry-all-errors --retry-max-time 120` with no `--fail`), within its step's own limit, and stops at once on an answer a retry cannot change: a 4xx (a 404 or `manifest unknown` is one request, a denial or unauthorized one request), or a digest that does not match (no second download).

| Path | What reaches it | Its tests |
| --- | --- | --- |
| `ci_tools_curl` / `ci_tools__curl_held` (`.github/scripts/ci-tools.sh`) | every `ci_tools_fetch`, `ci_tools_fetch_fallback`, `ci_tools_fetch_primary` call: each `install-*` action, `install-elan/install.sh`, `install-model-tools/install.sh`, `setup-bun`'s npm fallback, `ci-tools-proof.sh stage`, `mirror-ci-tools.sh`; `install-noble-packages.sh` (`install-zsh`, each package fetch capped at 22 s; `install-tmux`); `install-omp.sh`; `go-install-archive.sh` (`ci.yaml#changes`, `ci-caches-changes.yaml`); `install-pgdg-key.sh`, the PostgreSQL signing key of `ci-job-daemon-go.yaml` | `ci-tools.test.sh` (the 60-s outage on the real curl, 404 one request, wrong digest one download) |
| `install-omp.sh` | `install-omp` | `setup-fetch.test.sh` |
| `pull-test-images.sh` | `pull-test-images`, and `dispatch-browser.yaml`'s four former direct pulls | `setup-fetch.test.sh` (60-s outage, EOF once, `manifest unknown` one pull, wrong digest one pull, from the runner's captured Docker answers) |
| `release-push.sh`'s `leak_engine_fetch` | the release workflows' publish jobs | `release-push.test.sh` |
| the skopeo read-back in the step's own `run:` | the three push steps of `image-candidate.yaml` and `release-envoy-listener.yaml` | `setup-fetch.test.sh` |
| `registry_read` (`.github/scripts/gh-read.sh`, crane, buildx) | `browser-image.yaml`'s decide and record steps, `mirror-ci-images.sh`; through `release-push.sh registry-read`, `release_publish`'s "Determine latest" and `worker_image_release`'s tag step | `gh-read.test.sh`, `release-push.test.sh`, `mirror-ci-images.test.sh` |
| `registry_read_py` (`.github/scripts/check-ci-images.sh`, crane config, `urlopen`) | `check-ci-images.sh package` (`ci-job-ci-images.yaml`) | `check-ci-images.test.sh` |
| the buildx read-back in the step's own `run:` | `release-envoy-listener.yaml`'s `image_index` and `merge_window_index` | `setup-fetch.test.sh` |
| `dispatch-browser-fetch-artifact.sh` | each browser job's second read | `dispatch-browser-fetch-binaries.test.sh` |
| `gh_read` | every caller its header lists (writes keep 3 attempts and stop at once on a 4xx) | `gh-read.test.sh` |
| `gh_read` for every git network read | the two-builds history fetch, each `git fetch`, `git clone` and `git ls-remote` of CI, `release-push.sh`'s fetches | `gh-read.test.sh`'s git cases |

## Reads that follow their own step's write (spec R1, decision D13)

A registry can answer `manifest unknown` or `not found` for a moment after its own write acknowledged the manifest (`.github/ci-notes/release-envoy-listener.md`). So each of these reads tries again on those answers within its window, and still stops at once on a denial, an unauthorized answer or a digest that does not match. A read before any write keeps `manifest unknown` permanent.

| Read after a write | Cases: (a) `manifest unknown` once, then the manifest: 2 reads; (b) `manifest unknown` to the end: fails at the window; (c) a denial after the write: 1 read |
| --- | --- |
| `image-candidate.yaml#listener` "Push the candidate"; `release-envoy-listener.yaml` `docker_push` and `merge_window_push` "Push the archive by its digest" (skopeo after `skopeo copy`) | `setup-fetch.test.sh`: "each push's manifest read after its copy reads again on manifest unknown, and passes with 2 reads"; "… answered manifest unknown to the end stops when its 120 s are spent" (6 reads, waits 5 10 20 40 40); "… answered a denial after its copy makes one read" |
| `release-envoy-listener.yaml` `image_index` and `merge_window_index` (`imagetools inspect` after `imagetools create`) | `setup-fetch.test.sh`: "each index step's inspect after its create reads again …", "… to the end stops when its 120 s are spent", "… a denial after its create makes one read" |
| `release.yaml#worker_image_release` tag step (`imagetools inspect` after `imagetools create`, `release-push.sh registry-read --after-write`) | `release-push.test.sh`: "worker_image_release's tag step reads its new tag again on manifest unknown, and once on a denial" (2 reads 5 s apart; 6 reads at 115 s; 1 read) |
| `browser-image.yaml#build` record step (`crane manifest` after `crane tag`, `registry_read --after-write`, window 40 s) | `setup-fetch.test.sh`: "browser-image's record step reads the image it tagged again …", "… to the end stops when its 40 s are spent" (4 reads, waits 5 10 20), "… a denial after its tag makes one read"; control: "where this run pushed nothing, makes one read on manifest unknown" |
| `mirror-ci-images.sh` `crane digest` after `crane copy` | `mirror-ci-images.test.sh`: "the read after a copy answered manifest unknown once reads again, and gets the digest", "… to the end stops when its window is spent", "… a denial makes one read" |
| `registry_read --after-write` itself | `gh-read.test.sh`: "a registry read after a write answered manifest unknown once reads again …" (crane and buildx), "… to the end stops when its window is spent", "… a denial makes one request" (three fixtures) |

Negative control (run in the pod on a copy): with `manifest unknown|` put back into `release-envoy-listener.yaml`'s push loop, case (a) fails after 1 read: `FAIL: docker_push: copies once and passes on its second read, 5 s after the first (rc|copies|reads|waits: 1|1|1|)`, and `merge_window_push` the same.

One limit: buildx prints `<ref>: not found` for a refused login too (`buildx-badlogin.stderr`), so after a write that refusal is read again until the window ends.

## Second paths (each first step, its guard and its second path)

`python3 .github/scripts/step-limits.py pairs` at the head lists 9 pairs, each first step with a limit of its own and a guard that lets the second path run only when the runner's own trace says that limit cut the first step (`.github/scripts/first-try-cut.sh`; decision D12); 51 tool-fallback installs, each with the step that reads its outcome; 0 failures. At c49a397a the same command fails 40 times: every second path ran on `outcome != 'success'`.

| Job | First step (limit) | Second path (limit) |
| --- | --- | --- |
| `ci-job-dispatch-two-builds.yaml#dispatch-two-builds` and `#dispatch-two-builds-same` | "Check out the change, first try" (2 min) | "Check out again, after a first attempt that did not complete" (2 min) |
| `dispatch-browser.yaml#shard` and `#alone` | "Download the binaries, first read" (3 min) | "Download the binaries again, …" (2 min) |
| `dispatch-browser.yaml#shard`, `#alone`, `#multiprocess`, `#embedder`, `#visual` | "Download the dashboard, first read" (2 min) | "Download the dashboard again, …" (2 min) |

## Each GitHub action's own retry

A fetch through a GitHub action keeps the retry the action makes itself, read in its source at the pinned commit; the step that uses it gets its own limit above.

| Action (pin) | Fetch | Attempts and waits | Retried | A 404 or 403 | Source at the pin |
| --- | --- | --- | --- | --- | --- |
| `actions/checkout` v7.0.1 `3d3c42e5` | `git fetch`, `ls-remote`, `lfs fetch`; the REST tarball when git is missing | 3, random 10-20 s | any failure | retried like any other | `src/retry-helper.ts:3-5,25-51`; `src/git-command-manager.ts:315-317`; `src/github-api-helper.ts:35-38,177-195` |
| `actions/cache/restore` v6.1.0 `55cc8345` | lookup (cache service v2) | 5, 3 s then random 4.5-15.2 s | 500, 502, 503, 504; a connection error ends at once as a miss | not retried | `dist/restore-only/index.js:92691-92834` |
| | download (Azure SDK) | 4 tries per request, 0, 4, 12 s | 500, 503 and network errors | not retried | `:64368-64509`, `:91611-91757` |
| `actions/download-artifact` v8.0.1 `3e5f45b2` | artifact list (Twirp) | 5, as the cache lookup | 500, 502, 503, 504, 429 | not retried | `dist/index.js:81859-81984` |
| | blob download | 5, fixed 5 s | any error, 30 s idle | retried | `:125120-125186` |
| `actions/setup-go` v7.0.0 `b7ad1dad` | Go archive (`@actions/tool-cache` `downloadTool`) | 3, random 10-20 s | 5xx, 408, 429, network errors | not retried | `dist/setup/index.js:41852-41976` |
| `actions/setup-node` v7.0.0 `82076278` | Node archive (`downloadTool`) | 3, random 10-20 s | as setup-go | not retried | `src/distributions/base-distribution.ts:138-161` |
| `oven-sh/setup-bun` v2.2.0 `0c5077e5` | binary (`downloadTool`) | 3, random 10-20 s | as setup-go | not retried | `src/action.ts:182`; `dist/setup/index.js:116` |
| `docker/setup-buildx-action` v4.4.1 `f87e5991` | releases JSON; binary (`downloadTool`) | 3 (1 s, 3 s); 3, random 10-20 s | 408, 429, 5xx, network errors | not retried | `dist/index.cjs:119,162` |
| `github/codeql-action/init` v4.39.3 `33d7b85d` | CodeQL bundle | 1 streamed attempt, then 3 `downloadTool` attempts, random 10-20 s | as setup-go | 404 thrown; 403 falls back once | `src/tools-download.ts:36,62-122`; `src/setup-codeql.ts:967-1019` |

None of these bounds its whole retry chain; each step that uses one gets its limit here (R2).

## The controls on GitHub runners

Each ran on a scratch pull request into this branch, titled as not to be merged: cybermonklabs/legion#7139 (branch `legion/INFRA-7846-scratch`) and cybermonklabs/legion#7212 (at 6fe28d84, closed and its branches deleted).

- The runner's timeout line is in its own trace while the job runs, and a job token cannot read its check run's annotations then (W10 item 0, decision D12): the guard reads the trace.
- zsh and tmux from the pinned packages in `buildpack-deps:noble-curl` on amd64 and arm64 (run 47470244773): each installs with `apt's lists are unchanged: no index was read`; one changed hex digit of a pin fails the step before `dpkg` and installs nothing.
- The second paths (run 47482136508): each case as `c-step-second-path` records below.
- The hang at 6fe28d84 (#7212, run 47469441597): "Install tmux" with `sleep 600` and no limit of its own ran until the job's 5-minute limit.
- The `changes` job and a Bun job with a stalled install (run 47500583326): each stalled attempt cut at 90 s; both stalled fail the step at 180 s and the `changes` job writes no filters file; one stalled lets the second attempt install and the generator compute the filters.
- Cost: 154 runner-minutes over 16 runs, each job rounded up, at most $0.92 at GitHub's $0.006 (x64) and $0.005 (arm64) a minute; one "Dispatch unit suite repeated" run the scratch push started was cancelled at once.

## The command of c-setup-filters in the pod

From a copy of a commit's tree under `$TMPDIR`, with a stand-in `bun` first on `PATH` whose first `install` stalls and whose later calls run the real bun: at 6fe28d84 `timeout 180 bun install --frozen-lockfile`, at the head `.github/scripts/install-frozen-bun.sh 90`, then `CI_FILTERS_BASE= .github/scripts/ci-filters-generate.sh "$RUNNER_TEMP/ci-filters.yaml"`, and `CI_FILTERS_FILE=<a fail-open file> .github/scripts/check-image-trigger-paths.sh` at the head. The script is in the implementer's evidence on the scratch branch `legion/INFRA-7846-wip` (`infra7846-scratch/c-setup-filters-pod.sh`).

## Lines other open pull requests also change

Named to each tree's architect, with the lines: dispatch://INFRA-7796/comment/565e062f-c238-44ad-b8e2-28303ce3f3ea (#7184, #7135, #7113), dispatch://INFRA-7797/comment/3731134f-c397-4ba2-a476-a969f3d6a1d8 (#7207, #7133, #7124) and dispatch://INFRA-1545/comment/8bd26416-2425-4d76-80fc-2c3c9dfedc5f (#2918). Of two pull requests that change one line, the one that merges second merges `main` forward and keeps both changes.

## Verification

**Threads:** 0.

**Thermo:** `simplify-settled-diff` once at a67d5c8b: applied → new heads b26076d2 and 0dceb4f2; defects reported: 13 by the code-reuse reviewer and 21 by the code-quality reviewer, with the efficiency reviewer's, fixed in those two commits; two simplifications reported and not applied (one reach engine for `check-workflow-files.sh` too, and a cache of blob text). The thermonuclear pair is the reviewer's.

**Checks:**
- Check c-setup-apt (before_merge): not yet recorded at f71ee8fe2bfec9d392e9a1776b9bfd90a7292f6f: it reads this head's own CI run's zsh and tmux logs, still running.
- Check c-setup-gh-read (before_merge): CI run test / test has no result (absent)
- Check c-setup-retry (before_merge): pass at f71ee8fe2bfec9d392e9a1776b9bfd90a7292f6f, recorded by implementer. 0 unmapped fetch lines (641 every path the grep finds is on the body's list,…
- Check c-setup-bun (before_merge): pass at f71ee8fe2bfec9d392e9a1776b9bfd90a7292f6f, recorded by implementer. 0 unwrapped frozen bun installs (67 the checks stay as they are; every other…
- Check c-setup-filters (before_merge): pass at f71ee8fe2bfec9d392e9a1776b9bfd90a7292f6f, recorded by implementer. Run 47083137095: 144172037457 action 'Install dependencies' has timed out after…
- Check c-step-limits (before_merge): pass at f71ee8fe2bfec9d392e9a1776b9bfd90a7292f6f, recorded by implementer. Head: all 730 in-step(s) satisfy step-limit (460 take 1.5 x their longest…
- Check c-step-second-path (before_merge): pass at f71ee8fe2bfec9d392e9a1776b9bfd90a7292f6f, recorded by implementer. Head: 9 pair(s) of a first step and a second path to its source, 51…
- Check c-setup-production (after_merge): not yet run

**Fast-follow:** none.

**Chain:** not stacked. It was stacked on `legion/LINUX-2412`; cybermonklabs/legion#6900 merged as 2dcdc1fc, GitHub retargeted this pull request to `main`, and `main` is merged forward at b37a639d.

Dispatch: INFRA-7846
