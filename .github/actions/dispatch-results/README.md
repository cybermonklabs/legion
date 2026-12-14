# Dispatch results

This composite action writes a CI job's results of the checks of `.dispatch/spec` to Dispatch.
It is the one action that does so.
It writes one result for each check whose `test.job` is the job that the job's check run maps to (`checkrunjob.JobOf`, R5 of the spec), with the job's own GitHub Actions OIDC token.
Each Go test job of `ci.yaml` runs it near its end, except `formal-models-legs` (`.github/workflows/ci-job-formal-models.yaml`), which uploads the Go test events of its model report and has no results step: the spec gives the model jobs and their checks to another issue.
`envoy-go-race-forced-order` and `daemon-go-legs` report the events their forced-order targets write (`packages/envoy/scripts/forced-order.sh`), since each of those targets inherits `RUNNER_TEMP` (`env_inherit` in `packages/envoy/scripts/BUILD.bazel`) and the script keeps its `go test -json` events under it.
`.github/scripts/ci-bazel-jobs.test.sh every-go-test-job-reports` holds each Go test job of `ci.yaml` to this step, and each harness that runs `go test` on a package of the repository to `env_inherit` of `RUNNER_TEMP`.

This file uses semantic line breaks: one sentence per line, and a long sentence may break after a clause.
A blank line separates list items.
Add a new item next to the item it belongs with, never at the end of a list unless it belongs there, so two pull requests that add items or change different sentences do not conflict.
`bun scripts/semantic-line-breaks.ts .github/actions/dispatch-results/README.md` checks the layout, and `--write` fixes it.

## What it does

The action asks GitHub for a token of the job with GitHub's default audience, since it reads only the token's claims, and reads the job's check run.
It reads the workflow file at the token's `job_workflow_sha` and the spec files at the check run's `head_sha`, then lists the checks of the job with `packages/envoy/cmd/spec-check`.
Dispatch accepts a result only for that mapped job and that check run's `head_sha`.
On `pull_request_review`, the action reads the workflow file the run entered through too, `large-pr-lanes.yaml`, at the token's `workflow_sha`, and hands it to `spec-check` and `ci-report` as `--caller-workflow`, since that run's check runs are named `approval / <ci.yaml's job> / <called file's job>`; no workflow of this repository starts this path.
For such a run whose token names no `base_ref`, as GitHub writes these tokens, Dispatch also checks the tested merge commit: it has exactly two parents, its first parent is on the default branch and its second parent is the check run's `head_sha`.
This rejects a stale `refs/pull/<n>/merge` whose code tests an older head than its check runs name.
The action then checks `config`, installs Bun and the workspace with `--ignore-scripts`, since the dispatch command needs no lifecycle script's output, tries to join the tailnet, asks GitHub for a new token of the job for `config`'s `audience`, and runs `packages/envoy/cmd/ci-report`, which writes one result for each check through the dispatch command with that token.
A token lives five minutes, and a job's calls can outlast it, so the action gives `ci-report` `config`'s `audience` in `DISPATCH_RESULTS_AUDIENCE`.
Before each call that the token it holds would not outlast by a call's bound and a margin, `ci-report` asks GitHub's token endpoint for a new token of that audience and writes `::add-mask::<token>` on its standard error before any call presents it, since the runner reads a workflow command on either stream, as it read the action's own mask of the first token.
Where that request fails, the check gets no call, its line has `stored` `false` and a `why` that names the token request, and a later check's call asks again.
If the Tailscale join fails, the action prints a notice naming that failure and still reports to the configured `url`, which the runner may already reach.
It prints one JSON line for each check, and an error annotation, with the check and the line's `why`, for each line whose `stored` is `false`: a write that Dispatch refused, one that failed, a call that printed no stored result, or one not made because a new token could not be had.
Once it has masked and read the token, it prints one notice that names the run the token names: its `event_name`, `ref`, `base_ref`, `sha`, `workflow_ref`, `job_workflow_ref`, `job_workflow_sha` and `check_run_id`, and never the token.

It writes nothing, and succeeds, in these cases:

- **The event is not `pull_request`, `merge_group`, `schedule` or `pull_request_review`.**
  Dispatch takes results of these runs alone.
  The action prints a notice and stops before it reads `config`.

- **The pull request is into another branch than the repository's default branch.**
  Its run tests the pull request's head merged into code the default branch does not hold, and Dispatch takes no result of such a run.
  On `pull_request` and `pull_request_review`, the action compares the base that the event's payload names (`.pull_request.base.ref` of the file at `GITHUB_EVENT_PATH`) with the default branch it names (`.repository.default_branch`), since GitHub sets `GITHUB_BASE_REF` on `pull_request` and `pull_request_target` alone.
  It prints a notice that names both branches, and stops before it asks for the token and before it reads `config`.

- **The runner gives the job no token.**
  A fork's pull request gets no token and no secret.
  The action prints a notice and stops before it reads `config`.

