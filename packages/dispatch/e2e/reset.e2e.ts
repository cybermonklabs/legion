/** @stack real
 *  The row stays on the real stack for the reason its exemption in e2e/no-browser-rows.ts gives:
 *  its claim is `resetDatabase()` itself, on the harness's real Dispatch, the database that
 *  server migrated and the psql session a worker holds. */
import type { ChildProcessWithoutNullStreams } from "node:child_process";
import { once } from "node:events";

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { harnessApplicationName, spawnPsql, sql } from "./psql";
import { resetDatabase, tablesTheResetMisses } from "./reset";
import { dateIssueBack, sqlLiteral } from "./seed";
import { expect, test } from "./test";

// The reset its row gave up on, which the comment above `resetDatabaseOnce` (e2e/reset.ts) tells
// of. This row stands one up and requires the next reset to end it and empty the database:
//
// - The abandoned reset is a psql under the harness's name (`harnessApplicationName`) that holds
//   ACCESS EXCLUSIVE on agent_read_tokens, the first table the reset locks, inside a statement that
//   does not end on its own: it waits for an advisory lock a second psql holds.
// - That psql is ended with SIGTERM, as the worker's exit ends the harness's own psql, and its
//   backend is read still running its statement.
// - `resetDatabase()` then has to finish, the abandoned backend has to be gone, the holder's
//   backend has to be alive, and a person the row wrote has to be gone with the rest.
//
// The row also holds the reset to the table the events' triggers keep, `issue_sessions` (migration
// 20261204124950): each (issue, session) pair a session event names, with the first time of the
// pair. Before the reset the row writes session events as a scenario's seeds do, a multi-row bare
// `INSERT INTO events` (e2e/scale-seed.ts writes its events the same way), and dates the issue back
// (`dateIssueBack`, an `UPDATE events SET created_at`), and requires the table to equal what
// `events` holds, grouped, after each. After the reset the table has to hold no row, since a pair a
// reset left would stand for a session of an issue the next row writes again under the same key.
//
// The row holds the reset to the task counts' rule stamps too (`issue_task_progress_rules`,
// migration 20261209152803), which no foreign key ties to an issue: before the reset it gives the
// issue a spec, a count of the spec's version 1 and that count's stamp, and after the reset the
// table has to hold no row. It then writes the same issue key with the same spec version again,
// with a count an earlier reading rule took of it and no stamp, and the count has to read as
// drift by the server's predicate (`issueCountIsDrift`, docs.TaskProgressDrift), which the
// server's reconciliation counts again at its next start; a stamp the reset left would vouch for
// that count. The server runs that reconciliation at its start alone, so the row reads the
// predicate rather than waiting for a count.
//
// The row holds the reset to the append-only CI report tables too (migration 20261221021155),
// whose row triggers refuse the delete that empties the others: before the reset it writes a row
// into each of the five, and after the reset each has to hold none.
//
// And the row holds the reset to every table of the schema the server migrated: each base or
// partitioned table of `public` has to be in one of the reset's six groups (the comment above
// `tables`, e2e/reset.ts), or be a partition of a table the reset empties, and the row fails naming
// each table in none, whether or not it holds a row (`tablesTheResetMisses`), since a table empty
// now is one the next row can write. A partition the row attaches to meaning_vectors, which the
// reset empties, is not named, and a partitioned table of its own with a partition, which the
// reset leaves, is named with that partition: that is the control.
//
// Last, the row runs a reset beside a CREATE INDEX CONCURRENTLY on that partition, as the server
// builds each partition's index (rowLocked, e2e/reset.ts, says why the reset locks meaning_vectors
// in ROW EXCLUSIVE): the reset has to finish, empty the partition, and leave the build to finish
// with a valid index. Its control runs ACCESS EXCLUSIVE on meaning_vectors from a DO block beside
// another such build, and one of the two has to fail with "deadlock detected". The index
// expression sleeps for each row, so each build's first pass over the partition takes seconds (its
// validating pass forms the expression only for a row the first pass did not index), and the lock
// comes while the build holds the partition, before it waits for older snapshots.
//
// The holder of the advisory lock is a psql under another name, as a server process or a person's
// session is: the reset may not end it, and it holds no table the reset locks, so it is what keeps
// the abandoned statement running and nothing more. Neither psql's statement names a time: the
// abandoned one ends when the reset ends its backend, and the holder when the row closes its
// stdin, which psql reads as the end of its input. Every query of the row reads this database
// alone, as the reset's own queries do: the server's activity view holds every database's sessions.
//
// Without the reset's terminate the reset waits for agent_read_tokens for as long as the abandoned
// backend lives, which is to the row's deadline, and its last line on the worker's stderr names the
// table and that backend. A terminate that took every backend of the database would take the
// holder's too, which the row reads.
const key = "hashtext('the abandoned reset of e2e/reset.e2e.ts')";
const thisDatabase = "(select oid from pg_database where datname = current_database())";

