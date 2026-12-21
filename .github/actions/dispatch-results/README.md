# Dispatch results

This composite action writes a CI job's results to Dispatch, with the job's own GitHub Actions OIDC token.
It writes two kinds of result.
For the checks of `.dispatch/spec`, it writes one result for each check whose `test.job` is the job that the check run maps to (`checkrunjob.JobOf`).
For Bazel tests, it writes Bazel's own record of each reported test target and the pull request's selection snapshot.
Catching up a missing report requires another CI run; Dispatch does not pull these results from GitHub.
The legs of `ci.yaml`'s Bazel test jobs `test-arm64`, `test-x86_64` and `test-browser` run it as their last step, and `ci.yaml`'s `selection-report` job sends the snapshot.

This file uses semantic line breaks: one sentence per line, and a long sentence may break after a clause.
A blank line separates list items.
Add a new item next to the item it belongs with, never at the end of a list unless it belongs there, so two pull requests that add items or change different sentences do not conflict.
`bun scripts/semantic-line-breaks.ts .github/actions/dispatch-results/README.md` checks the layout, and `--write` fixes it.

## What it does

The action asks GitHub for a token of the job with GitHub's default audience, since it reads only the token's claims, and reads the job's check run.
It reads the workflow file at the token's `job_workflow_sha`, and where the check run's `head_sha` holds `.dispatch/spec`, the spec files there, then lists the checks of the job with `packages/envoy/cmd/spec-check`.
The workflow and check-run commit IDs can be 40 lowercase hexadecimal digits (SHA-1) or 64 (SHA-256).
Dispatch accepts a result only for that mapped job and that check run's `head_sha`.
It also holds the token to the project's default repository by the GitHub ids of the repository and its owner, the token's `repository_id` and `repository_owner_id`.
Dispatch records those ids when the default repository is set.
When a project has no recorded IDs, Dispatch's fill reads them through its GitHub App at boot and every 10 minutes, never at a job's write.
It checks them against the IDs in the project's stored pull requests and its latest visibility record.
Where one disagrees, as after another account registered the name, the fill records a refusal with its reason and no ids, and each write is refused with `DEFAULT_REPOSITORY_IDS_NOT_RECORDED`, as it is where Dispatch has no App; only a person's set of the default repository replaces that refusal.
Until the fill has read them, as while GitHub does not answer or refuses the App the repository (an App not installed there, or suspended), each write is refused with `REPOSITORY_IDS_UNREADABLE`, and the job's next write passes once the fill has: the fill repeats so that a GitHub failure at boot, or an App installed later, does not hold the writes until Dispatch restarts.
Once they are recorded, a repository another account registers under the same name writes nothing; a name Dispatch never recorded an id for is taken as GitHub names it at the fill.
With an App, a set of the same default repository while GitHub answers records the ids by hand, a project whose fill recorded none among them:

```sh
dispatch api --method PUT --path /api/v1/projects/<KEY>/default-repository --body '{"repo":"<owner>/<name>"}'
```

For a spec check, the action uses Bun to run the dispatch command.
When Bazel reports are also due, it reuses Bun if the version on `PATH` matches `.bun-version`; otherwise it runs `setup-bun`.
The workspace install disables lifecycle scripts because the dispatch command needs none of their output.
A token lives five minutes, and a job's calls can outlast it, so the action gives `ci-report` `config`'s `audience` in `DISPATCH_RESULTS_AUDIENCE`.
Before each call that the token it holds would not outlast by a call's bound and a margin, `ci-report` asks GitHub's token endpoint for a new token of that audience and writes `::add-mask::<token>` on its standard error before any call presents it, since the runner reads a workflow command on either stream, as it read the action's own mask of the first token.
Where that request fails, the check gets no call, its line has `stored` `false` and a `why` that names the token request, and a later check's call asks again.
If the Tailscale join fails, the action prints a notice naming that failure and still reports to the configured `url`, which the runner may already reach.
If spec planning, Bun setup, the workspace install or the spec reporter fails, the action still sends the Bazel reports and fails the step.
It prints one JSON line for each check, and an error annotation, with the check and the line's `why`, for each line whose `stored` is `false`: a write that Dispatch refused, one that failed, a call that printed no stored result, one not made because a new token could not be had, or one whose test two report files hold, whose names say which target, run, shard or attempt each holds.
Once it has masked and read the token, it prints one notice that names the run the token names: its `event_name`, `ref`, `base_ref`, `sha`, `workflow_ref`, `job_workflow_ref`, `job_workflow_sha` and `check_run_id`, and never the token.

It writes nothing, and succeeds, in these cases:

- **The event is not `pull_request`, `merge_group` or `schedule`, nor a `push` of the merge bot's staging branches (`refs/heads/automation/merge-bot/*`).**
  Dispatch takes results of these runs alone: a staging push tests the group the bot stages, as a merge group's run tests the queue's.
  The action prints a notice and stops before it reads `config`.

- **The pull request is a draft, comes from a fork, or targets a branch other than the repository's default branch.**
  The action stops before asking GitHub for a token.
  On a pull request into a different branch, the tested merge includes a base the default branch does not hold.