- **The report matches no file.**
  A job that wrote no go test report has no result to write.
  The action prints a warning that names the patterns, and stops before it asks for the token.

- **The run did not enter through `ci.yaml`.**
  Dispatch takes the results of a run whose token's `workflow_ref` is the repository's `.github/workflows/ci.yaml` at the run's `ref`, or on `pull_request_review` its `.github/workflows/large-pr-lanes.yaml`.
  For a run of another workflow file that calls the job's file, the action prints a notice that names both, and stops before it builds anything, installs Bun or joins the tailnet.

- **No check names the job.**
  The action prints a notice and stops before it checks `config`, installs Bun or joins the tailnet, whatever `config` holds.
  Where the check run's name maps to no job of its workflow file, as where two jobs of the file can make it, `spec-check` lists no check and says why, and the notice names that refusal rather than a job that no check names.

Once a check names the job, a `config` that is empty or no JSON object, or that lacks a field the run's event needs or holds it empty, fails the step with an error that names the field, and writes nothing.
So a run whose caller passes no `DISPATCH_RESULTS` fails the step only in a job that a check names.

## Inputs

- `config`: the job's settings, one JSON object, from the repository secret `DISPATCH_RESULTS`.
  Its shape is:

  ```json
  {
    "project": "<the key of the Dispatch project>",
    "url": "<Dispatch's URL on the tailnet>",
    "audience": "<the audience of the job's token that Dispatch takes>",
    "tailnet": {
      "pull_request": {"client_id": "<id>", "audience": "<audience>"},
      "merge_group": {"client_id": "<id>", "audience": "<audience>"},
      "schedule": {"client_id": "<id>", "audience": "<audience>"},
      "pull_request_review": {"client_id": "<id>", "audience": "<audience>"}
    }
  }
  ```

  Each value is private, and the repository is public.
  So the action masks every string value of the object before it prints anything, part by part, since the runner masks only the secret as a whole.
  It also masks `url` with every trailing slash removed, since the dispatch client's failed-write error can print that form.
  Once a check names the job, it checks each field that the run's event needs, by name, and an error names the field and never its value.
  The action picks the entry of `tailnet` by the run's event name, `tailnet.pull_request_review` on a pull request review's run.
  `audience` is Dispatch's resolved canonical URL, exactly as it is configured, or one of its `DISPATCH_SERVED_ORIGINS`.
  The canonical URL is `DISPATCH_SERVER_URL`, or the `dispatch.serverUrl` setting of the server's envoy.json file.
  `DISPATCH_FORMER_ORIGINS` never admits a token.

- `report`: the job's `go test -json` files, one or more paths or glob patterns, one a line.
  The action expands each pattern with bash's `nullglob`, in sorted order, and passes each regular file that a pattern matches to `ci-report` as its own `--report`.
  A Go test job passes two patterns, `${{ runner.temp }}/go-test-events/*.jsonl` and `${{ runner.temp }}/go-test-reused/*.jsonl`, one a line.
  The subdirectories `cpu/`, `pg/` and `bazel/` of `go-test-events/` hold no test events, and the patterns do not reach them.
  A pattern that matches no file adds no report, and the action warns only when no pattern matches any file.

- `outcomes`: one line for each check, `<check id>=<step outcome>`, in place of `report`.
  Each outcome is classed by the one table of conclusions, `cievidence`'s `Conclusion.Class`: success gives pass, failure and an outcome GitHub does not document give fail, and cancelled and skipped give `could_not_run`.

The action takes `report` or `outcomes`, exactly one.

## How a job calls it

The step runs after the job's test steps, as the step just before its `Report ci-ok when this job decides a merge-group run` step, which stays the job's last step.
`.github/actions/bazel-test` converts each Go test result's `test.log` to `go test -json` events on every leg that runs tests, whether or not the job keeps a CPU record.
A Go test result is a `go_test`'s, or an `sh_test`'s tagged `wraps-go-test`: the `with_tools_test` that `bazel/go/defs.bzl` makes of a Go test that names tools, such as `internal/dispatch/api`'s `api_test`, whose wrapped Go test binary writes that `sh_test`'s own `test.log`.
A result Bazel executed in this job goes to `$RUNNER_TEMP/go-test-events/`, the execution stream that the job's upload, the CPU record and the coverage list read.
A result Bazel reused from its cache goes to `$RUNNER_TEMP/go-test-reused/`, which only this step reads, since a build tool's reuse of an unchanged run counts as a run of its test at the commit.
Each result goes to only one directory, so no run is in both streams.
Native Go test steps also write their events to `$RUNNER_TEMP/go-test-events/`.
The results step reads both.
Where the job uploads the execution stream, the results step runs after the upload:

```yaml
      - name: Report the results of this job's spec checks
        if: ${{ !cancelled() }}
        continue-on-error: true
        timeout-minutes: 5
        uses: ./.github/actions/dispatch-results
        with:
          config: ${{ secrets.dispatch_results }}
          report: |
            ${{ runner.temp }}/go-test-events/*.jsonl
            ${{ runner.temp }}/go-test-reused/*.jsonl
```

