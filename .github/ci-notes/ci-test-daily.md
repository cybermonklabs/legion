# Notes for the daily flaky-test reading

`.github/workflows/ci-test-daily.yaml` runs `tools/bazelci/cmd/ci-test-results collect` and then `analyze`.
A test that failed and passed at one input key is flaky by definition, so the reading names each such test from the results CI already keeps.

The workflow runs on a dispatch of main alone.
Each leg of ci.yaml keeps its compact execution log and its rows, and ci-ok merges them into each run's `ci-results-<attempt>` report ([the result rows](ci-job-test-arm64.md#the-result-rows)).
`producerStart` (`daily.go`) stays zero, so a reading reads no day yet; the daily schedule and `producerStart` come in a follow-up pull request after that producer merges, with `producerStart` the start of the UTC day after the merge day, the first day every run of that day keeps its logs and rows.

## What the reading reads and publishes

Each run of ci.yaml publishes one report for each attempt, `ci-results-<attempt>`: each test leg decodes its own invocations into `ci-rows-<job>-<leg>` (report.json and rows.jsonl, one row for each Bazel test result, and metadata.json, what GitHub's API said of the run attempt, its artifacts and its jobs, each artifact without its run's branch name), and ci-ok merges the attempt's legs into one archive, a directory for each leg.
A row holds the result's input key, computed from the leg's compact execution log, together with its target, configuration, shard, attempt, status, time and JUnit cases, and the run's ref, event and head and the job's runner.
The reading's cutoff is the start of the current day in UTC, or the earlier day's start that a dispatch names.
It reads the day before the cutoff, and takes the six days before that from earlier readings' artifacts, which it reads again only where one is missing, incomplete or of another schema.
A day is complete over what was published in it. Its population is each `bazel-bep-<job>-<leg>` (each job's legs 1 to 16) and each `ci-results-<attempt>` artifact whose API `created_at` falls in the day, as GitHub lists them now; a day is complete only when the reading read each of them with its digest.
Discovery lists `ci-results-1` to `ci-results-51` by name. That rests on an operating contract: GitHub's Actions limits page says "A workflow run can be re-run a maximum of 50 times", so a run has at most 51 attempts. GitHub Support can raise that limit, so a discovered run whose `run_attempt` is above 51 is unread for good and its day incomplete; a report above 51 of a run discovery never finds is not seen.
GitHub lists a name's artifacts by id, newest first, and an artifact's `created_at` can be minutes later than one listed on an earlier page. No documented bound ties an id to its time, so a name listing stops on an observed operating bound, which two checks hold each reading to without proving that unseen pages are in time order:

- A walk stops only after a whole page of 100 that lies before the day's start minus 6 hours (`github.ListingMargin`), or at the list's end, where it must hold as many distinct ids as GitHub counts. Each day records the largest disorder any walk saw, an artifact newer than one on an earlier page, rounded up to whole seconds, in `interval.json` and the manifest (`listing_disorder_seconds`); above 3 hours (`github.ListingDisorderLimit`) the day is incomplete.
- Each name is walked twice, and the second walk must give the first's artifacts of the window, apart from those created after the first walk began, since a deletion during a walk shifts the later pages and can skip a live artifact. A disagreeing pair is walked once more; that pair must agree and hold every such artifact any walk gave, an unsettled one's too, or the day is incomplete and the next reading walks it again.

It catalogs each source, and the run it names, as a listing finds it, so a listing that fails keeps what it found before.
For each run it reads the run, its artifact list and the jobs of all its attempts, with their steps, once; each list must hold as many distinct ids as GitHub counts, or the run and its sources are unread.
It reads each report of the day, and each leg of the day that no report of the day it read holds with the leg's id and digest, from its original; a held leg names a report the interval read, or the interval is refused. A report published after midnight carries its rows into its own day's collection; the 7-day join keeps one copy of each row by its original source identity: its run and `run_attempt`, its job, its invocation and its whole Bazel result id, with Bazel's attempt.
A report is held to that API data: its run, attempt, event, ref and workflow; each source leg's id, name and digest, published while its job ran; the job token its leg's name gives; and that job's id, name and attempt. Each row must name its source's leg, job and invocation. A report the API contradicts, or one that cannot be read whole, is set aside, and its legs are read from their originals.
A leg read from its original keeps the attempt and job that uploaded it.
Each run the day's sources name owes the artifact of each leg job of any attempt whose step "Run this leg's ordinary bazel test" ran, success or failure. A job owes none when that step is listed as skipped or cancelled, or when it started no step; a job that ran steps but lists no step of that name owes its leg, so the reading fails closed. Runs are settled after every day of the reading read its sources. An owed leg that the run no longer lists and that no report read in the collection holds, because a later attempt's artifact of its name replaced it or its upload failed, is unread for good. A run is not settled while a day's discovery is unfinished, or while a report of it some day left unread can still be read: it stays unread until the reading that can settle it.
Each archive downloaded must have the SHA-256 its listing gives.
An invocation that left build events and no compact execution log is unread.
Rows name no path of the reading's own, so two readings of the same sources write the same bytes.
For each day, `catalog.json` names every source the reading found, and `interval.json` names each source read, held, set aside or left unread, with the reason.
A row is as old as its leg artifact, as GitHub's API lists it: a report that republishes an earlier leg never makes its rows newer.
A failure counts when its leg was published in the last 24 hours before the cutoff; a pass counts when its leg was published in the last 7 days.
Only executed results of runs whose head is in this repository are failures or passes. A keyed result a cache served, of any event, is kept to bind its key to main where its run's head is a commit of main, and is never a witness.

Each attempt uploads `ci-test-daily-<attempt>`:

- `collection/`: the collection: collection.json, and intervals/<stamp>/ with each day's catalog.json, interval.json and rows.jsonl.
- `reading/`: flaky-tests.json, main-confirmed.json (a reading of its own day's cutoff alone), unread.json, manifest.json and summary.md.

A day is complete only when its discovery was whole and it left no source and no invocation unread: a source that no later reading can read (a cut log, an expired leg) still leaves it incomplete.
A reading that left a source unread, whose discovery stopped, or that was cut at its 100-minute deadline still publishes what it read, marked incomplete, and the run fails.
The next reading takes that progress and reads only the sources it left.
A reading makes about 1,100 calls: each name walked twice over the day and the 6-hour margin, about 15 pages for a busy leg name. It records its token's hourly limit and what remained of it from GitHub's first answer (`first_rate` in collection.json and the manifest). Under a budget of 1,000 calls an hour, the client waits for the reset GitHub names, inside the step's deadline, and a reading cut at that deadline publishes incomplete; the next reading reads what it left.
A re-run attempt collects nothing: it publishes an incomplete refusal under its own attempt's name, which names a new dispatch on main as the way to read again.
Days that end by `producerStart` (`daily.go`) are recorded as before the producer, and no source of them is read.

## One reading at a time

The job's concurrency group is fixed, never cancels a running reading and queues every waiting one (`queue: max`).
A later reading takes an earlier reading's published progress, so two readings at once would each read the same sources, and a cancelled reading would leave its day for the next one.

## Which main-confirmed.json a reader takes

`main-confirmed` holds main-confirmed.json alone, because the merge bot's artifact reader refuses an archive of more than one file. Only a complete reading whose cutoff is the start of its own UTC day uploads it.
A reader takes it from the newest successful run of this workflow on main whose cutoff is the start of its own UTC day.
A dispatch that names an earlier cutoff fills that day's interval: `analyze` refuses a collection of any other cutoff, and the run publishes no main-confirmed.json.
The next reading of a later cutoff takes that interval from the dispatch's `ci-test-daily-1` artifact, as it takes any earlier reading's, when the artifact was published in the eight days before its cutoff.
