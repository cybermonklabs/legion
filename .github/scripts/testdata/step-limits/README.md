# Fixtures for `step-limits.test.sh`

Each file under `c49a397a/` is a committed copy from cybermonklabs/legion commit `c49a397a` (the parent head of #6900), trimmed to the jobs that `step-limits.test.sh`'s offline negative-control cases read, so the harness runs without git history in CI's one-commit-deep checkout.

## Implementation modules

`python3 .github/scripts/step-limits.py <subcommand>` is the CLI; it holds argparse and `main`.
The harness imports each implementation from the module that defines it:

- `step_limits_inventory.py`: step classification, static inventory, and `list`, `check`, `fetches`, `bun-installs`, `retries` and `pairs`.
- `step_limits_read.py`: Actions API reads and cache writers.
- `step_limits_sizing.py`: the timing join, limit arithmetic, `limits`, `rebound` and `audit`.
- `step_limits_bounds.py`: BOUNDS entries and their sizers, including tree-keyed ladder and per-item readers.
- `step_limits_yaml.py`: shared YAML reading, matrix resolution and identity helpers.

Imports run from the CLI to sizing, reading and inventory, from reading to inventory, from inventory and sizing to bounds, and from those modules to the shared YAML helpers.
The YAML helpers import none of the other step-limits modules.

## Neutral keys in the captures

This repository is public, so its captures name no deployment's Dispatch key (AGENTS.md, "Conventions").
Where a capture held such a key, it now reads the neutral key `ACME` with the same number, and nothing else in the file changed.

- The copied workflow files under `c49a397a/`, `head-60502d9f/` and `heads/` keep the jobs, steps and values the sections below name, as their commit holds them.
  Nine comment lines changed: each names an issue as `ACME-<n>` where the commit's comment named it by the deployment's key.
  So each of the five files that hold those lines is no longer byte for byte the file at its commit, and its git blob id differs from that file's, but YAML parses both to the same data, since comments carry none.

- In `runs/`, `jobs/` and `run-objects/46801611985.json`, each `head_branch` of the form `legion/<key>-<n>` reads `legion/ACME-<n>`, with the rest of the branch name as captured (`legion/ACME-5581-stacked-merge`).
  No other byte changed: each file is the trimmed capture the sections below describe.
  `step_limits_read.py` copies each run's `head_branch` into a reading's cache, but neither `step_limits_sizing.py`'s join of a run's jobs to the steps of the files at the run's revision nor its limit arithmetic uses that field, so no case depends on the opaque project prefix.

The bytes as captured, deployment keys included, are kept outside this repository, with the private evidence of the issue that [pull request #7157](https://github.com/cybermonklabs/legion/pull/7157) links.

## Source commands

Each file was captured on 2026-12-04 from the local git store with `git show c49a397a:<path>`:

- `c49a397a/.github/actions/pull-test-images/action.yml`: whole file from `git show c49a397a:.github/actions/pull-test-images/action.yml`.

- `c49a397a/.github/workflows/image-candidate.yaml`: whole file from `git show c49a397a:.github/workflows/image-candidate.yaml` (job `listener`, holding the `skopeo inspect --raw` loop).

- `c49a397a/.github/workflows/ci-job-envoy-go.yaml`: from `git show c49a397a:.github/workflows/ci-job-envoy-go.yaml`, trimmed to jobs `envoy-go-legs`, `envoy-go-alone`, and `envoy-go-natslive` (the `Pull test container images` steps with no step limit).

- `c49a397a/.github/workflows/dispatch-browser.yaml`: from `git show c49a397a:.github/workflows/dispatch-browser.yaml`, trimmed to jobs `shard`, `alone`, `multiprocess`, `embedder` and `visual`, each with the lines below its key up to the next job's key (job `multiprocess` holds the direct `docker pull` step; the five hold the 7 first reads of an artifact whose second reads run on the first read's outcome alone, which the `pairs` cases read).

- `c49a397a/.github/workflows/ci-job-dispatch-two-builds.yaml`: from `git show c49a397a:.github/workflows/ci-job-dispatch-two-builds.yaml`, trimmed to jobs `dispatch-two-builds` and `dispatch-two-builds-same`, each with the lines below its key up to the next job's key (the two checkouts whose second attempts run on the first attempt's outcome alone, which the `pairs` cases read).

- `c49a397a/.github/workflows/ci-job-daemon-go.yaml`: from `git show c49a397a:.github/workflows/ci-job-daemon-go.yaml`, trimmed to job `daemon-go-race-legs` (PostgreSQL signing key `curl` step).

