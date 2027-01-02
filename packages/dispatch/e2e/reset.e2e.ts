/** @stack real
 *  The row stays on the real stack: its claim is `resetDatabase()` itself, on the harness's real
 *  Dispatch, the database that server migrated and the psql session a worker holds. */
import type { ChildProcessWithoutNullStreams } from "node:child_process";
import { once } from "node:events";

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { harnessApplicationName, spawnPsql, sql } from "./psql";
import { resetDatabase, tablesTheResetMisses } from "./reset";
import { dateIssueBack, sqlLiteral } from "./seed";
import { expect, test } from "./test";

const key = "hashtext('the abandoned reset of e2e/reset.e2e.ts')";
const thisDatabase = "(select oid from pg_database where datname = current_database())";

const taskProgressRule = "paragraph-task-markers-v1";

const pairsIssue = "RSET-1";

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

const issueCountAndStamp = `select i.tasks_done || '/' || i.tasks_total || ' at ' || i.tasks_version || ', stamped '
    || coalesce(r.counted_version || ' ' || r.rule, 'nothing')
  from issues i left join issue_task_progress_rules r on r.issue_key = i.key where i.key = '${pairsIssue}'`;

const loggedPairs = `select issue_key, actor->>'id' as session_id, min(created_at) as first_at from events
  where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null group by 1, 2`;

const pairsDiffer = `select count(*) from (
  (select issue_key, session_id, first_at from issue_sessions except all ${loggedPairs})
  union all
  (${loggedPairs} except all select issue_key, session_id, first_at from issue_sessions)) differing`;

async function expectPairsOfTheLog(when: string, pairs: string): Promise<void> {
  expect(await sql(pairsDiffer), `${when}, the rows issue_sessions differs from events by`).toBe(
    "0"
  );
  expect(
    await sql("select count(*) from issue_sessions"),
    `${when}, the pairs issue_sessions holds`
  ).toBe(pairs);
}

const scenarioRepo = "reset-row/read";

const scenarioRows = [
  `insert into check_state_pull_scope_owed (issue_key, generation) values ('${pairsIssue}', pg_current_xact_id())`,
  "insert into delivery_rank_order_wakes (project_key, advanced) values ('RSET', true)",
  `insert into project_repository_ids (project, repo, repository_id) values ('RSET', '${scenarioRepo}', 1)`,
  `insert into pull_request_heads (repo, number, head_sha, state)
    values ('${scenarioRepo}', 7, repeat('a', 40), 'open')`,
  `insert into pull_request_commit_read_heads (repo, number) values ('${scenarioRepo}', 7)`,
  `insert into repository_default_branch_read_retries (repo, retry_at) values ('${scenarioRepo}', now() + interval '1 hour')`,
  `insert into repository_default_branches (repo, default_branch, read_at) values ('${scenarioRepo}', 'main', now())`,
  `insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at)
    values ('${scenarioRepo}', 'main', 'reset-row', now())`,
];

const scenarioTables = [
  "check_state_pull_scope_owed",
  "delivery_rank_order_wakes",
  "project_repository_ids",
  "pull_request_commit_read_heads",
  "pull_request_heads",
  "repository_default_branch_read_retries",
  "repository_default_branches",
  "workflow_task_readiness_base_tips",
];

const scenarioTableProbes = scenarioTables
  .map((table) => `select '${table}' as name where exists (select from ${table})`)
  .join("\n  union all ");

const scenarioTablesHolding = `select coalesce(string_agg(name, ',' order by name collate "C"), '')
  from (${scenarioTableProbes}) holding`;

const watchedRepo = "reset-row/watched";

const legacyInstance = "00000000-0000-4000-8000-000000000025";

const keptSeeds = [
  `insert into qualified_need_legacy_instances (instance) values ('${legacyInstance}') on conflict do nothing`,
  `insert into workflow_task_readiness_repositories (repo) values ('${watchedRepo}') on conflict do nothing`,
];

const keptRows = `select (select coalesce(string_agg(singleton || ' ' || coalesce(fence::text, 'no fence') || ' '
      || coalesce(activated_at::text, 'not activated'), ','), 'no row') from qualified_need_activation)
  || '; ' || (select count(*) from qualified_need_legacy_instances where instance = '${legacyInstance}')
  || '; ' || (select count(*) from workflow_task_readiness_repositories where repo = '${watchedRepo}')`;

const keptState = "true no fence not activated; 1; 1";

const dutyLeaseNamespace = 0x4c4f4f50;

