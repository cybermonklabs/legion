# Fixtures of the merge-group verdict

These files are the GitHub answers that `ci-ok-merge-group`'s tests serve from a fake GitHub.
Each one is a real answer of GitHub's REST API for cybermonklabs/legion, captured with `gh api`, unless its section names a hand edit.
Each hand edit is written below with its reason, as a command that rebuilds it from the captured file.
Every time is UTC.
A time given as "captured" is the time the request started.

The JSON files hold one compact value per line: a top-level array holds one element per line, a top-level object and each object it holds hold one member per line, and an array of objects holds one object per line.
So a job object stays whole on one line, its steps included, as GitHub served it apart from the scrub below.
`biome.json` leaves this directory out of `biome check`, as it does `.github/scripts/testdata/go-cpu`, so that layout stays as it is.

## The shared definitions

Every command below runs in this directory after this block, with `gh` 2.98.0, jq 1.7 (its Oniguruma regexes read look-arounds) and mikefarah's yq v4.

```sh
R=repos/cybermonklabs/legion
KEY_RE='(?<![[:alnum:]])(?!(?:LEGION|ACME)-)[A-Z][A-Z0-9]+-(?<n>[0-9]+)'
SCRUB='walk(if type == "string" then gsub($re; "ACME-\(.n)") else . end)'
FMT='def fmt($d): if type == "array" and length > 0 and ($d <= 1 or any(.[]; type == "object" or type == "array")) then "[\n" + (map(tojson) | join(",\n")) + "\n]" elif type == "object" and length > 0 and $d <= 1 then "{\n" + (to_entries | map((.key | tojson) + ": " + (.value | fmt($d + 1))) | join(",\n")) + "\n}" else tojson end; fmt(0)'
HTTP='split("\n") | map(rtrimstr("\r")) | index([""]) as $i | {status_line: .[0], headers: (.[1:$i] | map(capture("^(?<k>[^:]+): (?<v>.*)$") | {(.k): .v}) | add), body: (.[$i + 1:] | join("\n") | fromjson)}'
PROJ='{"env": {"CI_OK_EXEMPT": .env.CI_OK_EXEMPT}, "jobs": (.jobs | map_values({"name": .name, "if": .if, "uses": .uses, "needs": .needs, "strategy": {"matrix": .strategy.matrix}}))} | ... comments = ""'
scrub() { jq -r --arg re "$KEY_RE" "$SCRUB | $FMT"; }
scrub_text() { jq -R -r --arg re "$KEY_RE" 'gsub($re; "ACME-\(.n)")'; }
http_json() { scrub_text | jq -R -s "$HTTP" | scrub; }
```

- `scrub` reads one JSON answer, applies the scrub to every string value in it, and writes it in the layout above (`FMT`).

- `scrub_text` applies the scrub to each line of a text answer.

- `http_json` turns the text of `gh api -i` (a status line, the headers, a blank line and a JSON body) into one JSON object, `{"status_line", "headers", "body"}`, each header as gh printed it, so a page keeps its headers and still parses as JSON.

- `PROJ` is the cut of a workflow file to what the declared set reads, with every comment dropped.

## The scrub

This repository is public, so no fixture holds an issue key of the deployment's own projects.
Before any file was written, the capture pipeline replaced every match of `(^|[^[:alnum:]])([A-Z][A-Z0-9]+)-([0-9]+)` whose key is neither `LEGION` nor `ACME` with `ACME-<n>`, the number kept (`KEY_RE` above).
It is applied to every string value of a JSON answer, including text inside a value, such as a commit message, and to every line of a text answer.
It replaced keys in these fields alone, all of one project:

- `head_branch` of each job, in the jobs listings of runs 47226227529, 47317346894, 47327695112 (both attempts) and 47376410725, and in the jobs-route page of run 47373433991;

- `display_title`, `head_branch`, `head_commit.message` and `pull_requests[].head.ref` of the object of run 47327695112's attempt 1;

- `workflow_runs[].head_branch` and `workflow_runs[].referenced_workflows[].ref` of the run list read with the branch's short name, the same and `workflow_runs[].head_commit.message` of the list of the five newest runs, and those three and `workflow_runs[].pull_requests[].head.ref` of the list of completed runs.

It found nothing to replace anywhere else: the workflow files lose their comments to `PROJ`, and their values hold no key.
The fake GitHub serves the scrubbed files, so every test compares against what it served.
Before each push, a grep over this directory with the pattern of rule 6 of `.github/scripts/check-private-names.sh`, built outside the repository from the deployment's key list, prints nothing.
`PRIVATE_NAME_PUBLIC_ONLY=yes PRIVATE_NAME_BARE_HOSTS=yes .github/scripts/check-private-names.sh .github/scripts/testdata/ci-ok-merge-group` passes too: the job logs and run lists hold only public data of this repository.

## The runs and their heads

Each jobs listing is paired with the workflow files of its run's own head, never with this checkout's.
The head is the `head_sha` of the run's own object, `run-<run>.json`.

