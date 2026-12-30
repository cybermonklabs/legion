# The measured receipt time on the final parts C and E

`final-receipts.sh` runs one variant of `c-receipt-time` as one cluster Job, fetches the evidence that the Job stored, and judges it.
The database-container witness described below has not been run; no runtime result is claimed for it.

The check is the one of Verification v37, with nothing scaled: the measured ten minutes (12,536 copies), then the quiet minutes 23:07 to 23:11 again until at least 100 messages count.
The p99 from storage to durable receipt must be at most 2,000 ms, and the session must become current again after the peak minute.
The load is the pinned file of `INPUT` in the script; no new production query is made.

## Before the first run

1. Main checks the script with `bash -n`, then runs each row below once with `--prepare-only` and a suffix such as `prep`.
   That makes the fixture commit and the manifest, pushes nothing and starts no Job.
2. Both hosts need a proof build.
   Neither C `849cd135` nor E `ca108716` has the proof hook, so the driver refuses them.
   Give `--held-product`: one commit on the product that changes only the host's plugin package.
   On Claude Code the hook must also report `hand-over`; without it a run fails only after the whole replay.
   `67f5e318`, the held product of part D, never reports it.
3. `claude sql` and the control need part B's keeper (`packages/daemon/internal/launcher/claude_save.go`) in the product.
   E `ca108716` does not have it; `legion/INFRA-8612-b` at `8bbc1193` does.
4. The hold patches that exist for Claude Code do not apply to E `ca108716` and need a refit.
   For Oh My Pi, `frozen-driver/scripts/e2e/controls/host-records/pi.patch` applies to C `849cd135`.

The script refuses a build that lacks the hook of item 2 or the keeper of item 3 before it starts a Job.

## Runs

```bash
cd /legion/scratch/tmp/tester/later
C=<product C> CH=<held C> E=<product E> EH=<held E> V=<qualified driver>
./final-receipts.sh "$C" "$V" pi file r1 --held-product "$CH"
./final-receipts.sh "$C" "$V" pi sql r1 --held-product "$CH"
./final-receipts.sh "$E" "$V" claude file r1 --held-product "$EH" --claude-version 2.1.311
./final-receipts.sh "$E" "$V" claude terminal r1 --held-product "$EH" --claude-version 2.1.311
./final-receipts.sh "$E" "$V" claude sql r1 --held-product "$EH" --claude-version 2.1.311
./final-receipts.sh "$E" "$V" claude sql r1 --held-product "$EH" --claude-version 2.1.311 --negative-control
./final-receipts.sh "$E" "$V" claude file r1 --held-product "$EH" --claude-version 2.1.358
./final-receipts.sh "$E" "$V" claude terminal r1 --held-product "$EH" --claude-version 2.1.358
./final-receipts.sh "$E" "$V" claude sql r1 --held-product "$EH" --claude-version 2.1.358
./final-receipts.sh "$E" "$V" claude sql r1 --held-product "$EH" --claude-version 2.1.358 --negative-control
```

| Variant | Schedule | What it runs |
| --- | --- | --- |
| `pi file` | `requested-save` | Oh My Pi with local session files |
| `pi sql` | `requested-save` | Oh My Pi with PostgreSQL as its session store |
| `claude file` | `requested-save` | Claude Code behind the pod's bridge, with local files |
| `claude terminal` | `terminal-save` | Claude Code in a terminal, with local files |
| `claude sql` | `database-save` | Claude Code behind the bridge, under the real launcher and keeper, with PostgreSQL |
| `claude sql --negative-control` | `periodic-save-control` | The same, with a launcher that saves only every 2 seconds |

Runs on 2.1.311, the product's pin, decide. Runs on 2.1.358 are diagnostic, and their manifest says `"deciding": false`.

These are the variants of `closed-receipt.runs` and `closed-receipt-2.1.358.runs`, and Oh My Pi with each store.

### The pod's bridge

The check wants Claude Code through the pod's bridge with each store, and in the terminal with local state.
The three `claude` states are those three. In the driver at `3c199ff3`:

- `scripts/e2e/lib/host-records-agent.ts:173` starts `legion claude-bridge -- claude -p …` for each host that is not a terminal, with `LEGION_ROLE` and `LEGION_ISSUE` set as in a pane.
- `scripts/e2e/lib/host-records-scenarios.ts` makes a terminal for `terminal-save`, and not for `requested-save` or `database-save`.
- `database-save` also starts `legion launcher` with the session database (`startLocalLauncher` in `host-records-host.ts`), and that launcher starts the same bridge.

Each run must also show it: see `observedRoutes` below.

Each command is an independent Job, so they can run side by side.
Start each as a background job with no command deadline (`timeout: 0`). Each waiting client takes about 200 MB of this pod's memory.
A Job asks for 7 CPUs and 16 GiB, with its CPU requests equal to its limits.
Four Claude Code schedules in one earlier Job took 3,353 s and at most 5.5 GiB; the largest Oh My Pi Job took 12.2 GiB.
No receipt run of Oh My Pi has been measured on this route.

