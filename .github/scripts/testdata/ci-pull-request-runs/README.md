# Fixtures for the pull-request runs script

The answers GitHub gives about a pull request and its runs, for `.github/scripts/ci-pull-request-runs.sh`
(its modes `cancel` and `same-head`; .github/ci-notes/ci.md#the-cancel-of-a-pull-requests-older-heads
and .github/ci-notes/ci.md#the-same-head-read-and-the-skip-run say what each does), read by its
harness, `.github/scripts/ci-pull-request-runs.test.sh`, and by the skip-run cases of
`.github/scripts/ci-ok.test.sh`, each through the stand-in `gh` of this directory.

These files were captured for pull request #7347 of INFRA-7844, before the router became the
configured graph of #7520, and are carried over byte for byte (each is the file of that branch's
commit `85a3cc527a28`); the runs, jobs and pull requests they hold are the ones they were read from.

Read from `cybermonklabs/legion` on 2026-12-05 between 19:50Z and 20:10Z with gh 2.98.0. Every read
is a GET but the two force-cancels below, which the implementer made on a run that had already
completed, so GitHub refused each and changed nothing. After a capture or a derivation each JSON
file was formatted with `bunx --package @biomejs/biome@2.5.15 biome format --write <file>`, as the
lint job's whole-tree Biome check requires; formatting changes no value.

## A case's directory

These files are the material; a case copies the ones it needs into a directory of its own under the
names the stand-in `gh` reads (`gh` in this directory, whose header gives the layout whole):
`pull-<k>.json` for the k-th read of the pull request, `snapshot-1/<status>.json` and
`snapshot-2/<status>.json` for the first and later live-status snapshots, `completed.json`, `head.json` for the runs at a head,
`run-<id>.json`, `jobs-<id>.json`, `cancel-<id>.http` and `compare-<base>...<head>.json`, with a
`.refused` file for a read refused at every attempt. A case edits a copy, never the file here: the
head of a pull request's read, a run's `created_at` or `head_sha`, and the like.

## The stand-in

`gh` answers those routes from a case's directory, `rate_limit` with both budgets left (so
`.github/scripts/gh-read.sh` reads a refusal as the call's own and waits for no reset), and a
refused read as GitHub's captured 404 of a pull request, `pull-404.json` on stdout and
`pull-404.stderr` on stderr with exit 1. It answers no other call: each exits 2, naming it. It is
hand-made, from the routes and shapes of the captures below.

The live snapshot changes when the harness's stand-in ten-second sleep marks the later phase.
It does not change for a count probe, a next page or a split created window within that phase.
The old one-call-per-snapshot answers and their consumer expectations are unchanged.

Run lists apply `event`, `head_sha`, `branch`, `status` and `created` before counting.
They serve real `per_page`-sized pages, at most 1000 rows of one filtered query, while `total_count` still counts the whole matching population.
An unpaginated `.total_count` probe is allowed; other list reads still require `--paginate`.

### Generated history-completeness cases

`.github/scripts/ci-pull-request-runs.test.sh history-completeness` runs only these cases.
The default harness also runs them.
They generate rows in their temporary case directories from the captured run template, keeping only the fields the consumer reads; no captured JSON file changes.

- Same-head selection has an older completed work source, this run, and 999 later completed skip runs.
  The capped first 1000 omit the work source.
  A whole read must find it and avoid duplicate work.
- Each live snapshot has a case whose older queued run is behind 1000 later same-head runs, split across two seconds.
  Only that snapshot holds the older-head source, so the other snapshot cannot hide an incomplete read.
  Each of the other four live statuses also has a short-leaf case.
- The recently completed list has the same capped history.
  Its older source must be logged as ended before the cancel, not silently omitted.
- Each reader also gets a short leaf, a leaf whose duplicate row fills the omitted source's place, and exactly 1000 distinct runs created in one second.
  The first two use `history_omit_ids` and optional `history_duplicate_ids` in the temporary answer document.
  These faults alter served rows after query filtering and counting, including in split windows.
  Thus the advertised count exceeds the number of distinct served IDs, even when the raw row count agrees.
  The single-second population cannot be accepted as complete merely because its advertised count equals its 1000 served rows.

