# Which bun tests a CI job ran

Current `ci.yaml` runs Bun suites as Bazel targets, not native wrapper steps.
Find the suite's label, such as `//packages/pi-shared:bun_test`, in `ordinary/bep.json` across the run's `bazel-bep-*` artifacts (`bazel-bep-<job>-<leg>`).
The matching artifact holds the target's `ordinary/testlogs/<package>/<target>/test.xml`, `test.log` and `test.outputs/`, and the invocation's `ordinary/test-results.jsonl` execution records.
Use the test result's `test.log` URI to locate the directory rather than assuming a leg or configuration path.
[Which tests a CI job ran](which-tests-a-ci-job-ran.md) describes that evidence.

## Native wrapper records from before the graph-only cut

This section describes historical runs that used `.github/scripts/bun_test_run.py` and uploaded its records; no current `ci.yaml` job produces them.
The reader below still reads them.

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

- On a cancel or a step's `timeout-minutes` the runner signals the step's shell alone, so the wrapper and bun run on until the job ends.
  A step's timeout ends that step as failed, not the job as cancelled (`.github/scripts/ci-tools-proof.sh` reads such a step as `outcome=failure`), so the reader's line for a cancelled job does not see it.
  An upload before bun ends finds the run's marker with no exit status, which the first clause makes unknown;
  an upload after bun ended on its own reads the run whole, as its tests did run.

- What the record cannot see: a step that never started (an earlier step failed, or its `if:` was false) writes nothing, and nothing of it is printed.
  A file that did not load, a file or describe whose hook threw, or a crashed worker can leave tests out of the report.
  The run is unknown, and the log holds what bun printed.
  Rule 10 does not require the wrapper for forms its docstring lists as unread or for workflows outside `ci.yaml`'s run.
  Such a bun test keeps a record only if its step runs it under the wrapper anyway.

## Bazel legs and the reader

- A Bazel `bun_test` target (`bazel/bun/defs.bzl`) runs bun under `bazel/bun/runner.sh`, which adds bun's JUnit reporter with Bazel's `XML_OUTPUT_FILE` as its outfile, so the target's `test.xml` is bun's report.
  Each leg of a current `ci.yaml` test job uploads the artifact `bazel-bep-<job>-<leg>` (`.github/scripts/ci-leg.sh`, `.github/scripts/leg-evidence.sh`), with a directory for each Bazel run: `ordinary/` for the ordinary run and, on a run that owes the daily pair, `fresh/` for the run from nothing.
  A run's directory holds its Build Event Protocol file `bep.json`, its `test-results.jsonl` execution records, each target's testlogs directory under `testlogs/`, which holds its `test.xml` and `test.log`, and its Go ledger, whose `go-test-events/bazel/<job>-<leg>/targets.txt` lists the labels the run requests.
  Earlier runs uploaded each leg as the artifact `bazel-bep-<job>-<unit>-<leg>`, with `bep.json`, `targets.txt`, `test-results.jsonl` and `testlogs/` at its root.
  The artifact names no check run, and a later attempt that re-runs the leg replaces it, so it holds the last attempt that ran the leg.

- `.github/scripts/bun_test_reports.py <run id>`, which needs Python 3.12 or later, prints one JSON line per test of the run, from both kinds of artifact:
  its job and the attempt that ran it, its report, its file from the repository's root, its name with its describe blocks (`outer > inner > name`, as the console prints it), its status (pass, fail, skip, todo, unselected), bun's seconds and its line.
  Where a record is not whole it prints an `unknown` line and exits 1; its docstring lists every such line.
  A directory of a job's artifact that the reader cannot list gets an `unknown` line of its own under that job, since the runs it may hold are unknown.