| Run | Event | Head | Listings |
| --- | --- | --- | --- |
| 47066326538 | merge_group | e6bc1bf81570cde3dd0ed8e7edfc4cfe4c7e3051 | `jobs-47066326538.json` |
| 47226227529 | pull_request | 7421fab3bbb5d4de4c834a8142e8373165ab9b3b | `jobs-47226227529.json` |
| 47251097814 | merge_group | 6e0db2eea80679b38125c53b1e5b428a8f0ea3d9 | `jobs-47251097814.json` and `jobs-47251097814-recovery.json` |
| 47317346894 | pull_request | 2a2713f5aab1db28b50fb9d4881c882b8ef31ae8 | `jobs-47317346894.json` |
| 47327695112 | pull_request | 571a92abc88aa3c930f3383e1823d04242089314 | `jobs-47327695112-attempt1.json` and `jobs-47327695112-latest.json` |
| 47369406079 | pull_request | 8f4a00c98edae51403d200032d64142037e439e9 | `jobsroute-47369406079.json` |
| 47370278761 | pull_request | b8f42b1fc540ba5cda25c534a4f5b34411bfe3b4 | `jobsroute-47370278761.json` |
| 47373433991 | pull_request | f51e6e3b03071e3119489352b32bd600c61b0fa3 | `jobsroute-47373433991.json` |
| 47376410725 | pull_request | 0aea86f5657ece1119b3158ad967aa9f577590ed | `jobs-47376410725.json` |

Both attempts of run 47327695112 have the same head.
The poll pages of runs 47351551676 and 47351560625, the run lists and the event payload of run 47406532943 hold no jobs listing.

## `jobs-47066326538.json`

Every job of merge-group run 47066326538, which passed: 83 job objects, each whole, steps included.
`browser-image` is listed once, `skipped`, and no job of its called file is listed.
Job 144126998760 is the run's `ci-ok`, the existing verdict job, whose log gives `needs-47066326538.json`.
Captured at 2026-12-05T03:58:35Z:

```sh
gh api --paginate "$R/actions/runs/47066326538/jobs?filter=latest&per_page=30" --jq '.jobs[]' | jq -s . | scrub > jobs-47066326538.json
```

## `jobs-47226227529.json`

Every job of pull-request run 47226227529: 72 job objects.
`worker-image / attest` is created at 00:05:41Z, one second after `worker-image / build` completed at 00:05:40Z, and is skipped, its `completed_at` one second before its `created_at`.
Captured at 2026-12-05T03:58:40Z with the command of `jobs-47066326538.json`, run 47226227529 in place of 47066326538.

## `jobs-47251097814.json`

Every job of merge-group run 47251097814, as GitHub keeps it: 99 job objects, the raw capture.
Job 144773559520, `test / test`, was cancelled from outside: its step 74 ended `cancelled` at 02:55:53Z, and the job is listed `completed`, `cancelled`, at 02:56:01Z.
The queue removed the group at 02:56:07Z, and GitHub cancelled the run's open jobs at 03:11:53Z.
The run never lists `dispatch-browser / merge`, which its head's `dispatch-browser.yaml` declares.
Captured at 2026-12-05T03:58:44Z with the command of `jobs-47066326538.json`, run 47251097814 in place of 47066326538.

## `jobs-47251097814-recovery.json`

A hand-edited listing of run 47251097814, synthetic from 03:11:00Z on.
The tests of a replacement read it, since the raw run never ends green: the group was removed before its open jobs ended.
It is the raw capture up to 03:11:00Z, and from there:

- each job still unfinished at 03:11:00Z (its `completed_at` after it) ends `completed`, `success`, at 03:11:30Z: `daemon-go / daemon-go (leg 3)`, `daemon-go / daemon-go-race (leg 3)`, `dispatch-browser / visual`, the six `dispatch-browser / shard` legs, the four `dispatch-browser / alone` legs, `dispatch-browser / multiprocess`, `dispatch-browser / embedder`, `docs / private-names` and `claude-envoy / private-names`;

- in those jobs, each step that had not ended by 03:11:00Z ends `success` at 03:11:30Z, and one that had not started by then also starts at 03:11:30Z;

- a job that had not started by 03:11:00Z keeps the queued shape GitHub gives such a job (`started_at` equal to `created_at`, `runner_id` 0, empty runner names, no steps): `dispatch-browser / alone (webkit-alone)` started at 03:11:31Z, after its new end, so its start, runner and steps are reset to that shape;

- `dispatch-browser / merge`, the one job that a caller that ran declares at head 6e0db2ee and that the capture never lists (`dispatch-browser.yaml` declares it with `needs` on every other job of the file and `if: ${{ !cancelled() }}`), is added as created at the end of its last need, 03:11:30Z, started at 03:11:40Z, and completed `success` at 03:12:30Z.

The added job is a copy of a real completed job object: `dispatch-browser-pr / merge` of run 47317346894 (job 145028786925), the same job of the same called file under the pull-request caller.
The copy takes the synthetic id 144787000001, its `node_id` built from that id as GitHub builds one, the name `dispatch-browser / merge`, the run, head and branch of run 47251097814, the synthetic runner 1001826300, the times above, and each of its 18 steps shifted by the same amount, so they run from 03:11:41Z to 03:12:20Z.
A job created after 03:11:00Z would be dropped; the run has none.
Built from the two captured listings:

