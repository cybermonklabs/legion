# Checking a store before an upgrade

`legion store precheck` reads the store a project's daemon serves and says whether the migrations of its own release may run there without losing what the store records of work in flight.
It reads in one `REPEATABLE READ READ ONLY` transaction, in a session that cannot write, and it migrates nothing, takes no hold and opens no state directory, so it runs while the release before still serves.
It needs no `legion.yaml`, no operator token and no daemon.
Run the `legion` of the release you upgrade to:

```sh
legion store precheck --postgres-dsn-file <file> --project <PROJECT>
```

In a pod that reaches the database through the Cloud SQL Auth Proxy beside it, add `--through-local-proxy`:

```sh
legion store precheck --postgres-dsn-file <file> --project <PROJECT> --through-local-proxy
```

Run it while the release before still serves, and again after that daemon has stopped and before the new one starts, where you stop and start them apart: a hold or a row that the old daemon writes after the first run shows in the second.
A daemon of this release runs the same checks at its boot, before its first pending migration, and stops there, with no schema change, when they refuse or cannot read the store.
A check that cannot read the store because a migration still pending builds what it reads does not stop the boot there, and the guarded migrations' own transactions check instead.
Each guarded migration then checks again inside its own transaction: it runs the writer census and the suspension classes again, and `20261218200127` and `20261223231252` themselves stop on the rows the other two checks count, so a row written after the boot's check still stops the upgrade.
That refusal comes after the earlier migrations of the run were applied, and the daemon's log line names the migration that refused (`migration`), the migrations the run applied, in the order it applied them (`applied_versions`), how many (`applied`) and the last of them (`last_applied`).
It also lists every version the store's `schema_version` recorded when the boot refused, newest first (`recorded_versions`), and, where the store records every version of `6ca8f1c4` (the migrations of `legion-v34.1.0`), the rollback to that release: `rollback_target` is `6ca8f1c4` and `rollback` lists each recorded version `6ca8f1c4` lacks, newest first, as `{version, migration, action, reason}`.
Elsewhere `rollback_target` is `""` and `rollback` is `[]`.
A release may start on a store only where each version its `schema_version` records is one that release holds or one that stands for it: an older release does not refuse such a store, and runs its code against a schema it was not written for.
To start the older release on a store that such a refusal left partly upgraded, roll the store back first, as [The ways back a rollback runs](the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs) says: with every daemon stopped, newest first, the way back of each version the store records that the release lacks and that does not stand for it.
That set comes from the store and the release, never from `applied_versions`, which a second boot leaves empty, and a store that the refusing boot did not change needs no rollback for that boot.
In `rollback`, `way_back` means the last paragraph of the migration's header is the SQL to run, `standing` that the version stays recorded and `6ca8f1c4` runs with it, and `unknown` that nothing proves `6ca8f1c4` runs with it recorded, so `6ca8f1c4` may not start while it is.
For any other release, the guide's command ("The command that prints them") prints the set for its tag.
Read `docs/rollbacks/<migration>.md` too where the repository holds one, and the guide's section "How to run them", which the line's message points to.

## The flags

- `--postgres-dsn-file` names the file that holds the DSN, and the command reads the DSN from nowhere else.
  The file holds one `postgres://` or `postgresql://` URL, or `keyword=value` pairs, that name a user, a database and at most one host, with the password inside it; surrounding blank space is ignored, and a file larger than 16 KiB is refused.
  Keep the file readable by you alone, as any file that holds a password.
  No `PG*` environment variable, service file or password file changes where or how the command connects: a DSN that names `service`, `servicefile`, `passfile` or `hostaddr` is refused, and the command reads no password file.
  Where `PGSERVICE` is set, the driver still reads the service file it selects, and the command answers `dsn_invalid` when that file or its entry cannot be read; what the entry holds changes nothing.
  The command sets its own session settings, so the file's pool keys (`pool_max_conns`) and runtime parameters (`options`, `application_name`, any other key Postgres reads as a setting) change nothing.

- `--project` is the Dispatch key of the project whose daemon serves the store.

- `--through-local-proxy` connects to `127.0.0.1:5432` without TLS, since the proxy encrypts the connection to the database, and keeps only the file's database, user, password, `require_auth` and `channel_binding`: the file's host, port and TLS settings are ignored.
  Without it the command connects to the file's host and port with the file's TLS settings (`sslmode`, `sslrootcert`, `sslcert`, `sslkey`, `sslpassword`, `sslcertmode`, `sslsni`, `sslnegotiation`), and makes one attempt: `sslmode=allow` connects without TLS, and `sslmode=prefer`, the default, with TLS, and neither tries the other way when the first fails.
  A file without `--through-local-proxy` must name its host.

The command connects within 5 seconds and ends within a minute.
Its session ends a statement after 30 seconds, a wait for a lock after 5 seconds and an idle transaction after a minute, so a migration that holds a lock ends the read rather than the command waiting on it.

## What it prints

