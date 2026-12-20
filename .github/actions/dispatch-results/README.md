# Dispatch results

This composite action writes a CI job's results of the checks of `.dispatch/spec` to Dispatch.
It is the one action that does so.
It writes one result for each check whose `test.job` is the job that the job's check run maps to (`checkrunjob.JobOf`, R5 of the spec), with the job's own GitHub Actions OIDC token.
The legs of `ci.yaml`'s Bazel test jobs `test-arm64` and `test-x86_64` run it as their last step.
`test-browser` does not: its container cannot start `tailscaled`, and its class holds no Go or models target today.

This file uses semantic line breaks: one sentence per line, and a long sentence may break after a clause.
A blank line separates list items.
Add a new item next to the item it belongs with, never at the end of a list unless it belongs there, so two pull requests that add items or change different sentences do not conflict.
`bun scripts/semantic-line-breaks.ts .github/actions/dispatch-results/README.md` checks the layout, and `--write` fixes it.

## What it does

The action asks GitHub for a token of the job with GitHub's default audience, since it reads only the token's claims, and reads the job's check run.
It reads the workflow file at the token's `job_workflow_sha`, and where the check run's `head_sha` holds `.dispatch/spec`, the spec files there, then lists the checks of the job with `packages/envoy/cmd/spec-check`.
Dispatch accepts a result only for that mapped job and that check run's `head_sha`.
It also holds the token to the project's default repository by the GitHub ids of the repository and its owner, the token's `repository_id` and `repository_owner_id`.
Dispatch records those ids when the default repository is set.
For a project that holds none, as every project does after the release that adds them, Dispatch's fill reads them through its own GitHub App at boot and every 10 minutes after, never at a job's write, and checks them against the ids Dispatch recorded for that name before: every one its pull requests' stored texts hold, and the latest one its visibility record holds.
Where one disagrees, as after another account registered the name, the fill records a refusal with its reason and no ids, and each write is refused with `DEFAULT_REPOSITORY_IDS_NOT_RECORDED`, as it is where Dispatch has no App; only a person's set of the default repository replaces that refusal.
Until the fill has read them, as while GitHub does not answer or refuses the App the repository (an App not installed there, or suspended), each write is refused with `REPOSITORY_IDS_UNREADABLE`, and the job's next write passes once the fill has: the fill repeats so that a GitHub failure at boot, or an App installed later, does not hold the writes until Dispatch restarts.
Once they are recorded, a repository another account registers under the same name writes nothing; a name Dispatch never recorded an id for is taken as GitHub names it at the fill.
With an App, a set of the same default repository while GitHub answers records the ids by hand, a project whose fill recorded none among them:

```sh
dispatch api --method PUT --path /api/v1/projects/<KEY>/default-repository --body '{"repo":"<owner>/<name>"}'
```

The action then checks `config`, installs Bun and the workspace with `--ignore-scripts`, since the dispatch command needs no lifecycle script's output, tries to join the tailnet, asks GitHub for a new token of the job for `config`'s `audience`, and runs `packages/envoy/cmd/ci-report`, which writes one result for each check through the dispatch command with that token.
A token lives five minutes, and a job's calls can outlast it, so the action gives `ci-report` `config`'s `audience` in `DISPATCH_RESULTS_AUDIENCE`.
Before each call that the token it holds would not outlast by a call's bound and a margin, `ci-report` asks GitHub's token endpoint for a new token of that audience and writes `::add-mask::<token>` on its standard error before any call presents it, since the runner reads a workflow command on either stream, as it read the action's own mask of the first token.
Where that request fails, the check gets no call, its line has `stored` `false` and a `why` that names the token request, and a later check's call asks again.
If the Tailscale join fails, the action prints a notice naming that failure and still reports to the configured `url`, which the runner may already reach.
It prints one JSON line for each check, and an error annotation, with the check and the line's `why`, for each line whose `stored` is `false`: a write that Dispatch refused, one that failed, a call that printed no stored result, one not made because a new token could not be had, or one whose test two report files hold, whose names say which target, run, shard or attempt each holds.
Once it has masked and read the token, it prints one notice that names the run the token names: its `event_name`, `ref`, `base_ref`, `sha`, `workflow_ref`, `job_workflow_ref`, `job_workflow_sha` and `check_run_id`, and never the token.

It writes nothing, and succeeds, in these cases:

- **The event is not `pull_request`, `merge_group` or `schedule`.**
  Dispatch takes results of these runs alone.
  The action prints a notice and stops before it reads `config`.

- **The pull request is into another branch than the repository's default branch.**
  Its run tests the pull request's head merged into code the default branch does not hold, and Dispatch takes no result of such a run.
  On `pull_request`, the action compares the base that the event's payload names (`.pull_request.base.ref` of the file at `GITHUB_EVENT_PATH`) with the default branch it names (`.repository.default_branch`).
  It prints a notice that names both branches, and stops before it asks for the token and before it reads `config`.

- **The runner gives the job no token.**
  A fork's pull request gets no token and no secret.
  The action prints a notice and stops before it reads `config`.

- **The report matches no file.**
  A job that wrote no go test report has no result to write.
  The action prints a warning that names the patterns, and stops before it asks for the token.

- **The run did not enter through `ci.yaml`.**
  Dispatch takes the results of a run whose token's `workflow_ref` is the repository's `.github/workflows/ci.yaml` at the run's `ref`.
  For a run of another workflow file that calls the job's file, the action prints a notice that names both, and stops before it builds anything, installs Bun or joins the tailnet.