```sh
jq -r --slurpfile src jobs-47317346894.json '
  "2026-12-04T03:11:00Z" as $cut | "2026-12-04T03:11:30Z" as $end
  | (.[0].head_branch) as $branch
  | map(select(.created_at <= $cut)
      | if .completed_at > $cut then
          (if .started_at > $cut then
             .started_at = .created_at | .runner_id = 0 | .runner_name = "" | .runner_group_id = 0
             | .runner_group_name = "" | .steps = []
           else . end)
          | .status = "completed" | .conclusion = "success" | .completed_at = $end
          | .steps |= map(if .completed_at > $cut then
              .status = "completed" | .conclusion = "success" | .completed_at = $end
              | (if .started_at > $cut then .started_at = $end else . end)
            else . end)
        else . end)
  | 144787000001 as $id
  | (("2026-12-04T03:11:40Z" | fromdate) - ("2026-12-04T12:11:00Z" | fromdate)) as $shift
  | . + [$src[0][] | select(.id == 145028786925)
      | .id = $id | .name = "dispatch-browser / merge" | .node_id = "CR_kwDORFy7ds8AAAAhtfpKwQ"
      | .run_id = 47251097814
      | .run_url = "https://api.github.com/repos/cybermonklabs/legion/actions/runs/47251097814"
      | .url = "https://api.github.com/repos/cybermonklabs/legion/actions/jobs/\($id)"
      | .html_url = "https://github.com/cybermonklabs/legion/actions/runs/47251097814/job/\($id)"
      | .check_run_url = "https://api.github.com/repos/cybermonklabs/legion/check-runs/\($id)"
      | .head_sha = "6e0db2eea80679b38125c53b1e5b428a8f0ea3d9" | .head_branch = $branch
      | .runner_id = 1001826300 | .runner_name = "GitHub Actions 1001826300"
      | .created_at = "2026-12-04T03:11:30Z" | .started_at = "2026-12-04T03:11:40Z"
      | .completed_at = "2026-12-04T03:12:30Z"
      | .steps |= map(.started_at |= (fromdate + $shift | todate) | .completed_at |= (fromdate + $shift | todate))]
  ' jobs-47251097814.json | scrub > jobs-47251097814-recovery.json
```

The replacement runs that those tests read are built by the test file, as "What the rows of a replacement build" says.

## `jobs-47317346894.json`

Every job of pull-request run 47317346894, which failed: 95 job objects.
`dispatch-browser-pr / alone` is listed once, `skipped`, with no leg: the skip of a whole matrix job.
Captured at 2026-12-05T03:58:52Z with the command of `jobs-47066326538.json`, run 47317346894 in place of 47066326538.

## `jobs-47327695112-attempt1.json`

Every job of attempt 1 of pull-request run 47327695112: 86 job objects, each `run_attempt` 1.
`changes` is job 145030809140 (12:21:36Z to 12:22:35Z), and `worker-image / build` ended `failure`.
Captured at 2026-12-05T03:59:04Z, every page:

```sh
gh api --paginate "$R/actions/runs/47327695112/attempts/1/jobs?per_page=100" --jq '.jobs[]' | jq -s . | scrub > jobs-47327695112-attempt1.json
```

## `jobs-47327695112-latest.json`

Every job of the latest attempt, attempt 2, of the same run: 86 job objects, each `run_attempt` 2, in the same check suite.
`changes` is job 145084454622, and `worker-image / build` ended `success`.
Captured at 2026-12-05T03:59:09Z, every page:

```sh
gh api --paginate "$R/actions/runs/47327695112/jobs?filter=latest&per_page=100" --jq '.jobs[]' | jq -s . | scrub > jobs-47327695112-latest.json
```

## `run-47327695112-attempt1.json`

The whole run object of attempt 1 of run 47327695112: `run_attempt` 1, `check_suite_id` 127986082551, head 571a92abc88aa3c930f3383e1823d04242089314.
Captured at 2026-12-05T03:59:04Z:

```sh
gh api "$R/actions/runs/47327695112/attempts/1" | scrub > run-47327695112-attempt1.json
```

## `run-<run>.json`

The fields of each run's object that the wait reads, for each run with a jobs listing.
The live object of a run is its latest attempt: run 47327695112 is at attempt 2, and run 47373433991 at attempt 3, while its listing `jobsroute-47373433991.json` is of attempt 1.
Captured with:

```sh
gh api "$R/actions/runs/<run>" --jq '{id, event, run_attempt, created_at, head_sha, check_suite_id}' | scrub > run-<run>.json
```

| File | Captured |
| --- | --- |
| `run-47066326538.json` | 2026-12-05T03:58:58Z |
| `run-47226227529.json` | 2026-12-05T03:58:59Z |
| `run-47251097814.json` | 2026-12-05T03:59:00Z |
| `run-47317346894.json` | 2026-12-05T03:59:00Z |
| `run-47373433991.json` | 2026-12-05T03:59:01Z |
| `run-47370278761.json` | 2026-12-05T03:59:01Z |
| `run-47369406079.json` | 2026-12-05T03:59:02Z |
| `run-47376410725.json` | 2026-12-05T03:59:03Z |
| `run-47327695112.json` | 2026-12-05T03:59:03Z |

## `jobsroute-47373433991.json`

A whole jobs-route page (`{total_count, jobs}`) of `ci.yaml` run 47373433991 in its first minute: 80 jobs, 44 of them `queued`, each with `started_at` equal to its `created_at`, `completed_at`, `conclusion` and `runner_name` null, and no steps, such as job 145196349537, `priority-conflicts`.
Captured by the planner at 2026-12-04T16:34:44Z, while the run was still going, so it cannot be captured again; copied from the planner's capture archive (`planner-captures.tar.gz`, version 8).
The planner's command, on a run that `gh api "$R/actions/workflows/ci.yaml/runs?status=queued&per_page=10"` or `status=in_progress` listed:

```sh
gh api "$R/actions/runs/47373433991/jobs?filter=latest&per_page=100" | scrub > jobsroute-47373433991.json
```

## `jobsroute-47370278761.json`

