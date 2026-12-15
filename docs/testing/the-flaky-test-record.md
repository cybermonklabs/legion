# The flaky-test record

The flaky-test record is a public file that says, for `main`, which tests failed and passed with the same inputs, and which tests failed at `main`'s inputs.
The merge bot reads it: a retry of a failed test is admitted only where the record confirms that test flaky at the failure's own input key, and the bot's goal check holds each failure a landing adds against the record's failures on `main`.

## The input key

A test's input key is `execlog.(*Log).InputKey` of its own `TestRunner` spawn in the compact execution log: its arguments, environment, platform and inputs (`tools/bazelci/execlog`).
`tools/bazelci/results` reads one invocation's build events and compact log (`bep.ReadNative`) into one row for each `TestResult`.
It matches a result to its spawns by the label, the output directory the build events name for the result's configuration, the shard and the run, never by a spawn's place in the log.
The attempts of one shard share their inputs, so all of them are candidates, and a row holds a key only when every candidate gives the same one.
A result with no candidate, or whose candidates disagree, holds the key `unknown` and the reason.
A result Bazel's local action cache served logs no spawn and holds no key.
Every reader of test results calls this one function, so a failure and the record that confirms it carry keys of one encoding.

## The evidence attempt

`.github/ci/configurations.json` names, in `evidence_attempt`, the flag `--flaky_test_attempts=2`, and the planner (`tools/bazelci/cmd/bazel-shards`) adds it to each Bazel test group of these runs alone:

- a merge-group run;

- a dispatch of a branch under `force-march/` (the merge train) or `automation/merge-bot/` (the merge bot's staging);

- a dispatch whose `merge-bot-staging` input is true.

A test that fails runs once more.
Both attempts run one spawn, so they have one key, and a pass on the second attempt shows the test flaky at that key.
The native verdict does not change: a failed attempt fails the target and the run, whatever the next attempt does.
A pull request's run and the daily run take no evidence attempt.
A test that times out takes its time limit twice.

## The daily reading

`.github/workflows/ci-test-daily.yaml` runs at 06:17 UTC and reads the day that ended at 00:00 UTC, with its own read-only `GITHUB_TOKEN`.

`ci-test-results collect` lists that day's runs of `ci.yaml` and reads, from their `bazel-bep-*` artifacts:

- every artifact of each run whose head commit is on `main`, or whose head commit's tree is the tree of a commit on `main` (a train or staging run whose tested tree landed);

- of every other run that did not succeed, the artifacts of each job that failed.

It reads no run of a fork.
It makes no request while the hourly API budget, which every run of the repository shares, is under the smaller of 5,000 calls and half its limit: it waits for the budget's reset instead.
It names each artifact it could not read, and the day's rows are then incomplete.
The artifact `ci-test-rows` keeps the day's rows for 30 days.

`ci-test-results analyze` joins that day's rows with the six days before, from the earlier runs' `ci-test-rows` artifacts, and writes the artifact `main-confirmed` (`main-confirmed.json`).
A key is `main`'s key where a row of the target, executed or served by a remote or disk cache, holds it in a run on `main`.
A failure is a `FAILED` or `TIMEOUT` of a whole test action that its invocation executed.
A failure is no witness when its key is unknown, when its invocation's build events stop before `BuildFinished`, or when its invocation executed at least 10 test actions and more than 80% of them did not pass.
An entry is a target and a key where:

- the key is `main`'s key;

- a failure at the key is in a run of the last 24 hours;

- an executed pass at the key is in the week.

`failing_on_main` lists each target and key with a failure at `main`'s key in the week, with the earliest run that shows it.
The diagnosis lists each failure of the last 24 hours, with whether it is confirmed and the rule that kept it from a confirmation.
A week with a day missing or a source unread is incomplete.

To fill a day whose reading is missing or incomplete, dispatch the workflow on `main` with `through` set to the end of that day:

```sh
gh workflow run ci-test-daily.yaml --ref main -f through=2026-12-14T00:00:00Z
```

Under the budget's floor, collect waits for the hourly reset for up to 300 minutes from its start before it leaves the rest unread.

A dispatch of another branch, or with `days` and `failure-hours`, is a reading to diagnose with: `days` up to 7 reads that many days at once, and `failure-hours` widens the window in which a failure can confirm a test.
Only the runs on `main` feed a later reading and the record.

```sh
gh workflow run ci-test-daily.yaml --ref <branch> -f through=2026-12-15T00:00:00Z -f days=7 -f failure-hours=168
```

## The record

`.github/workflows/ci-main-record.yaml` runs after each successful daily reading, and on a dispatch of `main`.
It publishes the artifact `main-record`, which holds `main-record.json` alone: version 1 of the record, projected from the `main-confirmed` artifact of the daily reading on `main` with the highest `read_through`, an equal cutoff going to the higher artifact id.

- `confirmed_flaky` holds one row for each target and key the evidence confirms: its `main` commit, its failed and passed witnesses' runs and run attempts, and `excluded_runs`, both witness runs and the run of the row that shows the key on `main`.
  Its `confirmation` is the evidence's publication: the `main-confirmed` artifact's `created_at`, and the run and attempt that published it.
  A row the previous record held at the same target and key keeps that record's confirmation and the runs it excluded.

- `confirmed_cases` is empty: no browser case is confirmed, so no case retry is admitted.

- `failing_on_main` holds the evidence's failures at `main`'s key.

- `complete` is the evidence's.

The record names no owner and no issue.
A rehearsal's or a control's evidence (below), and evidence whose failure window is not the last 24 hours, is never published.

## The drill

`tools/bazelci/testdata/flakedrill` holds two `manual` test targets, which no wildcard pattern selects.
`flaky_test` fails on an attempt that finds no marker, after leaving one, and passes on the next.
`broken_test` passes, unless `FLAKE_DRILL_BREAK` is 1: then it fails on every attempt.
The `ci.yaml` dispatch input `flake-drill` runs these two targets alone, through the same `bazel-test` action as every other leg, with `--flaky_test_attempts=2` and no cached result: `run` runs both, and `break` sets `FLAKE_DRILL_BREAK` to 1.
It refuses a dispatch of `main`; a branch at `main`'s head tests `main`'s tree, so its keys are `main`'s keys.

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
