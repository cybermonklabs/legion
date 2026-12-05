# Notes for the step limits

The derivation of each step's own `timeout-minutes` under `.github/workflows`.
Each workflow file whose step limits this file derives names it once, in a `# why: .github/ci-notes/step-limits.md#the-reading` line above its `jobs:` key, and each such limit line holds its own arithmetic.
`.github/workflows/ci.yaml` alone writes its limits with no arithmetic, to keep below the 64,000 bytes of `.github/scripts/check-workflow-files.sh`, so the arithmetic of its limits is here.
`python3 .github/scripts/step-limits.py list` prints each step with its own limit and its job's, and `python3 .github/scripts/step-limits.py check` names each install or download step whose limit is missing or does not fit.

## The reading

Each step that installs or downloads something has a time limit of its own, at least 1 minute below the smallest limit of its job (a matrix leg's own where legs differ, else the job's `timeout-minutes`, else GitHub's 360), so that a fetch that hangs fails its own step and not its whole job.
A step that bounds its own attempts, or its own run, takes the limit of its bound, the time its attempts and the grace of each can take, in whole minutes rounded up, and at least 2 minutes (`.github/scripts/step-limits.py#BOUNDS` holds each bound).
Where the step runs its bounded command and nothing else, its limit is its bound alone.
Where the step does other work beside it, its limit adds 1.5 times the step's own longest successful run to the bound, which the reading gives.
No job's limit rises for a step.
Where a step's limit does not fit below its job's limit less 1 minute, the step takes smaller bounds that fit, fewer attempts or a shorter window (`.github/scripts/step-limits.py#bounded_limit`), and is named below with its bounds before and after.
A step whose smaller bounds would keep no second attempt takes the bound of one fetch's attempts where its fetches are ci_tools ladders: 1.5 times its longest successful run plus one ladder, 190 s, at least 2 minutes and at most its job's limit less 1, its fetches trying again only within that limit (D15, dispatch://INFRA-7846/comment/963d6675-4fec-45a2-b52e-862aa83d874f).

The reading ended at T0 = 2026-12-04T17:00:00Z and covers the 7 days before it: 73,563 runs, read into a cache under `$TMPDIR` that is not committed, by

```sh
python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z"
python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 30 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-30d" --files ci-caches.yaml
python3 .github/scripts/step-limits.py limits --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z" --cache-30 "$TMPDIR/step-limits-2026-12-04T17:00:00Z-30d" > "$TMPDIR/step-limits-2026-12-04T17:00:00Z.tsv"
python3 .github/scripts/step-limits.py check --limits "$TMPDIR/step-limits-2026-12-04T17:00:00Z.tsv"
```

A run of a pull request is read at the commit its `referenced_workflows` name, the merge commit whose files it ran, and any other run at its `head_sha`.

The reading's output, each step's row with its samples, its longest successful run and its rule, is `step-limits-reading.md` on INFRA-7846 (dispatch://INFRA-7846/artifact/step-limits-reading-md).

### The count of steps by rule

Of the 730 steps, 460 take 1.5 times their longest successful run, 45 run their bounded command alone (43 of them `install-frozen-bun.sh`), and 192 bound their own attempts beside other work.
Two take the 30-day reading of `.github/workflows/ci-caches.yaml`, whose 7 days held no successful run of them.
Two are second paths that run only after a cut, and take the step-kind rule.
Twenty-eight are installs whose log showed a failure in each run the API called a success, and take their bounds alone.
One is new in this change, and takes its bounds alone.

### The named steps

Second paths that run only after their first step's limit cut it, so have no successful run by design, 2 minutes each from `actions/checkout`'s step-kind 1.5 × 58 s: step 4 of the `dispatch-two-builds` and `dispatch-two-builds-same` jobs of `.github/workflows/ci-job-dispatch-two-builds.yaml`.

Steps of `.github/workflows/ci-caches.yaml` with no successful run in 7 days, from the 30-day reading: `dispatch-builds` step 10, 200 s + 1.5 × 77 s, 6 minutes; `elan` step 3, 380 s + 1.5 × 2 s, 7 minutes.

The 28 installs of `.github/workflows/ci-job-tool-fallback.yaml` that run under a planted fault, whose logs show a failure even where they recover, take their ladders alone, with no 30-day read (D14, dispatch://INFRA-7846/comment/62b73c10-7bac-4397-b01e-dcc2563b2026): `setup-bun` 190 s, 4 minutes (3 steps); `install-jj` 570 s, 10 minutes (2); every other install 380 s, 7 minutes (23).
The install of `tmux` in the `proof` job of `.github/workflows/e2e.yaml` is new in this change: its bounds, 420 s, 7 minutes.

Steps whose command bounds their run by a time of its own, longer than the 1.5 rule gave them, which take that bound:

- `.github/workflows/ci.yaml#changes` step 10, which runs `.github/scripts/ci-filters-generate.sh` alone: both trees' work within 300 s, killed 15 s later, and the base's fetch, 175 s, killed 5 s later: 495 s, 9 minutes, where the 1.5 rule gave 3.
- `.github/workflows/ci.yaml#ci-ok` step 6, which runs `.github/scripts/ci-ok-hold.sh` alone: the age its env sets, 10,200 s, its last pause of 30 s, its last read, 120 s of new attempts and one of 30 s, and the 30 s before the step's limit past which `.github/scripts/gh-read.sh#GH_WAIT_MARGIN` keeps that read from running: 10,410 s, 174 minutes, where the 1.5 rule gave 91.
- The five steps that run `packages/envoy/scripts/forced-order.sh`: go test's 10-minute -timeout, at which the test binary prints its goroutine dump, and go test's minute before it signals a binary still running and its minute before it kills it, 720 s, + 1.5 times the step's own longest run for its download and compiles: 14 and 14 minutes in `.github/workflows/ci-job-daemon-go.yaml#daemon-go-legs` (46 and 43 s), 16, 15 and 14 in `.github/workflows/ci-job-envoy-go-race.yaml#envoy-go-race-legs` (141, 107 and 69 s), where the 1.5 rule gave 2 to 4.
- The seven second reads of `.github/workflows/dispatch-browser.yaml`, which run `.github/scripts/dispatch-browser-fetch-artifact.sh`: its artifact list's ladder, 130 s of new attempts and one of 30 s, 160 s, + 1.5 times the step's longest run: 4 minutes for the binaries in the `shard` and `alone` jobs, 3 for the dashboard in each of the five jobs, where the 1.5 rule gave 2.
- The 18 steps of the release workflows' publish jobs that run `.github/scripts/release-push.sh` release, release-section or push-tag, whose leak guard fetches its scanner under a ladder of 130 s and a last attempt of 120 s, 250 s, + 1.5 times the step's longest run: 5 minutes each, 12 in `.github/workflows/release.yaml#publish`, 1 in `.github/workflows/release.yaml#worker_image_release`, 2 in `.github/workflows/release-envoy-infra.yaml#publish` and 3 in `.github/workflows/release-envoy-listener.yaml#release_publish`, where the 1.5 rule gave 2.
- `.github/workflows/ci-job-tool-fallback.yaml#tool-fallback` step 3, `.github/scripts/tool-fallback-package-blobs.sh`, which mints the package's token under one ladder: 190 s + 1.5 × 78 s, 6 minutes, where the 1.5 rule gave 2.
- `.github/workflows/ci-job-ci-images.yaml#ci-images` step 6, `.github/scripts/mirror-ci-tools.sh`: its token's ladder and one for each of the 20 ghcr-mirror rows it may fill, which takes one fetch's bound (D15, below), where the 1.5 rule gave 2.

Steps whose 1.5 × longest is above their job's limit less 1, clamped to it, the job's limit unchanged:

- `.github/workflows/ci-job-claude-envoy.yaml#claude-envoy` step 3, install-claude-code: 1.5 × 512 s, 11 minutes (job 12).
- `.github/workflows/ci-job-envoy-go-build.yaml#envoy-go-build` step 1, checkout: 1.5 × 639 s, 14 minutes (job 15).
- `.github/workflows/dispatch-browser.yaml#merge` step 4, the blob reports: 1.5 × 186 s, 4 minutes (job 5).
- `.github/workflows/release.yaml`'s checkouts: `pi_legion_build` 1.5 × 415 s, 9 minutes (job 10); `claude_envoy_build` 1.5 × 759 s, 14 minutes (job 15); `publish` 1.5 × 414 s, 9 minutes (job 10).

Steps whose bounds keep no second attempt below their job's limit less 1, which take one fetch's bound (D15):

- `.github/workflows/browser-image.yaml#build` step 2, install-crane: two ladders, 380 s, in a 3-minute job; 190 s + 1.5 × 2 s, 2 minutes, the cap.
- `.github/workflows/ci-job-tool-fallback.yaml#tool-fallback` step 5, which stages the bytes of every row: 19 ladders and 11 rows, 3,610 s, in a 22-minute job; 190 s + 1.5 × 73 s, 5 minutes.
- `.github/workflows/ci-job-ci-images.yaml#ci-images` step 6, which fills the package's copy of every ghcr-mirror row: 21 ladders, 3,990 s, in a 25-minute job; 190 s + 1.5 × 71 s, 5 minutes.

Steps that take smaller bounds that fit: steps 4 and 8 of `.github/workflows/browser-image.yaml#build`, whose registry reads each cut an attempt at 20 s and start none past 60 s (step 4, one read) or 40 s (step 8, two reads), so each read makes at least 3 attempts of a quick refusal and the step fits 2 minutes; and the `install-jj` steps of `.github/workflows/ci-job-contracts.yaml` (a window of 105 s for new attempts, 525 s) and `.github/workflows/ci-job-pi-shared.yaml` (115 s, 555 s), each set by `CI_TOOLS_RETRY_WINDOW`, whose three ladders under the whole 120-s window would not fit beside their runs.

Steps that one YAML anchor shares between two jobs of `.github/workflows/release-envoy-listener.yaml` carry one limit, the larger of the two jobs' (8 such mappings).

### The steps that run their bounded command alone

Of the 45 steps that run their bounded command alone, two run `.github/scripts/ci-filters-generate.sh` and `.github/scripts/ci-ok-hold.sh`, named above.
Each of the other 43 runs `.github/scripts/install-frozen-bun.sh` with its bound B, the seconds of one attempt: two attempts, each B and a 5-s kill grace, and 10 s for the wrapper, `2 × (B + 5) + 10` seconds.
B is the larger of 90 s and 1.5 times the site's 99th-percentile successful install in the reading, rounded up to 5 s; #6900's 90 at `.github/workflows/ci-job-claude-envoy.yaml` and 105 at the `dashboard` job of `.github/workflows/dispatch-browser.yaml` stay.

- `install-frozen-bun.sh 90`: 2 × (90 + 5) + 10 = 200 s, 4 minutes; 39 steps.
- `install-frozen-bun.sh 95`: 210 s, 4 minutes; the `fill` job of `.github/workflows/ci-caches-changes.yaml`, 1.5 × 61 s.
- `install-frozen-bun.sh 100`: 220 s, 4 minutes; the `docker` job of `.github/workflows/release-envoy-listener.yaml`, 1.5 × 65 s.
- `install-frozen-bun.sh 105`: 230 s, 4 minutes; the `re-record` job of `.github/workflows/dispatch-browser-nightly.yaml` (1.5 × 69 s), and the `dashboard` job of `.github/workflows/dispatch-browser.yaml` (#6900's).

Each of the 43 fits below its job's limit less 1 minute, so none takes a smaller B.
The least room is in the `merge` job of `.github/workflows/dispatch-browser.yaml`: a 4-minute install in a 5-minute job.
In `.github/workflows/ci.yaml`, the `changes` job's "Install dependencies" runs `install-frozen-bun.sh 90`, so its limit is 4 minutes.
Its limit was 3 minutes, 180 s, which cut its second attempt before that attempt's 95 s could end.
