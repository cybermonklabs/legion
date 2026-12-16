# What a spec costs the browser lane

Paths in this section are from `packages/dispatch` where that directory holds them, and from the repository root otherwise.

The full browser lane's spec groups run in ci.yaml's `test-browser` legs, and a merge group waits for its slowest leg.
So the time a spec adds to its group is time each change in the merge queue waits.

A spec's cost here is the row time of its rows in the full lane's group and alone targets (`.github/ci-notes/dispatch-browser.md`).
Each of those targets keeps its Playwright blob report among its Bazel test outputs, and the `test-browser` leg that ran it keeps them in its `bazel-bep-test-browser-<leg>` artifact, under `ordinary/testlogs/packages/dispatch/<target>/test.outputs/blob-report/` (a part of a sharded target under `<target>/shard_<k>_of_<m>/test.outputs/blob-report/`).
The targets of the `test-x86_64` legs (multiprocess, verified GitHub, two-process witness, embedder, ask-card and visual) write no blob report, so a spec that only they run is not in these reports.
A row is one test in one project.
Its time is the duration of every attempt it ran, summed, since a retry is time its target spent.
An attempt Playwright skipped counts no time, and a file whose every row was skipped is not listed.
A test runs once in each project that takes it:
`chromium` by its file, and `iphone`, `webkit` and `firefox` by a tag in its title (packages/dispatch/e2e/README.md, "Projects").
So a spec that four projects run can cost up to four times its tests.

To measure the lane, merge the blob reports of a passed merge-group run of ci.yaml into one JSON report.
This prints every spec with a row that ran, the costliest first, with its rows, its share of the lane's row time and the projects that ran it, and fails on a report that holds none:

```bash
gh run list --repo cybermonklabs/legion --workflow ci.yaml --event merge_group --status success --limit 10
run=<run id> # a passed run from the list above
dir="$(mktemp -d)"
gh run download "$run" --repo cybermonklabs/legion --pattern 'bazel-bep-test-browser-*' --dir "$dir/legs"
mkdir "$dir/blobs"
find "$dir/legs" -path '*/test.outputs/blob-report/*.zip' -exec cp {} "$dir/blobs/" \;
(cd packages/dispatch && PLAYWRIGHT_JSON_OUTPUT_NAME="$dir/report.json" bunx playwright merge-reports --reporter=json "$dir/blobs")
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

For a spec that only a `test-x86_64` target runs, read that target's attempt time from the build event file of the leg that ran it:

```bash
gh run download "$run" --repo cybermonklabs/legion --pattern 'bazel-bep-test-x86_64-*' --dir "$dir/x86"
jq -r 'select(.id.testResult and (.id.testResult.label | startswith("//packages/dispatch:e2e_")))
  | [.id.testResult.label, (.testResult.testAttemptDurationMillis | tonumber / 1000)] | @tsv' \
  "$dir"/x86/*/ordinary/bep.json
```

To measure a new spec, read the full lane from its pull request's merge group with the commands above.
A pull request runs the pull-request lane's groups and not the full lane's (`merge-group-placement`), so its reports do not hold the full lane's rows.

One run's times move with its runners.
Compare a spec's row-seconds with the lane's in the same run, not with another run's.