- `--store DIR` keeps what the reader downloads, and `--store DIR --offline` reads only what `DIR` holds.
  A store the reader cannot make ends the read on one run-level `unknown` line that names it.
  A store it cannot list or, in a live read, write gets a run-level `unknown` line that names it, and the read goes on.
  A read that fails to see or record the store changes nothing it cannot account for.
  Where the store cannot be listed, the reader looks up each artifact name it knows on its own.
  It decides nothing from a lookup that failed: a known name whose lookup fails, in a store it can list or not, is refused on its `unknown` line, and keeps the record the store had for it while the run lists no other id for it.
  Otherwise the name gets a pending record, or an expired one where the run lists it as expired, which an offline read names as `unknown` too.
  Once a live read cannot publish the inventory, it writes nothing more to the store, and refuses each artifact it would have downloaded on that artifact's `unknown` line.
  A job list it cannot write gets a run-level `unknown` line of its own, and the read's downloads go on, since the inventory that records them was published.
  The store also keeps `artifacts.json`, a map of known artifact names to their ids and any download or unpack refusal.
  The reader publishes that inventory atomically on the store's filesystem.
  A live read publishes the inventory before the initial job list.
  If the first snapshot stops between these writes, an offline read has no usable job list and exits 1; after the job-list write, known pending artifacts remain `unknown`.
  Offline reads report a refused or missing known artifact as `unknown` and exit 1, even if another artifact holds every required file.
  A pending artifact, from a stopped read or from a read that could not look up its name, is `unknown` with `has not been unpacked`; a known artifact whose cached directory is absent is `unknown` with `is missing from the store`.
  Both live and offline reads refuse malformed or unreadable `artifacts.json` with a run-level `unknown` line and exit 1, rather than ignoring it.
  Successful cached files remain usable when the live artifact listing marks them expired or omits them.
  This includes stores without `artifacts.json` and successful inventory records with an unknown id.
  The exception is a copy that the first read to record it could not reach: that read records it as pending, and a later read refuses it once its artifact expires.
  A live read replaces a cached artifact when its known id changes: it first moves the old copy into the artifact's `.partial` directory, so the artifact's name holds the old copy whole or nothing, and a failed replacement never falls back to the old reports.
  What a stopped or failed replacement leaves in that `.partial` directory, the artifact's next download removes, or names on the artifact's `unknown` line.
  The download makes the `.partial` directory anew, and refuses one that is already there rather than unpack over it.
  A prior refusal, absent cached files, or an expired artifact that was never cached remains `unknown`.
  Stores without `artifacts.json` cannot recover the names of artifacts an older reader failed to save.

- The reader reads a Bazel leg run by run.
  It reads the artifact's root as a run where the artifact holds a `bep.json` or a `targets.txt` there, as the older layout does, or holds no run directory and is no empty part's leg, and it reads each of `ordinary/` and `fresh/` that the artifact holds.
  A leg's ordinary run holds the tests the leg took, so an artifact with `fresh/` and no `ordinary/` gets an `unknown` line, and its `fresh/` is still read.
  An artifact that holds `empty-part` and nothing else is the leg of a validated empty part, and the reader prints no row and no `unknown` line for it; any other entry beside `empty-part`, a directory included, makes its root a run, read as above.
  `.github/scripts/ci-leg.sh validate` writes that file, the selection manifest's SHA-256, where the selection gave the leg no target, and such a leg runs no test; a file `--require-file` names still needs its entries in another record.
  A run's build events are `bep.json` at the root or `<run>/bep.json`; the reader never reads the copy of them in the run's Go ledger.
  A run's targets file is `targets.txt` at the root, or `<run>/go-test-events/bazel/<job>-<leg>/targets.txt`, where `<job>-<leg>` is the artifact's name after `bazel-bep-`.
  For each run, the reader takes each `testResult` event of a `bun_test` target from its `bep.json`, and the `test.xml` that result names, which the leg keeps under `testlogs/` beside that `bep.json`.

