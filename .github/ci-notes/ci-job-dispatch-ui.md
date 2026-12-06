# Notes for the dispatch-ui job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of `.github/workflows/ci-job-dispatch-ui.yaml`, which points into
this file. Each `# why:` line of that workflow names the section below that holds the derivation
or the record its job or step rests on. A value's own arithmetic stays beside the value.

## Why the checks run as two jobs

Until dispatch://INFRA-1075 measured it, one job ran every step in turn on one 4-core
`ubuntu-24.04-arm` runner. Its wall over every green merge-group run of 2026-11-27 (91 runs, the
27 that ran dispatch-ui) was p50 449 s (393 to 503). The step "Test dispatch dashboard"
ran the package's `test` script, the web lane and then the harness lane, and took p50 287 s
(245 to 331) of it; "Typecheck dispatch dashboard" took 53 s (48 to 63), "Build dispatch
dashboard" 37 s, "Test proof editor" 24 s, "Install zsh" 15 s, the checkout 14 s and
`bun install` 5 s. In 9 of those jobs' logs the web lane took 135.7/142.0/151.3/157.3/158.4/
159.9/163.1/169.5/177.4 s and the harness lane 112.7/123.3/124.7/128.3/137.7/141.7/142.7/145.6/
154.7 s.

That step is computation, not waiting. Scratch run 46022571148 (branch
probe/dispatch-ui-time at 684cceb1, whose parent is main 33a388c3, three jobs per variant,
Neoverse-N2, `nproc` 4) sampled
the whole runner's /proc/stat each second. Run one after the other, the web lane took
147.4/154.4/162.4 s at 3.67 to 3.86 busy cores (560/559/604 CPU-s) and the harness lane
117.4/130.7/158.7 s at 2.73 to 3.36 busy cores (291/337/322 CPU-s); the cores were idle only in
the tail of each lane, where its last files run alone (the web lane's useIssueDrafts.test.ts
sweep, 50 to 53 CPU-s, 34.9 to 36.8 s when run alone, and the harness lane's outside-* files,
whose rows wait out their own scripts' clocks). Run at the same time on the same runner, the
two lanes took 243.9/253.1/260.1 s against 271.8/278.1/321.1 s one after the other (each the two
lanes of one job): the six jobs' two lanes took 830 to 926 CPU-s, which four cores cannot run in
less than 207 to 232 s, so one runner gains at most the two tails. "Typecheck dispatch dashboard"
kept 1.36 to 1.40 cores busy for 51.1 to 59.1 s (all six jobs), leaving the rest of the runner
idle.

So the work is split over two runners, balanced by those medians: dispatch-ui runs the proof
editor's typecheck and tests, the web lane, the build and the asset checks, and since
dispatch://INFRA-7675 the clone gate, which reads its files in under a second;
dispatch-ui-harness runs the contracts build the harness's Playwright spawn reads, the
dashboard's typecheck, zsh's install and the harness lane. Both lanes still run on a runner of
their own with the package's `test` script's commands and its `--parallel=8`, so no row runs
under more load than it did.

What a run of the split costs and gains, read from the jobs API for each pair of jobs (the
three attempts of run 46036413948 and run 46045442090), every reading:

- The slower job's duration: 260/256/230/278 s, against the one job's p50 449 s (393 to 503).
- First start to last end: 284/403/231/278 s. This adds the second runner's start lag,
  24/147/1/0 s: the two jobs are created at once, and the second waits for a runner of its own.
  One job cannot pay that.
- Created to last end, which counts the queue the first job waited too: 326/563/490/283 s,
  against the one job's p50 470 s (397 to 641). The first job's own queue wait in those four
  was 42/160/259/5 s; the one job's was p50 4 s and at most 194 s.
- Runner-seconds, the two jobs together: 484/497/460/529 s, against the one job's 449 s: the
  second runner's own set-up, checkout, Bun and `bun install` (12/23/11/24 s in the harness job
  of these four), comes on top of the work.