A whole jobs-route page of `ci.yaml` run 47370278761 while it ran: 62 jobs, 7 of them `in_progress`, such as job 145181416156, `plugin-pack / plugin-pack`, with `completed_at` null, a runner and 14 steps, 8 `completed`, 1 `in_progress` and 5 `pending`.
Captured by the planner at 2026-12-04T16:34:44Z with the command of `jobsroute-47373433991.json`, run 47370278761 in its place; copied from the same archive.

## `jobsroute-47369406079.json`

A whole jobs-route page of `ci.yaml` run 47369406079: 70 jobs.
The caller `envoy-e2e-local` lists its called matrix job `envoy-refill-legs` once, under its `name:` with the matrix expression unevaluated, `envoy-e2e-local / envoy-refill (${{ matrix.scenario }})` (job 145177488114), `completed`, `skipped`, and no leg.
Captured by the planner at 2026-12-04T16:34:35Z with the command of `jobsroute-47373433991.json`, run 47369406079 in its place; copied from the same archive.

## `jobs-47376410725.json`

Every job of pull-request run 47376410725: 75 job objects.
Its `dispatch-browser-pr` called jobs all ended `cancelled` before their legs were made: `dispatch-browser-pr / shard` (job 145204519983) and `dispatch-browser-pr / alone` are each listed once, with no leg suffix and no steps.
Captured by the planner on 2026-12-04 and copied from the same archive:

```sh
gh api --paginate "$R/actions/runs/47376410725/jobs?filter=latest&per_page=100" --jq '.jobs[]' | jq -s . | scrub > jobs-47376410725.json
```

## `wfruns-dispatch-short.json`

The `workflow_runs` list of the `workflow_dispatch` runs of the CI workflow on one branch, read with the branch's short name: `total_count` 1, run 47378907430, actor `legion-implementer[bot]`, still `queued`.
Captured by the planner at about 2026-12-04T16:57Z and copied from the same archive:

```sh
gh api -X GET "$R/actions/workflows/ci.yaml/runs" -f event=workflow_dispatch -f branch=<the branch of run 47378907430> -f per_page=100 | scrub > wfruns-dispatch-short.json
```

## `wfruns-dispatch-fullref.json`

The same list read with the `refs/heads/` form of the same branch: `total_count` 0, since GitHub's `branch` filter matches the short name alone.
Captured by the planner at about 2026-12-04T16:57Z with the command of `wfruns-dispatch-short.json` and the branch's `refs/heads/` form in place of its short name; copied from the same archive.

## `wfruns-dispatch-fj.json`

The five newest `workflow_dispatch` runs of `ci.yaml`, 47378907430 first.
Captured by the planner at about 2026-12-04T16:57Z and copied from the same archive:

```sh
gh api "$R/actions/workflows/ci.yaml/runs?event=workflow_dispatch&per_page=5" | scrub > wfruns-dispatch-fj.json
```

## `wfruns-dispatch-completed.json`

The five newest completed `workflow_dispatch` runs of `ci.yaml`: run 47457243235 first, `completed`, `failure`, actor `legion-implementer[bot]`, with `updated_at` and `run_attempt`.
Captured by the planner at 2026-12-05T01:34:03Z and copied from the same archive:

```sh
gh api "$R/actions/workflows/ci.yaml/runs?event=workflow_dispatch&status=completed&per_page=5" | scrub > wfruns-dispatch-completed.json
```

## `event-merge-group-47406532943.json`

The shape of `$GITHUB_EVENT_PATH` for a merge group (`action: checks_requested`, `merge_group: {base_sha, base_ref, head_sha, head_ref}`), with the four values GitHub evaluated for failed merge-group run 47406532943.
GitHub's REST API serves no past event file, so the values come from the log of that run's `ci-ok` job (job 145330633488), whose hold step prints each `${{ github.event.merge_group.<field> }}`.
Assembled by the planner on 2026-12-04 and copied from the same archive; at 2026-12-05T03:59:21Z the same log gave the same four values through this command, whose output equals the file:

```sh
gh api --allow-escape-sequences "$R/actions/jobs/145330633488/logs" | grep -E 'BASE_SHA:|BASE_REF:|HEAD_SHA:|HEAD_REF:' \
  | jq -R -n '[inputs | capture("  (?<k>[A-Z_]+): (?<v>.*)$") | {(.k | ascii_downcase): .v}] | add | {action: "checks_requested", merge_group: {base_sha, base_ref, head_sha, head_ref}}' \
  | scrub > event-merge-group-47406532943.json
```

## `needs-47066326538.json`

The real `toJSON(needs)` of run 47066326538's `ci-ok` job (job 144126998760), `changes`' outputs among it, as `needs`, and the result lines that its step "Judge every job of this run" (`.github/scripts/ci-ok.sh`) printed, without their timestamps, as `lines`.
`needs` holds 53 jobs, and `lines` 54 lines: one line for each job, then the verdict's closing line.
The log was read at 2026-12-05T03:59:20Z; it is byte for byte the planner's `ciok.log` of the same job.
The `NEEDS:` value is cut from the step's env block, and the result lines are the lines between that step's group end and the next group:

