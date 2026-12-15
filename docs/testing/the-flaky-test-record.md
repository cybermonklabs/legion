# The flaky-test record

The flaky-test record is a public file that says, for `main`, which tests failed at `main`'s inputs, and its evidence says which tests failed and passed with the same inputs.
The merge bot's goal check holds each failure a landing adds against the record's failures on `main`.
The record permits no retry yet: a confirmation permits one only once a record names its owner and its issue, and no part of the record does so yet.

## The input key

A test's input key is `execlog.(*Log).InputKey` of its own `TestRunner` spawn in the compact execution log: its arguments, environment, platform and inputs (`tools/bazelci/execlog`).
`tools/bazelci/results` reads one invocation's build events and compact log (`bep.ReadNative`) into one row for each `TestResult`.
It matches a result to its spawns by the label, the output directory the build events name for the result's configuration, the shard and the run, never by a spawn's place in the log.
The attempts of one shard share their inputs, so all of them are candidates, and a row holds a key only when every candidate gives the same one.
A result with no candidate, or whose candidates disagree, holds the key `unknown` and the reason.
A result Bazel's local action cache served logs no spawn and holds no key.
The daily reading calls this one function; a producer of the failed-target keys the merge bot holds against the record must call it too, so that a failure and the record carry keys of one encoding.
No such producer exists yet.
The native verdict (`tools/bazelci/cmd/bazel-cache`) reads test results its own way, and needs no key.

## The evidence attempt

`.github/ci/configurations.json` names, in `evidence_attempt`, the flags `--nocache_test_results` and `--noremote_upload_local_results`, and no other: any other flag could change a key, and the catalog's check refuses it.
It names, in `except`, the Playwright suites, which take no attempt: a whole-target confirmation confirms no browser case, and their step limits leave no time for a second run.
The planner (`tools/bazelci/cmd/bazel-shards`) gives them to each other Bazel test group of these runs alone:

- a merge-group run;

