# When each shell harness ran its cases

Only CI runs from before the graph-only cut keep the time each case of a shell harness started and ended.
The cut deleted the jobs that ran shell harnesses through `.github/scripts/harness-pool.sh`, and the upload of their record, the artifact `harness-times-<job id>`.
`.github/scripts/harness_case_times.py` reads that record and no other: given a run whose jobs ran test legs and no pool, it exits 2 and says what to read instead.

## A run after the cut

`ci.yaml`'s test legs run each shell harness as a Bazel `harness_test` target, and keep no time for each case.
The target is named after the harness's file in its own directory's package (`bazel/sh/defs.bzl`): `.github/scripts/check-workflow-files.test.sh` is `//.github/scripts:check_workflow_files_test`.
Find that label in `ordinary/bep.json` across the run's `bazel-bep-*` artifacts (`bazel-bep-<job>-<leg>`), not by a leg's name: packing moves targets between legs.
Its test result there gives each attempt's start and duration, one for each shard of a harness that runs in parts.
Beside that file, `ordinary/testlogs/<package>/<target>/test.log` holds the harness's output, its `PASS:` and `FAIL:` lines among it, with no time on any line, and `test.xml` holds the target's verdict and duration.
[Which tests a CI job ran](which-tests-a-ci-job-ran.md#which-tests-a-ci-job-ran) says how a leg keeps that evidence.

The `targets` job still runs its quality report through the pool, in `$RUNNER_TEMP/harness-pool/quality`, and no step uploads that pool's record.

## The record of a run before the cut

Before the cut, the lint and envoy-go-build checks, and the test job's pooled native shell harnesses, ran through `.github/scripts/harness-pool.sh`.
Each had its own log, and the final pool wait printed those logs.
The pool calls each command it runs a harness, and so does this page.
GitHub stamps a job's log by the line, so each line of a pooled harness carries the time the wait printed it, and the time the harness wrote it, which is the only one that says how long a case took, is in no log GitHub keeps.

So the pool stamps the lines itself.
Beside each harness it starts `.github/scripts/harness_line_times.py` on that harness's log, which writes one record per line to `<entry>.lines`, `<epoch seconds with microseconds>` and a tab and the line's own bytes.
A line's time is when the stamper read it, which is after the line was written and normally within one poll of it, 50 ms; the sleep between polls is a least time, not a most, so a loaded runner can make that later.
A last line the harness left without a newline carries the time its bytes were last read, since nothing says when such a line ended.
The recorder starts the stamper once its harness is next in line for a slot, every harness queued before it having started, so a harness further back in the queue holds no stamper while it waits.
The harness starts only once it has its slot and the stamper is reading, and a stamper that is not reading two seconds after its harness's slot is granted is killed, so that no line is stamped with the time of a late first read: that entry then has no record, which the reader reports as UNKNOWN.
When the harness ends, the recorder first gives up the harness's slot (`<entry>.ended`), so the next harness queued never waits on the record, and then asks the stamper to stop.
The stamper reads the log to its end, checks what it stamped against the log's own bytes, and writes the bytes it read to `<entry>.lines.end`; the recorder writes the log's size to `<entry>.logbytes`, and the entry's exit status is written last of all, which is what the wait waits for.
A reader takes the record as whole only when those two numbers agree, and the wait drops `<entry>.logbytes` where a harness's log has grown since — a process the harness left behind — so that record reads as a part rather than as a whole one.

Each job that pooled harnesses uploaded those files, with each entry's `.name`, `.started`, `.ended` (the exact moment its command returned, `date +%s.%N`), `.seconds`, `.exit` and `.bound` and the wait's `judged` (how many harnesses it judged, which tells a job that queued none from one whose record was lost), as the artifact `harness-times-<job id>`, in a step with `if: always()`, so a failed, timed-out or cancelled job kept what was stamped.
A job with a second pool kept that pool's directory under `$RUNNER_TEMP/harness-pool/` (lint's quality report used `harness-pool/quality`), and the upload kept its record in the same artifact under that directory's name, while `.github/scripts/harness_case_times.py` reads the top-level pool.
The harnesses' own logs were not uploaded: `.lines` carries every line's text beside its time, and the wait step printed each log into the job's log.
The artifact was kept for 90 days, this repository's default: the two artifacts of run 46030298068, made on 2026-11-27, carry `expires_at` 2027-02-25.
They are small: in that run, 193,212 bytes for the test job's 55 harnesses and 77,657 for envoy-go-checks' 26, as GitHub stored them.

