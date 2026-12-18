# Notes for the daily flaky-test reading

`.github/workflows/ci-test-daily.yaml` runs `tools/bazelci/cmd/ci-test-results collect` and then `analyze`.
A test that failed and passed at one input key is flaky by definition, so the reading names each such test from the results CI already keeps.

The workflow runs on a dispatch of main alone.
Until the producer merges, no run of ci.yaml publishes a ci-results report, so a scheduled reading would fail as incomplete every day; the pull request that adds the producer adds the daily schedule.

## What the reading reads and publishes

Each run of ci.yaml publishes one report for each attempt, `ci-results-<attempt>`: each test leg decodes its own invocations into `ci-rows-<job>-<leg>` (report.json and rows.jsonl, one row for each Bazel test result), and ci-ok merges the attempt's legs into one archive, a directory for each leg.
A row holds the result's input key, computed from the leg's compact execution log, together with its target, configuration, shard, attempt, status, time and JUnit cases.
The reading's cutoff is the start of the current day in UTC.
It reads the reports published in the day before the cutoff, and takes the six days before that from earlier readings' artifacts, which it reads again only where one is missing, incomplete or of another schema.
For each day, `catalog.json` names every source the reading found: each report, each run that published leg results and no report for its last attempt, and each leg artifact read from its original in place of a missing or corrupt report.
`interval.json` names each source read and each source left unread, with the reason.
A failure counts when it was published in the last 24 hours before the cutoff; a pass counts when it was published in the last 7 days.
Only executed results of runs whose head is in this repository count; a result a cache served is never a witness.

Each attempt uploads `ci-test-daily-<attempt>`:

- `collection/`: the collection: collection.json, and intervals/<stamp>/ with each day's catalog.json, interval.json and rows.jsonl.
- `reading/`: flaky-tests.json, main-confirmed.json, unread.json, manifest.json and summary.md.

A reading that left a source unread, whose discovery stopped, or that was cut at its 100-minute deadline still publishes what it read, marked incomplete, and the run fails.
The next reading takes that progress and reads only the sources it left.
A re-run attempt collects nothing: it publishes an incomplete refusal under its own attempt's name, which names a new dispatch on main as the way to read again.
Days before the first `ci-results-1` report are recorded as before the producer, and no source of them is read.

## One reading at a time

The job's concurrency group is fixed, never cancels a running reading and queues every waiting one (`queue: max`).
A later reading takes an earlier reading's published progress, so two readings at once would each read the same sources, and a cancelled reading would leave its day for the next one.

## Which main-confirmed.json a reader takes

`main-confirmed` holds main-confirmed.json alone, because the merge bot's artifact reader refuses an archive of more than one file, and only a complete reading uploads it.
A reader takes it from the newest successful run of this workflow on main, which is also the newest source cutoff.
