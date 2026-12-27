# What a spec costs the browser lane

Paths in this section are from `packages/dispatch` where that directory holds them, and from the repository root otherwise.

In most merge groups the full browser lane is the last check to finish, and its slowest leg decides when it finishes.
So the time a spec adds to its leg is time each change in the merge queue waits.

A spec's cost here is the row time of its rows on the lane's shard, alone and layout legs.
The nightly browser workflow joins those legs into one Playwright report and uploads it as `dispatch-browser-report-<attempt>`.
The multiprocess, embedder and visual jobs write no row into that report, so a spec that only they run is not in it.
A row is one test in one project.
Its time is the duration of every attempt it ran, summed, since a retry is time its leg spent.
An attempt Playwright skipped counts no time, and a file whose every row was skipped is not listed.
`e2e/tools/shard-weights.ts` reads a row's time the same way.
`e2e/tools/lane-cost.ts` prints row-seconds by target, spec, project and stack.
A test runs once in each project that takes it:
`chromium` and `chromium-layout` by their files, and `iphone`, `webkit` and `firefox` by a tag in its title (packages/dispatch/e2e/README.md, "Projects").
So a spec that four projects run can cost up to four times its tests.

To measure fresh work, run `bun e2e/tools/lane-cost.ts --population <json> --records <dir>` from `packages/dispatch`.
Use the target outputs and Bazel Build Event Protocol files from a run with cached test results disabled.
The owning target's last `TestResult` decides whether its rows are fresh.
Cached results and missing `TestResult` events count no fresh row-seconds and make a complete budget verdict impossible.
Both `--budget` and `--real-budget` require target outputs through `--records` or `--requests`.
A merged report by itself cannot distinguish execution from reuse.

To rank stored rows for diagnosis, read the merged report from the last attempt of a successful nightly browser run.
The `test-browser` job in `ci.yaml` does not upload that merged report.
Choose only a run that contains `dispatch-browser-report-<attempt>` because a re-record-only run does not upload it.
This prints every spec with a row that ran, the costliest first, with its rows, its share of the lane's row time and the projects that ran it, and fails on a report that holds none:

```bash
gh run list --repo cybermonklabs/legion --workflow dispatch-browser-nightly.yaml --status success --limit 10
run=<run id> # a successful nightly run from the list above
attempt="$(gh run view "$run" --repo cybermonklabs/legion --json attempt --jq .attempt)"
dir="$(mktemp -d)"
gh run download "$run" --repo cybermonklabs/legion --name "dispatch-browser-report-$attempt" --dir "$dir"
jq -er '
  [.. | objects | select(has("tests") and has("file")) as $spec
    | $spec.tests[] | .projectName as $project
    | [.results[] | select(.status != "skipped") | .duration] | select(length > 0)
    | {file: $spec.file, project: $project, seconds: (add / 1000)}]
  | (map(.seconds) | add // 0) as $lane
  | if $lane == 0 then error("no row of this report ran") else . end
  | group_by(.file)
  | map({file: .[0].file, rows: length, seconds: (map(.seconds) | add),
         projects: (map(.project) | unique | join(" "))})
  | sort_by(-.seconds)
  | (["seconds", "rows", "share", "projects", "file"] | @tsv),
    (.[] | [(.seconds | round), .rows, "\(.seconds / $lane * 1000 | round / 10)%",
            .projects, .file] | @tsv)
' "$dir/report.json"
```

A spec that only the multiprocess, embedder or visual job runs is not in that report.
Read the time of each job's browser step instead:

```bash
gh run view "$run" --repo cybermonklabs/legion --json jobs --jq '.jobs[] | select(.name | startswith("dispatch-browser / ")) | .name as $job | .steps[] | select(.name | startswith("Browser-test")) | [$job, .name, .startedAt, .completedAt] | @tsv'
```

To diagnose a new spec in continuous integration, download the `bazel-bep-test-browser-<leg>` artifacts from the `ci.yaml` run that selected its targets.
Pass the directory containing those artifacts to `lane-cost.ts --records` so the reader can match each row to its target's result.
A pull request's run may omit targets that run only in the full lane, so use its merge group's artifacts for those targets.

One run's times move with its runners.
Compare a spec's row-seconds with the lane's in the same run, not with another run's.