const ownerLockNamespace = 0x4f574e52;

const consumerLocks = [
  { namespace: dutyLeaseNamespace, key: `check-states:${pairsIssue}` },
  { namespace: ownerLockNamespace, key: "project:RSET" },
];

function consumerLockStatements(call: string): string {
  return consumerLocks
    .map(({ namespace, key }) => `select ${call}(${namespace}, hashtext('${key}'));\n`)
    .join("");
}

function consumerLocksHeld(applicationName: string): string {
  const locks = consumerLocks
    .map(
      ({ namespace, key }) => `(${namespace}::oid, (hashtext('${key}')::bigint & 4294967295)::oid)`
    )
    .join(", ");
  return `select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
    where l.locktype = 'advisory' and l.granted and l.objsubid = 2 and l.database = ${thisDatabase}
      and a.application_name = ${sqlLiteral(applicationName)} and (l.classid, l.objid) in (${locks})`;
}

const probe = "meaning_vectors_reset_row";
const builderName = "dispatch-e2e-reset-row-builder";
const buildGate = "hashtext('dispatch-e2e-reset-row-build')";

const endStaleSweep = "update meaning_vectors_stale_sweep set done = true, done_at = now()";

const probeStatements = [
  `create table ${probe} partition of meaning_vectors for values in ('reset-row')`,
  "create table reset_row_parent (k text) partition by list (k)",
  "create table reset_row_part partition of reset_row_parent for values in ('a')",
  `create function reset_row_gated(text) returns text language plpgsql immutable as $$ begin
    perform pg_advisory_xact_lock_shared(${buildGate}); return $1; end $$`,
];

const probeRows = `insert into ${probe} (project_key, kind, id, owner_id, model, embedding)
  select 'reset-row', 'issue', 'RROW-' || g, 'RROW-' || g, 'reset-row', array_fill(0::real, array[1536])::halfvec(1536)
    from generate_series(1, 40) g`;

async function startBuild(
  holder: ChildProcessWithoutNullStreams,
  builder: ChildProcessWithoutNullStreams,
  name: string
): Promise<void> {
  holder.stdin.write(`select pg_advisory_lock(${buildGate});\n`);
  await expect
    .poll(() => sql(`select pg_try_advisory_xact_lock_shared(${buildGate})`), {
      message: `the holder's psql closed the gate of the build of ${name}`,
    })
    .toBe("f");
  builder.stdin.write(`create index concurrently ${name} on ${probe} (reset_row_gated(id));\n`);
  await expect
    .poll(
      () =>
        sql(
          `select count(*) from pg_stat_progress_create_index b join pg_locks l on l.pid = b.pid
            where b.relid = '${probe}'::regclass and b.phase like 'building index%'
              and l.locktype = 'advisory' and not l.granted`
        ),
      { message: `the build of ${name} waits at its gate in its scan of ${probe}`, timeout: 15_000 }
    )
    .toBe("1");
}

function openBuildGate(holder: ChildProcessWithoutNullStreams): void {
  holder.stdin.write(`select pg_advisory_unlock(${buildGate});\n`);
}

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

test("a reset waits for a server that removes a table, then empties the rest", async () => {
  const removalName = "dispatch-e2e-reset-row-removal";
  const removal = spawnPsql(removalName);
  let removalErrors = "";
  removal.stderr.on("data", (chunk: Buffer) => {
    removalErrors += chunk.toString();
  });
  try {
    await sql(
      "create table public.search_coverage_issues (key text)",
      "insert into people (email) values ('carol')"
    );
    removal.stdin.write(`\\set ON_ERROR_STOP on
      begin;
      lock table public.search_upkeep_switched in exclusive mode;
      drop table public.search_coverage_issues;\n`);
    await expect
      .poll(
        () =>
          sql(`select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
            where l.relation = 'public.search_coverage_issues'::regclass and l.mode = 'AccessExclusiveLock'
              and l.granted and l.database = ${thisDatabase} and a.application_name = ${sqlLiteral(removalName)}`),
        { message: "the removal's psql dropped the table and has not committed" }
      )
      .toBe("1");
    removal.stdin.write(`do $$ begin
        while not exists (select from pg_locks where not granted and pg_backend_pid() = any (pg_blocking_pids(pid))) loop
          perform pg_sleep(0.01);
        end loop;
      end $$;
      commit;\n`);

    await resetDatabase();

    expect(removalErrors, "what the removal's psql wrote to its standard error").toBe("");
    expect(
      await sql("select to_regclass('public.search_coverage_issues') is null"),
      "the removal committed while the reset waited"
    ).toBe("t");
    expect(
      await sql("select string_agg(email, ',' order by email) from people"),
      "the reset emptied the tables that are left"
    ).toBe("alice,bob");
  } finally {
    removal.kill("SIGKILL");
    await sql("drop table if exists public.search_coverage_issues");
  }
});