```sh
log=$(mktemp)
gh api --allow-escape-sequences "$R/actions/jobs/144126998760/logs" > "$log"
awk '/##\[group\]Run \.github\/scripts\/ci-ok\.sh$/{g=1} g && /^[^ ]+Z   NEEDS: /{sub(/^[^ ]+Z   NEEDS: /, ""); f=1; print; next} f && /^[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T/{exit} f' "$log" > "$log.needs"
awk '/##\[group\]Run \.github\/scripts\/ci-ok\.sh$/{g=1; next} g && /##\[endgroup\]/{r=1; next} r && /##\[group\]/{exit} r{sub(/^[^ ]+Z /, ""); print}' "$log" > "$log.lines"
jq -n --slurpfile needs "$log.needs" --rawfile lines "$log.lines" '{needs: $needs[0], lines: ($lines | rtrimstr("\n") | split("\n"))}' | scrub > needs-47066326538.json
rm -- "$log" "$log.needs" "$log.lines"
```

## `changes-outputs.zip`

A zip of one file, `changes-outputs.json`: one JSON object with each output of the `changes` job by its name and its string value, read off the captured `toJSON(needs)` of run 47066326538, the shape of the `changes-outputs` artifact.
It is built, not captured, so its time is fixed to the run's verdict:

```sh
z=$(mktemp -d)
jq '.needs.changes.outputs' needs-47066326538.json > "$z/changes-outputs.json"
touch -d 2026-12-03T08:51:41Z "$z/changes-outputs.json"
(cd "$z" && python3 -m zipfile -c "$OLDPWD/changes-outputs.zip" changes-outputs.json)
rm -r -- "$z"
```

## `artifacts-47251097814.json`

The artifact list of run 47251097814 filtered by name: one artifact, `ci-filters`, id 15801827087, `created_at` 2026-12-04T02:38:01Z, the shape from which the wait reads an artifact's `id` and `created_at`.
Captured at 2026-12-05T03:59:19Z, when the artifact had not expired (it expires 2026-12-11T02:38:00Z):

```sh
gh api "$R/actions/runs/47251097814/artifacts?name=ci-filters" | scrub > artifacts-47251097814.json
```

## `artifacts-link-47251097814-p1.txt`

The headers and body of page 1 of run 47251097814's artifact list, one artifact a page, the shape the wait's page reader parses.
Its `Link` header names `rel="next"` (page 2) and `rel="last"` (page 47).
Captured by the planner at 2026-12-04T22:39:11Z (its `Date` header) and copied from the same archive; the scrub found nothing to replace, and `scrub_text` ends the file with a newline:

```sh
gh api -i "$R/actions/runs/47251097814/artifacts?per_page=1&page=1" | scrub_text > artifacts-link-47251097814-p1.txt
```

## `artifacts-link-47251097814-p47.txt`

Page 47, the last page the first answer names: its `Link` header names `rel="prev"` and `rel="first"` and no `next`.
Across the pages, the artifacts' `created_at` values come in no order.
Captured by the planner at 2026-12-04T22:39:11Z with the command of page 1, `page=47` in its place; copied from the same archive.

## `commit-check-runs-<sha>-<status>-<n>.json`

Real pages of the poll route, `commits/<head sha>/check-runs?status=<queued|in_progress>&filter=all&per_page=100`, each with its headers, as `http_json` writes them: `status_line`, `headers` (`Etag` among them) and `body`.
Every check run carries `check_suite.id`, which the poll filters on.
Re-reading these routes for a finished run now answers `total_count` 0, so they are copied from the planner's captures in the same archive, each made with:

```sh
gh api -i "$R/commits/<head sha>/check-runs?status=<status>&filter=all&per_page=100" | http_json > commit-check-runs-<head sha>-<status>-<n>.json
```

`<n>` counts the captures of one route in time order.
Merge-group run 47351560625 has head 29e7d6fb7b509fc2a441f8d99cca60cb925b9554 and check suite 128050852885; merge-group run 47351551676 has head b3724b0ebf35be38631373857bff1ea9fc98024d and check suite 128050828026.

| File | Captured (its `Date` header) | Body |
| --- | --- | --- |
| `commit-check-runs-29e7d6fb7b509fc2a441f8d99cca60cb925b9554-queued-1.json` | 2026-12-04T14:29:36Z | `changes` and the exempt `cancel-started`, `pr-title` and `private-names`, and the run's own `ci-ok` (hand edit below) |
| `commit-check-runs-29e7d6fb7b509fc2a441f8d99cca60cb925b9554-in_progress-1.json` | 2026-12-04T14:29:36Z | empty; `Etag` `W/"5f8172ca…"`, the 200 that `commit-check-runs-304.txt` answers |
| `commit-check-runs-29e7d6fb7b509fc2a441f8d99cca60cb925b9554-in_progress-2.json` | 2026-12-04T14:30:27Z | `changes` alone |
| `commit-check-runs-29e7d6fb7b509fc2a441f8d99cca60cb925b9554-queued-2.json` | 2026-12-04T14:32:45Z | once `changes` ended: `total_count` 70, judged jobs such as `envoy-go-race / envoy-go-race (leg 6)` and `dispatch-multiprocess / dispatch-multiprocess`, every one of suite 128050852885 |
| `commit-check-runs-b3724b0ebf35be38631373857bff1ea9fc98024d-in_progress-1.json` | 2026-12-04T14:32:46Z | `changes` of suite 128050828026 |

The planner's file names were, in table order, `commit-queued-<sha>.txt`, `commit-in_progress-<sha>.txt`, `commit-in_progress-<sha>-b.txt`, `commit-queued-<sha>-e.txt` and `commit-in_progress-b3724b0ebf35be38631373857bff1ea9fc98024d.txt`.