- `c49a397a/.github/workflows/browser-image.yaml`: from `git show c49a397a:.github/workflows/browser-image.yaml`, trimmed to job `build` (bare `crane config` and `crane manifest` steps).

- `c49a397a/.github/workflows/release-envoy-listener.yaml`: from `git show c49a397a:.github/workflows/release-envoy-listener.yaml`, trimmed to jobs `docker_push` and `image_index` (with the `strategy: &image_platforms` anchor block from lines 173-180 inlined verbatim so the trimmed YAML is self-contained; holds the `skopeo inspect --raw` loop and the bare `docker buildx imagetools inspect` step).

## The reading's captures

The reading's cases of `step-limits.test.sh` read the runs below, each read on 2026-12-04 (plan item W2).
The harness lays the runs a case names out as a `read` cache, through `step_limits_read.py`'s own cache writers, so `limits` and `audit` read them by the code that reads a real reading.
Each file is trimmed to the jobs the cases use.

| Run | Event | Head | File | Jobs kept |
| --- | --- | --- | --- | --- |
| 47083137095 | `merge_group` | `cbfe6ae4` | `ci.yaml` | `changes` 144172037457 |
| 47255381305 | `merge_group` | `12794450` | `ci.yaml` | `daemon-go / daemon-go-race (leg 2)` 144788370169 |
| 46971203955 | `merge_group` | `f8b63c43` | `ci.yaml` | `claude-envoy / claude-envoy` 143792159756, `tool-fallback-arm / tool-fallback-arm` 143795553000, `dispatch-two-builds / dispatch-two-builds` 143792163343, `proof-sdk-offline / proof-sdk-offline` 143792162388, `tool-fallback / tool-fallback` 143795552985 (its steps up to 18) |
| 47327819035 | `pull_request` | `1bd63079` | `dispatch-unit-repeat.yaml` | `harness lane, round 1` 145023424553, `web lane, round 1` 145023424831, `web-cold lane, round 1` 145023425012 |
| 47270552711 | `pull_request` | `3b929cbf` | `codeql.yaml` | `Analyze` 144831857155 |
| 47336879925 | `pull_request_review` | `64c76929` | `large-pr-lanes.yaml` | `approval / daemon-go / daemon-go-race (leg 4)` 145070187774 |
| 47269265955 | `pull_request`, attempt 2 | `cc0bdda1` | `ci.yaml` | `changes` 144833580061 (attempt 1) and 144874062531 (attempt 2) |

Each run's files, and the command that captured each:

- `runs/<run>.json`: from `gh api repos/cybermonklabs/legion/actions/runs/<run>`, the fields `read` keeps of a listed run (`id`, `node_id`, `path`, `event`, `status`, `conclusion`, `created_at`, `run_attempt`, `head_sha`, `head_branch`).

- `run-objects/46801611985.json`: a `pull_request` run of `ci.yaml` whose `referenced_workflows` name its merge commit, the commit whose workflow files the run ran, not its `head_sha`, captured on 2026-12-05 with `gh api repos/cybermonklabs/legion/actions/runs/46801611985 --jq '{id, node_id, path, event, head_sha, head_branch, referenced_workflows}'`.
  Its head is `f96db88a`, and each of its 45 referenced workflows names `959b95fd` at `refs/pull/6420/merge`.

- `jobs/<run>.json`: the REST jobs, `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/<run>/jobs?filter=all&per_page=100'` (for run 47336879925, `per_page=30`), its pages one after another as gh prints them, each page holding the kept jobs alone and a page that holds none left out.

- `steps/<run>-1.json`: the first page of the GraphQL steps, `gh api graphql -F id="$(gh api repos/cybermonklabs/legion/actions/runs/<run> --jq .node_id)" -f query='query($id: ID!) { node(id: $id) { ... on WorkflowRun { databaseId runNumber checkSuite { checkRuns(first: 100, filterBy: {checkType: ALL}) { pageInfo { hasNextPage endCursor } nodes { name databaseId steps(first: 100) { nodes { number name status conclusion startedAt completedAt } } } } } } } }'`.

- `steps/<run>-<n>.json`: each next page, `gh api graphql -F id=<the run's node_id> -F after=<page n-1's endCursor> -f query='query($id: ID!, $after: String!) { node(id: $id) { ... on WorkflowRun { databaseId runNumber checkSuite { checkRuns(first: 100, after: $after, filterBy: {checkType: ALL}) { pageInfo { hasNextPage endCursor } nodes { name databaseId steps(first: 100) { nodes { number name status conclusion startedAt completedAt } } } } } } } }'`.
  Every page is kept, a page that holds no kept job too, since each page's `endCursor` leads to the next.