## Answers

| Exit | Meaning |
| --- | --- |
| 0 | Pass. For the control: the run was over the limit, as it must be |
| 1 | Fail. `failedChecks` in `verdict.json` names each check |
| 2 | The driver refused the build or the input |
| 3 | No verdict: the evidence is missing, incomplete or has another hash |
| 64 | The script refused before any Job |

A runner exit of 70 or 75 is no verdict on the product.
The client can lose the cluster while the Job goes on, so run `./final-receipts.sh --collect <evidence directory>` after the Job ends.
If the runner could not delete the Job, delete it with the command that it printed in `run.out`.
A setup failure in the pod exits 8, and `run.log` has a line that starts with `SETUP`.

The control passes only if all of these hold: at least 10 messages count, the p99 is over 2,000 ms, and the launcher logged `periodic-only` saves.
It plays only the quiet minutes, as the driver defines it. The driver has no such control for Oh My Pi.

## SQL database qualification

SQL rows capture `database-witness.json` after strict driver qualification and before starting the host driver.
The helper connects only through `LEGION_TEST_PG_DSN`, requiring the dedicated loopback server on port 5432, the `postgres` maintenance database and role, and `sslmode=disable`.
It does not use the agent-session storage DSN.
The runner source sets this dedicated URL for the test command at `/opt/legion-remote-test/legion-remote-test.sh:11297-11325`.
Its PostgreSQL sidecar mounts `pgdata` at `/var/lib/postgresql` at lines 13919 and 13934-13967; the witness does not assume that this is the actual `data_directory`.

`receipt-database-witness.py` reads `SHOW data_directory`, `SHOW fsync`, `SHOW full_page_writes`, and `SHOW synchronous_commit`.
It then issues server-side `COPY ... FROM PROGRAM` through the authenticated PostgreSQL superuser connection.
PostgreSQL executes `/bin/sh` in the database container, not the test container.
The program runs required `df -PT` on that exact data directory, resolves the physical directory there, runs `findmnt` if installed, and reads the complete `/proc/self/mountinfo` there.
Shell arguments use `shlex.join`; the program's SQL literal doubles single quotes with `standard_conforming_strings=on`.
COPY targets a temporary table inside a transaction that is rolled back; it makes no persistent schema change.
No Kubernetes token, container exec, extra service or privileged access is used.

The helper chooses the longest mount target covering the resolved directory and requires its filesystem, source device and target to agree with `df`.
Missing, ambiguous or unparseable evidence fails closed, as do `tmpfs`, `ramfs`, `devtmpfs`, or any of the three durability settings not being `on`.
If `findmnt` is absent, its `UNAVAILABLE` marker is retained; required server-side `df` plus the full server-side mountinfo record supply the filesystem, source, target, major:minor device and bind-mount root.
No test-container path is substituted.
A capture rejection exits setup before any measured workload and leaves no qualifying measurement.

Both capture connections record the PostgreSQL system identifier, postmaster start time, data directory and port.
They must identify the same server incarnation.
Each successful existing session-database sample records that same identity and the durability settings.
Collection requires at least one matching session sample and rejects any successful sample from another server or with durability off.
Connection failures without a returned sample retain the existing failed-sample accounting; they do not count as a matching observation.
The private `database-witness-validation.json` records sample counts and the derived mount evidence.
`durableDatabase` requires its positive validation, the helper hash from the manifest, and the existing live durability checks.
Historical SQL archives without this evidence no longer qualify when collected again; file and terminal rows do not require it.
The existing 2,000 ms threshold, replay, sampling interval, limits and file persistence checks are unchanged.

`manifest.json` adds `databaseWitnessSha256` for SQL rows.
Preparation copies those exact helper bytes beside the generated command, embeds that copy into `command.sh`, and checks its SHA-256 in the pod before capture.
Collection checks the archived helper against that manifest hash before running validation.
The qualifier receives `VERSION` explicitly so its selection matrix sees the same version as the driver.
All witness files, server paths, mount records and validation logs remain private artifacts.

### Parent-only helper controls

No helper or syntax checks were run by the worker that made this change.
The parent should run `bash -n final-receipts.sh`, compile the helper without writing bytecode, and syntax-check each prepared generated command before any remote SQL run.
The pure functions can be exercised without PostgreSQL: load the helper with `runpy.run_path`, build a controlled witness, and call `validate_witness(witness)` and `validate_sample(sample, witness)`.
The witness shape is `schemaVersion: 1`, `route: "postgresql-server-copy-from-program"`, `helperSha256`, `before`, `after`, `capturedAt`, and `programLines`.
Both metadata objects need `at`, `database: "postgres"`, `shownDataDirectory`, `server` and `settings`.
The server needs `systemIdentifier`, `postmasterStart`, `dataDirectory`, loopback `address`, and `port: 5432`.
All settings must be `"on"`; the sample instead names the isolated session database and has a `paths` array.

Use this controlled program payload, with the metadata's `dataDirectory` and `shownDataDirectory` both `/var/lib/postgresql/data`:

