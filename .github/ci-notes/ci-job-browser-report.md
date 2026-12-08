# Notes for the browser-report job

Derivations of `.github/workflows/ci.yaml#browser-report`.
A value's own arithmetic stays beside the value.

[Source context for “The router: every check a pull request or the merge queue runs” copied from ci.md](ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs)
[Source context for “Where a job's tools come from, and the steps that became targets” copied from ci.md](ci.md#where-a-jobs-tools-come-from-and-the-steps-that-became-targets)

## The browser-report job

`browser-report` needs `shard` and `browser`, merges the blob reports of the browser targets that ran, and then runs the two database skip reports (#the-database-skip-reports).
A target writes its blob report under its test outputs, which its bundle preserves with its target association.
`browser-report` downloads `bazel-results-shard-x86-64-*` and `bazel-results-browser-*`, and runs `bazel run //packages/dispatch:e2e_report_merge` over them.
That target takes the newest attempt of each target's blob report, merges them, reads two readings, the flake rate and the row durations, and fails on a failed row (.github/ci-notes/dispatch-browser.md#the-report-of-a-runs-browser-targets); the job uploads the merged report as `browser-report-<attempt>` and installs no tool, since the target holds the pinned Bun and `@bun_deps`' install.
A target the cache served brings its kept outputs only where its served result does, so a run whose every browser target was served with none has nothing to merge, and the job says so and succeeds.
A failed row failed its target too, so the merge gates nothing the targets do not; ci-ok judges the shard and browser jobs themselves.
It runs on arm64 for the reason the merge job does (.github/ci-notes/dispatch-browser.md#why-the-merge-job-runs-on-arm64).
Its 10 minutes hold Bazel's setup, the two downloads and the merge, which the replay of the issue's first runs measures; the merge job it replaced held 5 with Bun's own install.
The skip reports' two downloads and their count run within the same 10 minutes, and no run has measured them yet.

## The database skip reports

After the browser report, `browser-report` runs the two database skip reports that the envoy-go and envoy-go-race-api jobs ran before the shard plan, named `broker` and `dispatch-api` now.
Their steps run where the job was not cancelled, so a failed browser row hides neither report, and neither report hides the browser report.
The job downloads `bazel-results-shard-arm64-*` and the shard plan, and runs `bazel run //tools/bazelci/cmd/bazel-shards -- report-skips` over them; the package doc of that command says the rest.

Each report makes go test -json events of its logs with `go tool test2json` and hands them to `database-skips.sh --report`, the one counter; no test runs again.
So an unexpected skip, an `EXPECTED_SKIPS` line whose test no log holds, and a counted package with test files whose tests all skipped fail the job, as they failed the old reports.
Each report reads the logs of the configuration whose `database_skips` names it in `.github/ci/configurations.json`, so `report-skips` names no configuration or unit: `arm64-envoy` declares `"database_skips": "broker"`, and `arm64-race-3000` declares `"database_skips": "dispatch-api"`.
`tools/bazelci/configurations/configurations.go#Read` refuses a report it does not know, a report on a browser or lint configuration, whose results no shard job collects, and one report on two configurations; a report that no configuration names fails.
The broker report reads its configuration's logs in `internal/cipher` and every package under it, `cmd/cipherd` and `internal/holdrecord`, and hands the counter each such package.
The dispatch-api report reads its configuration's logs in `internal/dispatch/api`, and hands the counter that package whole.
Each line a report prints names the report and its configuration, as `broker (arm64-envoy)`; no step or check reads those lines, and the counter's `database_skips=` line is the counter's own.
Each report reads every shard entry that holds a group of its configuration: the plan splits a configuration's labels over the entries, and a package's `EXPECTED_SKIPS` lines must find their tests across all of them.
The two reports stay apart, as the old ones were.

Of each shard job, a report reads the newest attempt's artifact alone.
With several matching artifacts, the download gives each a directory named `bazel-results-<job>-<attempt>`.
With one matching artifact, the download extracts it into its path directly.
The report then reads its job and attempt from the invocation manifests, whose origins must agree on the repository, run, job and attempt.
It binds each log to the invocation the shard job collected for its group, whose origin must name the plan's head, that job, that attempt and that configuration.
A test the cache served keeps its `test.log` there and is counted.
A report counts nothing where a group of its configuration did not pass, since the shard job's failure is the verdict, as the old reports ran only after their legs passed.
A failure of an x86-64 entry or of another configuration does not stop a report.
A configuration with no group in the plan is a held-back suite only where `.github/ci/configurations.json` holds back each of its pattern sets, and its report then passes.
A planned group whose artifact or invocation is missing, or that the reader refuses, fails its report, and never reads as `database_skips=NONE`.

The reports run the go of the Go SDK Bazel fetched, which the binary holds in its data and puts first on the counter's PATH, and the runner's jq, which `LEGION_RUNNER_TOOLS` fingerprints; no step installs either.
The `bazel run` of the reports is an invocation of its own, collected at once as `skips-0000` into the job's one results and cache pair.

## The router: every check a pull request or the merge queue runs

Job: `browser-report`
Jobs started: 1
Runner: arm64
What it does: the merged browser report and the two database skip reports (#the-browser-report-job, #the-database-skip-reports)

## Where a job's tools come from, and the steps that became targets

The two reports that ran `database-skips.sh --report` over the logs of envoy-go's and envoy-go-race-api's legs are steps of `browser-report` now, which read the logs the shard jobs collected, with no tool a step installs (#the-database-skip-reports).

Within the packages they count (#the-database-skip-reports), the reports count every other skip, such as a `t.Skip` left in a test.