- A `bun_test` target is one named `bun_test` or `bun_test_<lane>`, the names `defs.bzl` gives that macro's targets: the build events give a `bun_test` target without services, a harness and a job's steps target alike the kind `sh_test rule`, and hold none of the runner's arguments.
  A target of such a name whose configured tags in `bep.json` hold `bun-runner`, or whose kind is `service_test rule` or `timed_service_test rule`, is a `bun_test` target, whatever any file declares: `defs.bzl` gives that tag to every Bun test target but the public one of a `bun_test` with services, which it moves to that test's inner target, and that public test has one of those kinds.
  Any other target of such a name is no `bun_test` target, and the reader leaves it out, when its package's `BUILD.bazel`, or a `.bzl` file of the main repository that `BUILD.bazel` loads, gives that name, as a literal string, to a call of another function, and none of them gives it to a `bun_test` call.
  A package where any `bun_test` call of those files gives a name that is no literal string, such as a list comprehension's or a macro's that passes its own name on, has no such target, since that call can name any target.
  A `bun_test` call is a call of `bun_test`, or of a name a `load` of the same file binds to it (`load("//bazel/bun:defs.bzl", service_bun = "bun_test")`).
  `.github/scripts/BUILD.bazel` calls `ci_run_targets()` from `families/ci_run.bzl`, which gives `bun_test_reports_test` to a `harness_test`, and neither file calls `bun_test`, so the reader leaves that target out.
  The reader reads each file a `load` names by a label of the main repository (`:<file>` in the package, or `//<directory>:<file>` with or without a leading `@` or `@@`), but no file of another repository and no file that a loaded file loads in turn.
  A loaded file that the reader cannot look up, read or parse gives no name, and the package's other files still count, so a target that only that file declares stays `unknown`, on a line that names the file and why it was not read.
  Before looking for a BUILD file, the reader accepts only the empty root package or a canonical relative POSIX package: no leading slash, empty component, `.` or `..` component, backslash or NUL.
  A target with an invalid package label stays `unknown`, both during selective extraction and when reading an offline store; a BUILD file cannot hide it as a non-Bun target.
  The reader reads a `bun_test` result's `test.xml` with `.github/scripts/bun_test_record.py`'s `read_report`, as it reads a wrapper's report, so a nested test keeps its describe blocks in its name.
  A test's file is from the directory bun ran in: the `directory` of the target's `bun_test` call in its package's `BUILD.bazel`, else the package.
  The reader reads that call from the checkout it runs in, or from the one `--root DIR` names, so read a run from a checkout whose `BUILD.bazel` files hold the run's `bun_test` calls.

- The `report` of a Bazel test's line names the artifact and the target, such as `bazel-bep-contracts-contracts-1 //packages/contracts:bun_test`.
  For a run directory it names the run's directory too, such as `bazel-bep-test-x86_64-3/ordinary //packages/pi-legion:bun_test`.
  For a run directory, the line's job is the one job the artifact's name names: `bazel-bep-<job>-<leg>` is the artifact of the matrix job named `<job> (<leg>)`, so `bazel-bep-test-x86_64-3` names `test-x86_64 (3)`, and that job's start and end must hold the start of the run's Bazel command.
  For a run at the root, whose artifact's name ends with a unit and a leg, the line's job is the job of the run whose name begins with the job the artifact names and whose start and end hold the start of the run's Bazel command.
  Where the artifact's name begins with the callers of two jobs (a called workflow's job is named `<caller> / <job>`), it names the longer caller: `bazel-bep-test-fixtures-test-fixtures-1` names `test-fixtures`, not `test`.
  Where more than one job matches a run at the root (two jobs of one called workflow, or two legs of a matrix, that ran at once), the job list cannot say which ran the leg, and the artifact's name already names it.
  The reader then prints the tests with a null `job_id`, `job` set to the caller the jobs share, and no `unknown` line, since the record is whole.
  A run directory's artifact names one matrix job, so where more than one job matches it, the reader prints its tests with a null job and adds an `unknown` line.
  Where no job matches, it prints the tests with a null job and adds an `unknown` line, as for a wrapper's artifact named for no job.
  A result Bazel reused from its cache (`cachedLocally`, or `executionInfo.cachedRemotely`, in its `testResult` event) keeps the `test.xml` of an earlier run: none of its tests ran in this job.
  Each row read from it carries `"execution": "reused-local"` or `"reused-remote"`, as `test-results.jsonl` names it, and `--require-file` counts only rows without `execution`.