Hand edit of `-queued-1.json`: it also holds the run's own `ci-ok` check run, which the poll must leave out.
The captured run had no such check run in its first minute, since the `ci-ok` job needs every judged job, while the new verdict needs none and is created with `changes`.
So the `ci-ok` check run of the planner's capture at 2026-12-04T13:32:38Z (`suite-queued.txt`, a page of the check suite route of suite 128009544831: check run 145081084208 of run 47336409136, `queued`) is taken into the page, with only what makes it this run's own changed: `head_sha` 29e7d6fb7b509fc2a441f8d99cca60cb925b9554, `check_suite.id` 128050852885, the run id in `html_url` and `details_url` 47351560625, and `started_at` 2026-12-04T14:12:58Z, the time the page's other check runs were created.
Its `id`, `node_id`, `external_id`, `url`, `status`, `output`, `app` and `pull_requests` are as captured, `total_count` becomes 5, and the page's headers, its `Etag` among them, are as captured:

```sh
suite=$(mktemp)
http_json < suite-queued.txt > "$suite"
jq --slurpfile s "$suite" '
  ($s[0].body.check_runs[] | select(.id == 145081084208)
    | .head_sha = "29e7d6fb7b509fc2a441f8d99cca60cb925b9554"
    | .check_suite.id = 128050852885
    | .html_url |= sub("/runs/47336409136/"; "/runs/47351560625/")
    | .details_url |= sub("/runs/47336409136/"; "/runs/47351560625/")
    | .started_at = "2026-12-04T14:12:58Z") as $ciok
  | .body.check_runs += [$ciok] | .body.total_count = (.body.check_runs | length)' \
  commit-check-runs-29e7d6fb7b509fc2a441f8d99cca60cb925b9554-queued-1.json | scrub > "$suite.page"
mv -- "$suite.page" commit-check-runs-29e7d6fb7b509fc2a441f8d99cca60cb925b9554-queued-1.json
rm -- "$suite"
```

The pages of two runs at once are built by the test file from these pages, not kept here.

## `commit-check-runs-304.txt`

The headers of the 304 that the `in_progress` route of head 29e7d6fb7b509fc2a441f8d99cca60cb925b9554 answered one second after `-in_progress-1.json`: `HTTP/2.0 304 Not Modified`, the strong `Etag` `"5f8172ca…"` with the same hash as that page's weak `W/"5f8172ca…"`, and no body.
gh exited 1 on it and printed `gh: HTTP 304` on stderr.
Captured by the planner at 2026-12-04T14:29:37Z (its `Date` header) and copied from the same archive (`commit-304-<sha>.txt`); the scrub found nothing to replace:

```sh
gh api -i -H 'If-None-Match: <the Etag of commit-check-runs-29e7d6fb7b509fc2a441f8d99cca60cb925b9554-in_progress-1.json>' "$R/commits/29e7d6fb7b509fc2a441f8d99cca60cb925b9554/check-runs?status=in_progress&filter=all&per_page=100" | scrub_text > commit-check-runs-304.txt
```

## `workflows-<head sha>/`

For each head of the table "The runs and their heads", `ci.yaml` and each file that its jobs' `uses:` name under `./.github/workflows/` at that head (45 files at every head), cut with `PROJ` to `env.CI_OK_EXEMPT` and each job's `name`, `if`, `uses`, `needs` and `strategy.matrix`, comments dropped.
For the heads with no planner capture, each file was read from the Contents API:

```sh
sha=<head sha>
mkdir -p "workflows-$sha"
fetch() { gh api "$R/contents/.github/workflows/$1?ref=$sha" -H "Accept: application/vnd.github.raw"; }
fetch ci.yaml > "workflows-$sha/ci.raw"
for f in ci.yaml $(yq '.jobs[].uses | select(. != null) | select(test("^\./\.github/workflows/")) | sub("^\./\.github/workflows/"; "")' "workflows-$sha/ci.raw" | sort -u); do
  fetch "$f" | yq "$PROJ" | scrub_text > "workflows-$sha/$f"
done
rm -- "workflows-$sha/ci.raw"
```

For the other six heads the same cut ran over the planner's whole files (`wf-<short sha>/` in the archive) in place of `fetch`.
At 2026-12-05T04:10:20Z, `ci.yaml` and `dispatch-browser.yaml` of each of those six heads, read again from the Contents API, were byte for byte the planner's files.

| Directory | Run | Source | Read |
| --- | --- | --- | --- |
| `workflows-e6bc1bf81570cde3dd0ed8e7edfc4cfe4c7e3051/` | 47066326538 | Contents API | 2026-12-05T04:03:47Z |
| `workflows-7421fab3bbb5d4de4c834a8142e8373165ab9b3b/` | 47226227529 | Contents API | 2026-12-05T04:04:11Z |
| `workflows-6e0db2eea80679b38125c53b1e5b428a8f0ea3d9/` | 47251097814 | planner's capture | 2026-12-04 |
| `workflows-2a2713f5aab1db28b50fb9d4881c882b8ef31ae8/` | 47317346894 | Contents API | 2026-12-05T04:04:37Z |
| `workflows-571a92abc88aa3c930f3383e1823d04242089314/` | 47327695112 | planner's capture, version 7 | 2026-12-05 |
| `workflows-8f4a00c98edae51403d200032d64142037e439e9/` | 47369406079 | planner's capture, version 5 | 2026-12-04 |
| `workflows-b8f42b1fc540ba5cda25c534a4f5b34411bfe3b4/` | 47370278761 | planner's capture, version 6 | 2026-12-05 |
| `workflows-f51e6e3b03071e3119489352b32bd600c61b0fa3/` | 47373433991 | planner's capture, version 6 | 2026-12-05 |
| `workflows-0aea86f5657ece1119b3158ad967aa9f577590ed/` | 47376410725 | planner's capture, version 4 | 2026-12-04 |