- a dispatch of a branch under `force-march/` (the merge train) or `automation/merge-bot/` (the merge bot's staging);

- a dispatch whose `merge-bot-staging` input is true, once `ci.yaml` declares that input;

- the flake drill's dispatch (below).

After such a group's invocation fails tests, `bazel-shards run` runs those test targets once more, in a second invocation with the group's own flags and those two (`tools/bazelci/cmd/bazel-shards/evidence.go`).
The flags change no argument, environment or input of a test's spawn, so the second invocation's spawns have the first invocation's keys, and a pass there at a failure's key shows the test flaky at that key.
They keep every result of the second invocation out of every cache: no later run is served a pass of a test that failed at its key.
The first invocation's results are cached as in any other run; Bazel uploads no failed action.
The native verdict is the first invocation's: a failed test fails the group and the run, whatever the second invocation does.
The second invocation writes into the leg's `evidence/` directory, which the leg's `bazel-bep-*` artifact holds; before it starts, the first invocation's test logs of each test it runs again are kept in the leg's `testlogs/`, and after it ends, its own in `evidence/testlogs/`.
A pull request's run and the daily run take no evidence attempt.
The attempt lengthens a failing group by the time its failed tests take once more, and starts only where that time, as the first invocation measured it, fits before the end of the `bazel-test` step's own limit less two minutes, counted from the start of `bazel-shards run`; otherwise the leg's log says why it did not start.
The time the job spent before `bazel-shards run` started is not subtracted, so the bound is an estimate, which the measured time and the two minutes mostly absorb.

## The daily reading

`.github/workflows/ci-test-daily.yaml` runs at 06:17 and 18:17 UTC with its own read-only `GITHUB_TOKEN`, and reads up to the start of that hour.
Two readings a day keep each one's API calls under 80% of the headroom above the budget's floor: one reading of the whole of 2026-12-14 took 9,232 calls of 10,000.

Each reading continues the last one on `main` (`collect --continue`): it lists the runs of `ci.yaml` created since that reading's end, and the runs it left pending, and reads, from their `bazel-bep-*` artifacts:

- every artifact of each run whose head commit is on `main`, or whose tested tree is the tree of a commit on `main` (a train or staging run whose tested tree landed);

- of every other run that did not succeed, the artifacts each failed job can have uploaded.

A `bazel-bep-*` artifact is named for its job's caller, unit and leg, and a job's name gives only its caller, whose prefix can also start another caller's names (`dispatch-browser-` and `dispatch-browser-pr-`).
So a failed job's artifacts are those its caller's prefix names that were created while the job ran, give or take a minute; a job with no recorded time keeps every artifact its prefix names.
A job named for its leg, `(leg N)`, keeps only leg N's artifacts: the catalog's check (`tools/bazelci/configurations`) refuses a job named `(leg ${{ matrix.leg }})` whose bazel-test steps pass another leg, and a job named for a leg in any other form.
The failed jobs are those of every attempt of the run, each with its own time: a re-run job that failed before its upload, in setup say, leaves the earlier attempt's artifact in place, created while the earlier attempt's job ran.
Every rule reads more, never less.
A failed job with no artifact ran no Bazel test invocation, such as `ci-ok` or a lint, and holds no result to read.

A run of a pull request tests the merge of its head into its base, which GitHub checks out, not its head: collect learns that merge commit from the commit the run's reusable workflows were called at, holds the run's invocations to it, and reads its tree alone to say whether the run tested a tree of `main` and so is read whole.
A pull-request run whose jobs all passed is read not at all, which spares one call for each, and contributes no witness either way.
It reads no run of a fork.
An artifact's invocation is the leg's, at the archive's root, or a directory with an `invocation.json` of its own, such as `evidence/`, which `bazel-shards run` writes before Bazel starts; each needs `bep.json` and the compact log.
One Bazel did not finish (no build events, no compact log, a log cut short or one that names no invocation) can never be read, since the run it belongs to has concluded and its artifact is final: it is named in the rows' `skipped` list where its run was cancelled, which stopped it, and in the `unreadable` list where its run concluded any other way (failure, timed out or success), as after a lost runner, a step limit, a leg that failed before Bazel started, or an evidence attempt that died.
Build events whose identity or pair does not match their run are unread.
Build events in a subdirectory with no `invocation.json` of its own were written by another tool in the same job, such as the uncached pass's `uncached/`: they are read under the leg's `invocation.json` where the compact log is beside them, and are named in the rows' `foreign` list otherwise.
`bazel-shards run` writes `invocation.json` before Bazel starts, so build events at the leg's root with neither `invocation.json` nor a compact log were written by another tool too, such as a branch's own changed CI, and are `foreign`; with a compact log beside them, they are this repository's own and unread.
It never waits.
A read that GitHub answers with a 5xx, a network error, a body cut short or no answer within 10 minutes is tried three times, the body read whole each time; when the last try fails, the run is left to the next reading.
A job list is read in pages of 100, and in pages of 30 where GitHub answers a page of 100 with a 5xx on every try, as it does for a run of about 130 jobs.
When the hourly API budget, which every run of the repository shares, is under the smaller of 5,000 calls and half its limit, or GitHub answers a 429 or a secondary-limit 403, it makes no more calls; after 50 minutes it starts no more runs.
Each run it leaves so is pending and unread, and it prints why, how many runs it read of how many, and that the rest is the next reading's.
A run that had not completed by the cutoff is pending, but not unread: it is the next reading's.
It names each other source it could not read, and the reading's rows are then incomplete; a run a later reading reads is no longer unread.
The rows say what the reading spent (`cost`): its API calls, and the bytes and time of its downloads and reads.
The artifact `ci-test-rows` keeps the reading's rows for 30 days.

`ci-test-results analyze` joins that reading's rows with the readings before it over a week, following the reading each one continued (`continues_from`) back from the earlier runs' `ci-test-rows` artifacts, and writes the artifact `main-confirmed` (`main-confirmed.json`).
A reading continues the newest reading on `main`, since every reading there continues the one before it.
It observes only attempts that started in the week; the earliest reading can start before it, and counts only for coverage.
A key is `main`'s key where a row of the target, executed or served by a remote or disk cache, holds it in a run on `main`.
A failure is a `FAILED` or `TIMEOUT` of a whole test action that its invocation executed.
A failure is no witness when its key is unknown, when its invocation's build events stop before `BuildFinished`, or when its invocation executed at least 10 test actions and more than 80% of them did not pass; nor is a pass of an invocation cut before `BuildFinished`.
An entry is a target and a key where:

- the key is `main`'s key;

- a failed attempt at the key started in the last 24 hours, or belongs to a run the newest reading read, so a run the reading before left pending has each of its failures judged;

- an executed pass at the key is in the week.

`failing_on_main` lists each target and key with a failure at `main`'s key in the week, with the earliest run that shows it.
The diagnosis lists each such failure, with whether it is confirmed and the rule that kept it from a confirmation.
A week with a gap between readings or a source unread is incomplete; the `skipped`, `unreadable` and `foreign` lists, which hold no test result to read, are named in the evidence and leave it complete, and collect's and analyze's log lines count them.

Every reading on `main` continues the last one, a dispatch as the schedule does; `days` sets only the length of the first, which no reading came before.
A dispatch of another branch with `days` and `failure-hours` is a reading to diagnose with, which continues no reading: `days` up to 7 reads that many days before `through` at once, and `failure-hours` widens the window in which a failure can confirm a test.
Only the readings on `main` feed a later reading and the record.

```sh
gh workflow run ci-test-daily.yaml --ref <branch> -f through=2026-12-15T04:00:00Z -f days=2 -f failure-hours=48
```

## The record

`.github/workflows/ci-main-record.yaml` runs after each successful daily reading, and on a dispatch of `main`.
It publishes the artifact `main-record`, which holds `main-record.json` alone: version 1 of the record, projected from the `main-confirmed` artifact of the daily reading on `main` with the highest `read_through`, an equal cutoff going to the higher artifact id.
It passes over evidence a record cannot be made from: a rehearsal's or a control's (below), one whose failure window is not the last 24 hours, and one of a run that did not succeed.

- `confirmed_flaky` is empty: a row there permits a retry, and a confirmation permits one only once a record names its owner and its issue.
  The confirmations are in `main-confirmed.json`, which is published on `main` too.

- `confirmed_cases` is empty: no browser case is confirmed, so no case retry is admitted.

- `failing_on_main` holds the evidence's failures at `main`'s key.

- `complete` is the evidence's, and `invocations`, `skipped`, `unreadable` and `foreign` count what its readings read and the sources complete did not wait for.

## The drill

`tools/bazelci/testdata/flakedrill` holds two `manual` test targets, which no wildcard pattern selects.
`flaky_test` fails on an attempt that finds no marker, after leaving one, and passes on the next.
`broken_test` passes, unless `FLAKE_DRILL_BREAK` is 1: then it fails on every attempt.
It is tagged `external`, so each drill executes it and the target-only control has its pass.
The `ci.yaml` dispatch input `flake-drill` runs these two targets and the drill job's own step check alone, through the same `bazel-test` action as every other leg and the same evidence attempt as a merge group: `run` runs them, and `break` sets `FLAKE_DRILL_BREAK` to 1.
`flaky_test`'s first invocation reads and writes the cache like any other, so the drill also shows that the evidence attempt's pass is never served: a second drill at the same commit runs `flaky_test` again, and it fails again.
The drill runs on a branch alone, in a concurrency group of its own: not on `main`, a `force-march/` or `automation/merge-bot/` branch, or a tag; a branch at `main`'s head tests `main`'s tree, so its keys are `main`'s keys.
`main-bypass-check.sh` counts no run dispatched with it.

```sh
git push origin origin/main:refs/heads/scratch/flake-drill
gh workflow run ci.yaml --ref scratch/flake-drill -f flake-drill=run
# once that run ends:
gh workflow run ci.yaml --ref scratch/flake-drill -f flake-drill=break
```

The next daily reading confirms `flaky_test` at its key, and lists `broken_test` in `failing_on_main` at the key with `FLAKE_DRILL_BREAK` set and in no entry, although it passed at another key.

## Reading by hand

A reading of chosen runs, a rehearsal, takes a branch's head commit as `main`'s:

```sh
go -C tools build -o /tmp/ci-test-results ./bazelci/cmd/ci-test-results
GITHUB_TOKEN=... /tmp/ci-test-results collect --repository cybermonklabs/legion --run <run> --run <run> \
  --through <after the last run> --hours <covering both> --out rows.json
/tmp/ci-test-results analyze --repository cybermonklabs/legion --rows rows.json --from <the rows' start> \
  --through <the rows' end> --assume-on-main <the runs' head commit> --out main-confirmed.json
/tmp/ci-test-results main-record --repository cybermonklabs/legion --evidence main-confirmed.json \
  --evidence-created-at <a time after the cutoff> --evidence-run 1 --evidence-attempt 1 --out record
```

`analyze --join target` is the control that shows the key join can fail: it pairs a failure with a pass of the same target at any key, so it lists the drill's `broken_test`, which the key join does not.
Its output is marked as a control, and no publisher takes it.
