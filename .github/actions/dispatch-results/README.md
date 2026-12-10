# Dispatch results

This composite action reports spec-file checks, Bazel target observations and complete target-selection snapshots to Dispatch.
The job presents its own GitHub Actions OIDC token in every mode.
In spec-check mode it writes one result per check whose `test.job` maps to the job's check run (`checkrunjob.JobOf`, R5 of the spec).
The Go test jobs use this mode except `formal-models-legs`, `envoy-go-race-forced-order` and `step-models-chain`, which have no spec-results step.
The latter runs with `-test.v`, under which a test can print a line that reads as its own pass.
Target mode reads the invocation's own evidence instead of spec files; selection mode reads the selector's complete snapshots.

This file uses semantic line breaks: one sentence per line, and a long sentence may break after a clause.
A blank line separates list items.
Add a new item next to the item it belongs with, never at the end of a list unless it belongs there, so two pull requests that add items or change different sentences do not conflict.
`bun scripts/semantic-line-breaks.ts .github/actions/dispatch-results/README.md` checks the layout, and `--write` fixes it.

## What it does

The action asks GitHub for the job's token and reads the job's check run.
It reads the workflow file at the token's `job_workflow_sha`; spec-check mode also reads spec files at the check run's `head_sha` and lists the job's checks with `packages/envoy/cmd/spec-check`.
On `pull_request_review`, it reads the workflow file the run entered through too, `large-pr-lanes.yaml`, at the token's `workflow_sha`, and hands it to `spec-check` and `ci-report` as `--caller-workflow`, since that run's check runs are named `approval / <ci.yaml's job> / <called file's job>`.
Then it installs Bun and the workspace, tries to join the tailnet, and runs `packages/envoy/cmd/ci-report` to send each check result or Bazel report through the dispatch command.
If the Tailscale join fails, the action prints a notice naming that failure and still reports to the configured `url`, which the runner may already reach.
It prints one JSON line per spec check or Bazel report, and an error annotation for each refused or failed write.
Spec-check lines are kept in `$RUNNER_TEMP/dispatch-results.jsonl`, target lines in the invocation's `dispatch-results.jsonl`, and selection lines in `$RUNNER_TEMP/dispatch-selection-results.jsonl`.
A target report runs after `.github/actions/bazel-test` has uploaded the invocation's evidence, so that upload holds no `dispatch-results.jsonl`: the report step's log holds its lines.
Once it has masked and read the token, it prints one notice that names the run the token names: its `event_name`, `ref`, `base_ref`, `sha`, `workflow_ref`, `job_workflow_ref`, `job_workflow_sha` and `check_run_id`, and never the token.

The same action and `ci-report` reporter take `bazel-results` for one captured Bazel invocation's target records, or `bazel-selection` for complete selection snapshots, one per declared configuration set.
Target/selection mode admits `ci.yaml` on `pull_request`, `merge_group` and `schedule`, and `large-pr-lanes.yaml` on `pull_request_review`.
An unadmitted producer prints its event and workflow and sends nothing.
Selection reports come only from the `selection-report` relay in ci.yaml, never from `changes` itself.
`changes` references no secret, captures and uploads `bazel-selection`, and the relay downloads that exact upload by artifact ID and sends its `selection.json` unchanged.
Each snapshot names the producing check run in `producer.check_run_id`, beside the producer's own words for its job, run and attempt.
Dispatch reads GitHub's job record for that check run and requires `changes` of the relay's verified run and attempt at its check-run head.
The answer's `check_run_url` must name the requested check run; addressing a job by its check-run id relies on an equality GitHub does not document, so a mismatch refuses with no fallback.
The job name is mapped from GitHub's record through the workflow file, never taken from the snapshot's words.
Reports from another job, including `changes`, or snapshots of another run, attempt, head or job are refused and store nothing.
The `<caller> / selection-report` and `<caller> / changes` names of large-pr-lanes.yaml's call follow the same checks.
The reporter calls `POST /api/v1/projects/{key}/ci-targets` or `POST /api/v1/projects/{key}/ci-selections` through the authenticated result transport.
Only that POST's own router refusal, `404 NOT_FOUND` with `no route for …`, continues as a compatibility skip.
Its notice names the method, actual route with the real project key and status, but not the server's private URL.
It marks the outcome `not_reported`, counts no stored report and sends no route-index probe.
Resource 404s, authentication refusals, proxy refusals and lost answers still fail the step.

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

- **The spec-check `report` matches no file.**
  A job that wrote no Go test report has no spec-check result to write.
  The action prints a warning that names the patterns, and stops before it asks for the token.

- **No spec check names the job, in spec-check mode.**
  The action prints a notice and stops before it installs Bun or joins the tailnet.

A missing or empty field of `config` fails the step with an error that names the field, and writes nothing.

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
  Then it checks each field that the run's event needs, by name, and an error names the field and never its value.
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
  Success gives pass, failure gives fail, and any other outcome gives `could_not_run`.

- `bazel-results`: one captured invocation directory with the build-event file `bep.json`, the per-result record `test-results.jsonl`, declared-flag metadata `configs.json` and referenced test logs.
  Go results also need `go-cases.jsonl` and the associated streams in `cases/`.
  The association retains the complete Bazel result identity.
  Each case stream has a bounded SHA-256 basename derived from that identity and the invocation, not a truncated label or configuration ID.
  `unit` names its CI unit and is required in this mode.
  The calling step also sets `STEP_TIMEOUT_MINUTES` to its own `timeout-minutes`, which `.github/scripts/check-workflow-files.sh` holds equal to it: that bound covers the whole step, the Go install, the reporter's build, Bun's install, the tailnet join and the writes.
  The action gives `ci-report` a total deadline (`--deadline`) that many minutes after its first step, less 15 seconds, so a slow send ends with `ci-report`'s own line naming the deadline, and never with the runner's cut alone.
  A report the deadline left unsent fails by name, and a write it cut is an unknown outcome, never a stored report.