/** The rule the server reads task items by, which each stamp it writes names
 *  (docs.TaskProgressRule, packages/envoy/internal/dispatch/docs/task_progress.go). */
const taskProgressRule = "paragraph-task-markers-v1";

const pairsIssue = "RSET-1";

const reportTables = [
  "ci_target_reports",
  "ci_target_rows",
  "ci_selection_reports",
  "ci_selection_rows",
  "ci_report_overflow",
];
/** One row in each of the report tables: a target report and its row, a selection report and its
 *  row, and an overflow mark. */
const reportStatements = [
  `with report as (
    insert into ci_target_reports
      (project_key,repository,commit_sha,job,unit,bazel_configuration,run_id,run_attempt,check_run_id,invocation,header)
    values ('RSET','acme/reset','${"1".repeat(40)}','bazel','reset','',1,1,1,'reset','{}')
    returning id)
  insert into ci_target_rows (report_id,target,records,summaries)
    select id,'//reset:test','[]','[]' from report`,
  `with report as (
    insert into ci_selection_reports (project_key,repository,commit_sha,base_sha,bazel_configuration,header)
    values ('RSET','acme/reset','${"1".repeat(40)}','${"2".repeat(40)}','','{}')
    returning id)
  insert into ci_selection_rows (report_id,target,selected,tags)
    select id,'//reset:test',false,'[]' from report`,
  `insert into ci_report_overflow (kind,repository,commit_sha,target)
    values ('target','acme/reset','${"1".repeat(40)}','//reset:test')`,
];

/** The statements that write the issue the pairs are of and its events, in one multi-row insert:
 *  two sessions, the first with two events, and a person's event, which names no pair. */
const pairsStatements = [
  "insert into projects (key, name, default_assignee) values ('RSET', 'The reset row', 'alice')",
  `insert into issues (key, project_key, number, title, status, priority, created_by, rank)
    values ('${pairsIssue}', 'RSET', 1, 'The pairs a reset forgets', 'todo', 1,
            '{"kind":"system","id":"e2e-seed"}', 'U')`,
  `insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
    ('${pairsIssue}', 1, 'message.created', '{"kind":"session","id":"reset-row-a"}', '{}', false, now() - interval '3 hours'),
    ('${pairsIssue}', 2, 'message.created', '{"kind":"session","id":"reset-row-a"}', '{}', false, now() - interval '2 hours'),
    ('${pairsIssue}', 3, 'message.created', '{"kind":"session","id":"reset-row-b"}', '{}', false, now() - interval '1 hour'),
    ('${pairsIssue}', 4, 'message.created', '{"kind":"user","id":"alice"}', '{}', false, now())`,
];

/** The statements that give the issue the pairs are of a primary spec whose version 1 holds two
 *  task items, one of them checked, and store `done` of `total` as the issue's count of that
 *  version, with no stamp. */
function taskCountStatements(done: number, total: number): string[] {
  return [
    `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
      values ('${pairsIssue}', 'RSET', 'spec', 'spec.md', 'doc', true, '{"kind":"system","id":"e2e-seed"}')`,
    `insert into artifact_versions (artifact_id, number, markdown, authors)
      select id, 1, ${sqlLiteral(fixture("tasks").markdown)}, '[]' from artifacts
        where issue_key = '${pairsIssue}' and is_primary`,
    `update issues set tasks_done = ${done}, tasks_total = ${total}, tasks_version = 1 where key = '${pairsIssue}'`,
  ];
}

