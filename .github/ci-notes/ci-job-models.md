# Notes for the formal-models-deep job

`.github/workflows/ci.yaml`'s job `formal-models-deep` calls `.github/workflows/ci-job-models.yaml`,
which runs the `deep` stage of every formal model of `tests/models/manifest.json`: a job that routes
each leg (`formal-models-deep-select`), one job per leg (`formal-models-deep`), and a verdict
(`formal-models-deep-verdict`).

## The deep run

The deep stage runs daily on main, on ci.yaml's schedule (`37 16 * * *`; scheduled runs start hours
after the cron), and on a dispatch: `gh workflow run ci.yaml --ref <ref> -f job=formal-models-deep`,
with `-f formal-models-models='<id> <id>'` to run some models alone. This is INFRA-6551's approved v9
R5 ("A run on `main` at a set time runs every model at its `deep` depth … with new random seeds,
which the run records") in the shape of its v16 design, a job of the shared `ci-job-models.yaml`
called by ci.yaml's job of that name. Two facts put it in ci.yaml rather than a workflow of its own:

- INFRA-6586's result route (spec v69, R5 and R6; pull request #11135) admits results only from runs
  of ci.yaml. A `schedule` run is one, and its reporting step may sit in a called file.
- GitHub starts a `workflow_dispatch` only of a workflow on the default branch. Through ci.yaml's
  dispatch, a branch's deep legs run before they merge.

The deep `simulate` stage keeps no `seed`, so each run picks a new one, and the report records it.

No merge, gate or approval waits for the job: it is not in `ci-ok`'s `needs`, and
`.github/scripts/ci-route.test.sh` exempts it from the verdict by name. Its failure fails the
workflow run.

A dispatch naming `formal-models-deep` starts no other job of ci.yaml. `targets`' `if:` ends in
`&& inputs.job != 'formal-models-deep'`, with its former condition in parentheses, because `&&` binds
tighter than the `||` inside it. So `targets` skips, each test job that needs it skips, and
`.github/scripts/ci-route.sh` never sees the name. The deep job's own `if:` refuses a train dispatch
(a `refs/heads/force-march/` ref); on such a dispatch `ci-ok` still runs, and fails on the skipped
`targets`. A deep dispatch is not combined with `daily-comparison` or `two-builds-previous`.

ci.yaml's concurrency group gives a dispatch of main the group `<sha>-<job>`, and GitHub keeps one
pending run per group: a newer pending run cancels the older one. So the group of a deep dispatch
ends in `-<run id>`, as `dispatch-browser-nightly.yaml` keys each dispatch, and no deep dispatch
cancels another. A scheduled run's group is already `schedule-<run id>`.

The calling job grants `contents: read` alone. The report step (below) adds `id-token: write` and
`checks: read`, which the results action needs, when it is added.

## The runner a leg lands on

`formal-models-deep-select` reads the runner it runs on, the runner class every leg lands on, and
hands it to `models select --depth deep --lists`:

- `--runner-memory-gib` is `MemTotal` of `/proc/meminfo` in whole GiB, rounded down
  (`int(kB / 1048576)`), so a runner is never read as larger than it is.
- `--runner-cpus` is `nproc`.
- `--runner-minutes` is 360, the legs' `timeout-minutes`, which the fit rule takes its 80 % of.

Each leg's `jobs` is `manifest.Fit` on `manifest.HostedRunner` (4 CPUs, 15 GiB, 360 minutes), the
figure `models validate` checks on every pull request. A leg runs where the runner it landed on fits
it at that `--jobs` (`manifest.FitAt`). The step prints `nproc` and `MemTotal`, so a run's log holds
the hosted arm64 runner's reading. `HostedRunner`'s 15 GiB comes from
`.github/ci-notes/ci-job-test-arm64.md` ("A hosted runner has 16 GB and 4 CPUs"), not from such a
reading; the branch dispatch of the change that added this job records the first.

## The routes

`select --lists` gives each leg a `route`:

- `runner`: the leg runs.
- `unfit`: the leg fits `HostedRunner` but not the runner it landed on, at the `--jobs` the fit rule
  gave it on `HostedRunner` (or it fits `HostedRunner` at none). Its `reason` names both runners'
  figures and the term that breaks. The leg fails, and never moves to a smaller `--jobs` or to a
  build Job, so the run that finds the mismatch is the notice to correct `HostedRunner`.
- `job`: the leg needs PostgreSQL or Bun, which this workflow does not install. Its `reason` names
  the `models job` command for its exhaustive stage where `models job` runs one. No workflow holds a
  build-namespace credential, so the leg fails, and a person submits the Job.
- `none`: the one leg of a selection with no leg. GitHub fails a job whose matrix has no row
  ([legs from the selection](ci-job-targets.md#legs-from-the-selection)), so an empty selection
  still takes one leg, whose `properties` are every check of every model at `deep`.

A leg of any route but `runner` runs no check: its first step after the start time writes `reason`
to the step summary and fails, and its outcomes step still writes `skipped` for each of its checks.
So an empty or refused run shows in Dispatch as results that could not run, beside the failed run.

The verdict job fails, naming the cause, when the select job did not succeed, when a leg did not
succeed, or when no leg of route `runner` ran.

## The run

A `runner` leg checks out the commit, sets up the Go that `tools/go.mod` names with setup-go's cache
off (`.github/scripts/check-action-pins.sh` requires `token: ''` and the Go download base), restores
the elan home and installs elan where the leg's model is a Lean model
([the elan home](ci-caches.md#the-elan-home)), and runs
`models run <model> [--leg <leg>] --depth deep --jobs <jobs> --run-number <run number>`, with
`MODELS_JAVA=1` where the leg runs TLC. `models run` installs the pinned model tools into
`MODELS_TOOLS_DIR` and skips those already there, so the leg has no install-model-tools step.
The run number picks each family's shard (`N mod shards`).

The report, the summary and each output the runner saves beside the report are in one directory,
kept as the artifact `formal-models-deep-<model>[-<leg>]` for 14 days. The step summary holds the
run's summary and a line with the minutes the leg ran of its 360-minute timeout and the fit rule's
worst case for it.

The legs declare `cache-mode: read` and the select and verdict jobs `cache-mode: none`, below the
cache access ci.yaml's own run has: a called workflow that declares more than its caller makes
GitHub refuse the caller's run.

## The outcomes

Each leg's last step writes `$RUNNER_TEMP/outcomes.txt`, one `<check id>=<outcome>` line for each
entry of the leg's `properties`, from the `go test -json` rows of package `models:<model>` in the
leg's report: a `pass` row gives `success`, a `fail` row gives `failure`, and a check with no row, or
whose row has no result, gives `skipped`. The filter reads each line of the report alone and passes
over one that is no JSON, so a run that crashed mid-write, or before its first row, gives `skipped`,
which the results action reads as `could_not_run`: no check reads as a pass. The check ids are those
of `.dispatch/spec/models.yaml`, which `select --lists` gives with each property.

The step that writes those outcomes to Dispatch (`.github/actions/dispatch-results` with
`outcomes:`, as INFRA-6586's R4 rewrites it in #11135) is not in the leg yet: #11135 is not on main.
Whichever of #11135 and this job lands second adds it to each leg, with `continue-on-error: true`
and `if: ${{ !cancelled() }}`, gives ci.yaml's `formal-models-deep` job `id-token: write` and
`checks: read`, and gives `ci-route.test.sh`'s check that no ci.yaml job holds `checks` one
exception for this job: the results action reads, and cannot write, its own check run. Each check
of `.dispatch/spec/models.yaml` has a 48-hour time limit, so a check whose scheduled run never
started reads `unknown (expired)`. A dispatch run is not one the result route admits, so only the
scheduled runs report.

## What the old job did that this one drops

The deep stage ran in `ci-results.yaml`'s `formal-models` job until pull request #9821 (landed in
#10005, `69cede1cceb`) deleted that workflow. That job ran only the models a `.dispatch/spec` check
named, and main held no `.dispatch/spec` file, so it ran no model on main; this job runs every model
at `deep`. That job cached `airlock`'s fuzz corpus between runs; this one fuzzes from the committed
corpus on each run.

## Ratchets

- Baseline: each leg's wall time on GitHub, measured by the branch dispatch of the change that adds
  this job (its Step 5).
- Safety timeout: 360 minutes for each leg, never raised. The fit rule keeps each leg's worst case,
  with 15 minutes of setup, at or under 80 % of it, and `models validate` fails the pull request that
  grows a leg past that.
- Target: each leg within half its timeout, 180 minutes.
- Robustness: the scheduled run green on main, and a red scheduled run fixed or reverted within a
  day.