- **The runner gives the job no token.**
  A runner without `id-token: write` cannot report.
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
  The action prints a notice, and where it also has no Bazel invocation to report, stops before it checks `config`, installs Bun or joins the tailnet, whatever `config` holds.
  Where the check run's name maps to no job of its workflow file, as where two jobs of the file can make it, `spec-check` lists no check and says why, and the notice names that refusal rather than a job that no check names.

- **The job started no Bazel test and names no spec report.**
  A leg whose part held no test runs no Bazel, so its step names no invocation, and the action prints a notice and stops.

- **The selection job wrote no snapshot.**
  A draft or a run with no selection step sends nothing.
  A missing snapshot makes no claim about which targets were selected; a completed empty selection sends `reached: []`.

A snapshot that is missing because its download failed is not such a case.
`selection-report` gives the action its download step's outcome in the env `SELECTION_DOWNLOAD_OUTCOME`, and where that outcome is set and is not `success`, the action prints an error annotation that names the failed download, and fails the step.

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
      "push": {"client_id": "<id>", "audience": "<audience>"}
    }
  }
  ```

  `push` is the federated identity of the merge bot's staging push.
  A staging push whose config lacks it prints an error annotation, joins no tailnet, and still writes to `url`.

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

- `bazel-results`: the job's Bazel test invocation directories, one a line, with `unit`, normally the job's ID.
  Each holds the run's `bep.json`, `test-results.jsonl`, `testlogs/`, `configs.json` (the `--config` names the run declared) and, for its Go results, `go-cases.jsonl` and `cases/`, which `.github/scripts/ci-leg.sh` and `.github/scripts/leg-evidence.sh` write.
  `ci-report` sends each target's result, read from Bazel's build events: its status, whether Bazel ran it or reused it from its local or remote cache, its tags (`external` among them) and its test cases, as one or more batches to `POST /api/v2/projects/{key}/ci-targets`.
  A harness that runs several Go packages may write `test.outputs/go-test.jsonl`; the reporter uses the package and test name together so two packages cannot supply the same case.
  An invocation with no build events, or partial or contradictory ones, is reported as UNKNOWN and sends nothing: never a pass.
  A target with missing or unreadable case evidence is named as UNKNOWN.
  The reporter withholds that target only if every attempt and summary is `PASSED`; otherwise it sends the attempts and summaries without cases.
  A `FLAKY` target with unreadable cases is sent, and Dispatch can count its `FLAKY` summary as a target pass even without case results.
  A target Bazel never ran (an aborted result) is left out and named on standard error, and the run's summary line counts it.

- `bazel-results-check-run-unit`: directories that report under the job's check-run name instead of `unit`, one per line.
  Each directory must also appear in `bazel-results`.

- `bazel-selection`: a selection snapshot file, which `ci-report` sends unchanged to `POST /api/v2/projects/{key}/ci-selections` (below).

- `join-tailnet`: `'true'` (the default) joins with `tailscale/github-action`, which runs `tailscaled` under `sudo`.
  `userspace` is for a job in a container, which cannot start `tailscaled` as root: the report step runs `userspace.sh`, which downloads Tailscale's static build at the version the host join uses, held to its pinned SHA-256, and starts `tailscaled --tun=userspace-networking` as the job's own user. It joins with the same federated identity, and gives only `ci-report` and the dispatch command its local HTTP proxy. GitHub's token endpoint and API stay outside the proxy. It logs the ephemeral node out after the writes.
  The userspace proxy resolves only IP addresses, MagicDNS names and Tailscale Service names, never the tailnet's split-DNS zones, so for a `userspace` caller `config`'s `url` names Dispatch by its Tailscale Service name; a host that only split DNS answers fails each write at its lookup, and each failed write's error annotation names the lookup.
  A failed join is a notice, and the writes still go to `url`. `'false'` joins nothing.

The action takes `report` or `outcomes`, at most one, beside `bazel-results`; `bazel-selection` takes no other.
A step that passes `bazel-results` or `bazel-selection` sets `STEP_TIMEOUT_MINUTES` to its own `timeout-minutes`, from which `ci-report`'s total deadline is set, so a slow send ends with `ci-report`'s own line naming the deadline.
Where Dispatch does not serve a report's route yet, its router answers `404 NO_ROUTE`, and `ci-report` writes that report as `not_reported`, which fails nothing; any other refusal fails the step, which `continue-on-error` keeps from failing the job.

## The selection report

When the selection step runs on a ready pull request, `.github/scripts/ci-targets/targets.py` writes `selection-snapshot.json` into the `targets` job's `ci-targets` artifact.
It names the full test universe with tags, the tests the run selected (`reached`), and the rest (`not_selected`).
If the selection step selects no tests, it writes one snapshot with `reached: []` and every candidate in `not_selected`.
It names the run's base, the merge commit the run tested, the configuration every leg declares (`""`, `--config=ci` alone), and its producer, the `targets` job, by its own check run.
`ci.yaml`'s `selection-report` job, after `targets` in the same run and attempt, downloads it and sends it unchanged with `bazel-selection`.
`ci-ok` does not wait for that job: a report failure never blocks a merge.
`targets` references the remote cache's secrets, so it sends nothing itself: a job that also referenced `DISPATCH_RESULTS` would have GitHub mask its lines and skip its outputs.
Dispatch takes a snapshot only from the `selection-report` job, and only where the check run it names is the `targets` job of that same run and attempt, as GitHub records it.
A target the pull request did not select must be proved by the merge group's run, not by a result at the base.
A selected target whose job did not report has no result; a missing report is not a nonselection.

## How a job calls it

The step runs after the job's test steps, as the job's last step.
The job names its `go test -json` files in `report`, and the action reads each file a pattern matches and no other.
Which files hold the job's results is the concern of the steps that write them, the job's producers of `go test -json` events: where a producer keeps the results a build tool reused from its cache apart from those it executed, the job names both in `report`, since such a reuse counts as a run of its test at the commit.
The legs of `.github/workflows/ci.yaml`'s Bazel test jobs `test-arm64`, `test-x86_64` and `test-browser` call it.
Their evidence steps (`.github/scripts/leg-evidence.sh`) write one spec report for each label the leg's runs hold, executed or reused, to `$RUNNER_TEMP/spec-report/`, and on a run that owes the daily pair, a pass the run from nothing disproved is reported as its failure.
The host legs pass the directories of their Bazel invocations:

```yaml
      - name: Report the results of this leg's spec checks
        if: ${{ !cancelled() }}
        continue-on-error: true
        timeout-minutes: 5
        env:
          STEP_TIMEOUT_MINUTES: 5
        uses: ./.github/actions/dispatch-results
        with:
          config: ${{ secrets.DISPATCH_RESULTS }}
          report: ${{ runner.temp }}/spec-report/*.jsonl
          bazel-results: |
            ${{ steps.ordinary.outputs.invoked == 'true' && format('{0}/leg/ordinary', runner.temp) || '' }}
            ${{ steps.daily.outputs.invoked == 'true' && format('{0}/leg/fresh', runner.temp) || '' }}
            ${{ steps.docker-canary.outputs.invoked == 'true' && format('{0}/leg/docker-canary', runner.temp) || '' }}
            ${{ github.job == 'test-x86_64' && steps.prepare.outputs.smoke-image == 'true' && format('{0}/leg/smoke-image', runner.temp) || '' }}
            ${{ github.job == 'test-x86_64' && steps.prepare.outputs.held-port-image == 'true' && format('{0}/leg/held-port-image', runner.temp) || '' }}
          bazel-results-check-run-unit: ${{ steps.docker-canary.outputs.invoked == 'true' && format('{0}/leg/docker-canary', runner.temp) || '' }}
          unit: ${{ github.job }}
          use-bazel-build: 'true'
```

Several legs run the Docker canary, so each uses its check-run name to keep one leg's pass from hiding another leg's failure while allowing a rerun with the same name to replace that leg's previous result.

`test-browser`'s step passes no `report` and `join-tailnet: userspace`.

- `if: ${{ !cancelled() }}`, in the expression braces, since YAML reads a bare leading `!` as a tag.
  Under a step's default `if: success()`, a test that failed would skip the step, and none of the job's results would be written, its passes among them.

- `continue-on-error: true`, so a failed write never fails the job or blocks a merge, and the failed step still shows on the run.

- `timeout-minutes: 5`, the step's own bound ("The step's time bound", below).
  A job that reaches its own `timeout-minutes` fails whatever `continue-on-error` says, so without the step's bound a stalled step would fail the job.

- The job grants `id-token: write` to every step, not just the results step, and uses `checks: read` to read the check run.
  The results step takes `config` from the repository secret `DISPATCH_RESULTS`.
  A job of a workflow file that ci.yaml calls takes it as a secret the called file declares (`on.workflow_call.secrets.dispatch_results`, `required: false`), which the calling job passes by name, never as `secrets: inherit`.

- The job checks out this repository.
  The action uses the job's Go and caches by default; Bazel test legs can set `use-bazel-build` to build the reporting commands with Bazel instead.

## The step's time bound

A step with both spec and Bazel reports uses one clock, starting when `plan.sh` starts.
For a 5-minute step, the cumulative cutoffs are:

- **60 s:** spec preparation ends, including the Git fetch and `spec-check`.

- **150 s:** the frozen workspace install ends.

- **225 s:** spec reporting ends, after time for the shared tailnet join and write-token request.

- **285 s:** Bazel reporting ends.
  It has 60 s between the spec cutoff and its own deadline.

- **300 s:** GitHub's step ends, leaving the last 15 s for result lines and annotations.

These cutoffs bound the spec commands, not shared prerequisites such as building `ci-report`, joining the tailnet and requesting the write token, or GitHub's nested Bun setup if Bun was not installed.
An overrun ends the command and its children; a partial or malformed spec line cannot stop Bazel reporting.
On a spec-only step there is no inner spec cutoff.
Allow at least 5 minutes for setup, the join and one spec check's write, then up to 105 s for each further check (the reporter's 30 s token request and 75 s call bounds).
A failed results step does not fail the job when it has `continue-on-error: true`.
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
