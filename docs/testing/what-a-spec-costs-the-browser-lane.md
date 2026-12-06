# What a spec costs the browser lane

Paths in this section are from `packages/dispatch` where that directory holds them, and from the repository root otherwise.

In most merge groups the full browser lane is the last check to finish, and its slowest leg decides when it finishes.
So the time a spec adds to its leg is time each change in the merge queue waits.

A spec's cost here is the row time of its rows on the lane's shard and alone legs, which the `dispatch-browser-report` job of `.github/workflows/ci.yaml` joins into one Playwright report with `.github/actions/dispatch-browser-report/action.yml` and uploads as `dispatch-browser-report-<attempt>`.
The multiprocess, embedder and visual jobs write no row into that report (`.github/ci-notes/dispatch-browser.md`), so a spec that only they run is not in it.
A row is one test in one project.
Its time is the duration of every attempt it ran, summed, since a retry is time its leg spent.
An attempt Playwright skipped counts no time, and a file whose every row was skipped is not listed.
`e2e/tools/shard-weights.ts` reads a row's time the same way.
A test runs once in each project that takes it:
`chromium` by its file, and `iphone`, `webkit` and `firefox` by a tag in its title (packages/dispatch/e2e/README.md, "Projects").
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

To measure a new spec before it merges, request `dispatch-browser` at the pull request's head and read that request's own run with the same commands (`.github/ci-notes/ci.md#requesting-a-held-back-slow-suite-on-a-pull-request`).
First check whether a pass already stands at that head; if not, request the job on the pull request's head branch, wait for that `workflow_dispatch` run to pass, and run the commands above from the `attempt=` line on (no `lane:` label turns on a slow suite, and a request runs once at the named head):

```bash
pr=<number>
branch="$(gh pr view "$pr" --repo cybermonklabs/legion --json headRefName --jq .headRefName)"
head="$(gh pr view "$pr" --repo cybermonklabs/legion --json headRefOid --jq .headRefOid)"
passes="$(gh api "repos/cybermonklabs/legion/commits/$head/check-runs?check_name=dispatch-browser%20%2F%20merge" \
  --jq '[.check_runs[] | select(.conclusion == "success")] | length')"
if [ "$passes" -eq 0 ]; then
  gh workflow run ci.yaml --repo cybermonklabs/legion --ref "$branch" \
    -f job=dispatch-browser -f pull-request="$pr" -f head-sha="$head" \
    -f issue="<KEY>" -f check="<check id>"
fi
# once that workflow_dispatch run passes at $head:
run="$(gh run list --repo cybermonklabs/legion --workflow ci.yaml --event workflow_dispatch \
  --commit "$head" --status success --limit 10 --json databaseId,displayTitle \
  --jq '.[] | select(.displayTitle | contains("job=dispatch-browser ")) | .databaseId' | head -n 1)"
```

One run's times move with its runners (`.github/ci-notes/dispatch-browser.md` measures the spread on the shard job's browser step).
Compare a spec's row-seconds with the lane's in the same run, not with another run's.