Incomplete same-head reads must keep the existing successful, no-skip refusal warning, rather than report known absence.
Incomplete cancellation lists must keep the existing failing list-error outcome.
The script reads each of these lists through `.github/scripts/gh-runs-list.sh`; the short and exact-second cases' negative control is the script beside a copy of that helper that ignores `total_count`, taking its distinct served runs as the count, which accepts both lists.

## Captured

- `cancel-409.http`, the implementer's, the answer of a force-cancel of a run that has completed
  (run 47561315392, a completed `pull_request` run of `ci.yaml`, read at 19:50Z): 409
  `Cannot cancel a workflow run that is completed.`

  ```bash
  gh api -i -X POST repos/cybermonklabs/legion/actions/runs/47561315392/force-cancel > cancel-409.http
  ```

- `cancel-403.http`, the implementer's, the same force-cancel with a read-only token, through the
  broker's proxy, so its first block is the proxy's `HTTP/1.1 200 Connection established`: 403
  `Resource not accessible by integration`.

  ```bash
  agent-secrets GITHUB_READ --target cybermonklabs/legion --reason '...' -- sh -c \
    'k=$GITHUB_READ && unset GITHUB_READ && printf "Authorization: Bearer %s" "$k" |
     curl -sS -i -X POST -H @- https://api.github.com/repos/cybermonklabs/legion/actions/runs/47561315392/force-cancel' > cancel-403.http
  ```

  INFRA-7844's plan named these two `cancel-409.json` and `cancel-403.json`. Each is an HTTP answer
  (status line, headers, body), which Biome's whole-tree check refuses to read as JSON, so they keep
  their bytes and take the suffix `.http`, as the two hand-made answers below do.

- `pull-404.json` and `pull-404.stderr`, GitHub's refusal of a pull request that does not exist, as
  gh prints it (it exits 1), which the stand-in prints for every refused read. Captured for the
  selector's harness of #7347 (`testdata/ci-scope/` at `85a3cc527a28`) and carried over unchanged:

  ```bash
  gh api repos/cybermonklabs/legion/pulls/999999999 > pull-404.json 2> pull-404.stderr
  ```

- `pull-7307.json`, the open pull request #7307 (`legion/INFRA-7838`), found as an open pull request
  with two runs at its head among the `pull_request` runs of `ci.yaml` created in the four hours
  before 20:02Z (`gh api --paginate "repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=pull_request&created=>=2026-12-05T16:02:24Z&per_page=100"`).
  It keeps the fields the runs script reads: `number`, `state`, `draft`, `created_at`, `head` (its
  `ref`, `sha` and `repo.full_name`) and `base` (its `ref` and `sha`):

  ```bash
  gh api repos/cybermonklabs/legion/pulls/7307 \
    --jq '{number, state, draft, created_at, head: {ref: .head.ref, sha: .head.sha, repo: {full_name: .head.repo.full_name}}, base: {ref: .base.ref, sha: .base.sha}}' > pull-7307.json
  ```

- `runs-head.json`, the runs of #7307 at its head `a8cd52e2…`: run 47562656293, `queued`, created
  19:58:43Z, and run 47562673229, `pending` behind it in its group, created 19:58:54Z:

  ```bash
  gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=pull_request&head_sha=a8cd52e24e851015ee8ff157d8ab0912f159fe17&per_page=100' > runs-head.json
  ```

- `runs-in_progress.json`, a branch with a run in progress, `legion/INFRA-7905` (#7256, run
  47556306227):

  ```bash
  gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=pull_request&branch=legion/INFRA-7905&status=in_progress&per_page=100' > runs-in_progress.json
  ```