## What the rows of a replacement build

No captured run holds a replacement run, which the replacement script of the work that runs a cancelled job again dispatches, so the rows of a replacement in `ci-ok-merge-group.test.sh` build what they serve from the captures here, with the edits below, each in the test file beside its row.
Nothing below is a file here.

- The run before is run 47251097814 through `jobs-47251097814-recovery.json`, with the row's edits of its times: `upto(s)` brings every time after T0 + s (T0 is 02:55:57Z) to T0 + s, so the jobs a row does not watch end by then and the row stays short; `cancel(name; s)` cancels a job from outside at T0 + s; `test_ok` ends `test / test` with `success`, for a row whose cancelled work is another one; and `bare_shard(s)` lists `dispatch-browser / shard` once, cancelled, in place of its six legs, as GitHub lists a matrix job cancelled before its legs were made, from run 47376410725's `dispatch-browser-pr / shard` (job 145204519983), the same job of the same file under the other caller.
  The real cancel of `test / test` (job 144773559520, step 74 cancelled at 02:55:53Z, the job listed completed at 02:56:01Z) is kept wherever a row reads it.

- That run's event is not captured: the rows give it the run's head, the base 8f4a89d1c9fdfa7c62a56953065ba40db51b8a1e and the group's branch `gh-readonly-queue/main/pr-6921-<base>`.

- That run's `changes-outputs.json` is built from the recovery listing and the `selected_by` that `ci-ok-classes.sh --outputs` reads off its head's workflow files: an output is `"true"` where no job it selects ended `skipped`, so a recovered NEEDS passes `ci-ok.sh`; it is served as artifact 900011, created at 02:38:00Z, while that run's `changes` ran.

- A replacement run is made by the stand-in of the replacement script at the moment it dispatches, from a template the row writes: a JSON array of job objects of this directory's shapes, the jobs of `jobs-47251097814-recovery.json` (its `changes`, `test / test` with its cancelled step ended as the job ends, each job of a caller), with new ids and each time, and each of its steps' times, as seconds after the dispatch, so a dispatch that comes later makes a run that ends later.
  A run completes 2 seconds after its last job ends, as GitHub completed run 47327695112 (last job 13:35:56Z, attempt 1 `updated_at` 13:35:58Z), unless the row gives another time.
  Where a row needs a job on the second page of 100 of a replacement's attempt-1 jobs, the template adds jobs of a name no workflow declares (`padding <n>`) before it.

- The replacement of row R14d is run 47327695112 itself, its check suite 127986082551: its attempt 1 is `jobs-47327695112-attempt1.json` and its re-run attempt 2 is `jobs-47327695112-latest.json`, each without the caller `test`, which that pull-request run skipped whole, and with this run's `test / test` added (new ids in each attempt), times as above, and 15 `padding <n>` jobs in attempt 1, so `test / test` is on its second page.

- A dispatched run's object, and its entry in the run list the wait and the stand-in read, is the first run of `wfruns-dispatch-completed.json` with the fields a replacement has: its id, `display_title` the replacement title of this run, work, attempt and head, `head_branch` the group's branch, `head_sha` the group's head, `event` `workflow_dispatch`, `actor` and `triggering_actor` `github-actions[bot]`, its check suite, and its times; its `status` and `conclusion` are those of the moment each request reads it.
  The capture's own actor, `legion-implementer[bot]`, is one the wait's filter refuses.

- The other runs of row R42b's lists are the run of `wfruns-dispatch-short.json` moved onto the group's branch and head: one dispatched by a person (`monalisa`), one by `github-actions[bot]` whose title names another run, each with a running `lint / lint` of its own at the head, and, for the row whose replacement must be on the list's second page, 100 dispatches by the person, newer than it.

- The check runs the polls read are not hand-edited pages: the stand-in GitHub lists, at the head, the check run of each job of each run the row serves (the run before and each replacement, both attempts of one), so a page holds the check runs of two suites, or three, as the row's runs make them.

- The annotations of a job that failed on the marker of a cancel from outside upstream (row R7) have the shape GitHub gives a failure annotation of a check run, the message `cancelled from outside, upstream: <producer>`.

