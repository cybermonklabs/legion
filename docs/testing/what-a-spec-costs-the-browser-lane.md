# What a spec costs the browser lane

Run the commands below from `packages/dispatch` unless noted otherwise.

A spec's cost here is the row time in the recorded Playwright report.
To measure the whole shard, standalone and layout population, collect the reports for all three.
A row is one test in one project.
Its time is the duration of every attempt it ran, summed, since a retry is time its leg spent.
An attempt Playwright skipped counts no time, and a file whose every row was skipped is not listed.
`e2e/tools/shard-weights.ts` reads a row's time from the JUnit report Playwright writes for each `e2e_full_shard_<n>` and `e2e_layout_shard_<n>` target, passed or failed: one attempt's time, the passing attempt's if there is one, else the first's.
Its table holds the rows `playwright test --list` lists in the checkout it runs in: a report gives a listed row its time, and never adds or removes a row.
`e2e/tools/lane-cost.ts` prints row-seconds by target, spec, project and stack.
A test runs once in each project that takes it:
`chromium` and `chromium-layout` by their files, and `iphone`, `webkit` and `firefox` by a tag in its title (packages/dispatch/e2e/README.md, "Projects").
So a spec that four projects run can cost up to four times its tests.

To collect fresh browser results on Linux, run the targets with `--nocache_test_results --nozip_undeclared_test_outputs --build_event_json_file=<dir>/bep.json`.
Copy their output directories from `bazel info --config=ci bazel-testlogs` to `<dir>/testlogs`, preserving each `<package>/<target>` path.
From `packages/dispatch`, run `bun e2e/tools/lane-cost.ts --records <dir>` for the row-seconds of the recorded targets.
To check completeness or group results by stack, pass `--population <json>` with an index for the same run.
For an archived run whose index was not saved, build `//packages/dispatch:e2e_population` in the historical checkout that declares it.
The owning target's last `TestResult` decides whether its rows are fresh.
Cached results and missing `TestResult` events count no fresh row-seconds and make a complete budget verdict impossible.
Both `--budget` and `--real-budget` require target outputs through `--records` or `--requests`.
A merged report by itself cannot distinguish execution from reuse.

For diagnosis of stored rows, run `bun e2e/tools/lane-cost.ts --report <report.json>` with a Playwright JSON report.
This counts row time without proving which tests executed in that run.
The `bazel-bep` CI artifact identifies test targets and cache hits.
It holds each target's `test.xml`, and a browser shard's is Playwright's JUnit report: one attempt's time for each row, but not the Playwright JSON report `lane-cost.ts` reads.

One run's times move with its runners.
Compare a spec's row-seconds with the lane's in the same run, not with another run's.