```text
RECEIPT_DATABASE_WITNESS_V1
DATA_DIRECTORY
/var/lib/postgresql/data
RESOLVED_DATA_DIRECTORY
/var/lib/postgresql/data
DF
Filesystem Type 1024-blocks Used Available Capacity Mounted on
/dev/example ext4 100000 1000 99000 1% /var/lib/postgresql
FINDMNT
UNAVAILABLE
MOUNTINFO
10 1 8:1 /example /var/lib/postgresql rw - ext4 /dev/example rw
END_RECEIPT_DATABASE_WITNESS_V1
```

The healthy payload and matching session sample must be accepted.
Replace both `ext4` and `/dev/example` with `tmpfs` to require memory-backed rejection.
Set either metadata object's `settings.fsync` to `"off"` to require durability rejection.
Change only the program's directory to `/elsewhere` to require incorrect-directory rejection.
Change only the sample's `server.systemIdentifier` or `postmasterStart` to require wrong-server rejection.
Also require refusal for missing program output, a non-covering mount target, disagreement between `df` and mountinfo, no successful samples, and helper bytes that differ from the manifest.
The command-line validator takes `validate --witness WITNESS_JSON --samples SAMPLES_JSONL --driver-started-at UTC_TIMESTAMP --source-sha256 HELPER_SHA256 --helper HELPER_PATH --out VERDICT_JSON`.
Its exit is 0 only for a positive validation; the parent must independently review the source and these negative controls before the one final-head private SQL row.


## Evidence

Each run has its own new directory, `final-receipts/<host>-<state>[-<version>][-control]-<suffix>/`. After a refusal or a stopped run, take another suffix.

- `manifest.json`: product, held product, driver and fixture commits, schedule, versions, input pin, sizes, and hashes of the runner, qualifier, SQL witness helper and command.
- `command.sh`: what the pod ran. `control.patch`: the control's change. SQL rows also keep the exact `receipt-database-witness.py`.
- `run.log`, `run.out`, `exit`: the Job's log, the client's output and its exit. These hold private storage addresses, so do not publish them.
- `artifacts.tar.gz` and `artifacts/receipts/`: `driver.log`, `pod.json`, `sql-live.jsonl`, `routes-live.jsonl`, the driver's own `evidence/`, and SQL-only `database-witness.json`, `database-witness.log` and `receipt-database-witness.py`.
- `verdict.json`: each check, the counts and times, and the SHA-256 and generation of the archive.

The large programs are removed in the pod before the archive is made; `removed-programs.txt` keeps their sizes and hashes.

`receipt-summary.json` says `"storage": "file"` for every local run, also with PostgreSQL, because the driver derives that field from the placement.
So the pod looks at the run itself every 30 seconds, and `verdict.json` holds what it saw:

- `observedStorage`: the session files in the run's own database. `sql` needs some there, and the other states need none.
- `observedRoutes`: what stood above each Claude Code process, read from the parents of that process. `claude file` needs only `bridge`, `claude sql` only `launcher bridge`, and `claude terminal` only `terminal`. An empty route, of a process whose parents had just ended, is not judged.

If only `route` or `storage` is in `failedChecks`, the evidence does not show the way that the run took; `routes-live.err` and `sql-live.err` say whether the look itself failed.

`summary.repeatTimes` has the two times that the check wants on Claude Code: the hand-over until the line is saved, with the agent free and with it busy, and the line until it is saved.
Each needs its count, median, p99 and longest time as a number, or the run fails; the driver alone would accept a missing one.
The control needs none of the three, because it is only asked whether it is over the limit.

The counts by minute are `storedByMinute` in `receipt-summary.json`. The query, the limits of its document and the measured counts are under `source` in the same file.

## The control's patch

It is `review17/controls/keeper-periodic-only.patch`, pinned by its SHA-256.
Part B moved a neighbouring line, so the script applies it with two lines of context and then requires exactly the reviewed line counts in the two launcher files.
That it still compiles is known only from the Job.

## Limits

- This route has no kind cluster, so nothing here runs in a Legion pod's image. The driver starts the same programs on the Job's machine.
- The measured load may not go to a public runner, so these runs stay off GitHub's machines.
- The script pushes one `scratch/INFRA-8612-tester-receipts-*` branch for each fixture. At C `849cd135` and E `ca108716` no workflow starts on such a push.
- The runs of the native transport belong to the native change.

## What makes a database run count (judge of 30 December)

- The server must be seen throughout the measured window: `startedAt` and `playedMs` of `receipt-summary.json`, with no gap over 90 seconds between two good observations. Failed observations count as a gap.
- The write-ahead log must lie in the data directory, on the same disk mount.
- The three durability settings are read in a session of the watcher, not in the program's own. A `SET` inside the program's session would not show. No code of the launcher, the plugins or `ompsessions` sets one to off, and `ompsessions/open.go` sets `synchronous_commit` to on.
- The judge runs with `python3 -I` from a copy outside the unpacked archive.
- The control patch for `--negative-control` is lost with another role's scratch directory. It is needed for Claude Code only.
