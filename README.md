# Checks of `main` that are still to run

These scripts belong to one tester. They are never to merge.
The repository is public, so private values are required inputs: `RUNNER`, `PROJECT`, `STATES`.
Start each Job as a background command with no time limit, and read its log file.
Each script reads the files beside it, so run it from a checkout of this branch.

Each result is recorded with `dispatch result --issue <issue> --check <check> --verdict <pass or fail> --commit <commit> --surface ... --run ... --observed-file ... --negative-control-file ...`, and without `--role`.

## `c-edit-time`

When: after #16330, #20653, #17019 and #22060 are on `main`, and the architect says so. One commit for both halves.

1. `edit-time/start.sh <commit> quiet <log>`, then `edit-time/start.sh <commit> typing <log>`.
2. Limits: the lock is held at most 1 s and the answer takes at most 1.8 s, as the median of three runs. Where another server does not answer, 1.5 s and 3.3 s are the rig's own limits.
3. Read the `MEDIAN` lines. Count the rows that say `NOT-JUDGED`: each needs a run that judges it.
4. `PARTS typing=0 stored-api=0 stored-docs=0` means that every text was stored and that the next edit loads only newer rows.
5. Early look at `d7d2ea13ec20`, as worst median of lock and answer. With no letter typed: 0.386 s and 0.971 s. Beside a page that types: 0.334 s and 0.754 s. With a server that does not answer: 0.816 s and 1.396 s.

## `c-room-limit`

When: after #17019 and #22060 are on `main`, and the architect says so. One commit for both halves.

Page half:

1. `CLONE=<clone> BRANCH=<scratch branch> room-limit/commit.sh <commit>`, push that branch, then `room-limit/start-page.sh <new commit> <log>`.
2. Before the start, look up which shard holds `e2e/busy-server.e2e.ts` at that commit and give it as `SHARD`.
3. Read the lines that begin with `ROW` in the `test.log` of the run's archive.
4. The limit is 1,500,000 bytes. It holds two new documents and never three: two are charged 1,057,130 and a third needs 536,768.
5. Do not use 1,250,000. Typing raises the first document's charge until its stored rows are folded, about 95 s later. The third page then waits about 120 s, which is correct and looks like a fault.

Heap half: `STATES=<object> room-limit/start-heap.sh <commit> <log>`. `PARTS whole=0 half=1` is the pass: with half the charge it must fail. If `heap.sh` ends with 7, the charge's lines in `roomlimit.go` have changed and its two replacements need their new words.

## `c-memory`

The run that counts is one measured hour of `main` at ten times, with its load and ten times the open documents. Its control is done.

1. Ask for: `series.json`, `open-docs.json`, `cgroup.jsonl`, both container snapshots, the server's commit, and the load that the run reached.
2. Read production's memory limits and the number of its processes on that day, from production itself. Production runs its background work in processes of their own, with another limit than the servers.
3. The sampler gives the web servers and the workers one role, `dispatch`. So one series holds all of them, and the pod's name tells them apart. If there is no series, build it: `loadgen open-docs-series -cgroup ... -drive ... -lines ... -snapshot-before ... -snapshot-after ... -out ...`.
4. `memory/start-judge.sh <commit> <log> <series.json>`. It must end with `verdict: pass`. The judge compares a process with its own limit.
5. `python3 -I memory/read-run.py --open-docs <open-docs.json> --series <series.json> --kind web '-dispatch-(?!worker-)' <limit in bytes> <processes> --kind worker '-dispatch-worker-' <limit in bytes> <processes>`. It compares with production's limit, and it finds refused pages, missing processes, missing readings and processes that ended. `memory/try-read-run.py <out dir>` shows that it finds each of these.
6. Look in each server's log for "pages are refused as busy". The drive counts only its own pages.
7. It passes only if all of this holds: the measured hour is whole, the load was the asked one, the judge passes, and `read-run.py` finds nothing. Record a fail with the number if one process reaches 80%.

The control, for the result's text: the judge at `d7d2ea13ec2036917019ded3f0923270cf635c7a`, over a real one-hour run at ten times with 350 documents, 490 sockets and 261 readings. Unchanged, it passes and writes the text that was kept with the run. With a limit of 24 GiB it passes, at most 3.20%. With one reading set to 20,615,843,021 bytes, just above 80%, it exits 1 and names memory alone, 1 of 8 clauses. One byte lower, it passes. `memory/series.py` rebuilds these series from the run's document, and `memory/control.sh` judges them.

## Recorded already

`c-short-reads` and `c-rebuild-once` passed on `main` at `d7d2ea13ec2036917019ded3f0923270cf635c7a`. `short-reads/` holds the test of the first.
