# Dispatch results

This composite action writes a CI job's results of the checks of `.dispatch/spec` to Dispatch.
It is the one action that does so.
It writes one result for each check whose `test.job` is the job that the job's check run maps to (`checkrunjob.JobOf`, R5 of the spec), with the job's own GitHub Actions OIDC token.
Each Go test job of `ci.yaml` runs it near its end, except the two jobs below.
`envoy-go-race-forced-order` runs harness targets that run Go tests themselves, rather than Go test targets, and has no results step.
`step-models-chain` has no results step: its test runs with `-test.v`, under which a test can print a line that reads as its own pass.
The model jobs (`model-fixture`, `model-airlock`, `model-merge-window` and `formal-models-deep`) in `.github/workflows/ci-job-models.yaml` run it too, with `outcomes` in place of `report`.

This file uses semantic line breaks: one sentence per line, and a long sentence may break after a clause.
A blank line separates list items.
Add a new item next to the item it belongs with, never at the end of a list unless it belongs there, so two pull requests that add items or change different sentences do not conflict.
`bun scripts/semantic-line-breaks.ts .github/actions/dispatch-results/README.md` checks the layout, and `--write` fixes it.

## What it does

The action asks GitHub for the job's token and reads the job's check run.
It reads the workflow file at the token's `job_workflow_sha` and the spec files at the check run's `head_sha`, then lists the checks of the job with `packages/envoy/cmd/spec-check`.
On `pull_request_review`, it reads the workflow file the run entered through too, `large-pr-lanes.yaml`, at the token's `workflow_sha`, and hands it to `spec-check` and `ci-report` as `--caller-workflow`, since that run's check runs are named `approval / <ci.yaml's job> / <called file's job>`.
Then it installs Bun and the workspace, tries to join the tailnet, and runs `packages/envoy/cmd/ci-report`, which writes one result for each check through the dispatch command.
If the Tailscale join fails, the action prints a notice naming that failure and still reports to the configured `url`, which the runner may already reach.
It prints one JSON line for each check, and an error annotation for each write that Dispatch refused or that failed.
Once it has masked and read the token, it prints one notice that names the run the token names: its `event_name`, `ref`, `base_ref`, `sha`, `workflow_ref`, `job_workflow_ref`, `job_workflow_sha` and `check_run_id`, and never the token.
The standalone deep workflow can instead pass retained manager-API Job records through `job-results`.
That path reports the Job's checked commit, which may precede the reporting run's head.
The server permits it only on the repository's default branch and after GitHub proves ancestry.

It writes nothing, and succeeds, in these cases:

- **The event is not `pull_request`, `merge_group`, `schedule` or `pull_request_review`, outside the narrow deep Job-record path.**
  Ordinary CI still takes results of those runs alone.
  A `workflow_dispatch` result requires retained Job records from the standalone deep workflow.
  An ordinary unsupported event stops before the action reads `config`.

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

- **No check names the job.**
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
      "pull_request_review": {"client_id": "<id>", "audience": "<audience>"},
      "workflow_dispatch": {"client_id": "<deep-dispatch id>", "audience": "<deep-dispatch audience>"}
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
  The `workflow_dispatch` entry is required only for a manually dispatched deep report.
  The action names a missing event-specific field and never substitutes another event's credentials.
  Its configured federated identity must admit the standalone deep workflow on the default branch.

- `report`: the job's `go test -json` files, one or more paths or glob patterns, one a line.
  The action expands each pattern with bash's `nullglob`, in sorted order, and passes each regular file that a pattern matches to `ci-report` as its own `--report`.
  A Go test job passes `${{ runner.temp }}/go-test-events/*.jsonl`; the subdirectories `cpu/` and `pg/` there hold no test events, and the pattern does not reach them.

- `outcomes`: one line for each check, `<check id>=<step outcome>`, in place of `report`.
  Success gives pass, failure gives fail, and any other outcome gives `could_not_run`.

Ordinary CI passes `report` or `outcomes`, exactly one.

### Deep Job results

`job-results` names a JSON file produced by the native deep submitter.
It is a source of its own, so `report` and `outcomes` stay empty.
Each array entry contains `Job`, the retained non-private manager-API record, and `Outcome`, its durable row result.
The action reads the checked SHA only from `Job.metadata.annotations["formal-model/commit"]`.
The Job's actual name and UID remain in that record.
Its commit, row and model identity must agree with `Outcome`, including the worker's actual `CheckedHead`.
Neither a free commit input nor the reporting checkout's HEAD supplies the subject.