To read one such run's cases, each with the time it started and ended:

```sh
.github/scripts/harness_case_times.py --run <run id>
```

It prints one JSON line per case — the job, the harness, the case's name, its status, its start, its end and its seconds — where a case is a `PASS:`/`FAIL:`, `ok`/`not ok`, `case: <name>` or `<name>: PASS` line of the harness's own output, a case ends at its line and starts at the previous case's line, and the first case of a harness starts when the harness did.
A harness that printed no case line gets one row for the whole harness.
A harness that exited non-zero always has a row of its own, `kind` `harness`, `status` `fail`, from its last case line to its end, and a passing harness gets a passing one when its end is more than 0.05 s after its last case line.
Its end is the exact time in `<entry>.ended`; an entry with an `.exit` and no `.ended` is UNKNOWN, since its end is not known.
Each harness row, and each UNKNOWN row of a harness whose `.exit` was read, carries that status as `exit`; a case row carries no `exit`.
To find failures, select on `status`: `fail` is a failed case or a harness that exited non-zero, and `unknown` is a record that cannot say; `exit` alone says nothing about a case row.

It prints an UNKNOWN row for a job that ran a pool wait step and has no artifact — an upload that failed included — and for a harness whose record is missing or does not cover its whole log — a stamper that was killed, or a harness still running when the job ended.
It exits 1 when any row is UNKNOWN, and 3 when any row failed and nothing is UNKNOWN.
An UNKNOWN row is printed rather than left out because a missing row reads as a case that never ran.

Nothing in this record may change what a test decides.
The stamper reads the log and never the harness, so the harness's output goes to the same file, with the same writer, as before the record existed; a stamper that cannot start, is killed or is cut off leaves an incomplete record and its own error output in the entry's recorder log, which the wait prints in the harness's group, and every file the recorder writes for the record is written so that a failure to write it cannot end the recorder.
A harness's CPU seconds stay its own: the recorder runs it in a subshell of its own and reads `times` there, and a subshell starts with no children's seconds, so nothing else the recorder started can reach that number; where `times` cannot be written or read, the CPU is written `?`, never 0.
The upload warned rather than failed when it found no file (`if-no-files-found: warn`), since a job whose every harness step was skipped by its `if:` queued nothing and was rightly green.
The upload step had `continue-on-error: true` in each job that uploaded this record, so an upload that failed was a red mark on that step alone: the job, and the ci-ok report that read its status, kept the harnesses' verdict, and the reader's UNKNOWN for a job with no artifact covers the lost record.

The one thing the record changes for a harness is buffering: the pool exports `PYTHONUNBUFFERED=1` to it, so a Python harness, and a Python program a harness runs, writes each line when it prints it.
Without it those lines reach the log when the program ends and carry that one time — a wrong time, which reads as a true one, where a missing record reads as missing.
It changes no output and no status; it does change the order in which a Python program's standard output and error reach the log, which is now the order it wrote them.

This repository's artifacts can be downloaded by anyone for those 90 days, and GitHub's log masking does not reach them: the record holds each harness's output as the harness wrote it.
A pooled command that is given a secret keeps it out of its output, as every harness whose log the wait prints must: the quality report gets `GH_TOKEN` for its read of the job's own record, and takes it out of its environment before it starts a tool, git or docker (.github/ci-notes/ci-job-lint.md#the-quality-report).
