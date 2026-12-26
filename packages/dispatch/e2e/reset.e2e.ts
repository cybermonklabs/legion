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

const probe = "meaning_vectors_reset_row";
const builderName = "dispatch-e2e-reset-row-builder";

const probeStatements = [
  `create table ${probe} partition of meaning_vectors for values in ('reset-row')`,
  "create table reset_row_parent (k text) partition by list (k)",
  "create table reset_row_part partition of reset_row_parent for values in ('a')",
  "create function reset_row_slow(text) returns text language plpgsql immutable as $$ begin perform pg_sleep(0.05); return $1; end $$",
];

const probeRows = `insert into ${probe} (project_key, kind, id, owner_id, model, embedding)
  select 'reset-row', 'issue', 'RROW-' || g, 'RROW-' || g, 'reset-row', array_fill(0::real, array[1536])::halfvec(1536)
    from generate_series(1, 40) g`;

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
    const artifactId = await sql(
      `select id from artifacts where issue_key = '${pairsIssue}' and is_primary`
    );
    expect(
      await sql(`select subject_project from artifacts where id = '${artifactId}'`),
      "the document whose source the reset removes belongs to the seeded project"
    ).toBe("RSET");
    const commentId = await sql(
      `with written as (
        insert into comments (artifact_id, author, body)
          values ('${artifactId}', '{"kind":"user","id":"alice"}', 'Retained reset comment')
          returning id
      ) select id from written`
    );
    const commentSource = `select coalesce((select to_jsonb(s) from comment_list_mark_sources s
      where s.artifact_id = '${artifactId}' and s.comment_id = '${commentId}'), 'null'::jsonb)`;
    const expectedCommentSource = {
      issue_key: null,
      artifact_id: artifactId,
      comment_id: commentId,
      project_key: "RSET",
      owner: null,
      parties: null,
      target_project_keys: [],
      target_owner_required: false,
      target_parties: [],
      reader_person: null,
    };
    expect(
      JSON.parse(await sql(commentSource)),
      "before the reset, the real comment has a retained source with its complete protection"
    ).toEqual(expectedCommentSource);
    await sql(
      "begin",
      `update comments set body = 'Retained reset comment changed' where id = '${commentId}'`
    );
    const queuedSource = await sql(
      `select jsonb_build_object('kind', s.kind, 'artifact_id', s.artifact_id,
          'item_id', s.item_id, 'project_key', q.project_key,
          'before_project', s.source_before->>'project_key',
          'after_project', s.source_after->>'project_key',
          'retained_search', s.old_search <> ''::tsvector and s.old_search = q.old_search)
        from search_term_queue_sources s join search_term_queue q using (id)
        where s.xid = pg_current_xact_id() and s.kind = 'comment' and s.item_id = '${commentId}'`
    );
    await sql("commit");
    expect(
      JSON.parse(queuedSource),
      "the comment edit queues its actual old search vector and source protection before a worker can drain it"
    ).toEqual({
      kind: "comment",
      artifact_id: artifactId,
      item_id: commentId,
      project_key: "RSET",
      before_project: "RSET",
      after_project: "RSET",
      retained_search: true,
    });
    const commentSeq = await sql(
      `select seq from comment_list_marks where artifact_id = '${artifactId}' and comment_id = '${commentId}'`
    );
    const documentRevision = await sql(
      `select sum(weight) from question_document_revisions where artifact_id = '${artifactId}'`
    );
    const versionRevision = await sql(
      `select sum(weight) from question_version_revisions where artifact_id = '${artifactId}' and number = 1`
    );
    expect(BigInt(commentSeq), "the seeded comment has a committed deferred mark").toBeGreaterThan(
      0n
    );
    expect(BigInt(documentRevision), "the live document has a revision").toBeGreaterThan(0n);
    expect(
      BigInt(versionRevision),
      "the live document's first version has a revision"
    ).toBeGreaterThan(0n);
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

    expect(
      await sql(`select count(*) from artifacts where id = '${artifactId}'`),
      "the reset removed the document that supplied the retained witnesses"
    ).toBe("0");
    expect(
      await sql(`select count(*) from comments where id = '${commentId}'`),
      "the reset removed the comment that supplied the retained mark"
    ).toBe("0");
    expect(
      JSON.parse(await sql(commentSource)),
      "after the reset, the deleted comment's retained source still has its complete protection"
    ).toEqual(expectedCommentSource);
    expect(
      JSON.parse(
        await sql(`select coalesce((select to_jsonb(s) from comment_list_mark_scopes s
          where s.artifact_id = '${artifactId}'), 'null'::jsonb)`)
      ),
      "the reset retained the deleted document's list scope"
    ).toEqual({
      issue_key: null,
      artifact_id: artifactId,
      project_key: "RSET",
      owner: null,
      parties: null,
    });
    expect(
      JSON.parse(
        await sql(`select coalesce((select to_jsonb(m) - 'seq' from comment_list_marks m
          where m.artifact_id = '${artifactId}' and m.comment_id = '${commentId}'), 'null'::jsonb)`)
      ),
      "the deferred deletion mark keeps the deleted comment's source and copied protection"
    ).toEqual({
      ...expectedCommentSource,
      copied_project_keys: [],
      copied_owner_required: false,
      copied_parties: [],
      copied_reader_people: [],
    });
    expect(
      JSON.parse(
        await sql(`select coalesce((select to_jsonb(w) - 'seq' from comment_watermarks w
          where w.artifact_id = '${artifactId}'), 'null'::jsonb)`)
      ),
      "the deferred deletion watermark keeps the deleted list's protection"
    ).toEqual({
      issue_key: null,
      artifact_id: artifactId,
      project_key: "RSET",
      owner: null,
      parties: null,
    });
    expect(
      await sql(`select m.seq > ${commentSeq} and m.seq = w.seq
        from comment_list_marks m join comment_watermarks w using (artifact_id)
        where m.artifact_id = '${artifactId}' and m.comment_id = '${commentId}'`),
      "the reset's commit advanced the deleted comment's mark and watermark together"
    ).toBe("t");
    expect(
      JSON.parse(
        await sql(`select coalesce((select jsonb_build_object('artifact_id', removed.artifact_id,
            'document', (select bool_and(r.project_key is null and r.owner is not distinct from 'deployment'
                and r.parties is not distinct from '{}'::text[])
              and sum(r.weight) > ${documentRevision} and bool_or(r.xid = removed.removed_xid)
              from question_document_revisions r where r.artifact_id = removed.artifact_id),
            'version', (select bool_and(r.project_key is null and r.owner is not distinct from 'deployment'
                and r.parties is not distinct from '{}'::text[]) and sum(r.weight) > ${versionRevision}
              from question_version_revisions r where r.artifact_id = removed.artifact_id and r.number = 1),
            'owner', (select bool_and(r.project_key is null and r.owner is not distinct from 'deployment'
                and r.parties is not distinct from '{}'::text[]) and sum(r.weight) > 0
              from question_owner_revisions r where r.artifact_id = removed.artifact_id))
          from question_document_removals removed where removed.artifact_id = '${artifactId}'), 'null'::jsonb)`)
      ),
      "the retained document, version and comment-owner revisions have the reset's actual removal as their source"
    ).toEqual({ artifact_id: artifactId, document: true, version: true, owner: true });
    expect(
      await sql(`select count(*) from search_term_queue_sources
        where issue_key = '${pairsIssue}' or artifact_id = '${artifactId}'`),
      "the reset left no queued search-source residue for the scenario's issue or document"
    ).toBe("0");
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
    expect(
      await tablesTheResetMisses(),
      "the tables of the migrated schema the reset neither empties, reaches through a foreign key, deletes a scenario's rows from, writes back nor keeps with a reason"
    ).toEqual([]);
    await sql("begin", ...pairsStatements.slice(0, 2), ...taskCountStatements(2, 3), "commit");
    await expect
      .poll(() => sql(issueCountAndStamp), {
        message:
          "the server counted again, and stamped, the issue key and version the row wrote again after the reset",
      })
      .toBe(`1/2 at 1, stamped 1 ${taskProgressRule}`);

    await sql(...probeStatements, probeRows);
    expect(
      await tablesTheResetMisses(),
      `the tables the reset misses beside a partition of meaning_vectors, which it empties, and a partitioned table of the row's own, which it leaves`
    ).toEqual(["reset_row_parent", "reset_row_part"]);
    await sql("drop table reset_row_parent");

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