/** The issue's stored count and its stamp, as one line. */
const issueCountAndStamp = `select i.tasks_done || '/' || i.tasks_total || ' at ' || i.tasks_version || ', stamped '
    || coalesce(r.counted_version || ' ' || r.rule, 'nothing')
  from issues i left join issue_task_progress_rules r on r.issue_key = i.key where i.key = '${pairsIssue}'`;

/** Whether the issue's stored count is drift, "true" or "false", by the server's predicate
 *  (docs.TaskProgressDrift, packages/envoy/internal/dispatch/docs/task_progress.go): a count that
 *  names another version than its spec's latest, or that no stamp of the server's rule vouches
 *  for. */
const issueCountIsDrift = `select (i.tasks_version is distinct from (
      select coalesce(max(v.number), 0) from artifacts a join artifact_versions v on v.artifact_id = a.id
      where a.issue_key = i.key and a.is_primary)
    or not exists (select 1 from issue_task_progress_rules r
      where r.issue_key = i.key and r.counted_version = i.tasks_version and r.rule = ${sqlLiteral(taskProgressRule)}))::text
  from issues i where i.key = '${pairsIssue}'`;

/** The pairs `events` holds as the Legion facts read them (legion's `sessionWrote`): the first time
 *  of each (issue, session) pair a session event names. */
const loggedPairs = `select issue_key, actor->>'id' as session_id, min(created_at) as first_at from events
  where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null group by 1, 2`;

/** How many rows `issue_sessions` and the pairs `events` holds differ by, in either direction. */
const pairsDiffer = `select count(*) from (
  (select issue_key, session_id, first_at from issue_sessions except all ${loggedPairs})
  union all
  (${loggedPairs} except all select issue_key, session_id, first_at from issue_sessions)) differing`;

/** Requires `issue_sessions` to equal `events`' pairs, and to hold `pairs` of them. */
async function expectPairsOfTheLog(when: string, pairs: string): Promise<void> {
  expect(await sql(pairsDiffer), `${when}, the rows issue_sessions differs from events by`).toBe(
    "0"
  );
  expect(
    await sql("select count(*) from issue_sessions"),
    `${when}, the pairs issue_sessions holds`
  ).toBe(pairs);
}

/** The partition of meaning_vectors the row attaches, and its psql that builds the index on it:
 *  a session under another name than the harness's, as the server's build is, so the reset may
 *  not end it. */
const probe = "meaning_vectors_reset_row";
const builderName = "dispatch-e2e-reset-row-builder";

/** The partition, a partitioned table of the row's own with a partition (the schema check's
 *  control), and the index expression, which sleeps 50 ms a row. */
const probeStatements = [
  `create table ${probe} partition of meaning_vectors for values in ('reset-row')`,
  "create table reset_row_parent (k text) partition by list (k)",
  "create table reset_row_part partition of reset_row_parent for values in ('a')",
  "create function reset_row_slow(text) returns text language plpgsql immutable as $$ begin perform pg_sleep(0.05); return $1; end $$",
];

/** The 40 vectors that make a build's first pass over the partition take 2 s. */
const probeRows = `insert into ${probe} (project_key, kind, id, owner_id, model, embedding)
  select 'reset-row', 'issue', 'RROW-' || g, 'RROW-' || g, 'reset-row', array_fill(0::real, array[1536])::halfvec(1536)
    from generate_series(1, 40) g`;

/** Starts a concurrent build of the index `name` on the partition in `builder`, and waits until it
 *  scans the partition, holding SHARE UPDATE EXCLUSIVE on it. */
async function startBuild(builder: ChildProcessWithoutNullStreams, name: string): Promise<void> {
  builder.stdin.write(`create index concurrently ${name} on ${probe} (reset_row_slow(id));\n`);
  await expect
    .poll(
      () =>
        sql(
          `select count(*) from pg_stat_progress_create_index
            where relid = '${probe}'::regclass and phase like 'building index%'`
        ),
      { message: `the build of ${name} scans ${probe}`, timeout: 15_000 }
    )
    .toBe("1");
}

/** Waits until the builder's statement has ended, and answers whether the index `name` is valid:
 *  `true`, `false`, or `none` where there is no index of that name. */
