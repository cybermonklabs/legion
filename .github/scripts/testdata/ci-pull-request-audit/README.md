# Captures for the same-head and older-head cancel audit

The answers GitHub gave about two pull requests and their `pull_request` runs of `ci.yaml`, in the
layout `.github/scripts/ci-pull-request-audit.py` describes in its docstring, read by its harness,
`.github/scripts/ci-pull-request-audit.test.sh`, through `--recount`.
The acquisition inventory schema is in `.github/ci-notes/ci.md`, "The pull-request audit".
They were captured before the parsers were written, and each parser reads the shape a file here has.

- Pull request #7347 (`legion/INFRA-7844`, closed): its runs 47597819278 and 47607201023 ran the
  cancel step "Cancel the runs of this pull request's older heads" of `changelog-fragments`, as
  INFRA-7844's branch wrote it, so their job logs hold the step's lines and the runner's
  `GITHUB_TOKEN Permissions` block. No older run of the pull request was live when either step ran.
- Pull request #7357 (`legion/INFRA-7988`, closed): its runs 47592403213 and 47592439740 are two
  runs at one head, `dd99f581…`, 28 seconds apart, the first a draft's run of the router before
  #7520, which started no work job and ended `cancelled`. That branch's `ci.yaml` had no cancel step.

Read from `cybermonklabs/legion` on 2026-12-07 between 15:58Z and 16:30Z with gh 2.98.0. Every read
is a GET. Three reads of a run's attempt jobs answered `502 Server Error` and were made again; the
files hold the answer of the read that succeeded. After the capture each JSON file was formatted with
`node_modules/.bin/biome format --write <file>` (Biome 2.5.15), as the lint job's whole-tree Biome
check requires; formatting changes no value.

The listing under `listing/` is a later, unformatted capture.
The `files.includes` exclusion in `biome.json` keeps its bytes unchanged.

## Captured

- `pulls/<n>.json`, for 7347 and 7357:

  ```bash
  gh api repos/cybermonklabs/legion/pulls/<n> --jq '{number, state, draft, created_at, closed_at, merged_at, head: {ref: .head.ref, sha: .head.sha, repo: {full_name: .head.repo.full_name}}, base: {ref: .base.ref}}' > pulls/<n>.json
  ```

- `runs/7347.json` and `runs/7357.json`, every `pull_request` run of `ci.yaml` of the branch
  (`legion/INFRA-7844`, 3 runs; `legion/INFRA-7988`, 14 runs):

  ```bash
  gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=pull_request&branch=<branch>&per_page=100' \
    --jq '.workflow_runs[] | {id, name, path, event, display_title, head_branch, head_sha, head_repository: {full_name: .head_repository.full_name}, run_attempt, status, conclusion, created_at, run_started_at, updated_at, pull_requests: [.pull_requests[] | {number}]}' \
    | jq -s . > runs/<n>.json
  ```

  GitHub lists no pull request under a closed pull request's runs, so `pull_requests` is empty in
  each; the audit finds a pull request's runs by its head repository and branch, as
  `ci-pull-request-runs.sh` does.

- `attempts/<run>-1.json` and `jobs/<run>-1.json`, for the runs of the window below (each has one
  attempt): 47586518756, 47597819278 and 47607201023 of #7347; 47587827936, 47592403213,
  47592439740 and 47605630824 of #7357. Each job's steps are kept for `changes` and
  `changelog-fragments`, the two jobs whose steps the audit reads:

  ```bash
  gh api repos/cybermonklabs/legion/actions/runs/<run>/attempts/1 \
    --jq '{id, run_attempt, event, head_sha, head_branch, status, conclusion, created_at, run_started_at, updated_at}' > attempts/<run>-1.json
  gh api --paginate 'repos/cybermonklabs/legion/actions/runs/<run>/attempts/1/jobs?per_page=100' \
    --jq '.jobs[] | {id, run_id, run_attempt, name, status, conclusion, created_at, started_at, completed_at, runner_id, steps: (if .name == "changes" or .name == "changelog-fragments" then [.steps[]? | {name, number, status, conclusion, started_at, completed_at}] else [] end)}' \
    | jq -s . > jobs/<run>-1.json
  ```