- `heads/<head_sha>/<path>`: each workflow and action file the kept jobs use, at the run's head, `gh api 'repos/cybermonklabs/legion/contents/<path>?ref=<head_sha>' -H 'Accept: application/vnd.github.raw'`.
  A workflow file keeps the text before its `jobs:` key and the kept jobs (with the jobs of `ci.yaml` and `large-pr-lanes.yaml` that call them), each with the comment lines just above its key; `codeql.yaml` and `dispatch-unit-repeat.yaml` are whole.
  `heads/f8b63c43…/.github/actions/setup-bun/action.yml` and `…/install-crane/action.yml` are whole: through them a case's tree classes the steps that use them as `in`.

The GraphQL capture asks no check run's `id`, `startedAt`, `completedAt` or `conclusion`, which `read`'s own query asks.
The harness takes them from the REST job of the same id: a job is its check run, and the case "the GraphQL steps equal the REST steps of each fixture job" holds the two captures' steps equal.
Job 143795552985 has 122 steps in its REST record and 100 in its GraphQL page (`steps(first: 100)`): both are trimmed to its step 18, the step its case reads.

The job logs, in `job-logs/<job>.txt` (the repository's `.gitignore` ignores a `logs` directory and `*.log`), each from `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/<job>/logs`, trimmed to the lines of one step:

- `job-logs/143795552985.txt`: lines 910 to 960, its step 18 (`Run ./base/.github/actions/install-crane`, 21:30:29Z to 21:30:31Z), whose `##[error]` lines at 21:30:31.52Z drop that step's sample.

- `job-logs/144172037457.txt`: lines 24305 to 24323, its step 8 (`Install dependencies`, 10:09:15Z to 10:12:27Z) up to its timeout's `##[error]` line at 10:12:27.55Z.

- `job-logs/144833580061.txt`: lines 24493 to 24530, its step 8 (`Install dependencies`, 05:25:03Z to 05:25:07Z), which holds no `##[error]` line.

`head-60502d9f/` holds files of commit `60502d9f`, from the local git store with `git show 60502d9f:<path>`: `.github/workflows/ci.yaml` trimmed to its jobs `claude-envoy` and `daemon-go`, `.github/workflows/ci-job-claude-envoy.yaml` to `claude-envoy`, `.github/workflows/ci-job-daemon-go.yaml` to `daemon-go-race-legs`, and `.github/actions/install-tmux/action.yml` and `.github/scripts/install-frozen-bun.sh` whole.
It is the head the alias table maps the window's identities to (`install-frozen-bun.sh 90`, `install-tmux`), and the tree whose 5-minute `Install tmux` limit `audit` holds job 144788370169 against.

## The files a tree's bounds are sized from

`step_limits_bounds.py` sizes a step's ladders from the `.github/ci-tools.yaml` of the tree it reads, so each tree above whose steps fetch through `ci_tools_fetch` holds its commit's: `c49a397a/`, `head-60502d9f/`, and under `heads/` those of `12794450`, `1bd63079`, `64c76929`, `cbfe6ae4`, `cc0bdda1` and `f8b63c43`.
Each is trimmed to the rows that tree's steps fetch, and each row to the keys a fetch's ladders are sized by, `name`, `primary`, `primary_member`, `second_source` and `max_time`, as the commit holds them.
Each was captured on 2026-12-06 with `git show <commit>:.github/ci-tools.yaml`: `c49a397a`'s and `60502d9f`'s from the local git store, and each of `heads/` from a scratch repository after `git fetch --depth 1 --filter=blob:none https://github.com/cybermonklabs/legion.git <head>`.
`heads/f8b63c43…/.github/scripts/ci-tools-proof.sh` holds that commit's `STAGED_ROWS` line, the one line of it `step_limits_bounds.py` reads, below a shebang and the ShellCheck directive a line used nowhere else in the file needs.

## Trees written for the cases

`reads/`, `e2e-legs/`, `pairs/` and `ci-images/` are copies of no commit: each is written for the cases of `step-limits.test.sh` that hold a rule of `list`, of `pairs` or of a bound on a tree of their own, not on the step names, counts or limits of the real tree.
Each step name in them is the tree's own.

- `reads/.github/workflows/ci.yaml`: one job whose steps are each in through one kind of read.
  `Install the tool from its script` uses `reads/.github/actions/install-tool`, whose step runs the `install.sh` beside it, which calls `ci_tools_fetch`.
  `Read the manifest through registry_read` and `Read the latest index through release-push.sh` make a registry read in their own run, the first through `registry_read` and the second through `release-push.sh registry-read`.
  `Read the tags through gh_read` runs `reads/.github/scripts/read-tags.sh`, named from `$GITHUB_WORKSPACE`, which reads the remote's tags through `gh_read`.
  `Check the image package` runs `reads/.github/scripts/check-ci-images.sh`, whose program for python3 reads a manifest through `urllib.request.urlopen`.

- Rows of `.github/scripts/step_limits_inventory.py#FETCH_EXPLICIT_TABLE` name three paths that files here carry, and each of those files holds a line its row maps as a read.
  `reads/.github/workflows/image-candidate.yaml` holds a `skopeo inspect --raw`.
  `reads/.github/workflows/release-envoy-listener.yaml` holds a `skopeo inspect --raw` and a `docker buildx imagetools inspect`.
  `reads/.github/scripts/check-ci-images.sh` holds a `urlopen` in the program it hands python3.
  A change to one of those rows changes its line here.

- `e2e-legs/.github/workflows/e2e.yaml`: a `proof` job whose matrix is `fromJSON` of the rows its `select` job writes, as the real e2e.yaml's is, with a step with no `if:`, a step on `contains(matrix.apt, 'tmux')`, and a step on `matrix.apt != '' && matrix.apt != 'tmux'`.
  `e2e-legs/.github/e2e-scripts.json` holds five hosted rows: no `apt` word at 10 and 75 minutes, `tmux` at 20, and `postgresql-client` at 25 and 35.

- `pairs/.github/workflows/second-paths.yaml`: three jobs, each of whose second paths runs only on its guard's cut.
  In `checkout` a checkout with a limit of 2 minutes continues on error, its guard names that step's display name and limit in its env (`FIRST_STEP` and `FIRST_STEP_MINUTES`), and a step that ends what the first checkout left and the second checkout run on the guard's cut.
  In `runner` an artifact's first read has a limit of 3 minutes, its guard runs `first-try-cut.sh` with that name and limit, and the second read runs `dispatch-browser-fetch-artifact.sh` on the cut.
  In `boxed`, whose container mounts the runner's home read-only, the binaries' first read has a limit of 3 minutes and the dashboard's one of 2, and the dashboard's second read is `actions/download-artifact` again.
  The cases change copies of it, one rule at a time: the guards of `checkout` and `runner` taken away and their second paths run on the first step's outcome, the names of the first reads taken away, and the container's mount taken away.

- `pairs/.github/workflows/ci-job-tool-fallback.yaml` and `pairs/.github/workflows/ci-job-tool-fallback-arm.yaml` carry the two file names whose installs `pairs` lists (`.github/scripts/step_limits_inventory.py#TOOL_FALLBACK_FILES`).
  In `tool-fallback` the head's install with an id is read by a `ci-tools-proof.sh report` step that is given its limit as `--limit-minutes`, the merge base's crane and setup-bun installs (`./base/`) by a `tool-fallback-nowhere-controls.sh` step that is given each limit as the env entry `<NAME>_LIMIT_MINUTES` beside the `<NAME>` that reads its outcome, and the head's helm install, which does not continue on error, by nothing.
  In `tool-fallback-arm` two `setup-bun` installs do not continue on error.
  A case raises, in a copy, the limits of the install the report step reads and of the merge base's setup-bun.

- `ci-images/.github/ci-images.yaml`: seven rows.
  Four are copies: an image that is no Go named by tag, another named by digest alone, a `library/golang` named by tag, and a `library/golang` named by digest alone, which claims no Go (`.github/scripts/ci_images.py#upstream_go`) and so has no config read.
  Three are rows this repository builds.
  So `mirror-ci-images.sh` makes 2 × 4 + 1 = 9 registry reads and `check-ci-images.sh package` makes 1 + 7 + 3 = 11 (`.github/scripts/step_limits_bounds.py#mirror_image_reads` and `.github/scripts/step_limits_bounds.py#package_check_reads`), each in a window of 120 s.
  `ci-images/.github/workflows/ci-job-ci-images.yaml` runs the two in one job whose limit, 10 minutes, is too small for either step's every read, so each takes one read's window and its run (D15).

The "Determine latest" case copies that step from the working tree's `release-envoy-listener.yaml` into its own temporary workflow.
With the identity entry, it keeps one read's 120-s window, its longest run and the 3-minute limit, and its note counts the two initial reads and the runtime commit loop.
Without that entry, `list` refuses the fixture copy by step name: the call of its own `image_digest` function inside the `while` loop is a registry read.