async function builtIndex(name: string): Promise<string> {
  await expect
    .poll(
      () =>
        sql(
          `select count(*) from pg_stat_activity where datname = current_database()
            and application_name = ${sqlLiteral(builderName)} and state <> 'idle'`
        ),
      { message: `the build of ${name} ended`, timeout: 30_000 }
    )
    .toBe("0");
  return sql(
    `select coalesce((select indisvalid::text from pg_index where indexrelid = to_regclass(${sqlLiteral(name)})), 'none')`
  );
}

test("a reset ends the backend of a reset its row gave up on, then empties the database", async () => {
  const holderName = "dispatch-e2e-reset-row-holder";
  const holder = spawnPsql(holderName);
  const abandoned = spawnPsql();
  const builder = spawnPsql(builderName);
  // What the builder's psql reports, which holds a build's error.
  let builderErrors = "";
  builder.stderr.on("data", (chunk: Buffer) => {
    builderErrors += chunk.toString();
  });
  // A psql that could not be started is an `error` of its child: held here rather than thrown at
  // the process, and thrown by the first poll, which a started psql answers.
  let spawnError: Error | undefined;
  for (const child of [holder, abandoned, builder]) {
    child.on("error", (error) => {
      spawnError ??= error;
    });
  }
  try {
    await sql("insert into people (email) values ('carol')");
    // Session events written as a seed writes them, and dated back as a scenario dates one: the
    // table the events' triggers keep follows each write.
    await sql(...pairsStatements);
    await expectPairsOfTheLog("after a multi-row insert of session events", "2");
    await dateIssueBack(pairsIssue, "12 hours");
    await expectPairsOfTheLog("after dateIssueBack", "2");
    expect(
      await sql("select count(*) from issue_sessions where first_at > now() - interval '12 hours'"),
      "after dateIssueBack, the pairs whose first time is within the 12 hours it moved them out of"
    ).toBe("0");
    // The issue's spec, a count of its version 1 and that count's stamp, as the server writes them.
    await sql(
      ...taskCountStatements(1, 2),
      `insert into issue_task_progress_rules (issue_key, counted_version, rule)
        values ('${pairsIssue}', 1, ${sqlLiteral(taskProgressRule)})
        on conflict (issue_key) do update set counted_version = excluded.counted_version, rule = excluded.rule`
    );
    expect(await sql(issueCountAndStamp), "before the reset, the issue's count and its stamp").toBe(
      `1/2 at 1, stamped 1 ${taskProgressRule}`
    );
    await sql(...reportStatements);
    for (const table of reportTables) {
      expect(await sql(`select count(*) from ${table}`), `the row wrote a row into ${table}`).toBe(
        "1"
      );
    }
    holder.stdin.write(`select pg_advisory_lock(${key});\n`);
    await expect
      .poll(
        () => {
          if (spawnError !== undefined) throw spawnError;
          return sql(
            `select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
              where l.locktype = 'advisory' and l.granted and l.database = ${thisDatabase}
                and a.datname = current_database() and a.application_name = ${sqlLiteral(holderName)}`
          );
        },
        { message: "the holder's psql took its advisory lock" }
      )
      .toBe("1");

    abandoned.stdin.write(
      `begin;\nlock table agent_read_tokens in access exclusive mode;\nselect pg_advisory_lock(${key});\n`
    );
    let pid = "";
    await expect
      .poll(
        async () => {
          pid = await sql(
            `select a.pid from pg_locks l join pg_stat_activity a on a.pid = l.pid
              where l.relation = 'agent_read_tokens'::regclass and l.mode = 'AccessExclusiveLock'
                and l.granted and l.database = ${thisDatabase} and a.datname = current_database()
                and a.application_name = ${sqlLiteral(harnessApplicationName)}
                and a.wait_event_type = 'Lock' and a.wait_event = 'advisory'`
          );
          return pid;
        },
        {
          message:
            "the abandoned reset holds agent_read_tokens inside a statement still running, waiting for the advisory lock",
        }
      )
      .not.toBe("");

    const ended = once(abandoned, "exit");
    abandoned.kill("SIGTERM");
    await ended;
    expect(
      await sql(`select state from pg_stat_activity where pid = ${pid}`),
      `the backend ${pid} goes on with its statement once its psql is gone, as an abandoned reset's does`
    ).toBe("active");

    await resetDatabase();

    await expect
      .poll(() => sql(`select count(*) from pg_stat_activity where pid = ${pid}`), {
        message: `the reset ended the abandoned backend ${pid}`,
      })
      .toBe("0");
    expect(
      await sql(
        `select count(*) from pg_stat_activity
          where datname = current_database() and application_name = ${sqlLiteral(holderName)}`
      ),
      "the reset spared the holder's backend, a session under another name than the harness's"
    ).toBe("1");
    expect(
      await sql("select string_agg(email, ',' order by email) from people"),
      "the reset took the person the row wrote and wrote back the people the scenarios act as"
    ).toBe("alice,bob");
    expect(
      await sql(`select count(*) from events where issue_key = '${pairsIssue}'`),
      "the reset took the events of the issue the row wrote"
    ).toBe("0");
    await expectPairsOfTheLog("after the reset", "0");
    expect(
      await sql("select count(*) from issue_task_progress_rules"),
      "the reset took the task counts' stamps"
    ).toBe("0");
    for (const table of reportTables) {
      expect(await sql(`select count(*) from ${table}`), `the reset emptied ${table}`).toBe("0");
    }
    expect(
      await tablesTheResetMisses(),
      "the tables of the migrated schema the reset neither empties, reaches through a foreign key, deletes a scenario's rows from, writes back nor keeps with a reason"
    ).toEqual([]);
    // The same issue key and spec version written again, with the count an earlier reading rule
    // took of that version and no stamp: a stamp the reset left would vouch for that count, and
    // the server's next start would leave it standing.
    await sql(...pairsStatements.slice(0, 2), ...taskCountStatements(2, 3));
    expect(
      await sql(issueCountAndStamp),
      "the issue key and version the row wrote again after the reset, with no stamp"
    ).toBe("2/3 at 1, stamped nothing");
    expect(
      await sql(issueCountIsDrift),
      "the count the row wrote again after the reset is drift, which the server's next start counts again"
    ).toBe("true");

    await sql(...probeStatements, probeRows);
    expect(
      await tablesTheResetMisses(),
      `the tables the reset misses beside a partition of meaning_vectors, which it empties, and a partitioned table of the row's own, which it leaves`
    ).toEqual(["reset_row_parent", "reset_row_part"]);
    await sql("drop table reset_row_parent");

    // The control: ACCESS EXCLUSIVE on meaning_vectors from a DO block, as the reset took it on
    // every table it empties, beside a build on its partition.
    await startBuild(builder, "reset_row_control");
    let controlError = "";
    try {
      await sql(
        "do $$ begin perform 1; lock table meaning_vectors in access exclusive mode; end $$"
      );
    } catch (error) {
      controlError = String(error);
    }
    await builtIndex("reset_row_control");
    expect(
      `${controlError}\n${builderErrors}`,
      "ACCESS EXCLUSIVE on meaning_vectors from a DO block beside a concurrent build on its partition: the DO block's error, then the build's"
    ).toContain("deadlock detected");
    await sql("drop index if exists reset_row_control");
    builderErrors = "";

    await startBuild(builder, "reset_row_built");
    await resetDatabase();
    // Read at once, and held to after the build's own result, which says more where it failed.
    const runningAfterReset = await sql(
      `select count(*) from pg_stat_progress_create_index where relid = '${probe}'::regclass`
    );
    expect(
      await builtIndex("reset_row_built"),
      `whether the build beside the reset made a valid index (the build's psql said: ${builderErrors || "nothing"})`
    ).toBe("true");
    expect(builderErrors, "what the build beside the reset reported").toBe("");
    expect(
      runningAfterReset,
      "builds still running on the partition when the reset ended, which is what puts the reset beside one"
    ).toBe("1");
    expect(
      await sql(`select count(*) from ${probe}`),
      "the vectors the reset left in a partition of meaning_vectors"
    ).toBe("0");
  } finally {
    abandoned.kill("SIGTERM");
    // A holder or builder that already exited fired its `exit` before this line, and one that
    // never started fires none, so only one still running is waited for. The builder's psql ends
    // once a build it still runs has ended.
    for (const child of [holder, builder]) {
      if (child.exitCode === null && child.signalCode === null && spawnError === undefined) {
        const closed = once(child, "exit");
        child.stdin.end();
        await closed;
      }
    }
    await sql(
      `drop table if exists ${probe}`,
      "drop table if exists reset_row_parent",
      "drop function if exists reset_row_slow(text)"
    );
  }
});
