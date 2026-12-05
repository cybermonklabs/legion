# W2b: the reading's join, `limits` and `audit`, with fixtures and cases

## Target

Plan item W2 (plan-v13.md lines 75-118) but its `read` bullet, which is built: the join, the identity and its alias table, the successful-run rule with its log check, `limits`, `audit`, the fixtures and every case of "Cases of `step-limits.test.sh` for the reading". Read also the spec's Design part "Step limits" (`/legion/scratch/tmp/infra7846-impl.NH1miS/spec.md`) for the fallback rules and the step-kind table.
Files in scope: `.github/scripts/step-limits.py`, `.github/scripts/step-limits.test.sh`, `.github/scripts/testdata/step-limits/` (new fixture directories and README rows), the gate `.github/ci-gates/test.step_limits_test.py` if its subjects change.
Not in scope: `pairs` (W8a), and any workflow change.

## Change

1. The join, the identity rule (W1's step key; the alias table maps an identity that changed in the window to the head's identity, each row with its reason), the leg, the unmatched records and the successful-run rule exactly as W2's bullets say, reading the cache that `read` writes. A continue-on-error step's samples are read longest first, each kept only when its job's log has no `##[error]` line from the step's `started_at` to one second past its `completed_at`; logs come through the same cached client (`gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/<id>/logs`), and only the longest few samples of such a step need one. A log that cannot be read makes its sample unknown and unused.
2. `limits --cache <dir> --end <T0>` writes the TSV that W1's `check --limits` reads (keep W1's header contract; add the columns W2 names: identity, number of successful runs, the longest one's run, job, step number and seconds, the rule and fallback used, the raw value, the rounding, the floor, the clamp, the final limit), and prints the named steps (clamped, 30-day, step-kind, same-command, 5-minute, bounded) and the unmatched records. It exits non-zero while any file is `unread`. It names the files whose steps need the 30-day read, and reads that second cache when it is given (`--cache-30 <dir>` or as you design it).
3. The bounded-step formula with its two cases from W1's `BOUNDS` table (alone: `ceil(bound/60)`; other work: `ceil((bound + 1.5 × longest)/60)`; both with the 2-minute floor; a step that does not fit below its smallest job limit less 1 is named with the smaller bounds it needs, and no job limit rises: decision D11).
4. `audit --start <t> --end <t> --cache <dir>` as W2 says (merge-group runs of `ci.yaml` in the interval; each listed step that ran, against its limit at the merge, each that ran past it, and each listed step that ran in none).
5. Fixtures: capture each run W2 lists with the three commands it gives (REST jobs, GraphQL steps, the files at the run's head) and job 143795552985's log trimmed to its step, trim each to the jobs a case uses, and write each command in `testdata/step-limits/README.md`. Keep the fixtures small. A case reads the fixtures through the same code path as a real cache (lay them out as a cache, or give the client a fixture source), never through a second parser.
6. Every case title of W2's "Cases of `step-limits.test.sh` for the reading", printed as `case: <title>`, with the numbers the plan gives (a 38-s longest gives 2, a 405-s longest gives 11, 405 s in a 10-minute job gives 9; `install-frozen-bun.sh 90` gives 4; `install-omp` gives 4; `install-zsh` gives 2; job 145070187774 gives one 9-s sample to `ci-job-daemon-go.yaml#daemon-go-race-legs` leg 4; the re-run pair of run 47269265955 gives one sample; the audit flags job 144788370169's `Install tmux` against a 5-minute limit).

## Acceptance

- `step-limits.test.sh` passes, every W2 reading case among its `case:` lines; W1's cases still pass.
- Against the small smoke cache W2a's worker left (if any) or a fresh `read` of a small window, `limits` runs end to end and prints rows; paste a few rows and the counts by rule.
- `audit` over the same small cache runs; paste its head.
- The shared context's checks pass, and the fixtures stay below 1 MB in all.
- Keep GitHub reads for the fixture capture below 400 REST calls and 400 GraphQL points.

## Where an earlier worker stopped (read this first)

An earlier worker on this brief was stopped by a pod replacement. Its edits are in the working copy now (uncommitted): small preparatory changes to `step-limits.py` (`BoundSpec.attempt_bound`, `_expand_matrix_legs(e2e_text=…)`, `StepRecord.uses`/`run`, `_Log(stream)`, `ActionsReader.job_log`, `cmd_read` calling `run_reading(...)`; `read`'s request keys and cache layout unchanged) and the trimmed fixtures under `.github/scripts/testdata/step-limits/` (`runs/`, `jobs/`, `steps/`, `heads/<sha>/…`, `head-60502d9f/…`, `logs/`). None of it was run: run `python3 -m py_compile` and `step-limits.test.sh` first, and fix what they find. Two files it meant to drop: `heads/f8b63c43…/.github/actions/setup-bun/action.yml` and `…/install-crane/action.yml`.
Its raw captures and scripts are in `/legion/scratch/tmp/w2b-capture.RFusNY/` (`capture.sh`, `trim.py <testdata dir>` rebuilds the trimmed fixtures, `show.py`, `keys.py`, the full logs); use them rather than read GitHub again.
Not written: the join, the alias table, the successful-run rule with its log check, `limits`, `audit`, the 30-day cache handling, the bounded-step formula function, every W2 case in `step-limits.test.sh`, the README rows with each capture command, the smoke runs, and a fix so `check --limits` skips `#` lines and reads the TSV's quotes literally.
Its notes:
- The alias table needs four rows mapping 6fe28d84-era identities to the head's: `bun install --frozen-lockfile` → `install-frozen-bun.sh <B>` (`claude-envoy`, `dispatch-browser.yaml#dashboard`); the apt tmux install → `install-tmux` (`daemon-go-legs`, `daemon-go-race-legs`, `pi-envoy`); the apt zsh install → `install-zsh` (`claude-envoy`, `dispatch-ui-harness`); `docker pull <image>` → `pull-test-images` with `images` (`claude-envoy`, `envoy-client`).
- In every fixture job the REST step records equal the GraphQL ones; workflow steps are numbered contiguously after the runner's first steps, and `Post` steps far past them.
- Job 143795552985 has 122 REST steps but the GraphQL capture returns 100; both are trimmed to step 18. Job 144172037457's step 8 ran 192 s against a 3-minute limit, its log's `##[error]` timeout line at 10:12:27.55Z.

The bounded-step cases test the formula function directly with the plan's numbers (bound 180 s, other work, longest 31 s → 4; 2 × 22 s, other work, 34 s → 2; `install-frozen-bun.sh 90`, alone → 4), never the live `BOUNDS` table's rows, which later items change.

The 7-day `read` is running again into `$TMPDIR/step-limits-2026-12-04T17:00:00Z` from a frozen copy of commit 387918ad's script: do not change `read`'s request keys or cache layout, and never write into that directory.
