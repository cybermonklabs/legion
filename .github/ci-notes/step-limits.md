# Notes for the step limits

The derivation of each step's own `timeout-minutes` under `.github/workflows`.
Each workflow file whose step limits this file derives names it once, in a `# why: .github/ci-notes/step-limits.md#the-reading` line above its `jobs:` key, and each such limit line holds its own arithmetic.
`.github/workflows/ci.yaml` alone writes its limits with no arithmetic, to keep below the 64,000 bytes of `.github/scripts/check-workflow-files.sh`, so the arithmetic of its limits is here.
`python3 .github/scripts/step-limits.py list` prints each step with its own limit and its job's, and `python3 .github/scripts/step-limits.py check` names each install or download step whose limit is missing or does not fit.
The evidence index of these limits is https://github.com/cybermonklabs/legion/pull/7157.
The issue that pull request links, the linked issue below, holds the decisions this file names by number (D14, D15 and D16), the tester's measurement it cites, and each artifact it names by file name: download an artifact from there into `$TMPDIR` before the commands that read it.

## The reading

Each step that installs or downloads something has a time limit of its own, at least 1 minute below the smallest limit of its job (a matrix leg's own where legs differ, else the job's `timeout-minutes`, else GitHub's 360), so that a fetch that hangs fails its own step and not its whole job.
A step that bounds its own attempts, or its own run, takes the limit of its bound, the time its attempts and the grace of each can take, in whole minutes rounded up, and at least 2 minutes (`.github/scripts/step_limits_bounds.py#BOUNDS` holds each bound).
A step that runs its window once per item takes one window per item, 120 s for each image pull-test-images pulls and for each registry read its script or its loop makes, and where those windows do not fit, one item's window is its one fetch (D15, below).
Where the step runs its bounded command and nothing else, its limit is its bound alone.
Where the step does other work beside it, its limit adds 1.5 times the step's own longest successful run to the bound, which the reading gives.
No job's limit rises for a step.
Where a step's limit does not fit below its job's limit less 1 minute, the step takes smaller bounds that fit, fewer attempts or a shorter window (`.github/scripts/step_limits_sizing.py#bounded_limit`), and is named below with its bounds before and after.
A step whose smaller bounds would keep no second attempt takes the bound of one fetch's attempts where its fetches are ci_tools ladders: 1.5 times its longest successful run plus one ladder, 190 s, at least 2 minutes and at most its job's limit less 1, its fetches trying again only within that limit (D15).
The "Determine latest" step of `.github/workflows/release-envoy-listener.yaml#release_publish` reads twice before its loop, then once for each main commit newer than the run's.
No run fixes that count, so its identity entry in `.github/scripts/step_limits_bounds.py#BOUNDS` takes one read's 120-s window and 1.5 times its longest successful run, 23 s: 3 minutes.
Each read tries again only within the step's limit (D15).

The reading ended at T0 = 2026-12-04T17:00:00Z and covers the 7 days before it: 73,563 runs, read into a cache under `$TMPDIR` that is not committed, by

```sh
python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z"
python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 30 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-30d" --files ci-caches.yaml
python3 .github/scripts/step-limits.py limits --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z" --cache-30 "$TMPDIR/step-limits-2026-12-04T17:00:00Z-30d" > "$TMPDIR/step-limits-2026-12-04T17:00:00Z.tsv"
python3 .github/scripts/step-limits.py check --limits "$TMPDIR/step-limits-2026-12-04T17:00:00Z.tsv"
```

A run of a pull request is read at the commit its `referenced_workflows` name, the merge commit whose files it ran, and any other run at its `head_sha`.

The reading's output, each step's row with its samples, its longest successful run and its rule, is `step-limits-reading.md` on the linked issue.

The complete TSV that run of `limits` wrote is `step-limits-before.tsv.gz` on the linked issue, and the TSV `rebound` made of it under the current bounds is `step-limits-rebounded.tsv.gz`.
To apply changed bounds without reading the API again, download `step-limits-before.tsv.gz` into `$TMPDIR`, decompress it, and rebound and check it:

```sh
gunzip "$TMPDIR/step-limits-before.tsv.gz"
python3 .github/scripts/step-limits.py rebound --limits "$TMPDIR/step-limits-before.tsv" > "$TMPDIR/step-limits-rebounded.tsv"
python3 .github/scripts/step-limits.py check --limits "$TMPDIR/step-limits-rebounded.tsv"
```

`rebound` keeps the reading's samples, longest run, fallback inputs and frozen-install B, and calls the same limit functions as `limits`.
Each row uses the current resolved job limits from the working tree, taking the smallest of the legs the step runs on, not the historical TSV's `job_limit`.
Thus an independent job-limit change, such as `.github/workflows/dispatch-browser.yaml#shard` from 40 to 56 minutes, is preserved and moves the row's clamp where needed.
It recomputes the smaller bounds a step takes to fit below its job's limit less 1 (`.github/scripts/step_limits_sizing.py#bounded_limit`), the bounds-only limits of D14, the one-fetch limits of D15, and the one limit of each mapping a YAML anchor shares (`.github/scripts/step_limits_sizing.py#share_limits`).
It refuses a row with no successful run whose fallback names no other work, rather than size its limit by a guess, and a step whose job's limit the working tree leaves unresolved (an expression such as `${{ inputs.minutes }}`), since no ceiling then sizes it.
Unchanged bounds and job limits produce the same TSV.

A step that a later merge of `main` adds after the tree the reading sized takes its row from its own runs in the same window: `read --end 2026-12-04T17:00:00Z --days 7 --files <its files> --runs <run ids>` reads only the runs whose revision holds such a step, and `limits` with the same `--end`, `--files` and `--runs` writes its row (`.github/scripts/step_limits_sizing.py#cmd_limits`).
`rebound --add <that TSV>` adds that row to the reading's TSV and sizes it as every other row, keeping the TSV's own rows and `#` lines (`.github/scripts/step_limits_sizing.py#cmd_rebound`).
The merge of `main` at 08971c64 brought 14 such steps: the ten round-trip steps #6868 added to `.github/workflows/ci-job-envoy-go.yaml`, and the four steps #7053 copied into the `multiprocess` job of `.github/workflows/dispatch-browser.yaml`.
Of the window's 16,024 kept runs of the workflows that call those two files, 85 held them, each read at its revision: 80 on the branch of #6868 and its scratch branches, and 5 on one other branch.
`select-holding-runs.py` on the linked issue lists them from the cached listings, and the TSV that `rebound --add` made is `step-limits-merged.tsv.gz`:

```sh
python3 select-holding-runs.py . "$TMPDIR/step-limits-2026-12-04T17:00:00Z-main-steps" 2026-11-27T17:00:00Z 2026-12-04T17:00:00Z "$TMPDIR/step-limits-rebounded.tsv" "$TMPDIR/holding-runs.txt" ci-job-envoy-go.yaml dispatch-browser.yaml
python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-main-steps" --files ci-job-envoy-go.yaml dispatch-browser.yaml --runs "$TMPDIR/holding-runs.txt"
python3 .github/scripts/step-limits.py limits --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-main-steps" --files ci-job-envoy-go.yaml dispatch-browser.yaml --runs "$TMPDIR/holding-runs.txt" > "$TMPDIR/step-limits-holding.tsv"
python3 .github/scripts/step-limits.py rebound --limits "$TMPDIR/step-limits-rebounded.tsv" --add "$TMPDIR/step-limits-holding.tsv" > "$TMPDIR/step-limits-merged.tsv"
python3 .github/scripts/step-limits.py check --limits "$TMPDIR/step-limits-merged.tsv"
```

The selection's listings are those of a `read --files ci-job-envoy-go.yaml dispatch-browser.yaml` of the same window into the same cache, which the pod's memory stopped after it had listed every run.

The three steps that pull the actionlint image, and the step of the lint job that lists the shell files before its pull, are new in this change, so no run of the window holds them.
Their rows come from a reading of three runs inside the window, two of `ci.yaml` (47382129074 and 47381049614) and one of `workflow-files.yaml` (47380793817), which reads the definitions of the workflows the steps are in; `limits` then finds the steps in no revision of those runs, and sizes each pull from its bounds alone and the list, which no row of `.github/scripts/step_limits_bounds.py#BOUNDS` bounds, from the 5-minute fallback (`new-step`, `.github/scripts/step_limits_sizing.py#cmd_limits`).
`rebound --add` takes from that TSV only the rows of keys the earlier TSV lacks, so the three runs change no other row.
The TSV this made is `step-limits-round-4.tsv.gz` on the linked issue:

```sh
printf '%s\n' 47382129074 47381049614 47380793817 > "$TMPDIR/new-pull-runs.txt"
python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-main-steps" --files ci-job-ci-filters.yaml workflow-files.yaml ci-job-lint.yaml --runs "$TMPDIR/new-pull-runs.txt"
python3 .github/scripts/step-limits.py limits --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-main-steps" --files ci-job-ci-filters.yaml workflow-files.yaml ci-job-lint.yaml --runs "$TMPDIR/new-pull-runs.txt" > "$TMPDIR/step-limits-new-pulls.tsv"
python3 .github/scripts/step-limits.py rebound --limits "$TMPDIR/step-limits-merged.tsv" --add "$TMPDIR/step-limits-new-pulls.tsv" > "$TMPDIR/step-limits-round-4.tsv"
python3 .github/scripts/step-limits.py check --limits "$TMPDIR/step-limits-round-4.tsv"
```

### The later merge's acquisition steps

The later merge adds the merge-group base steps of `ci-job-lint.yaml` and `ci-job-tool-fallback.yaml`, and lint's boundary-check install.
The clone-check step of `ci-job-dispatch-ui.yaml` now calls edited-migrations-base.sh explicitly on a merge group and passes its commit through the gate's existing `--base` option.
That makes its acquisition visible to the existing inventories.
Together these add four rows to the earlier 746.
The combined clone command is absent from the reading and runs no command another step ran, so it takes the new-step 5-minute fallback.
The boundary check existed before T0 and takes its own joined samples, with no fallback; its derivation is in .github/ci-notes/ci-job-lint.md#the-merged-base-and-boundary-steps-limits.

The two base steps were introduced after T0, so no run of the reading holds either step, and no run of the supplementary reading below does either.
Each runs the same command as `.github/workflows/ci.yaml#changes`'s base step, so each takes that command's longest successful run (`same-command`, `.github/scripts/step_limits_sizing.py#cmd_limits`).
The two readings hold different runs of that command, and each gives 2 minutes:

- The supplementary reading, of 97 runs, holds 71 successful runs of it, the longest 19 s (run 47125522608, job 144320749858, step 9).
  Each base step's row takes that run: `1.5 × 19 s` is 28.5 s, 1 minute rounded up, which the 2-minute floor raises to 2.
- The full 7-day reading holds 11,941 successful runs of it, the longest 76 s (run 46356944094, job 141643135620, step 9), the run that sizes the `changes` base step itself: `1.5 × 76 s` is 114 s, 2 minutes.

The supplementary reading uses the same T0 and 7-day window as the full reading, and reads 97 runs of `.github/workflows/ci.yaml`, whose ids are `step-limits-entry7-runs.txt` on the linked issue.
Two of them are the runs 47382129074 and 47381049614 of the reading of the new pulls above.
The other 95 are every run whose revision holds lint's boundary check, which `select-holding-runs-entry7.py` on the linked issue chose from the cached listings of a `read --files ci-job-lint.yaml ci-job-tool-fallback.yaml ci-job-dispatch-ui.yaml` of the same window.
Given `step-limits-round-4.tsv`, the window from 2026-11-27T17:00:00Z to T0 and the files `ci-job-lint.yaml` and `ci-job-tool-fallback.yaml`, it looked for the three steps of those files that the TSV holds no row of: the two base steps and the boundary check.
It checked all 15,958 kept runs of those listings at their 14,629 revisions, and read the 147 distinct blobs of the two files at those revisions, none of them missing.
No revision held either base step.

To recompute these rows after a command changes, download `step-limits-round-4.tsv.gz` and `step-limits-entry7-runs.txt` from the linked issue into `$TMPDIR`.
The commands read into the cache the two readings above share, and `rebound --add` adds only the rows the earlier TSV lacks.
The TSV this made, of 750 rows, is `step-limits-entry7.tsv.gz` on the linked issue:

```sh
gunzip "$TMPDIR/step-limits-round-4.tsv.gz"
python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-main-steps" --files ci-job-lint.yaml ci-job-tool-fallback.yaml ci-job-dispatch-ui.yaml --runs "$TMPDIR/step-limits-entry7-runs.txt"
python3 .github/scripts/step-limits.py limits --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-main-steps" --files ci-job-lint.yaml ci-job-tool-fallback.yaml ci-job-dispatch-ui.yaml --runs "$TMPDIR/step-limits-entry7-runs.txt" > "$TMPDIR/step-limits-entry7-added.tsv"
python3 .github/scripts/step-limits.py rebound --limits "$TMPDIR/step-limits-round-4.tsv" --add "$TMPDIR/step-limits-entry7-added.tsv" > "$TMPDIR/step-limits-entry7.tsv"
python3 .github/scripts/step-limits.py check --limits "$TMPDIR/step-limits-entry7.tsv"
```

`limits` over this restricted reading can exit 1 for existing steps whose samples it does not cover.
That is not a passing check: only its complete new rows supplement the full reading, and `rebound --add` keeps the earlier TSV's own rows instead of replacing them with pending rows.
The final TSV must have a computed row for every current acquisition step and pass `check --limits`.
The job and clone notes describe their current behavior: .github/ci-notes/ci-job-tool-fallback.md#the-jobs-budget-and-the-bound-every-install-step-carries and .github/ci-notes/ci-job-dispatch-ui.md#the-clone-gates-merge-group-base-and-step-limit.

### The race-api Bun steps

`step-limits-entry8.tsv.gz` accounts for 752 acquisition steps: the 750 rows of `step-limits-entry7.tsv.gz` plus the two Bun steps of `.github/workflows/ci-job-envoy-go-race-api.yaml#envoy-go-race-api-legs`.
Both steps have 474 successful observations in the same 7-day window, from 2026-11-27T17:00:00Z to T0 = 2026-12-04T17:00:00Z.
`.github/scripts/step_limits_sizing.py#ALIASES` maps this site's old `bun install --frozen-lockfile` to `.github/scripts/install-frozen-bun.sh 90`, preserving its historical successful durations.
Both rows use their own site's measurements, with no fallback; their limits do not depend on a merge date.

- setup-bun's longest successful run was 4 s (run 46936515150, job 143668979894, runner step 6, leg 1).
  Its ladder plus other work gives `190 s + 1.5 × 4 s = 196 s`, 4 minutes.
- The frozen install's longest successful run was 68 s (run 46999410500, job 143893162848, runner step 7, leg 1).
  Its 99th percentile was 15 s over 474 successful installs, so B stays 90 s; none took longer than B.
  Its bound alone gives `2 × (90 + 5) + 10 = 200 s`, 4 minutes.

The wrapper, step name and unchanged 90-minute job limit are described in [ci-job-envoy-go-race-api.md](ci-job-envoy-go-race-api.md#why-the-legs-install-bun-and-the-limits-of-those-two-steps).

`select-race-api-runs.py` checked all 15,958 kept run listings at 14,629 revisions and read 118 distinct blobs.
It conservatively included one unresolved revision, yielding the 211 candidate ids in `step-limits-entry8-runs.txt`.
The reader completed all 211 candidates: 206 heads, 23,142 check runs and 281,006 steps, with none gone, unread or uncompleted.

To reproduce, download `step-limits-entry7.tsv.gz`, `step-limits-entry8-runs.txt` and `read-one-call.py` from the linked issue into `$TMPDIR`.
These commands use the attached ids and can populate an empty cache.
The plain reader permits up to four concurrent API calls.
The restricted TSV is `step-limits-entry8-added.tsv.gz`; `rebound --add` keeps the earlier TSV's own rows and `#` lines, adding only the two missing keys.

```sh
gunzip "$TMPDIR/step-limits-entry7.tsv.gz"
python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-main-steps" --files ci-job-envoy-go-race-api.yaml --runs "$TMPDIR/step-limits-entry8-runs.txt"
python3 .github/scripts/step-limits.py limits --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-main-steps" --files ci-job-envoy-go-race-api.yaml --runs "$TMPDIR/step-limits-entry8-runs.txt" > "$TMPDIR/step-limits-entry8-added.tsv"
python3 .github/scripts/step-limits.py rebound --limits "$TMPDIR/step-limits-entry7.tsv" --add "$TMPDIR/step-limits-entry8-added.tsv" > "$TMPDIR/step-limits-entry8.tsv"
python3 .github/scripts/step-limits.py check --limits "$TMPDIR/step-limits-entry8.tsv"
```

The published reading used this serialized command after the four-call run lost child processes to the shared pod's memory guard:

```sh
python3 "$TMPDIR/read-one-call.py" .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-main-steps" --files ci-job-envoy-go-race-api.yaml --runs "$TMPDIR/step-limits-entry8-runs.txt"
```

This changes only API concurrency, not selection, joining or sizing.

To reuse the attached rows without another API read, decompress `step-limits-entry7.tsv.gz` and `step-limits-entry8-added.tsv.gz` into `$TMPDIR` and run only `rebound` and `check` above.

To regenerate the candidate ids after `read` populates the cache's listings, download `select-race-api-runs.py` from the linked issue and run:

```sh
python3 "$TMPDIR/select-race-api-runs.py" . "$TMPDIR/step-limits-2026-12-04T17:00:00Z-main-steps" 2026-11-27T17:00:00Z 2026-12-04T17:00:00Z "$TMPDIR/step-limits-entry7.tsv" "$TMPDIR/step-limits-entry8-runs.txt" ci-job-envoy-go-race-api.yaml
```

### The steps of the merge of main at 1b5ea0a0

`step-limits-entry9.tsv.gz` on the linked issue accounts for all 752 current acquisition steps.
The merge of `main` at 1b5ea0a0 changes the key of four steps, removes one and adds one, and changes no other.

- The four `docker/setup-buildx-action` steps (`.github/workflows/browser-image.yaml#build`, `.github/workflows/release-envoy-listener.yaml#docker` and `#merge_window_docker`, `.github/workflows/worker-image.yaml#build`) gain `cleanup: false` in their `with:`, which changes each step's key and not what it fetches.
  `rebound` takes each from the row of the same file, job and step name whose key the head lacks (`.github/scripts/step_limits_sizing.py#cmd_rebound`), so each keeps its limit.
- The second checkout of `.github/workflows/worker-image.yaml#build` is gone, and `rebound` drops its row.
- The checkout of the new job `.github/workflows/e2e.yaml#head-worker-image` is in no revision of the window's runs.
  The step-kind rule gives it `1.5 × 58 s`, 87 s, `actions/checkout`'s longest in the spec's table: 2 minutes (`new-step`).

Its row comes from a reading of two runs of `e2e.yaml` inside the window, 47377764591 and 47367961233, which reads the workflow's definitions at their revisions.
`rebound --add` takes from that TSV only the new checkout's row:

```sh
gunzip "$TMPDIR/step-limits-entry8.tsv.gz"
printf '%s\n' 47377764591 47367961233 > "$TMPDIR/step-limits-entry9-runs.txt"
python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-main-steps" --files e2e.yaml --runs "$TMPDIR/step-limits-entry9-runs.txt"
python3 .github/scripts/step-limits.py limits --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-main-steps" --files e2e.yaml --runs "$TMPDIR/step-limits-entry9-runs.txt" > "$TMPDIR/step-limits-entry9-added.tsv"
python3 .github/scripts/step-limits.py rebound --limits "$TMPDIR/step-limits-entry8.tsv" --add "$TMPDIR/step-limits-entry9-added.tsv" > "$TMPDIR/step-limits-entry9.tsv"
python3 .github/scripts/step-limits.py check --limits "$TMPDIR/step-limits-entry9.tsv"
```

### The mirror-chain correction

A `ghcr-mirror` second source takes three independent ladders: the token, the blob request and its redirected store request (`.github/scripts/ci-tools.sh#ci_tools__fetch_ghcr`).
An `npm` or `pypi` source takes one.
Each ladder uses its row's own `.github/ci-tools.yaml#max_time`.
The tester measured 508.6 s for a primary plus mirror chain, above the former two-ladder bound of 380 s.
The corrected four-ladder bound is 760 s at the current 60-s `max_time`.
`install-jj` has seven ladders, 1,330 s; `install-model-tools` has eight, 1,520 s, or sixteen with Java, 3,040 s.
The stage command has 33 ladders over its 11 rows, 6,270 s instead of 3,610 s.
The mirror-fill command still has its token plus one primary fetch per mirrored row, 21 ladders and 3,990 s; the package-blob check still has its one token ladder, 190 s.
The stage and mirror-fill limits remain 5 minutes under D15.

### The count of steps by rule

The 746-step TSV before the later merge of `main` has 472 steps that take 1.5 times their longest successful run, 45 that run their bounded command alone (43 of them `install-frozen-bun.sh`), and 192 that bound their own attempts beside other work.
Fourteen of them came with the merge of `main` and take the rows of their own runs: 13 the 1.5 times rule, and `Build the previous build` its bound beside other work.
Two take the 30-day reading of `.github/workflows/ci-caches.yaml`, whose 7 days held no successful run of them.
Two are second paths that run only after a cut, and take the step-kind rule.
Twenty-eight are installs whose log showed a failure in each run the API called a success, and take their bounds alone.
Five are new in this change: four take their bounds alone, and one, which bounds nothing, takes the 5-minute fallback.
These rule counts are unchanged by the mirror-chain correction: 75 limits change, but no reading input or job limit changes.

### The named steps

Second paths that run only after their first step's limit cut it, so have no successful run by design, 2 minutes each from `actions/checkout`'s step-kind 1.5 × 58 s: step 4 of the `dispatch-two-builds` and `dispatch-two-builds-same` jobs of `.github/workflows/ci-job-dispatch-two-builds.yaml`.

Steps of `.github/workflows/ci-caches.yaml` with no successful run in 7 days, from the 30-day reading: `dispatch-builds` step 10, 200 s + 1.5 × 77 s, 6 minutes; `elan` step 3, 760 s + 1.5 × 2 s, 13 minutes.

The 28 installs of `.github/workflows/ci-job-tool-fallback.yaml` that run under a planted fault, whose logs show a failure even where they recover, take their ladders alone, with no 30-day read (D14): `setup-bun` 190 s, 4 minutes (3 steps); `install-jj` 1,260 s under its 110-s window, 21 minutes (2); primary plus ghcr-mirror installs 760 s, 13 minutes (14); other two-source installs 380 s, 7 minutes (9).
The install of `tmux` in the `proof` job of `.github/workflows/e2e.yaml` is new in this change: its bounds, 840 s for two sources of each of three packages, give 14 minutes.
The three steps that pull the actionlint image through `.github/actions/pull-test-images` before a `docker run` runs it with `--pull=never` are new in this change: step 7 of `.github/workflows/ci-job-ci-filters.yaml#ci-filters`, step 4 of `.github/workflows/workflow-files.yaml#workflow-files` and step 41 of `.github/workflows/ci-job-lint.yaml#lint`; their bounds, the action's 120 s, 2 minutes each.
Step 40 of `.github/workflows/ci-job-lint.yaml#lint`, which lists the shell files the change adds or edits so that the pull after it runs only when the list holds one, is new in this change too: no row of `.github/scripts/step_limits_bounds.py#BOUNDS` bounds it, so it takes the 5-minute fallback, 5 minutes.

Steps whose command bounds their run by a time of its own, longer than the 1.5 rule gave them, which take that bound:

- `.github/workflows/ci.yaml#changes` step 10, which runs `.github/scripts/ci-filters-generate.sh` alone: both trees' work within 300 s, killed 15 s later, and the base's fetch, 175 s, killed 5 s later: 495 s, 9 minutes, where the 1.5 rule gave 3.
- `.github/workflows/ci.yaml#ci-ok` step 6, which runs `.github/scripts/ci-ok-hold.sh` alone: the age its env sets, 10,200 s, its last pause of 30 s, its last read, 120 s of new attempts and one of 30 s, and the 30 s before the step's limit past which `.github/scripts/gh-read.sh#GH_WAIT_MARGIN` keeps that read from running: 10,410 s, 174 minutes, where the 1.5 rule gave 91.
- The five steps that run `packages/envoy/scripts/forced-order.sh`: go test's 10-minute -timeout, at which the test binary prints its goroutine dump, and go test's minute before it signals a binary still running and its minute before it kills it, 720 s, + 1.5 times the step's own longest run for its download and compiles: 14 and 14 minutes in `.github/workflows/ci-job-daemon-go.yaml#daemon-go-legs` (46 and 43 s), 16, 15 and 14 in `.github/workflows/ci-job-envoy-go-race.yaml#envoy-go-race-legs` (141, 107 and 69 s), where the 1.5 rule gave 2 to 4.
- The seven second reads of `.github/workflows/dispatch-browser.yaml`, which run `.github/scripts/dispatch-browser-fetch-artifact.sh`: its artifact list's ladder, 130 s of new attempts and one of 30 s, 160 s, + 1.5 times the step's longest run: 4 minutes for the binaries in the `shard` and `alone` jobs, 3 for the dashboard in each of the five jobs, where the 1.5 rule gave 2.
- The 18 steps of the release workflows' publish jobs that run `.github/scripts/release-push.sh` release, release-section or push-tag, whose leak guard fetches its scanner under a ladder of 130 s and a last attempt of 120 s, 250 s, + 1.5 times the step's longest run: 5 minutes each, 12 in `.github/workflows/release.yaml#publish`, 1 in `.github/workflows/release.yaml#worker_image_release`, 2 in `.github/workflows/release-envoy-infra.yaml#publish` and 3 in `.github/workflows/release-envoy-listener.yaml#release_publish`, where the 1.5 rule gave 2.
- `.github/workflows/ci-job-tool-fallback.yaml#tool-fallback` step 4, `.github/scripts/tool-fallback-package-blobs.sh`, which mints the package's token under one ladder: 190 s + 1.5 × 78 s, 6 minutes, where the 1.5 rule gave 2.
- `.github/workflows/ci-job-ci-images.yaml#ci-images` step 6, `.github/scripts/mirror-ci-tools.sh`: its token's ladder and one for each of the 20 ghcr-mirror rows it may fill, which takes one fetch's bound (D15, below), where the 1.5 rule gave 2.

Steps whose 1.5 × longest is above their job's limit less 1, clamped to it, the job's limit unchanged:

- `.github/workflows/ci-job-claude-envoy.yaml#claude-envoy` step 3, install-claude-code: 1.5 × 512 s, 11 minutes (job 12).
- `.github/workflows/ci-job-envoy-go-build.yaml#envoy-go-build` step 1, checkout: 1.5 × 639 s, 14 minutes (job 15).
- `.github/workflows/dispatch-browser.yaml#merge` step 4, the blob reports: 1.5 × 186 s, 4 minutes (job 5).
- `.github/workflows/release.yaml`'s checkouts: `pi_legion_build` 1.5 × 415 s, 9 minutes (job 10); `claude_envoy_build` 1.5 × 759 s, 14 minutes (job 15); `publish` 1.5 × 414 s, 9 minutes (job 10).

Steps whose bounds keep no second attempt below their job's limit less 1, which take one fetch's bound (D15):

- `.github/workflows/browser-image.yaml#build` step 2, install-crane: four ladders, 760 s, in a 3-minute job; 190 s + 1.5 × 2 s, 2 minutes, the cap, unchanged.
- `.github/workflows/ci-job-tool-fallback.yaml#tool-fallback` step 6, which stages the bytes of every row: 33 ladders and 11 rows, 6,270 s, in a 22-minute job; 190 s + 1.5 × 73 s, 5 minutes, unchanged.
- `.github/workflows/ci-job-ci-images.yaml#ci-images` step 6, which fills the package's copy of every ghcr-mirror row: 21 ladders, 3,990 s, in a 25-minute job; 190 s + 1.5 × 71 s, 5 minutes.
- The `install-jj` steps of `.github/workflows/ci-job-contracts.yaml#contracts` step 5, `.github/workflows/ci-job-pi-shared.yaml#pi-shared` step 5, and `.github/workflows/ci-job-text-checks.yaml#text-checks` step 7: seven ladders, 1,330 s, whose 840-s minimum leaves no room for a second attempt plus other work under jobs of 10, 11 and 15 minutes; 190 s + 1.5 times their longest runs of 10, 23 and 7 s, 4 minutes each (D16 authorizes these three sites).

Steps 4 and 8 of `.github/workflows/browser-image.yaml#build` keep their registry reads' existing smaller bounds: 20 s per attempt and no new attempt past 60 s (step 4, one read) or 40 s (step 8, two reads), fitting 2 minutes.
Twelve steps now set `CI_TOOLS_RETRY_WINDOW` to fit their ladders below the unchanged job limit less 1:

| Workflow and job | Step | Window, s | Corrected full bound → fitted bound, s |
| --- | --- | --- | --- |
| `.github/workflows/ci-job-claude-envoy.yaml#claude-envoy` | 10, zsh | 119 | 560 → 556 |
| `.github/workflows/ci-job-envoy-go-build.yaml#envoy-go-build` | 9, gotestsum | 116 | 760 → 744 |
| `.github/workflows/ci-job-text-checks.yaml#text-checks` | 3, gotestsum | 115 | 760 → 740 |
| `.github/workflows/ci-job-tool-fallback.yaml#tool-fallback` | 11, jj-primary | 109 | 1330 → 1253 |
| `.github/workflows/ci-job-tool-fallback.yaml#tool-fallback` | 24, base-jj | 110 | 1330 → 1260 |
| `.github/workflows/ci-job-tool-fallback.yaml#tool-fallback` | 40, head jj | 67 | 1330 → 959 |
| `.github/workflows/ci-job-tool-fallback.yaml#tool-fallback` | 63, jj-second-source | 110 | 1330 → 1260 |
| `.github/workflows/ci-job-pi-envoy.yaml#pi-envoy` | 4, tmux | 90 | 840 → 660 |
| `.github/workflows/e2e.yaml#proof` | 6, jj | 91 | 1330 → 1127 |
| `.github/workflows/release-envoy-listener.yaml#release_build` | 3, changie | 64 | 760 → 536 |
| `.github/workflows/release.yaml#pi_envoy_build` | 3, changie | 64 | 760 → 536 |
| `.github/workflows/release.yaml#pi_legion_build` | 3, changie | 63 | 760 → 532 |

Steps that one YAML anchor shares between two jobs of `.github/workflows/release-envoy-listener.yaml` carry one limit, the larger of the two jobs' (8 such mappings).

### The steps that run their bounded command alone

Of the 46 current steps that run their bounded command alone, two run `.github/scripts/ci-filters-generate.sh` and `.github/scripts/ci-ok-hold.sh`, named above.
Each of the other 44 runs `.github/scripts/install-frozen-bun.sh` with its bound B, the seconds of one attempt: two attempts, each B and a 5-s kill grace, and 10 s for the wrapper, `2 × (B + 5) + 10` seconds.
B is the larger of 90 s and 1.5 times the site's 99th-percentile successful install in the reading, rounded up to 5 s; #6900's 90 at `.github/workflows/ci-job-claude-envoy.yaml` and 105 at the `dashboard` job of `.github/workflows/dispatch-browser.yaml` stay.

- `install-frozen-bun.sh 90`: 2 × (90 + 5) + 10 = 200 s, 4 minutes; 40 steps.
- `install-frozen-bun.sh 95`: 210 s, 4 minutes; the `fill` job of `.github/workflows/ci-caches-changes.yaml`, 1.5 × 61 s.
- `install-frozen-bun.sh 100`: 220 s, 4 minutes; the `docker` job of `.github/workflows/release-envoy-listener.yaml`, 1.5 × 65 s.
- `install-frozen-bun.sh 105`: 230 s, 4 minutes; the `re-record` job of `.github/workflows/dispatch-browser-nightly.yaml` (1.5 × 69 s), and the `dashboard` job of `.github/workflows/dispatch-browser.yaml` (#6900's).

Each of the 44 fits below its job's limit less 1 minute, so none takes a smaller B.
The least room is in the `merge` job of `.github/workflows/dispatch-browser.yaml`: a 4-minute install in a 5-minute job.
In `.github/workflows/ci.yaml`, the `changes` job's "Install dependencies" runs `install-frozen-bun.sh 90`, so its limit is 4 minutes.
Its limit was 3 minutes, 180 s, which cut its second attempt before that attempt's 95 s could end.

Each of those sites is a workflow step that ran a bare `bun install --frozen-lockfile`, and it keeps the display name it had (`Run bun install --frozen-lockfile` where it had none of its own).
Three scripts run this checkout's wrapper in a tree that may predate it.
`.github/scripts/ci-filters-generate.sh` runs it in the base tree, with a B cut below 90 s where two attempts would leave the base tree's generation less than 15 s of the 300 s the script gives both trees.
`packages/envoy/scripts/build-dispatch-build.sh` runs it in the archive of the commit it builds, and `scripts/e2e/lib/live-rig.sh` in the pinned listener's tree, with that install's own arguments after the seconds.
`bun install --lockfile-only`, which installs nothing, runs bare, and `python3 .github/scripts/step-limits.py bun-installs` fails on a frozen install that does not run the wrapper.

### The two-source zsh and tmux package bounds

Each pinned package can use two `ci_tools_curl` ladders, one for each of its architecture's sources.
The source that served one package is asked first for the next, but that source can stall on the next package while the other serves it.
Thus source preference does not reduce the worst case: zsh's two packages can use four ladders, and tmux's three can use six.
At the default 120-s retry window and 10-s attempt bound each ladder is `120 + 10 + 10 = 140 s`, giving 560 s and 840 s.
Each step adds 1.5 times its own longest successful run for dpkg and other work, or takes its bounds alone where it has no successful run.

The two steps whose full ladders do not fit use the existing CI_TOOLS_RETRY_WINDOW, which the installer passes unchanged to each ladder.
In claude-envoy, `560 + 1.5 × 67 = 660.5 s` exceeds the 660 s below its 12-minute job.
A window of 119 s gives `4 × (119 + 10 + 10) = 556 s`; with 100.5 s of other work, 656.5 s rounds to 11 minutes.
In pi-envoy, `840 + 1.5 × 118 = 1,017 s` exceeds the 840 s below its 15-minute job.
A window of 90 s gives `6 × (90 + 10 + 10) = 660 s`; with 177 s of other work, 837 s rounds to 14 minutes.
These are the largest whole-second windows that fit, both above the 30-s minimum, and each keeps a second attempt.
The other five steps keep the default 120-s window.
No job limit or frozen Bun B changes.

| Workflow and job | Step | Old → current limit, min | Current arithmetic, s | Current job, min |
| --- | --- | --- | --- | --- |
| `.github/workflows/ci-job-claude-envoy.yaml#claude-envoy` | 10, zsh | 7 → 11 | 556 + 1.5 × 67 = 656.5 | 12 |
| `.github/workflows/ci-job-daemon-go.yaml#daemon-go-legs` | 5, tmux | 9 → 16 | 840 + 1.5 × 54 = 921 | 88 |
| `.github/workflows/ci-job-daemon-go.yaml#daemon-go-race-legs` | 7, tmux | 9 → 16 | 840 + 1.5 × 53 = 919.5 | 75 |
| `.github/workflows/ci-job-dispatch-ui.yaml#dispatch-ui-harness` | 7, zsh | 7 → 12 | 560 + 1.5 × 68 = 662 | 15 |
| `.github/workflows/ci-job-pi-envoy.yaml#pi-envoy` | 4, tmux | 10 → 14 | 660 + 1.5 × 118 = 837 | 15 |
| `.github/workflows/dispatch-unit-repeat.yaml#repeat` | 4, zsh | 7 → 11 | 560 + 1.5 × 64 = 656 | 140 |
| `.github/workflows/e2e.yaml#proof` | 2, tmux | 7 → 14 | 840, new-step bounds | 20 |

### The job limits set before their steps' own

The `.github/workflows/dispatch-browser-nightly.yaml#re-record` job keeps the 30 minutes it took when its Chromium install had the 4 minutes the `multiprocess` job's install then had: the recording step's 22 + 4 = 26, and 200 s of steps with no budget rounded it up to 30.

### Each limit changed by the mirror-chain correction

Every filename below is under `.github/workflows/`.
Step numbers are the workflow's own steps, not the runner's additional setup and post steps.
The bounds column compares the old model with the corrected bound under the step's configured window.
For D15, it also gives the one-fetch allowance used to size the limit; the step deadline still caps the complete chain.
The reading's longest run and each line's arithmetic remain in the TSV and on the workflow's limit line.

| Workflow | Job, step and install | Minutes, old → new | Bounds in seconds, old → current |
| --- | --- | --- | --- |
| `ci-caches.yaml` | elan, 3, elan | 7 → 13 | 380 → 760 |
| `ci-job-airlock-lean.yaml` | airlock-lean, 3, gotestsum | 8 → 15 | 380 → 760 |
| `ci-job-airlock-lean.yaml` | airlock-lean, 5, elan | 7 → 13 | 380 → 760 |
| `ci-job-broker-multiprocess.yaml` | broker-multiprocess, 3, gotestsum | 7 → 13 | 380 → 760 |
| `ci-job-ci-images.yaml` | ci-images, 2, crane | 8 → 15 | 380 → 760 |
| `ci-job-contracts.yaml` | contracts, 5, jj | 9 → 4 | 525 → 1330; D15 190 |
| `ci-job-daemon-go.yaml` | daemon-go-legs, 3, gotestsum | 7 → 14 | 380 → 760 |
| `ci-job-daemon-go.yaml` | daemon-go-legs, 6, jj | 12 → 24 | 570 → 1330 |
| `ci-job-daemon-go.yaml` | daemon-go-race-legs, 3, gotestsum | 8 → 15 | 380 → 760 |
| `ci-job-daemon-go.yaml` | daemon-go-race-legs, 9, jj | 12 → 24 | 570 → 1330 |
| `ci-job-dispatch-memory.yaml` | dispatch-memory, 3, gotestsum | 7 → 13 | 380 → 760 |
| `ci-job-dispatch-multiprocess.yaml` | dispatch-multiprocess, 3, gotestsum | 7 → 13 | 380 → 760 |
| `ci-job-dispatch-two-builds.yaml` | dispatch-two-builds, 7, gotestsum | 7 → 14 | 380 → 760 |
| `ci-job-dispatch-two-builds.yaml` | dispatch-two-builds-same, 7, gotestsum | 7 → 13 | 380 → 760 |
| `ci-job-envoy-go-build.yaml` | envoy-go-build, 9, gotestsum | 8 → 14 | 380 → 744 |
| `ci-job-envoy-go-checks.yaml` | envoy-go-checks, 7, helm | 9 → 15 | 380 → 760 |
| `ci-job-envoy-go-claim-model.yaml` | envoy-go-claim-model, 3, gotestsum | 7 → 14 | 380 → 760 |
| `ci-job-envoy-go-race.yaml` | envoy-go-race-legs, 3, gotestsum | 7 → 13 | 380 → 760 |
| `ci-job-envoy-go.yaml` | envoy-go-legs, 10, Quint | 14 → 26 | 760 → 1520 |
| `ci-job-envoy-go.yaml` | envoy-go-alone, 3, gotestsum | 7 → 13 | 380 → 760 |
| `ci-job-envoy-go.yaml` | envoy-go-race-impossible, 3, gotestsum | 8 → 15 | 380 → 760 |
| `ci-job-envoy-go.yaml` | envoy-go-skips, 3, gotestsum | 8 → 15 | 380 → 760 |
| `ci-job-envoy-go.yaml` | envoy-go-skips, 16, jj | 14 → 26 | 570 → 1330 |
| `ci-job-envoy-go.yaml` | envoy-go-natslive, 3, gotestsum | 7 → 13 | 380 → 760 |
| `ci-job-envoy-infra-go.yaml` | envoy-infra-go, 3, gotestsum | 7 → 13 | 380 → 760 |
| `ci-job-envoy-infra-go.yaml` | envoy-infra-build, 3, gotestsum | 7 → 13 | 380 → 760 |
| `ci-job-envoy-smoke.yaml` | envoy-smoke, 3, gotestsum | 7 → 14 | 380 → 760 |
| `ci-job-listener-server-change.yaml` | listener-server-change, 3, gotestsum | 8 → 14 | 380 → 760 |
| `ci-job-pi-legion.yaml` | pi-legion, 3, jj | 10 → 23 | 570 → 1330 |
| `ci-job-pi-shared.yaml` | pi-shared, 5, jj | 10 → 4 | 555 → 1330; D15 190 |
| `ci-job-plugin-pack.yaml` | plugin-pack, 5, gotestsum | 7 → 14 | 380 → 760 |
| `ci-job-plugin-pack.yaml` | step-models-chain, 6, jj | 11 → 24 | 570 → 1330 |
| `ci-job-test.yaml` | test, 4, changie | 7 → 14 | 380 → 760 |
| `ci-job-test.yaml` | tooling-checks, 6, changie | 7 → 13 | 380 → 760 |
| `ci-job-text-checks.yaml` | text-checks, 3, gotestsum | 8 → 14 | 380 → 740 |
| `ci-job-text-checks.yaml` | text-checks, 7, jj | 10 → 4 | 570 → 1330; D15 190 |
| `ci-job-tool-fallback-arm.yaml` | tool-fallback-arm, 5, crane | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback-arm.yaml` | tool-fallback-arm, 6, changie | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback-arm.yaml` | tool-fallback-arm, 7, gotestsum | 8 → 15 | 380 → 760 |
| `ci-job-tool-fallback-arm.yaml` | tool-fallback-arm, 8, jj | 10 → 23 | 570 → 1330 |
| `ci-job-tool-fallback-arm.yaml` | tool-fallback-arm, 9, elan | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback-arm.yaml` | tool-fallback-arm, 18, crane | 7 → 14 | 380 → 760 |
| `ci-job-tool-fallback-arm.yaml` | tool-fallback-arm, 21, changie | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback-arm.yaml` | tool-fallback-arm, 24, gotestsum | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback-arm.yaml` | tool-fallback-arm, 28, jj | 15 → 28 | 570 → 1330 |
| `ci-job-tool-fallback-arm.yaml` | tool-fallback-arm, 32, elan | 8 → 15 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 11, jj-primary | 10 → 21 | 570 → 1253 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 18, base-crane | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 20, base-changie | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 22, nowhere-gotestsum | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 24, base-jj | 10 → 21 | 570 → 1260 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 29, base-elan | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 37, head crane | 10 → 16 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 38, head changie | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 39, head gotestsum | 8 → 14 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 40, head jj | 15 → 21 | 570 → 959 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 43, head elan | 7 → 14 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 47, head helm | 8 → 14 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 50, crane-primary | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 53, crane-second-source | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 56, changie-primary | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 59, changie-second-source | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 63, jj-second-source | 10 → 21 | 570 → 1260 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 75, elan-primary | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 79, elan-second-source | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 100, helm-primary | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 103, helm-second-source | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 106, gotestsum-primary | 7 → 13 | 380 → 760 |
| `ci-job-tool-fallback.yaml` | tool-fallback, 109, gotestsum-second-source | 7 → 13 | 380 → 760 |
| `e2e.yaml` | proof, 6, jj | 10 → 19 | 570 → 1127 |
| `release-envoy-listener.yaml` | release_build, 3, changie | 7 → 9 | 380 → 536 |
| `release.yaml` | legion_build, 10, changie | 7 → 13 | 380 → 760 |
| `release.yaml` | pi_envoy_build, 3, changie | 7 → 9 | 380 → 536 |
| `release.yaml` | pi_legion_build, 3, changie | 7 → 9 | 380 → 532 |
| `release.yaml` | claude_envoy_build, 3, changie | 7 → 13 | 380 → 760 |

## The attempt bound of each read

`gh_read` runs each attempt of a read under a bound: the caller's `--bound`, else `GH_READ_BOUND`, 35 s (`.github/scripts/gh-read.sh#GH_READ_BOUND`), and never past the seconds the step's deadline leaves.
A first attempt that stalls then ends at its bound, or `timeout`'s kill grace later (`.github/scripts/gh-read.sh#GH_READ_KILL_GRACE`, 5 s) where its signal does not end it, and the window's next attempt runs while the deadline leaves time.
A first attempt on `GH_READ_BOUND` also runs to no more than half of the seconds the deadline leaves once the ladder's first wait and that kill grace are set aside, since an attempt cut at the seconds left leaves no second attempt.
A one-minute step's deadline leaves about 30 s, fewer than `GH_READ_BOUND`, so its first attempt runs to about 10 s, and a stall cut there ends at 10 s, or at 15 s where `timeout` kills it, and the second starts after the 5-s wait, by 20 s.
Where the seconds left hold no two attempts of a second each beside that wait and grace, the first attempt runs to the seconds left, as every later attempt does.
A two-minute step's 90 s leave 40 s at that half, so its first attempt keeps `GH_READ_BOUND`, and a caller's `--bound` below is a measured attempt and is never halved.
Each bound is 1.5 times the longest attempt of that read in the logs of the slowest successful runs of the 7 days before T0, rounded up to 5 s, and at least `GH_READ_BOUND`.
`durations.md` on the linked issue holds each measurement, taken from the job log's line times.
Those runs ran before the git reads went through `gh_read`, so each fetch measured is one plain attempt, and none printed an error.

| Read | Longest attempt | Bound |
| --- | --- | --- |
| The fetch of `.github/scripts/fetch-depth-if-shallow.sh`: the deepening fetches of `.github/scripts/edited-migrations-base.sh`, and the fetches of `.github/scripts/postgres-service-settings.sh` and `.github/scripts/ci-filters-generate.sh` | 41.79 s, a depth-256 fetch (job 141643135620) | 65 s |
| The fetch of main's history without blobs in `.github/workflows/worker-image.yaml#build` and `.github/workflows/ci-job-daemon-go.yaml#daemon-go-legs` | 31.73 s (job 143741178267) and 25.55 s (job 142895776419) | 50 s |
| The registry reads of `.github/scripts/mirror-ci-images.sh` | 33.17 s (job 143658872892, a run whose 24 reads took 3 to 33 s; two other runs took 0.4 to 1.4 s a read) | 50 s |
| The clone of the base branch and the commit fetches of `.github/scripts/check-pr-text.sh` | none: the issue-key rule that makes them is inactive, so no run made them | 50 s and 65 s, the bounds of the same kinds of fetch above |
| Every other read: the API reads, the ref reads, the fetch of `.github/scripts/fetch-main-history.sh` (19.13 s, job 143659548531), the fetches of `.github/scripts/release-push.sh` (0.47 s) and its registry reads (21.81 s at the most, for two to eleven reads together, job 143639451000), the fetch of `.github/scripts/priority-conflicts.sh` (1 s) | 21.81 s at the most | 35 s |

A write has no such bound, only the deadline: a write that a timeout cut may have landed, and the ladder's next attempt would make it twice.

The ladder starts no wait that would end past the deadline, the step's limit less `GH_WAIT_MARGIN`'s 30 s, and cuts every attempt there.
So what each step's limit leaves is a second attempt that starts and runs until the deadline cuts it, not a second attempt as long as the first; each time below counts from the read's first attempt:

- The two steps that fetch main's history without blobs, 2 minutes each: a stalled attempt ends at 50 s, or at 55 s where `timeout` kills it, and the second starts after the 5-s wait, by 60 s.
- The copy step of `.github/workflows/ci-job-ci-images.yaml`, 9 minutes for its reads: each read keeps its second attempt.
- The steps that read the Postgres service's settings back, 2 minutes each, whose whole run takes 6 s at the most: a stalled fetch ends at 65 s, or at 70 s where `timeout` kills it, and the second starts after the 5-s wait, by 75 s.
- The steps of `.github/scripts/edited-migrations-base.sh`, 2 minutes each, whose three fetches took 75.8 s together at the longest: a fetch that stalls ends at 65 s, or at 70 s where `timeout` kills it, and its second attempt runs only while the deadline leaves time, cut at the deadline.
