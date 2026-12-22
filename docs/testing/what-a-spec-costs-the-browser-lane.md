# What a spec costs the browser lane

Paths in this section are from `packages/dispatch` where that directory holds them, and from the repository root otherwise.

In most merge groups the full browser lane is the last check to finish, and its slowest leg decides when it finishes.
So the time a spec adds to its leg is time each change in the merge queue waits.

A spec's cost here is the row time of its rows on the lane's shard, alone and layout legs, which the merge job of `.github/workflows/dispatch-browser.yaml` joins into one Playwright report and uploads as `dispatch-browser-report-<attempt>`.
The multiprocess, embedder and visual jobs write no row into that report, so a spec that only they run is not in it.
A row is one test in one project.
Its time is the duration of every attempt it ran, summed, since a retry is time its leg spent.
An attempt Playwright skipped counts no time, and a file whose every row was skipped is not listed.
`e2e/tools/shard-weights.ts` reads a row's time the same way.
`e2e/tools/lane-cost.ts` prints row-seconds by target, spec, project and stack.
With target outputs (`--records` or `--requests`), it joins each output to its Bazel Build Event Protocol (BEP) `TestResult`.
Cached results and targets without a `TestResult` count no fresh rows or time and are reported as `UNKNOWN`.
A merged Playwright report alone is diagnostic: it cannot tell fresh rows from stored rows, so `--budget` and `--real-budget` require the target outputs.

With `--requests`, the meter starts at the first `Before Hooks` step and ends at the recorded completion of the first page navigation, even inside that hook.
For the load boundary, the `Navigate` or `Reload` step must record `params.waitUntil: "load"` at its start and complete without error in the same attempt.
This is the completion of a command that waited for load, not an independent browser event timestamp.
Playwright blobs that omit the wait condition cannot prove the command waited for load; a missing hook, navigation, or load completion is also `UNKNOWN`.
Worker request logs supply the Node requests logged before that boundary. An absent or unreadable log does not mean zero requests.
A test runs once in each project that takes it:
`chromium` and `chromium-layout` by their files, and `iphone`, `webkit` and `firefox` by a tag in its title (packages/dispatch/e2e/README.md, "Projects").
So a spec that four projects run can cost up to four times its tests.

To measure the lane, read the report of a passed merge-group run of ci.yaml.
A run whose change did not select the browser lane holds no such report, and `gh run download` then fails.
The report of a passed run is the one its last attempt uploaded.
This prints every spec with a row that ran, the costliest first, with its rows, its share of the lane's row time and the projects that ran it, and fails on a report that holds none:

```bash
gh run list --repo cybermonklabs/legion --workflow ci.yaml --event merge_group --status success --limit 10
run=<run id> # a passed run from the list above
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

To measure a new spec, read the full lane's report from its pull request's merge group with the commands above.
A pull request's own run leaves the full lane's group targets out, as their timeout is long, so it uploads no report of their rows.

One run's times move with its runners.
Compare a spec's row-seconds with the lane's in the same run, not with another run's.
