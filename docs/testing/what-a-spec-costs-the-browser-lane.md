# What a spec costs the browser lane

Paths in this section are from `packages/dispatch` where that directory holds them, and from the repository root otherwise.

In most merge groups the full browser lane is the last check to finish, and its slowest leg decides when it finishes.
So the time a spec adds to its leg is time each change in the merge queue waits.

A spec's cost here is the row time of its rows on the lane's shard and alone legs, which the `browser-report` job of `.github/workflows/ci.yaml` merges into one Playwright report (`//packages/dispatch:e2e_report_merge`) and uploads as `browser-report-<attempt>`.
The multiprocess, embedder and visual legs write no row into that report (`.github/ci-notes/dispatch-browser.md`), so a spec that only they run is not in it.
A row is one test in one project.
Its time is the duration of every attempt it ran, summed, since a retry is time its leg spent.
An attempt Playwright skipped counts no time, and a file whose every row was skipped is not listed.
`e2e/tools/shard-weights.ts` reads a row's time the same way.
A test runs once in each project that takes it:
`chromium` by its file, and `iphone`, `webkit` and `firefox` by a tag in its title (packages/dispatch/e2e/README.md, "Projects").
So a spec that four projects run can cost up to four times its tests.

To measure the lane, read the report of a passed scheduled run of ci.yaml.
The daily audit run requests the full lane and runs every target again with no result from the cache (`.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip`), so its report holds the rows of every shard and alone leg.
A run that reads the cache, a merge group's among them, merges only the legs that ran in it: a leg the cache served wrote no blob report, and a run whose every browser target was served uploads no report, so `gh run download` then fails.
The report of a passed run is the one its last attempt uploaded.
This prints every spec with a row that ran, the costliest first, with its rows, its share of the lane's row time and the projects that ran it, and fails on a report that holds none:

```bash
gh run list --repo cybermonklabs/legion --workflow ci.yaml --event schedule --status success --limit 10
run=<run id> # a passed run from the list above
attempt="$(gh run view "$run" --repo cybermonklabs/legion --json attempt --jq .attempt)"
dir="$(mktemp -d)"
gh run download "$run" --repo cybermonklabs/legion --name "browser-report-$attempt" --dir "$dir"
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

A spec that only the multiprocess, embedder or visual leg runs is not in that report.
Read the time of the step "Run this entry's configuration groups" of each `browser (<entry>)` job of the attempt instead.
The jobs API answers a page at a time, so `--paginate` reads every page:

```bash
gh api --paginate "repos/cybermonklabs/legion/actions/runs/$run/attempts/$attempt/jobs?per_page=100" --jq '.jobs[] | select(.name | startswith("browser (")) | .name as $job | .steps[] | select(.name | startswith("Run this entry")) | [$job, .name, .started_at, .completed_at] | @tsv'
```

To measure a new spec before it merges, run the full lane on its pull request and read that run's report with the same commands.
That run reads the cache, so its report holds the legs that ran in it, and a spec's share is of their row time.
Add the label `lane:dispatch_browser` to the pull request.
The label takes effect at the next push, or when you close and reopen the pull request, and each later push requests the full lane again, so take the label off once the run passes (`.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request`).
Then set `run` to the passed ci.yaml run of the pull request's head, and run the commands above from the `attempt=` line on:

```bash
pr=<number>
gh pr edit "$pr" --repo cybermonklabs/legion --add-label lane:dispatch_browser
# after the next push, once the CI run of the new head has passed:
head="$(gh pr view "$pr" --repo cybermonklabs/legion --json headRefOid --jq .headRefOid)"
run="$(gh run list --repo cybermonklabs/legion --workflow ci.yaml --event pull_request --commit "$head" --status success --limit 1 --json databaseId --jq '.[].databaseId')"
```

One run's times move with its runners (`.github/ci-notes/dispatch-browser.md` measures the spread on the shard job's browser step).
Compare a spec's row-seconds with the lane's in the same run, not with another run's.