- `if: ${{ !cancelled() }}`, in the expression braces, since YAML reads a bare leading `!` as a tag.
  Under a step's default `if: success()`, a test that failed would skip the step, and none of the job's results would be written, its passes among them.

- `continue-on-error: true`, so a failed write never fails the job or blocks a merge, and the failed step still shows on the run.

- `timeout-minutes: 5`, the step's own bound ("The step's time bound", below).
  A job that reaches its own `timeout-minutes` fails whatever `continue-on-error` says, so without the step's bound a stalled step would fail the job.

- The called workflow declares `on.workflow_call.secrets.dispatch_results`, with `required: false`.
  The calling job of `.github/workflows/ci.yaml` passes `secrets: { dispatch_results: ${{ secrets.DISPATCH_RESULTS }} }`, never `secrets: inherit`, and grants `id-token: write` beside `checks: write`, which covers the read of the check run.

- The job checks out this repository and installs a Go at least as new as the `go` line of `packages/envoy/go.mod` before the step, since the action builds `spec-check` and `ci-report` with `.github/scripts/build-envoy-command.sh`, in `packages/envoy` alone, with the job's module and build caches and `GOTOOLCHAIN=local`.
  A job that installs the Go of another module, as the daemon, infra and plugin-pack jobs do, meets this while that module's `go` line is no older; an older Go fails the build by name.
  The action installs Bun itself, and only when a check names the job.

## The step's time bound

The step's `timeout-minutes` is its worst normal path for a job that one check names, added up:

- 1 minute for the GitHub reads, the fetch of the two commits and the builds of `spec-check` and `ci-report`.
  The whole first step, with a build of `spec-check` from a cold cache, took 4 to 12 s in the jobs of run 49283526911.

- 1 minute for Bun's setup and the frozen install, which took up to 20 s and 18 s in this repository's other jobs (`.github/ci-notes/dispatch-browser.md`, `.github/ci-notes/ci-job-dispatch-ui.md`).

- 1.2 minutes for the join: Tailscale's download and the start of its daemon, under 30 s, and two tries of `tailscale up` at 20 s each with 2 s between them, the step's `timeout: 20s` and `retry: '2'`.
  `tailscale/github-action`'s own defaults, five tries of two minutes each, take more than 10 minutes.

- 1.75 minutes for the check's write: a new write token, which `ci-report` asks for within 30 s (`tokenRequestBound`), and the dispatch command's call, which `ci-report` ends at 75 s (`callBound`).

That is 4.95 minutes, so the step takes 5.
Each further check that names the job adds 105 s, so the step of a job that two checks name takes 7.
`TestTheResultsActionWritesTheChecksOfItsCheckRunsJob` (`packages/envoy/internal/dispatch/api`) holds each step to at least 5 minutes, and the step of a job that checks name to the minutes those checks take, counting each check that a program runs, whose runner is `go` or `models`.
A job that no check names stops in the first step, within its first minute.
A step that reaches its bound ends as failed, and `continue-on-error` keeps its job going.
Each calling job's `timeout-minutes` holds its slowest whole run in runs 48768618271, 48751106000, 48100652686, 48093092750, 48090141828, 48025534996, 49077581312, 49229496302, 48952209070, 49283526911 and 49256431579, and 5 minutes more; text-checks has the least room, 572 s of its 900 s at most.
Some jobs' limits are the sum of their steps' own bounds, with no room for this one: there the step's bound holds only while the other steps end well within theirs, as they did in every run read.

## Run go test without -v

A check of `.dispatch/spec` names only a job whose go test lines pass no `-v` and no `-test.v`, but the `-test.v=test2json` that `-json` passes itself.
`go test -json` runs the test binary with `-test.v=test2json`, which marks each line of go test's own, so the reader tells a line a test prints from go test's end of a test.
Under `-v`, the test binary runs with `-test.v=true`, and Go's own converter turns a line a test prints, such as `--- PASS: <name>`, into a `pass` event of that test.
So no reporter can tell that pass from a real one.
The doc of `packages/envoy/internal/dispatch/specgraph/gotest.go#ReadGoTestJSON` says the same, as the reader's stated limit.
A Bazel run is the same: rules_go's wrapper gives the test binary `-test.v=test2json` and then the configuration's test arguments, so a `--test_arg=-test.v` wins.
`TestTheResultsActionWritesTheChecksOfItsCheckRunsJob` (`packages/envoy/internal/dispatch/api`) refuses a check that a program runs, whose runner is `go` or `models`, whose job has no step of this action, whose `run:` lines pass go test a `-v` or a `-test.v`, or one of whose Bazel configurations in `.github/ci/configurations.json` passes `-test.v` as a test argument.
It does not read a flag that a script or `xargs` adds to a go test.