Standard output is one JSON object and a line feed, and standard error is empty, for every run that names its flags rightly, a run that could not check included.
The command exits 0 when the status is `clean`, 2 when it is `refused` and 3 when it is `unknown`.
A malformed invocation (a word that is no flag, an unknown flag, a value that cannot be read, a project that is no Dispatch key, a missing flag) exits 1 and writes one fixed usage text on standard error, which repeats nothing given; `--help` prints the help and exits 0.

The object's keys, in this order:

- `status`: `clean`, `refused` or `unknown`.

- `checks`: the four checks, in the order they run, each `{name, status}`: `writer_census`, `legacy_agent_waits`, `obsolete_holds` and `suspension_preservation`.
  A check's status is `clean`, `refused`, `already_applied` (the store records the migration the check guards), `uninitialized` (the store lacks a table or column the check reads) or `unknown`.

- `findings`: one `{migration, condition, rows, issues}` for each class that refuses, with the migration whose statement loses it, how many of its rows belong to issues still in the workflow and which issues; a `writer_census` finding names migration 0 and lists the other `projects`.
  A finding of `claim.retired.stop_marked` also lists `claims`: each refusing claim as `{token, issue, role, reason}`.
  Where `writer_census` is `unknown`, `findings` also lists, under migration 0, what the census could not rule out, as "What to do with the answer" says.

- `error`: `null`, or why the store could not be checked: `dsn_file` (the file is missing, unreadable, empty, too large or no regular file), `dsn_invalid` (the DSN does not parse, names several hosts, lacks a user, a database or, without the proxy, a host, names a service, a password file or a host address, or `PGSERVICE` selects a service that cannot be read), `connect`, `permission`, `timeout`, `schema`, `query` or `writer_unknown`.

- `suspension_versions`: the migrations that take a claim's suspension or the mark of its stop, `20261223231252`, `20261225235258`, `20261225235259`, `20261225235300`, `20261225235301`, `20261225235303`, `20261225235304` and `20261225235305`, each with whether the store records it (`applied`) and its `history`: `not_applied`, or `unavailable_history` where it was applied and nothing kept what it rewrote.
  The list is empty where the command could not read which migrations the store records.

- `reported`: one `{migration, condition, rows, issues, out_of_workflow}` for each class the upgrade rewrites or deletes without losing stored work, and one for the rows of a refusing class that belong to an issue the workflow has left (`triage`, `icebox`, `backlog`, `done`), which never refuse.
  `claim.retired.stop_marked` also lists its claims that refuse nothing: those of issues out of the workflow, and, in a second entry with `out_of_workflow` false where there are any, those in the workflow; each entry with rows names them in `claims`, `{token, issue, role, reason}`.
  Each class of a migration the store does not record is listed even at 0 rows, ordered by migration and, within a migration, in a fixed class order; a non-refusing class is listed twice, first its rows in the workflow and then its rows out of it.
  A class whose rows several migrations take is listed under each, with the rows that one takes: `release.session_snapshot` counts the sessions of an uncommitted idle release under `20261225235258`, which deletes that release and its sessions with it, and every other session under `20261225235356`, which drops the table.
  `release.queued.teardown` and `release.queued.workspace_check` are split the same way: `20261225235258` deletes the queued rows of an uncommitted idle release with no pod release, and `20261225235356` deletes the rest.
  `claim.suspended.kept_phase_task`, which refuses, is listed in `findings` and `reported` under the migration that rewrites each claim's stop: `20261225235258` for a release's stop, `20261225235259` for an operator's or the controller's, and `20261225235301` for a project release's.
  `condition` is the class's name, such as `claim.suspended.operator`, and the six classes that refuse are:

  - `claim.suspended.operator` — a claim an operator suspended, which the upgrade queues to start again with no record of who stopped it

  - `claim.suspended.controller` — the same, where the controller suspended the claim

  - `claim.suspended.kept_phase_task` — a claim suspended by an operator, the controller or a release, whose pending task delivery keeps the phase it stopped in, which the upgrade loses

  - `claim.retired.stop_marked` — a retired claim that carries the write mark of its stop, which the upgrade drops, where a path of the new release would start the queued claim the upgrade makes of it with no new start written.
    `packages/daemon/internal/store/upgrade_precheck_stop_marked.sql` gives each such claim its `reason`, the first that holds:
    `S1`, its issue is out of the workflow;
    `R1`, boot or project resume starts it at its issue's open step;
    `R2`, admission sends it an entry an open run of its issue owes it;
    `R3`, a message to the root architect it is starts it;
    `S2`, none of these.
    Only `R1`, `R2` and `R3` refuse; `S1` and `S2` are reported.

  - `claim.retired.start_outlived` — a queued start of a claim that was retired at or after that start was written

  - `hold.person` — an issue or a plan task held with no hold reason or with `escalated`, that is, held for a person

  Every other class the upgrade touches appears under `reported` with its rows and issues, and never refuses.

The checks run in order, and the first one that refuses or that is `unknown` or `uninitialized` decides the status: `refused`, or `unknown` with that check's error.
A proven refusal outranks only a check after it that could not be read.
A check before it that could not be read, such as a writer the census cannot rule out or a legacy-wait guard it could not read, decides first, so the command prints `unknown` and exits 3: what it could not read may stop more than the refusal names, and must be resolved first.
Every check still runs whatever another answers, so the refusal's findings are printed in both orders, and both exits stop the upgrade.