- `job-logs/145918846439.txt` and `job-logs/145948430060.txt`, the whole logs of the
  `changelog-fragments` jobs of runs 47597819278 and 47607201023, byte for byte (each begins with
  the byte order mark GitHub writes); the directory is not `logs/`, which the repository's
  .gitignore holds. gh refuses to print a log that holds terminal escape sequences unless it is
  told to:

  ```bash
  gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/<job>/logs > job-logs/<job>.txt
  ```

- `activity/7347.json` and `activity/7357.json`, every page of the branch's activity, from its
  creation to its last push:

  ```bash
  gh api --paginate 'repos/cybermonklabs/legion/activity?ref=refs/heads/<branch>&per_page=100' \
    --jq '.[] | {id, ref, before, after, timestamp, activity_type, actor: .actor.login}' | jq -s . > activity/<n>.json
  ```

- `listing/ci-audit-run-list.json`, the complete response page for one head:

  ```bash
  gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=pull_request&head_sha=b44953014a0b38d19166125b14277a0971af98e5&per_page=100'
  ```

  Its SHA-256 is `e2e4e2454be2636cbffcc9fd04db6308aacea7c9138d2b645e3f1a2fee111273`; its size is 13,735 bytes.
  Its `total_count` and distinct run count both equal 1.
  The file is copied byte for byte from the captured response, not formatted or reduced to the fields the audit reads.
  Its source artifact is `dispatch://INFRA-7843/artifact/ci-audit-run-list-e2e4e245-json`.

## Hand-made

- `meta.json`, the window the recount judges: `cybermonklabs/legion` from 2026-12-06T00:00:00Z to
  2026-12-06T05:00:00Z, which holds the seven runs above and no other run of the two pull requests.

- The harness's `derived-stage-*`, `derived-window-*` and `derived-branch-*` cases are derived, not captured.
  They copy the listing's response envelope and run shape, then substitute the built-in `Case` builder's pull requests, branches, heads, timestamps, attempts, jobs and logs.
  The mismatch responses advertise more runs than their distinct rows.
  The cap responses contain 1,000 distinct rows, with complete child responses, refused child responses or an indivisible second as the case requires.
  The duplicate-page responses repeat a page while advertising a second distinct run.
  The boundary responses place runs on the split and window boundaries.
  Initial-window fillers have no resolved pull request; branch-history fillers ended before the measurement window and need no attempt reads.
  A complete split must expose the omitted run's failed cancel step, not merely satisfy a row-count assertion.
  The stand-in applies the requested `created` bounds inclusively, as GitHub does, and records each route, its bounds and the response it served.
  Stage cases refuse a selected GET or remove one saved input, then judge both the live result and its saved answers through the existing CLI.

- The ownership recount uses the built-in `Case` builder's complete synthetic inventory.
  Its control owns the known initial run; its negative changes only that run's head repository while keeping the ID in the branch list.
  The negative must remain unresolved rather than passing with no judged runs.

## What the recount of these files shows

Verdict `unresolved`: these legacy captures have no `population.json`, so the recount cannot establish population completeness.
They remain readable for partial findings, but cannot pass without source-supplied inventory.
The recount does not manufacture that inventory from the captured files.

The two recorded cancel steps ended `success`, and each job's permissions block lists `Actions: write`.
No eligible older attempt among the recorded runs outlived either step, so those comparisons hold no opportunity and prove no cancellation's effect.
The two runs at `dd99f581…` are one same-head event that met a live earlier attempt, with no duplicate work, since the first started no work job.
Run 47592403213's cancel, which no recorded request names (the router before #7520 cancelled it by its group), is listed as unattributed.
The harness holds the unresolved completeness verdict and each of these partial findings.