- A replacement of the work `changes` (rows R35, R35b to R35e, R35h, R35i's no-run-id upper-cap case, R35l, R35o, R35q, R38, N3b and N3c) follows `changes` of run 47251097814 cancelled from outside: its template holds that listing's `changes` and `test / test`, both ended `success` (for row R35b, every job of the listing, as a replacement of the whole work runs them again), and a `changes` cancelled from outside for the first attempt of row N3b.
  Its `changes-outputs` artifacts are listed in its artifact list from the moment they are created, a number of seconds after the dispatch that the row gives, inside the interval of its attempt 1's `changes` (or, for a row that needs one outside it, after); each is the artifact of `artifacts-47251097814.json` with the name `changes-outputs`, its own id, URLs and times, and the replacement run in `workflow_run`.
  Its zip is run 47251097814's built `changes-outputs.json` with `test` set to `"true"`, and the zip of that run's own artifact 900011 the same with `test` set to `"false"`, so a verdict that judges `test` selected read the replacement's outputs and no other run's.

- The replacement of row N3c is run 47327695112 itself, re-run by a person: its attempt 1 is job 145030809140 of `jobs-47327695112-attempt1.json`, that attempt's `changes`, and its attempt 2 is job 145084454622 of `jobs-47327695112-latest.json`, the same job at the latest attempt, each with this run's `test / test` after it and times as above, so the two attempts' `changes` ran at different times.
  Its artifact list, one artifact a page with the `Link` header the stand-in GitHub writes in the shape of `artifacts-link-47251097814-p1.txt`, gives an artifact created during attempt 2's `changes` first and the one created during attempt 1's second, or, for the row whose list holds none in attempt 1's interval, two outside it.

- Where a row's time depends on GitHub answering two readers differently, as its answers can trail one another, a rule of the stand-in GitHub gives one route the answer it would have given a number of seconds before (its `lag`): the stand-in script's read of the run list or of a replacement's attempt 1 (rows R35e, R35i, R35k, R35l, R35m, R35n, R35o and R35q), or both readers' (row R35j (b), whose replacement completes at second 1 and is answered running until second 90).
  The times below are what the wait under test does with each fixture: each row asks the call due once the wait's own read shows the run completed and holds the cap of calls on one full read as a maximum, so it also passes a wait that makes no call past the one due.
  R35i's test replacement completes at 1; with the script's attempt read 31 seconds late, its calls at 30 and 31 answer replacing and a third at 32 replaced, and with it 32 seconds late, the calls at 30, 31 and 32 all answer replacing and the read at 60 decides, which lets the row fail a fourth call at 33.
  R35l's changes replacement was dispatched with no run id: the script learns it on the completed list at 30 but its attempt read lags by 130 seconds, so it stays replacing on that read and on the next three, at 60, 90 and 120, before first answering replaced on the read at 150.
  On each of those four reads the wait makes the call due and may make one more; the wait under test makes both, so its calls there come at 30, 31 and 32, and so on.
  The wait prefetches that replacement's authoritative outputs at the end of the read at 30's last call, at 33 here, and reuses them at 150, with one artifact list and download in all.
  R35n's test replacement was dispatched with its run id, its last job ending at 43 and its run completing at 45: the script's attempt read lags by 46 seconds, so every call to 90 answers replacing, the calls at 60 and 61 and, where the wait makes it, a third at 62, and the new read at 90 answers replacing at 90 and replaced on its extra call at 91.
  That fixture gives the call at 0 no fake duration and every later call one second, so the read at 60 ends at 63 with three calls and at 62 with two, and either way the read at 90 makes its calls at 90 and 91.
  R35o reuses R35h's changes replacement: the script's list omits it at 60 and names it at 61, but its attempt read lags by 12 seconds behind the run's completion at 50.
  Its calls at 60 and 61 answer pending and replacing the run id, with no sleep between them; a further call at 62 answers replaced, and a wait that leaves it gets replaced on the read at 90.
  R35q is R35o with that lag 20 seconds, so the attempt read says running until 70: the calls at 60 and 61 answer pending and replacing the run id, a further call at 62 still answers replacing, a call past the cap at 63 would too, and the read at 90 answers replaced.
  R35k's variant whose daemon-go run the extra call learns lists that run from 44, so the script's list, 16.5 seconds late, shows it first to the call at 61, while it shows test's run first at 61.5.

- Row R35m cuts `ci.yaml` to `changes`, `test`, `daemon-go` and the verdict, so this run's listing is one page of 11 jobs, and counts the wait's own requests over ten fake minutes against one verdict's figure of the cadence.

- In row R35j this run's `dispatch-browser / merge` runs until the second the row gives.
  In row R42c the row gives the second this run's `dispatch-browser / shard (3)` ends, and its `dispatch-browser / merge`, created at that second, ends 60 seconds later.
  So in both a job of the work in this run is still running when its replacement has completed; the read that sees the replacement completed makes the call due and at most one more, all answered replacing.

- In row R35p this run's `daemon-go / daemon-go (leg 3)` runs until 95, after test's replacement first answers replaced on full read 2 at 60.
  Full read 3 at 120 answers replaced again and ends the wait at 121, so the log's bound must name the first deciding read rather than the last.

## The harness's clock and request log

The harness serves these shapes through the real gh and curl on one simulated timeline.
Its existing clock file is read by `date`; one clock in the stand-in GitHub handles every request latency and shell delay.
The shell stand-ins reach that clock from bash itself, over the stand-in GitHub's clock channel: a loopback TCP socket it binds to a port the kernel gives it and holds until it exits.
Reaching it starts no process, so a shell delay, a deadline or a drain costs one connection.
The generated `timeout`, and the bound of each step, run their command as a process group of its own, whose shell registers the group and its deadline, and has that acknowledged, before it execs the command.
A latency or delay that would cross the earliest deadline kills that command and its nested subprocess groups there, before they can finish their work.
Real time only guards a broken harness, whose expiry fails the part by name instead of supplying the simulated status 124.
A part or a run stopped before its end prints its last case, and each command and request still in flight, before it removes its scratch.

Each accepted request is registered before its server thread starts.
A command's end is acknowledged only once those threads have finished their responses and closed their sockets, and a new case drains them before replacing its state.
The clock regression cuts an inner 30-second request at its outer step's 5-second bound, before an answer due at 8, then proves the next case reads its own answer at zero.

The request-log helpers pass their route regular expressions to awk through the environment, not `-v`.
That preserves the literal `\?` which separates a route from its query: gawk decodes a `-v` string before compiling the expression and otherwise drops that backslash.