- **The check run's commit holds no `.dispatch/spec`.**
  No check names the job, so the action prints the notice that says so and stops before it builds anything, installs Bun or joins the tailnet.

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
      "schedule": {"client_id": "<id>", "audience": "<audience>"}
    }
  }
  ```

  Each value is private, and the repository is public.
  So the action masks every string value of the object before it prints anything, part by part, since the runner masks only the secret as a whole.
  It also masks `url` with every trailing slash removed, since the dispatch client's failed-write error can print that form.
  Once a check names the job, it checks each field that the run's event needs, by name, and an error names the field and never its value.
  `audience` is Dispatch's resolved canonical URL, exactly as it is configured, or one of its `DISPATCH_SERVED_ORIGINS`.
  The canonical URL is `DISPATCH_SERVER_URL`, or the `dispatch.serverUrl` setting of the server's envoy.json file.
  `DISPATCH_FORMER_ORIGINS` never admits a token.

- `report`: the job's `go test -json` files, one or more paths or glob patterns, one a line.
  The action expands each pattern with bash's `nullglob`, in sorted order, and passes each regular file that a pattern matches to `ci-report` as its own `--report`.
  The legs of `ci.yaml`'s Bazel test jobs pass `${{ runner.temp }}/spec-report/*.jsonl`, one file for each Bazel label the leg's runs hold.
  A pattern that matches no file adds no report, and the action warns only when no pattern matches any file.

- `outcomes`: one line for each check, `<check id>=<step outcome>`, in place of `report`.
  Each outcome is classed by the one table of conclusions, `cievidence`'s `Conclusion.Class`: success gives pass, failure and an outcome GitHub does not document give fail, and cancelled and skipped give `could_not_run`.

The action takes `report` or `outcomes`, exactly one.

## How a job calls it

The step runs after the job's test steps, as the job's last step.
The job names its `go test -json` files in `report`, and the action reads each file a pattern matches and no other.
Which files hold the job's results is the concern of the steps that write them, the job's producers of `go test -json` events: where a producer keeps the results a build tool reused from its cache apart from those it executed, the job names both in `report`, since such a reuse counts as a run of its test at the commit.
The legs of `.github/workflows/ci.yaml`'s Bazel test jobs `test-arm64` and `test-x86_64` call it.
Their evidence steps (`.github/scripts/leg-evidence.sh`) write one spec report for each label the leg's runs hold, executed or reused, to `$RUNNER_TEMP/spec-report/`, and on a run that owes the daily pair, a pass the run from nothing disproved is reported as its failure:

```yaml
      - name: Report the results of this leg's spec checks
        if: ${{ !cancelled() }}
        continue-on-error: true
        timeout-minutes: 5
        uses: ./.github/actions/dispatch-results
        with:
          config: ${{ secrets.DISPATCH_RESULTS }}
          report: ${{ runner.temp }}/spec-report/*.jsonl
```

- `if: ${{ !cancelled() }}`, in the expression braces, since YAML reads a bare leading `!` as a tag.
  Under a step's default `if: success()`, a test that failed would skip the step, and none of the job's results would be written, its passes among them.

- `continue-on-error: true`, so a failed write never fails the job or blocks a merge, and the failed step still shows on the run.

- `timeout-minutes: 5`, the step's own bound ("The step's time bound", below).
  A job that reaches its own `timeout-minutes` fails whatever `continue-on-error` says, so without the step's bound a stalled step would fail the job.

- The job grants `id-token: write` beside `checks: read`, which covers the read of the check run, and takes `config` from the repository secret `DISPATCH_RESULTS`.
  A job of a workflow file that ci.yaml calls takes it as a secret the called file declares (`on.workflow_call.secrets.dispatch_results`, `required: false`), which the calling job passes by name, never as `secrets: inherit`.

- The job checks out this repository and installs a Go at least as new as the `go` line of `packages/envoy/go.mod` before the step, since the action builds `spec-check` and `ci-report` with `.github/scripts/build-envoy-command.sh`, in `packages/envoy` alone, with the job's module and build caches and `GOTOOLCHAIN=local`.
  A job that installs the Go of another module meets this while that module's `go` line is no older; an older Go fails the build by name.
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
Each leg's `timeout-minutes`, which `.github/scripts/ci-targets/targets.py` writes, takes the step's own minutes on top of the rest of the leg's limit (`RESULTS_JOBS`, `RESULTS_STEP_MINUTES`), still at most the 360 a hosted runner gives a job, so a leg near its limit is not cut while the step runs.
`.github/scripts/ci-route.test.sh` holds those jobs and minutes to the step in `ci.yaml`.

## Run go test without -v

A check of `.dispatch/spec` names only a job whose go test lines pass no `-v` and no `-test.v`, but the `-test.v=test2json` that `-json` passes itself.
`go test -json` runs the test binary with `-test.v=test2json`, which marks each line of go test's own, so the reader tells a line a test prints from go test's end of a test.
Under `-v`, the test binary runs with `-test.v=true`, and Go's own converter turns a line a test prints, such as `--- PASS: <name>`, into a `pass` event of that test.
So no reporter can tell that pass from a real one.
The doc of `packages/envoy/internal/dispatch/specgraph/gotest.go#ReadGoTestJSON` says the same, as the reader's stated limit.
A `bazel test` line is the same: rules_go's wrapper gives the test binary `-test.v=test2json` and then the line's test arguments, so a `--test_arg=-test.v` wins.
`TestTheResultsActionWritesTheChecksOfItsCheckRunsJob` (`packages/envoy/internal/dispatch/api`) refuses a check that a program runs, whose runner is `go` or `models`, whose job has no step of this action, or whose job's `run:` lines pass go test a `-v` or a `-test.v`, or pass a test binary one through `--test_arg`.
It does not read a flag that a script or `xargs` adds to a go test.