test("a reset ends the backend of a reset its row gave up on, then empties the database", async () => {
  const holderName = "dispatch-e2e-reset-row-holder";
  const holder = spawnPsql(holderName);
  const abandoned = spawnPsql();
  const builder = spawnPsql(builderName);
  let builderErrors = "";
  builder.stderr.on("data", (chunk: Buffer) => {
    builderErrors += chunk.toString();
  });
  let spawnError: Error | undefined;
  for (const child of [holder, abandoned, builder]) {
    child.on("error", (error) => {
      spawnError ??= error;
    });
  }
  try {
    await sql("insert into people (email) values ('carol')");
    await sql(
      `insert into podview_metric_refreshes (metric, attempted_at, held_until)
        values ('spend', now(), 'infinity'), ('turns', now(), 'infinity')
        on conflict (metric) do update
        set attempted_at = excluded.attempted_at, held_until = excluded.held_until`,
      `insert into podview_metric_cache (metric, session_id, asked_at)
        values ('spend', 'reset-probe', now())`
    );
    await sql(...pairsStatements);
    await expectPairsOfTheLog("after a multi-row insert of session events", "2");
    await dateIssueBack(pairsIssue, "12 hours");
    await expectPairsOfTheLog("after dateIssueBack", "2");
    expect(
      await sql("select count(*) from issue_sessions where first_at > now() - interval '12 hours'"),
      "after dateIssueBack, the pairs whose first time is within the 12 hours it moved them out of"
    ).toBe("0");
    await sql(
      ...taskCountStatements(1, 2),
      `insert into issue_task_progress_rules (issue_key, counted_version, rule)
        values ('${pairsIssue}', 1, ${sqlLiteral(taskProgressRule)})
        on conflict (issue_key) do update set counted_version = excluded.counted_version, rule = excluded.rule`
    );
    expect(await sql(issueCountAndStamp), "before the reset, the issue's count and its stamp").toBe(
      `1/2 at 1, stamped 1 ${taskProgressRule}`
    );
    let switchRecord: string | undefined;
    let activatedBeforeReset = "";
    if ((await sql("select to_regclass('public.search_upkeep_switched') is not null")) === "t") {
      await sql("insert into search_upkeep_switched default values on conflict do nothing");
      switchRecord = await sql("select xmin from search_upkeep_switched");
      await expect
        .poll(() => sql("select activated_at is not null from search_upkeep_state where id"), {
          message: "the real server activates search upkeep before the reset",
        })
        .toBe("t");
      activatedBeforeReset = await sql(
        "select activated_at::text from search_upkeep_state where id"
      );
      expect(
        await sql("select not public.search_upkeep_kept_triggers_stand()"),
        "the permanently switched fixture no longer depends on legacy coverage upkeep"
      ).toBe("t");
      expect(
        await sql(`select count(*) from pg_class c join pg_namespace n on n.oid = c.relnamespace
          where n.nspname = 'public' and c.relname in (
            'search_coverage_counts', 'search_coverage_deltas',
            'search_coverage_issues', 'embedding_issue_sources')`),
        "the browser stack starts without the older search upkeep's tables"
      ).toBe("0");
      await sql(
        `insert into embedding_queue (kind, id, text_snapshot, content_hash, next_attempt_at)
          values ('issue', '${pairsIssue}', 'Text the reset removes with its source',
            'reset-queued-text', 'infinity')
          on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot,
            content_hash = excluded.content_hash, next_attempt_at = excluded.next_attempt_at`
      );
      expect(
        await sql(`select exists(select from embedding_queue where kind = 'issue' and id = '${pairsIssue}')
          and exists(select from issues where key = '${pairsIssue}')`),
        "the fixture holds queued text and the source that the reset must empty together"
      ).toBe("t");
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
    holder.stdin.write(consumerLockStatements("pg_advisory_lock"));
    await expect
      .poll(() => sql(consumerLocksHeld(holderName)), {
        message:
          "the holder's psql took the lease the check states settler and the owner lock the rank order worker each delete under",
      })
      .toBe("2");
    await sql(...scenarioRows, ...keptSeeds);
    expect(
      await sql(scenarioTablesHolding),
      "before the reset, the tables that hold the rows a scenario's work wrote"
    ).toBe(scenarioTables.join(","));
    expect(
      await sql(keptRows),
      "before the reset, the rollout's row, the legacy process and the watched repository"
    ).toBe(keptState);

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
    expect(
      await sql(`select coalesce(string_agg(metric, ',' order by metric), '')
        from podview_metric_refreshes
        where attempted_at = '-infinity' and held_until = '-infinity'`),
      "the reset cleared both refresh leases without removing the migration's rows"
    ).toBe("spend,turns");
    expect(
      await sql("select count(*) from podview_metric_cache"),
      "the reset took the cached pod metrics"
    ).toBe("0");
    if (switchRecord !== undefined) {
      expect(
        await sql("select xmin from search_upkeep_switched"),
        "the reset kept the row that records the switch to search upkeep, not one the server wrote again"
      ).toBe(switchRecord);
      expect(
        await sql("select marking from search_upkeep_state where id"),
        "the reset keeps source marking enabled after physical removal"
      ).toBe("t");
      expect(
        await sql(
          `select count(*) from embedding_queue where kind = 'issue' and id = '${pairsIssue}'`
        ),
        "the reset removes queued text together with its deleted source"
      ).toBe("0");
      await expect
        .poll(
          () =>
            sql(`select marking and activated_at > ${sqlLiteral(activatedBeforeReset)}::timestamptz
              from search_upkeep_state where id`),
          { message: "the real server reactivates search upkeep after the reset" }
        )
        .toBe("t");
    }
    expect(
      await sql(scenarioTablesHolding),
      "the tables that still hold the rows a scenario's work wrote after the reset"
    ).toBe("");
    expect(
      await sql(keptRows),
      "the rollout's row, the legacy process and the watched repository the reset keeps"
    ).toBe(keptState);
    expect(
      await tablesTheResetMisses(),
      "the tables of the migrated schema the reset neither empties, reaches through a foreign key, deletes a scenario's rows from, writes back nor keeps with a reason"
    ).toEqual([]);
    holder.stdin.write(consumerLockStatements("pg_advisory_unlock"));
    await expect
      .poll(() => sql(consumerLocksHeld(holderName)), {
        message:
          "the holder's psql gave back the settler's lease and the rank order worker's owner lock",
      })
      .toBe("0");
    await sql("begin", ...pairsStatements.slice(0, 2), ...taskCountStatements(2, 3), "commit");
    await expect
      .poll(() => sql(issueCountAndStamp), {
        message:
          "the server counted again, and stamped, the issue key and version the row wrote again after the reset",
      })
      .toBe(`1/2 at 1, stamped 1 ${taskProgressRule}`);

    await sql(endStaleSweep, ...probeStatements, probeRows);
    expect(
      await tablesTheResetMisses(),
      `the tables the reset misses beside a partition of meaning_vectors, which it empties, and a partitioned table of the row's own, which it leaves`
    ).toEqual(["reset_row_parent", "reset_row_part"]);
    await sql("drop table reset_row_parent");

    await startBuild(holder, builder, "reset_row_control");
    const control = sql(
      "do $$ begin perform 1; lock table meaning_vectors in access exclusive mode; end $$"
    ).then(() => "", String);
    await expect
      .poll(
        () =>
          sql(`select count(*) from pg_locks where relation = '${probe}'::regclass
            and mode = 'AccessExclusiveLock' and not granted`),
        { message: `the DO block waits for the build's lock on ${probe}` }
      )
      .toBe("1");
    openBuildGate(holder);
    const controlError = await control;
    await builtIndex("reset_row_control");
    expect(
      `${controlError}\n${builderErrors}`,
      "ACCESS EXCLUSIVE on meaning_vectors from a DO block beside a concurrent build on its partition: the DO block's error, then the build's"
    ).toContain("deadlock detected");
    await sql("drop index if exists reset_row_control");
    builderErrors = "";

    await startBuild(holder, builder, "reset_row_built");
    await resetDatabase();
    const runningAfterReset = await sql(
      `select count(*) from pg_stat_progress_create_index where relid = '${probe}'::regclass`
    );
    openBuildGate(holder);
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
      "drop function if exists reset_row_gated(text)",
      `delete from qualified_need_legacy_instances where instance = '${legacyInstance}'`,
      `delete from workflow_task_readiness_repositories where repo = '${watchedRepo}'`
    );
  }
});