The checks:

- `writer_census` refuses where another project's daemon writes this database, by its live hold or writer lock, and is `unknown` with `writer_unknown` where nothing shows whether a daemon writes it.
  It names each of three sources it finds, as one finding under migration 0 with `issues` empty: the projects the store records whose daemon holds no lock (`projects`, and `rows` their count), the sessions that hold this database's writer gate under a key no recorded project owns (`rows` their count), and the projects whose hold key a session holds that names no daemon (`projects`, and `rows` their count).
  A project the store records is one that `leader` or `daemon_boot` names.
  For the third source the census also reads the projects that `issues` and `claims` name, so a session that still holds a project's hold key is named after that project's `leader` and `daemon_boot` rows are gone.

- `legacy_agent_waits` refuses on each running retro wait that `20261218200127_legacy_agent_waits` stops at.

- `obsolete_holds` runs `packages/daemon/internal/store/obsolete_holds_precheck.sql` and refuses on each of its rows whose `rows` is not 0; [the rollback page of that migration](../rollbacks/20261223231252_obsolete_holds.md#when-the-upgrade-stops-at-this-migration) says how to end each hold.

- `suspension_preservation` reads each class of every guarded migration the store does not record, and refuses on the six whose rows carry a stop or a hold that the upgrade would lose: `claim.suspended.operator`, `claim.suspended.controller`, `claim.suspended.kept_phase_task`, `claim.retired.stop_marked`, `claim.retired.start_outlived` and `hold.person`, counting only the rows of issues still in the workflow.
  Of `claim.retired.stop_marked` it counts only the claims whose reason is `R1`, `R2` or `R3`.
  Every other class, the out-of-workflow rows of those six, and the `S2` claims of `claim.retired.stop_marked` go to `reported`.
  A class that cannot be read because no migration pending before its own could build the table or column it reads makes the check `unknown` with `schema`.
  So does `hold.person` on a store before `20261207052831`: it cannot be read until `20261207052831` and the migrations before it that build its columns run, and those migrations carry a held issue the store holds now into the rows it counts, so the daemon's boot checks it in the transaction of each guarded migration, from `20261218200127` on.
  A class whose table or column such a migration builds empty, or with a value no refusing class counts, is not read and not listed: the daemon's boot reads a refusing one again in the transaction of each guarded migration before its own, and stops at its own migration where it still cannot read it.

## What to do with the answer

- Exit 0: upgrade.

- Exit 2: do not upgrade.
  End what each finding names with the release before, and run the command again.

- Exit 3: do not upgrade; the store was not checked.
  `error` says what stopped the command: fix the file or the connection for `dsn_file`, `dsn_invalid`, `connect`, `permission` and `timeout`, and run again.
  `schema` means the store lacks a table or column a check reads: check that the file names the daemon's own database.
  `writer_unknown` means the census could not rule out a writer, and its findings under migration 0 name each source; the command has no way to learn that a daemon has left for good.
  Find the sessions that hold an advisory lock on this database with

  ```sql
  select a.pid, a.usename, a.application_name, a.client_addr, l.objsubid, l.classid, (l.classid::bigint << 32) | l.objid::bigint as key
  from pg_locks l join pg_stat_activity a on a.pid = l.pid
  where l.locktype = 'advisory' and l.granted and l.database = (select oid from pg_database where datname = current_database());
  ```

  Every login reads `pid`, `usename` and `application_name` for every session.
  `client_addr` reads null for a session of another role unless your login has `pg_read_all_stats`, so name the session by the first three.
  A project's hold key is `select hashtextextended('legion.daemon:<KEY>', 0)`, held with `objsubid` 1, and the writer gate is a lock with `objsubid` 2 and `classid` 1208002.

  Where `usename` and `application_name` do not say which process holds the lock, end its session by `pid` with `select pg_terminate_backend(<pid>)`.
  That needs a superuser for a superuser's session, and otherwise a member of the session's role or of `pg_signal_backend`.
  A process that connects again and takes the lock again shows in the next answer, so run the command again after you end it.

  Take the findings in this order, and run the command again after each step:

  - For a finding of a writer gate no recorded project owns: find the session that holds the gate with the query, stop the process it belongs to (its `usename` and `application_name` say which, or end the session by `pid`), and run the command again.

  - For a finding that names the projects whose hold key a session holds that names no daemon: find the session that holds that project's hold key with the query, stop the process it belongs to (its `usename` and `application_name` say which, or end the session by `pid`), and run the command again.
    Do this before you delete a row of that project: the census names that session only while the store names its project.

  - For a finding that names the projects the store records and no lock shows: stop that project's daemon everywhere it runs and each session the finding above names for that project, and run the command again.
    Then confirm `select project, epoch from leader` and `select project, max(started_at) from daemon_boot group by project` name no project you still serve from this database, delete the rows of the projects that have left (`delete from leader where project = '<KEY>'`, `delete from daemon_boot where project = '<KEY>'`), and run the command again.

  The daemon's boot refuses on the same answer, with the same findings, so the same steps let it migrate.