The submitter retains the record through the repository's standard Actions artifact mechanism before retiring the Job.
It verifies the selected artifact's repository, workflow path, event and owning run through GitHub's API.
The run's `head_branch` is a short name, so its commit must also compare as behind or identical to the default branch.
The download names that exact artifact ID and run, not an artifact-name glob.
The newest authorized snapshot fails on corruption, expiry or an unreadable record.
There is no older or empty fallback.
Only the Job's minimal name/UID, creation time, commit/row/model association, typed outcomes and Dispatch acknowledgements enter the archive.
Private Job configuration, bucket, account, namespace, environment and logs do not.

In this path each line of `$RUNNER_TEMP/dispatch-results.jsonl` also names `commit`, its batch's checked commit.
The deep workflow records a check as acknowledged only from such a line with exit 0 and a stored result ID.
It reports only records and checks that are not yet acknowledged.

The action reads each checked commit's spec files and uses the authenticated reporting job's workflow to bind its checks.
Dispatch independently authorizes cross-commit writes only from `.github/workflows/formal-models-deep-jobs.yaml` on the default branch.
The checked SHA must be an ancestor of that run's authenticated SHA.
Ordinary CI retains its existing commit and workflow restrictions.
Stored subjects name the checked commit, while the existing attestation run fields name the reporting run.
The response shape and broker result-token route remain unchanged.

This path requires the updated Dispatch server and the configured identity for its actual event.
No live publication or deployment result is implied by the action's presence.

## How a job calls it

The step runs after the job's test steps, as the step just before its `Report ci-ok when this job decides a merge-group run` step, which stays the job's last step.
`.github/actions/bazel-test` converts each Go test target's `test.log` to `go test -json` events in `$RUNNER_TEMP/go-test-events/` on every leg that runs tests, whether or not the job keeps a CPU record.
Where the job uploads those files, the results step runs after the upload:

```yaml
      - name: Report the results of this job's spec checks
        if: ${{ !cancelled() }}
        continue-on-error: true
        uses: ./.github/actions/dispatch-results
        with:
          config: ${{ secrets.dispatch_results }}
          report: ${{ runner.temp }}/go-test-events/*.jsonl
```

- `if: ${{ !cancelled() }}`, in the expression braces, since YAML reads a bare leading `!` as a tag.
  Under a step's default `if: success()`, a test that failed would skip the step, and none of the job's results would be written, its passes among them.

- `continue-on-error: true`, so a failed write never fails the job or blocks a merge, and the failed step still shows on the run.

- The called workflow declares `on.workflow_call.secrets.dispatch_results`, with `required: false`.
  The calling job of `.github/workflows/ci.yaml` passes `secrets: { dispatch_results: ${{ secrets.DISPATCH_RESULTS }} }`, never `secrets: inherit`, and grants `id-token: write` beside `checks: write`, which covers the read of the check run.

- A called workflow gets a secret only from its direct caller, so `ci.yaml` declares `on.workflow_call.secrets.DISPATCH_RESULTS`, with `required: false`, and the job of `.github/workflows/large-pr-lanes.yaml` that calls `ci.yaml` at a large pull request's approval, `.github/workflows/large-pr-lanes.yaml#approval`, passes it `secrets: { DISPATCH_RESULTS: ${{ secrets.DISPATCH_RESULTS }} }` and no other secret.
  The pull request's own `pull_request` run gets that secret already, so its approval run gives the pull request's code nothing new, and a fork's review run gets no secret from GitHub.

- The job checks out this repository and installs the Go that `packages/envoy/go.mod` names before the step, since the action builds `spec-check` and `ci-report`.
  The action installs Bun itself, and only when a check names the job.

## Run go test without -v

A check of `.dispatch/spec` names only a job whose go test lines pass no `-v` and no `-test.v`, but the `-test.v=test2json` that `-json` passes itself.
`go test -json` runs the test binary with `-test.v=test2json`, which marks each line of go test's own, so the reader tells a line a test prints from go test's end of a test.
Under `-v`, the test binary runs with `-test.v=true`, and Go's own converter turns a line a test prints, such as `--- PASS: <name>`, into a `pass` event of that test.
So no reporter can tell that pass from a real one.
The doc of `packages/envoy/internal/dispatch/specgraph/gotest.go#ReadGoTestJSON` says the same, as the reader's stated limit.
Some Go test jobs run a step with `-v` today, no check names such a job, and no rule refuses one, so whoever adds a check reads the job's go test lines first.