- `runs-pending.json` and `runs-queued.json`, read at 20:02:49Z (19 runs pending, 69 queued), each
  cut to #7307's run in it, 47562673229 and 47562656293:

  ```bash
  gh api --paginate "repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=pull_request&status=<status>&per_page=100" > runs-<status>-raw.json
  jq '.workflow_runs |= map(select(.id == <id>)) | .total_count = (.workflow_runs | length)' runs-<status>-raw.json > runs-<status>.json
  ```

- `runs-closed-pr.json`, runs 47345923857 and 47345470087 of 2026-12-04, both `cancelled`, of pull
  request #7123 (`legion/INFRA-6586-leakguard`), which merged at 2026-12-05T17:10:19Z, so GitHub gives
  them `pull_requests: []` now. They serve only as the closed pull request's runs of S7 and C4:

  ```bash
  gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=pull_request&head_sha=0007b54793fe359dd751a24c3ff0f2b63c48df49&per_page=100' > runs-closed-pr.json
  ```

- `runs-completed.json`, the completed answer of C28: run 47558911048 of #7295, `cancelled`, created
  19:19:22Z, updated 19:29:26Z:

  ```bash
  gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=pull_request&branch=infra-4015/agents-card-snapshot&status=completed&created=>=2026-12-04T20:02:49Z&per_page=100' > runs-completed.json
  ```

- `jobs-ready.json` (run 47555246836 of #7289, ready, `success`; `changes`, `lint / lint`,
  `pr-title`, `changelog-fragments` and `ci-ok` succeeded), `jobs-draft.json` (run 47560272072 of the
  draft #7298: `changes` skipped, `ci-ok` failed) and `jobs-cancelled.json` (run 47345470087,
  cancelled):

  ```bash
  gh api --paginate "repos/cybermonklabs/legion/actions/runs/<id>/jobs?filter=latest&per_page=100" \
    --jq '.jobs[]' | jq -s . > jobs-<name>.json
  ```

- `compare-ahead.json` and `compare-behind.json`, over `a0e2b05e…` and its child `4c4b5987…` on
  `legion/INFRA-7843`: `ahead` by 1, and `behind` by 1:

  ```bash
  gh api 'repos/cybermonklabs/legion/compare/a0e2b05e40e6eec97bac0211a367718b421879b4...4c4b5987a486877e83a03d4c0b89911be30f8096' | jq 'del(.files[].patch)' > compare-ahead.json
  gh api 'repos/cybermonklabs/legion/compare/4c4b5987a486877e83a03d4c0b89911be30f8096...a0e2b05e40e6eec97bac0211a367718b421879b4' | jq 'del(.files[].patch)' > compare-behind.json
  ```

  Each file's `patch` is dropped: the script reads only `status`, and `.github/scripts/ci_citations.py`
  reads every text file under `.github/`, a diff's text among them, as this repository's own.

## Derived from a capture

- `runs-waiting.json` and `runs-requested.json`: no `pull_request` run of `ci.yaml` stood in
  `waiting` or `requested` at 20:02:49Z (both reads answered `total_count` 0), so each is
  `runs-pending.json` with `jq '.workflow_runs[0].status = "waiting"'`, or `"requested"`.
- `runs-fork.json`, a fork's runs: `runs-head.json` with
  `jq '.workflow_runs |= map(.head_repository.full_name = "JasonGross/legion" | .pull_requests = [])'`.
  Two fields, not one: GitHub lists no pull request on a fork's run (the script's header says how
  it finds a fork's runs), and a fork's run that named one would test a case GitHub does not give.
- `runs-rerun.json`, a re-run's run (C22): `runs-in_progress.json` with
  `jq '.workflow_runs[0].run_attempt = 2 | .workflow_runs[0].run_started_at = "2026-12-05T20:02:49Z"'`;
  `created_at` stays, and `run_started_at` "Resets on re-run", as GitHub's workflow-run schema says.