- A Bazel run's record is unknown when a `bun_test` result names no `test.xml` or one the artifact does not hold, or when its `test.xml` is not bun's report (Bazel writes a `test.xml` of its own for a target whose bun wrote none).
  It is also unknown when a `bazel test` holds no result for a `bun_test` target that the run's targets file or `bep.json` names, or when Bazel's status for the target is neither PASSED nor FLAKY and its report shows no failure that explains it.
  So is a target that `bep.json` names in a configuration, by the id of a `targetCompleted`, `testSummary` or `testResult` event or of one an event announces, with no result in that configuration, even where it has a result in another.
  A run that holds no `bep.json` is unknown too, except for a run that took no target, whose targets file is empty.
  So is one whose `bep.json` does not parse or has no `started` event, whatever its targets file holds; an event id, or an id an event announces, that holds more than one key does not parse.
  So is a result whose `test.xml` URI is no `file:///` URI or holds a percent escape, a `..` segment, a `?` or a `#`, since a reader that decodes, folds or cuts them, or takes what follows `file://` as a host, names another file.
  So is a `bep.json` with no `buildFinished` event (Bazel was stopped before its build ended) when the run holds no targets file to name the targets Bazel had not reached.
  An artifact that holds nothing at its root and no run directory is read as a root run with no `bep.json`, so it is unknown too, and so is a run directory or a `bep.json` that the reader cannot look up, and an artifact directory it cannot list, of which it cannot say whether it is an empty part's leg.
  Each gives an `unknown` line, which names the run's files from the artifact's root, and exit 1.

- `--require-file PATH`, which may be repeated, names a test file, from the repository's root, whose tests the caller needs (`--require-file packages/contracts/src/dispatch-tools.test.ts`).
  A named file that no record of the run holds an entry of gives an `unknown` line and exit 1, so a missing report, or a report without that file's entries, is never read as a pass.
  Without it, a read that prints no line exits 0, which shows nothing about a file it does not name.
  A store that holds no `bun-test-reports-*` or `bazel-bep-*` artifact, and whose `artifacts.json` names none, gives a run-level `unknown` line and exit 1, with or without `--require-file`, since a read of no artifact says nothing of which bun tests the run ran; an empty part's leg is an artifact read.

- A run's own tests can write into its artifact, so the reader treats it as untrusted input.
  It matches a `.t` only as a literal substring and refuses a report with more than 100 nested `<testsuite>` levels under clause 2.
  It refuses a compressed artifact above 64 MiB, whether GitHub lists that size or the downloaded zip exceeds it.
  Before extracting any member it refuses an archive with more than 10,000 zip members.
  It bounds the sum of extracted file sizes to 64 MiB per artifact.
  For a wrapper artifact this includes every member.
  For a Bazel artifact it first extracts the bounded `bep.json` and targets file of the root and of each run directory, and the `empty-part` of an archive that holds that member alone, then only the reports that the results of targets named `bun_test` or `bun_test_<lane>` name in each `bep.json`, found beside that `bep.json`, and any `<report>.t` pattern sidecars, using the report reader's testlogs-path and sidecar rules.
  An `empty-part` beside any other member, a directory included, stays packed, so a store never reads as the leg of an empty part that its archive was not.
  It chooses those reports by the target's name alone, never by a BUILD file under `--root`, so a store kept under one `--root` reads the same under another.
  The bound includes those metadata files, all selected reports and their pattern sidecars together.
  Unrelated Go logs, Go reports, the Go ledger's copy of a run's build events and other test outputs are neither extracted nor read.

- What a Bazel record cannot see: a leg whose job ended before its upload leaves no artifact, so the reader cannot see the leg at all.
  A Bazel result keeps no error count of bun's, so where another test of the target failed too, a file that did not load shows only as a required file with no entry.
