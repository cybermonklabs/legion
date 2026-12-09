# Which bun tests a CI job ran

Every Bun test run of `ci.yaml`'s run is a `bun_test` target (`bazel/bun/defs.bzl`): a configuration of `.github/ci/configurations.json` requests it, and the shard, browser or lint job whose plan entry holds that configuration runs it.
The target runs `bazel/bun/runner.sh`, which runs the target's command (one `bun test`, or a `bun run` of a script that is one `bun test`) under `.github/scripts/bun_test_run.py`.
That wrapper appends `--reporter=junit --reporter-outfile=<report>` to the command, and where Bun exits non-zero it exits with Bun's status.
Where Bun exits 0, the wrapper reads the run under the rule of a whole record that `.github/scripts/bun_test_record.py` states, and exits 1 when the run breaks a clause of it (no report, a report that is not Bun's whole JUnit, or a failed entry of a hook or a worker), naming each clause in the target's `test.log`.
The runner exits with the wrapper's status, and copies the report Bun wrote to the target's `test.xml`.
Where that copy fails, the runner exits 1 if the wrapper exited 0, and otherwise keeps the wrapper's non-zero status.
A target with `tmpdir_left_empty` also exits 1 where the wrapper exited 0 and the run left a file in its `TMPDIR`.
So a `bun_test` target's `test.xml` is Bun's JUnit report, and the target passes only where Bun exited 0 and the rule reads the run as whole.
A `bun_script_test` (a typecheck, a build, a lint) runs under no wrapper and passes no reporter, and its `test.xml` is the one Bazel writes for a test that wrote none.

The job keeps each target's `test.log` and `test.xml` in its artifact `bazel-results-<job>-<attempt>`, whose `manifest.json` names, for each `TestResult`, the path of each report under a copied `testlogs/dNNNNNN/` directory (`which-tests-a-ci-job-ran.md` gives the layout).
A target whose inputs an earlier run passed is served from the remote cache, and its `test.xml` is then the report of the run that wrote the cache entry, not a run of this job.
`bazel-cache ran` prints each target's state with its configuration and invocation UUID, and each `TestResult`'s own state with its run, shard and attempt: `failed`, `ran`, `partial`, `served` (remote), `disk`, `local`, `action-free` or `missing`.
The [test evidence notes](which-tests-a-ci-job-ran.md) give the identity and comparison rules.
To list one job's targets with what happened to each, and the `test.xml` of each run, shard and attempt of a target, from the repository root:

```sh
gh run download <run id> -R cybermonklabs/legion -n bazel-results-<job>-<attempt> -D <directory>
go run ./tools/bazelci/cmd/bazel-cache ran <directory>
jq -r '.results[] | .result as $r | .reports[] | select(.reference.name == "test.xml") | [$r.label, $r.run, $r.shard, $r.attempt, .path] | @tsv' <directory>/<invocation>/manifest.json
```

Bun's report has the root `<testsuites name="bun test">`, a `<testsuite>` for each test file and one inside it for each describe block, and a `<testcase>` for each test, with its `file`, its `line` and its seconds (`time`).
A test's status is read off its `<testcase>`:

- a `<failure>` or an `<error>` child: it failed;

- a `<skipped message="TODO">` child: it is a todo;

- another `<skipped>` child: it was skipped, or a `-t` pattern did not select it, since Bun writes both alike: the target's `bun_args` in its `BUILD.bazel` say whether the run had a pattern;

- none of those: it passed.

A `<testcase>` with no `line` is no test: `(unnamed)` is a `beforeAll` or `afterAll` hook, and `(worker crashed)` is a `--parallel` worker.
Where such an entry failed, the tests of its describe block or file that did not run are not in the report.

A test that is not in the report is unknown, never a pass.
A file that did not load, a hook that threw or a worker that crashed can leave tests out of the report.
Such a run fails the target: Bun 1.4.4 exits non-zero when its summary counts an error, and where a hook's or a worker's entry failed in a run Bun exited 0, the wrapper exits 1 under clause 4.
A `test.xml` whose root is not `<testsuites name="bun test">` is Bazel's own, written where Bun wrote no report, and every test of that run is unknown.
Bun 1.4.4 exits 0 with no report when a test calls `process.exit` and when it cannot write its outfile.
The wrapper then exits 1 under clause 2, so the target fails, and its `test.xml` is Bazel's own.

A target the run did not request (a held-back suite on an ordinary pull request), or whose group had not started when its job ended, has no `TestResult` in the manifest, and nothing of it is listed.

A target's own tests can write its `test.xml` and anything under its `test.outputs/`, so a report in the artifact is what the run left, and no proof of what Bun saw.
The artifact is kept 90 days and is public, as the log is.

Runs from before `ci.yaml` ran its Bun tests as Bazel targets ran each under the same wrapper in a job's step, and uploaded the record the wrapper wrote as `bun-test-reports-<job id>`.
A `bun_test` target uploads no such artifact: the runner keeps the record in the target's own temporary directory, and gives Bazel the report alone.
`.github/scripts/bun_test_reports.py <run id>` still reads those artifacts, under the same rule.
Rule 10 of `.github/scripts/check-workflow-files.sh` (`.github/scripts/bun_test_steps.py`) still holds any step of `ci.yaml`'s run that runs `bun test` to that wrapper and its upload action, and no step of `ci.yaml` runs one now.