- `jobs-skip.json`, a skip run's jobs, hand-made until a live skip run (Verification's `c-same-head`)
  gives one to capture: `jobs-ready.json` with every job but `changes`, `ci-ok`, `pr-title` and
  `changelog-fragments` that had not ended `skipped` given the fields of a skipped job of that capture:

  ```bash
  jq 'map(if (.name | IN("changes", "ci-ok", "pr-title", "changelog-fragments")) or .conclusion == "skipped" then .
          else .conclusion = "skipped" | .steps = [] | .runner_id = null | .runner_name = null
            | .runner_group_id = null | .runner_group_name = null | .started_at = .created_at | .completed_at = .created_at end)' \
    jobs-ready.json > jobs-skip.json
  ```

- `jobs-skip-entry.json`, a skip run's jobs beside one entry of #7520's `shard` job, which the
  jobs API names by `shard (${{ matrix.entry.entry }})`, as `shard (x86-64-1)`; no run of the
  configured graph's `ci.yaml` was captured here. It is `jobs-skip.json` with one job added: the
  captured `lint / lint` job of `jobs-ready.json`, which ended `success`, under that name, its
  only changed field:

  ```bash
  jq --slurpfile ready jobs-ready.json '. + [$ready[0][] | select(.name == "lint / lint") | .name = "shard (x86-64-1)"]' \
    jobs-skip.json > jobs-skip-entry.json
  ```

- `compare-diverged.json` is `compare-ahead.json` changed by `jq '.status = "diverged" | .behind_by = 1'`,
  hand-made in those two fields: no two commits of the repository with a small diff diverge where a
  read found them. Its `commits`, `files` and `merge_base_commit` stay those of the `ahead` answer.

## Hand-made

- `cancel-202.http`: the 202 GitHub documents for a force-cancel, whose body is an empty object
  (github/rest-api-description at `b92256ce46b5b43d8b43e016c9a8158167a23b0a`,
  `descriptions/api.github.com/api.github.com.json`,
  `paths["/repos/{owner}/{repo}/actions/runs/{run_id}/force-cancel"].post.responses["202"]`), in the
  frame of `cancel-409.http`: status line `HTTP/2.0 202 Accepted`, the same headers with
  `Content-Length: 2`, body `{}`. A real 202 cancels a live run, so none is captured.
- `cancel-500.http`: status line `HTTP/2.0 500 Internal Server Error`, the headers of
  `cancel-409.http` with `Content-Length` set to the body's bytes, and a body in the shape of the two
  captured answers (`message`, `documentation_url`, `status`; the schema's `basic-error`):
  `{"message":"Server Error",…,"status":"500"}`. No call makes GitHub answer 500 at will.
- `event-synchronize.json` (synchronize), `event-ready_for_review.json` (ready_for_review),
  `event-reopened.json` (reopened) and `event-fork.json` (a fork's synchronize), the payloads `$GITHUB_EVENT_PATH` holds, from the schemas
  `webhook-pull-request-synchronize`, `webhook-pull-request-ready-for-review` and
  `webhook-pull-request-reopened` of github/rest-api-description at `b92256ce`
  (`components.schemas` of the same file), since no API returns a past run's payload. Each holds
  every top-level property its schema requires (`action`, `number`, `pull_request`, `repository`,
  `sender`, and `before` and `after` for `synchronize`), and of those objects only what the
  workflows and scripts read: of `pull_request` its `number`, `state`, `draft`, `created_at`, `head`
  (`ref`, `sha`, `repo.full_name`, `repo.fork`) and `base` (`ref`, `sha`, `repo.full_name`); of
  `repository` its `full_name`, `name`, `owner.login`, `default_branch` and `fork`; of `sender` its
  `login` and `type`. The first three are #7307's, from `pull-7307.json`, with `before`
  `9c5733ac…`, the parent of its head on its branch
  (`gh api repos/cybermonklabs/legion/pulls/7307/commits`). `event-fork.json` is a `synchronize` of
  the fork's pull request #2653 (`JasonGross/legion`), with `before` `d4c7fc90…`, the parent of its
  head `7837abb7…` (`gh api --paginate 'repos/cybermonklabs/legion/pulls/2653/commits?per_page=100'`).
  The cancel step prints its own head and `before` on its `this run:` line, so the log of its first
  live run can be compared with these files.
