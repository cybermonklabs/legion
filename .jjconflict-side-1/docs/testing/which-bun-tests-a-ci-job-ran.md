# Which bun tests a CI job ran

Current `ci.yaml` runs Bun suites as Bazel targets, not native wrapper steps.
Find the suite's label, such as `//packages/pi-shared:bun_test`, in `ordinary/bep.json` across the run's `bazel-bep-*` artifacts (`bazel-bep-<job>-<leg>`).
The matching artifact holds the target's `ordinary/testlogs/<package>/<target>/test.xml`, `test.log` and `test.outputs/`, and the invocation's `ordinary/test-results.jsonl` execution records.
Use the test result's `test.log` URI to locate the directory rather than assuming a leg or configuration path.
[Which tests a CI job ran](which-tests-a-ci-job-ran.md) describes that evidence.

## Native wrapper records from before the graph-only cut

The rest of this page describes historical runs that used `.github/scripts/bun_test_run.py` and uploaded its records.
It does not describe evidence produced by current `ci.yaml` jobs.

- A native Bun step ran under `.github/scripts/bun_test_run.py`, such as `.github/scripts/bun_test_run.py scripts-dispatch bun test scripts/dispatch` or `.github/scripts/bun_test_run.py scripts-e2e-lib bun run test:e2e-lib` at the root.
  The wrapper adds bun's JUnit reporter (`--reporter=junit --reporter-outfile`) and writes the record of the run under `$RUNNER_TEMP/bun-test-reports/`, at the path of the working directory then the name it is given (`scripts-dispatch.xml` for a step at the root):
  the report, `<report>.run` before bun starts, `<report>.t` for a `-t` pattern, and `<report>.exit` once bun has ended, with bun's exit status and error count.
  At status 0 the count is zero, because bun 1.4.4 exits non-zero when its summary counts an error.
  At a non-zero status the count comes from bun's summary.
  A whole summary block sets it to the block's error count, or zero if the block has none.
  A walk back from a `Ran` line that finds a non-summary line leaves the count unchanged.
  If the walk reaches the start of the trimmed 64 KiB buffer, it sets the count to null even after an earlier whole block.
  The count starts at null, so it can also stay null if bun prints no whole block or the step's log reader stalls past `DRAIN_SECONDS` before the wrapper reaches it.
  When bun starts, the wrapper exits with bun's status, except that it exits 1 if bun exits 0 and its record breaks clause 1, 2 or 4 (below).
  For a plain run, the wrapper's verdict decides the step.
  For a run `.github/scripts/harness-pool.sh` starts, the step that queues it passes.
  The pool's wait step reports the wrapper's verdict and names the suite.
  The console is bun's, but for the `::error::` lines the wrapper adds when it refuses a run or fails one.

- `.github/scripts/bun_test_record.py` states the one rule that says when a run's record is whole, in five clauses:
  an exit status is there; a report bun 1.4.4 writes is there;
  bun counted no error outside a test (a file that does not load is one);
  no entry with no line is a failure (a hook that threw, a `--parallel` worker that crashed); and a non-zero exit comes with a failure the record shows.
  The reader prints an `unknown` line for each clause a run breaks, and for clause 4 one for each failed entry, and exits 1;
  the wrapper exits 1 when bun exited 0 and its run breaks one (bun 1.4.4 exits 0 and writes no report when it cannot write its outfile, and when a test calls `process.exit`).

- The wrapper refuses, before bun starts, a run whose record could not be whole.
  It checks `-t` and `--test-name-pattern` on the command line and in the script `bun run` runs, even when the pattern is attached to the flag (`-tpicked`, `-t=picked`, or `--test-name-pattern=picked`).
  It refuses a pattern with a regular expression's special characters or more than 1,000 characters.
  It also refuses a reporter of the command's or the script's own, a `bun run` from a directory with no `package.json`, a `bun run` that names no script, a `package.json` that does not parse, a script name that `package.json` does not have, and a script that is not one `bun test` command (for example, one with a line break).
  bun runs a script at its package's root and gives the reporter flags to the last command alone.
  For a chained `test` script, CI runs each test command under its own wrapper invocation.

- The job uploads that directory, its hidden files included, as the artifact `bun-test-reports-<job id>` in its step "Keep the bun test reports" (`.github/actions/bun-test-reports-upload`), under `if: always()`, after its last bun test step (after the pool's wait, for a run `harness-pool.sh` starts).
  The job id is the check run id in the job's URL.
  A re-run attempt gives the jobs it re-runs new ids and artifacts of their own;
  a job it does not re-run is listed again under a new id with no artifact, and the artifact keeps the id of the attempt that ran the job.
  The artifact is kept for the repository's retention, 90 days, and is public, as the log is.

- `.github/scripts/check-workflow-files.sh`'s rule 10 (`.github/scripts/bun_test_steps.py`) refuses a bare `bun test` or `bun run test…` in a form the rule reads.
  If a step uses `harness-pool.sh start` to start the wrapper, a later step must run `harness-pool.sh wait`.
  The job must use the upload action after its last bun test ends.
  The rule checks the first such step for the name, condition and check run id above, even if a correct upload step follows.
  It also checks the upload action's artifact name, path and hidden-files setting.

- bun writes a test that a `-t` pattern does not select as skipped, exactly as it writes a `test.skip`.
  So the reader calls a skipped test whose name the run's `<report>.t` does not find `unselected`:
  it did not run in that step, which says nothing about its code.

- `.github/scripts/bun_test_reports.py <run id>` prints one JSON line per test of the run:
  its job and the attempt that ran it, its file from the repository's root, its name with its describe blocks (`outer > inner > name`, as the console prints it), its status (pass, fail, skip, todo, unselected), bun's seconds and its line.
  Where a record is not whole it prints an `unknown` line and exits 1; its docstring lists every such line.
  `--store DIR` keeps what it downloads.

- On a cancel or a step's `timeout-minutes` the runner signals the step's shell alone, so the wrapper and bun run on until the job ends.
  A step's timeout ends that step as failed, not the job as cancelled (`.github/scripts/ci-tools-proof.sh` reads such a step as `outcome=failure`), so the reader's line for a cancelled job does not see it.
  An upload before bun ends finds the run's marker with no exit status, which the first clause makes unknown;
  an upload after bun ended on its own reads the run whole, as its tests did run.

- A run's own tests can write into its artifact, so the reader treats it as untrusted input.
  It matches a `.t` only as a literal substring and refuses a report with more than 100 nested `<testsuite>` levels under clause 2.
  It names an artifact above 64 MiB without downloading it if GitHub lists its size above that bound.
  It names an artifact without unpacking any member if its members unpack to more than 64 MiB or it holds more than 10,000 zip members.

- What the record cannot see: a step that never started (an earlier step failed, or its `if:` was false) writes nothing, and nothing of it is printed.
  A file that did not load, a file or describe whose hook threw, or a crashed worker can leave tests out of the report.
  The run is unknown, and the log holds what bun printed.
  Rule 10 does not require the wrapper for forms its docstring lists as unread or for workflows outside `ci.yaml`'s run.
  Such a bun test keeps a record only if its step runs it under the wrapper anyway.