- `bazel-selection`: the path to a JSON file containing the selector's complete snapshot array, one per declared configuration set, in place of the other input modes.
  Each snapshot names its `universe`, `reached` and `not_selected` targets as arrays, and an empty set is an empty array (`[]`).
  The reporter and Dispatch refuse a snapshot that leaves one of the three out or sends it as `null`, and Dispatch stores nothing of it: a missing complement is no evidence that a target went unselected.
  `producer.check_run_id` names the `changes` job that captured the snapshot; `producer.job`, `producer.run_id` and `producer.run_attempt` record that job's own words for artifact readers, not authority for Dispatch.
  A snapshot without a producer check run is refused.

The action takes exactly one of `report`, `outcomes`, `bazel-results` and `bazel-selection`.

## How a job calls it

For spec checks, the reporting step runs after the job's tests, just before its final ci-ok report.
For Bazel targets, each step that runs a test leg, `.github/actions/bazel-test` or `.github/scripts/bazel-test-direct.sh`, has an `id` and hands its job `invoked`, set once Bazel starts, and `results`, the invocation's directory.
The job reports each such step in a step of its own, after the job's evidence uploads and before its spec-check results step and its ci-ok report, so the report spends none of the test step's limit and a slow report delays no upload:

```yaml
      - name: Report the <unit> unit's target observations
        if: ${{ !cancelled() && steps.<id>.outputs.invoked == 'true' }}
        continue-on-error: true
        timeout-minutes: <whole-step bound>
        env:
          STEP_TIMEOUT_MINUTES: <whole-step bound>
        uses: ./.github/actions/dispatch-results
        with:
          config: ${{ secrets.dispatch_results }}
          bazel-results: ${{ steps.<id>.outputs.results }}
          unit: <unit>
```

A producer that never started Bazel, a skipped one among them, reports nothing; one whose tests failed still reports its actual Bazel results.
A build step and a `list-only` step run no test and have no report.
`TestEveryBazelTestInvocationReportsTargets` in `packages/envoy/cmd/ci-report` holds each test step to exactly one such report.
Producers whose `if:` conditions never both hold may share one report, whose `bazel-results` fails by name where two of them produced results; .github/ci-notes/dispatch-browser.md#report-steps gives that form.
The whole-step bound follows the budget rule of `.github/ci-notes/dispatch-browser.md`, from hosted measurements of the report step; .github/ci-notes/ci.md#why-each-bazel-test-leg-reports-its-targets-in-a-step-of-its-own says which bound stands until those measurements exist.

The shared `.github/scripts/bazel-target-capture.sh` helper converts each Go result's own `test.log` to `go test -json` events for both Bazel entry paths, whether or not the job keeps a CPU record.
A result Bazel executed in this job goes to `$RUNNER_TEMP/go-test-events/`, the execution stream that the job's upload, the CPU record and the coverage list read.
A result Bazel reused from its cache goes to `$RUNNER_TEMP/go-test-reused/`, which only this step reads, since a build tool's reuse of an unchanged run counts as a run of its test at the commit.
Each result goes to only one directory, so no run is in both streams.
The results step reads both.
Where the job uploads the execution stream, the results step runs after the upload:

```yaml
      - name: Report the results of this job's spec checks
        if: ${{ !cancelled() }}
        continue-on-error: true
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

- The called workflow declares `on.workflow_call.secrets.dispatch_results`, with `required: false`.
  The calling job of `.github/workflows/ci.yaml` passes `secrets: { dispatch_results: ${{ secrets.DISPATCH_RESULTS }} }`, never `secrets: inherit`, and grants `id-token: write` beside `checks: write`, which covers the read of the check run.

- A called workflow gets a secret only from its direct caller, so `ci.yaml` declares `on.workflow_call.secrets.DISPATCH_RESULTS`, with `required: false`, and the job of `.github/workflows/large-pr-lanes.yaml` that calls `ci.yaml` at a large pull request's approval, `.github/workflows/large-pr-lanes.yaml#approval`, passes it `secrets: { DISPATCH_RESULTS: ${{ secrets.DISPATCH_RESULTS }} }` and no other secret.
  The pull request's own `pull_request` run gets that secret already, so its approval run gives the pull request's code nothing new, and a fork's review run gets no secret from GitHub.

- The job checks out this repository.
  Spec-check modes need the Go that `packages/envoy/go.mod` names to build `spec-check`; Bazel modes install Go in the action.
  Both build `ci-report`, install Bun and the workspace, and try the tailnet only after planning admits a report.

## Run go test without -v

A check of `.dispatch/spec` names only a job whose go test lines pass no `-v` and no `-test.v`, but the `-test.v=test2json` that `-json` passes itself.
`go test -json` runs the test binary with `-test.v=test2json`, which marks each line of go test's own, so the reader tells a line a test prints from go test's end of a test.
Under `-v`, the test binary runs with `-test.v=true`, and Go's own converter turns a line a test prints, such as `--- PASS: <name>`, into a `pass` event of that test.
So no reporter can tell that pass from a real one.
The doc of `packages/envoy/internal/dispatch/specgraph/gotest.go#ReadGoTestJSON` says the same, as the reader's stated limit.
Some Go test jobs run a step with `-v` today, no check names such a job, and no rule refuses one, so whoever adds a check reads the job's go test lines first.