Each lane's own wall after the split is web 171/149/148/184 s and harness 130/162/144/146 s,
against 135.7 to 177.4 s and 112.7 to 154.7 s over 9 jobs before it.

dispatch://INFRA-7728 added one step to dispatch-ui-harness, right after "Typecheck dispatch
dashboard": "Check every TypeScript file is a root of exactly one program", the census
(`bun run check:programs`) that holds every tracked TypeScript file of packages/dispatch and
packages/proof-editor to exactly one of the programs CI typechecks. It reads TypeScript's parse
of each project file and compiles nothing: 0.36 s wall in an issue pod, against the 48 to 63 s
the typecheck took in the readings above, so it leaves the balance above as it was.

## dispatch_ui: The dashboard's and the proof editor's fast checks (dispatch-ui)

The dashboard's and the proof editor's fast checks (dispatch-ui): what their lint,
typecheck, unit tests and the dashboard's build and asset checks read. No Go and no
Dispatch server: the job runs neither.

## dispatch_ui: The script whose `references)` arm lists the references lane's spec files

The script whose `references)` arm lists the references lane's spec files,
.github/scripts/dispatch-browser-shard-suite.sh: packages/dispatch/e2e/__tests__/reading-walk.test.ts
reads that list out of it and fails on a reading spec the lane does not name, so a change to
that list runs the job that runs the test. packages/dispatch/e2e/__tests__/pull-request-lane.test.ts
reads its `full)` and `pull-request)` arms too, and fails when the full lane, which replaces the
pull-request lane on a run that selects it, would not run every row of the pull-request lane, so a
change to either arm runs that test as well.

## dispatch_ui: The one markdown fixture table, read through `web/src/__tests__/pmdoc-fixtures.ts`

The one markdown fixture table, read through `web/src/__tests__/pmdoc-fixtures.ts`'s
pmdocFixtures, whose path is that file's TABLE_PATH, by the three suites this job runs over it:
features/refs/fixture-table-readings.test.ts,
markdown-engine.test.ts and markdown-surfaces.test.tsx. The dispatch-browser job
declares it too, for the browser rows that import the same module, but that job
runs no unit test.

## dispatch_ui: The dashboard's tsc program compiles @legion/envoy-client's

The dashboard's tsc program compiles @legion/envoy-client's sources, and its e2e
helpers' test/fake-dispatch with them, through the workspace's "bun" export
condition, so check-ts-filters.sh holds this filter to both. The two suites of
`e2e/__tests__` that import it, `packages/dispatch/e2e/__tests__/delivery-live-probe.test.ts#startFakeDispatch` and
`packages/dispatch/e2e/__tests__/local-instance-support.test.ts#startFakeDispatch`, run in the
step "Test dispatch harness" of .github/workflows/ci-job-dispatch-ui.yaml's dispatch-ui-harness
job and in no other, so that read is this gate's (ci_job_reads.py's dispatch_ui).

## The dashboard's and the proof editor's lint, typecheck, unit tests, build and

The dashboard's and the proof editor's lint, typecheck, unit tests, build, asset checks and clone
gate.
They were split out of the browser suite (the dispatch-browser job), whose full lane - the one
the merge queue, the nightly, a trusted approval of a large pull request and a requested
`dispatch-browser` run execute - is a slow suite, while these checks must come back on every push.
No Postgres service and no Go, but contracts is built
before the suites: one case of the dashboard's harness lane spawns Playwright, whose own
resolution reads contracts' built dist/ (the comment on the step "Build contracts for the
suites that spawn Playwright" of .github/workflows/ci-job-dispatch-ui.yaml says what failed
without it). tsc and
bun read @legion/contracts through the workspace's "bun" export condition and the dashboard's
Vite build reads its sources through the "browser" one, so that spawn is the whole of what the
build is for.
The checks run in two jobs of that file, at once, each on a runner of its own
(.github/ci-notes/ci-job-dispatch-ui.md#why-the-checks-run-as-two-jobs says why and what each
holds).

