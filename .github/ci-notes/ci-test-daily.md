# Notes for the daily flaky-test reading

`.github/workflows/ci-test-daily.yaml` runs `tools/bazelci/cmd/ci-test-results collect` and then `analyze`.
A test that failed and passed at one input key is flaky by definition, so the reading names each such test from the results CI already keeps.

The workflow runs on a dispatch of main alone.
Until the producer merges, no run of ci.yaml publishes a ci-results report, so a scheduled reading would fail as incomplete every day; the pull request that adds the producer adds the daily schedule.

## What the reading reads and publishes

Each run of ci.yaml publishes one report for each attempt, `ci-results-<attempt>`: each test leg decodes its own invocations into `ci-rows-<job>-<leg>` (report.json and rows.jsonl, one row for each Bazel test result), and ci-ok merges the attempt's legs into one archive, a directory for each leg.
A row holds the result's input key, computed from the leg's compact execution log, together with its target, configuration, shard, attempt, status, time and JUnit cases.
The reading's cutoff is the start of the current day in UTC, or the earlier day's start that a dispatch names.
It reads the day before the cutoff, and takes the six days before that from earlier readings' artifacts, which it reads again only where one is missing, incomplete or of another schema.
It finds the day's runs by every leg artifact (`bazel-bep-<job>-<leg>`, each job's legs 1 to 16) and every `ci-results-1` to `ci-results-5` published that day, so a re-run of any leg is found.
For each run it reads the run and its artifact list once. It catalogs every `ci-results-*` report of the run published that day, whatever its attempt, and each leg published after the run's newest report, which no report can hold, to read from its original.
A report is held to that API data: its run, attempt, event, ref and workflow, each source leg's id and digest, and each row's leg, job and invocation. A leg published before the report that it does not declare is read from its original. A report the API contradicts, or one that cannot be read whole, is set aside, and its run's legs are read from their originals.
Each archive downloaded must have the SHA-256 its listing gives.
A leg whose every invocation left build events and no compact execution log was made without the producer: the run records that, and it holds no row.
For each day, `catalog.json` names every source the reading found, and `interval.json` names each source read, set aside or left unread, with the reason.
A row is as old as its leg artifact, as GitHub's API lists it: a report that republishes an earlier leg never makes its rows newer.
A failure counts when its leg was published in the last 24 hours before the cutoff; a pass counts when its leg was published in the last 7 days.
Only executed results of runs whose head is in this repository are failures or passes. A keyed result a cache served, of any event, is kept to bind its key to main where its run's head is a commit of main, and is never a witness.

Each attempt uploads `ci-test-daily-<attempt>`:

- `collection/`: the collection: collection.json, and intervals/<stamp>/ with each day's catalog.json, interval.json and rows.jsonl.
- `reading/`: flaky-tests.json, main-confirmed.json (a reading of its own day's cutoff alone), unread.json, manifest.json and summary.md.

A day is complete only when its discovery was whole and it left no source and no invocation unread: a source that no later reading can read (a cut log, an expired leg) still leaves it incomplete.
A reading that left a source unread, whose discovery stopped, or that was cut at its 100-minute deadline still publishes what it read, marked incomplete, and the run fails.
The next reading takes that progress and reads only the sources it left.
A re-run attempt collects nothing: it publishes an incomplete refusal under its own attempt's name, which names a new dispatch on main as the way to read again.
Days that end by `producerStart` (`daily.go`), which the producer's pull request sets, are recorded as before the producer, and no source of them is read.

## One reading at a time

The job's concurrency group is fixed, never cancels a running reading and queues every waiting one (`queue: max`).
A later reading takes an earlier reading's published progress, so two readings at once would each read the same sources, and a cancelled reading would leave its day for the next one.

## Which main-confirmed.json a reader takes

`main-confirmed` holds main-confirmed.json alone, because the merge bot's artifact reader refuses an archive of more than one file. Only a complete reading whose cutoff is the start of its own UTC day uploads it.
A reader takes it from the newest successful run of this workflow on main whose cutoff is the start of its own UTC day.
A dispatch that names an earlier cutoff fills that day's interval: `analyze` refuses a collection of any other cutoff, and the run publishes no main-confirmed.json.
The next reading of a later cutoff takes that interval from the dispatch's `ci-test-daily-1` artifact, as it takes any earlier reading's, when the artifact was published in the eight days before its cutoff.
