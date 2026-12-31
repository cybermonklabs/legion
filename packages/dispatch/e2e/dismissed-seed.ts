import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";
import type { Request, Response } from "@playwright/test";

import type { MyRepliesResponse } from "../web/src/api/types";
import { dismissInbox, listMyReplies } from "./api";
import { stackValue } from "./harness-ports";
import {
  agentRowId,
  bulkReplyThreadsInsert,
  replyRowId,
  seedBulkReplyThreads,
} from "./inbox-threads";
import { withDatabase } from "./pg-url";
import { createServerDatabase, dropDatabase, openPsql, type PsqlConnection, sqlAt } from "./psql";
import { sqlLiteral } from "./seed";
import { expect } from "./test";

const corpusSnapshot = `create temp table corpus (relation text, rows bigint, data jsonb);
do $$
declare item record;
begin
  for item in
    select n.nspname, c.relname, c.relkind
    from pg_class c join pg_namespace n on n.oid = c.relnamespace
    where c.relkind in ('r', 'p', 'S') and c.relpersistence <> 't'
      and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg_toast%'
    order by n.nspname, c.relname
  loop
    if item.relkind = 'S' then
      execute format(
        'insert into corpus select $1, 1, jsonb_build_array(to_jsonb(r)) from
         (select last_value, log_cnt, is_called from %I.%I) r', item.nspname, item.relname
      ) using format('%I.%I', item.nspname, item.relname);
    else
      execute format(
        'insert into corpus select $1, count(*), coalesce(jsonb_agg(pg_temp.normalize_seed_row($1, to_jsonb(r)) order by pg_temp.normalize_seed_row($1, to_jsonb(r))), ''[]''::jsonb) from only %I.%I r',
        item.nspname, item.relname
      ) using format('%I.%I', item.nspname, item.relname);
    end if;
  end loop;
end $$;
select jsonb_build_array(relation, rows, data::text) from corpus order by relation;`;

function stableComparisonInsert(insert: string): string {
  return insert
    .replace(
      "comments (issue_key, author, body, created_at)",
      "comments (id, issue_key, author, body, created_at)"
    )
    .replace("select 'CORE-1',", "select md5('dismissed-root:' || g::text)::uuid, 'CORE-1',")
    .replace("now()", "timestamptz '2020-01-01T00:00:00Z'")
    .replace(
      "comments (issue_key, author, body, reply_to, created_at)",
      "comments (id, issue_key, author, body, reply_to, created_at)"
    )
    .replace(
      "select 'CORE-1',",
      "select md5('dismissed-reply:' || roots.id::text)::uuid, 'CORE-1',"
    );
}

type RelationRows = [string, number, string];

async function readFixtureSnapshot(
  db: PsqlConnection,
  seedTime: string,
  xid: string,
  count: number
): Promise<Map<string, string>> {
  await db.query(
    "create temp table seed_inputs (relation text, field text, own_value text)",
    `insert into seed_inputs values
      ('public.comment_block_state', 'owed_at', ${sqlLiteral(seedTime)}),
      ('public.comment_block_state', 'windows_owed_at', ${sqlLiteral(seedTime)}),
      ('public.refs_forms_owed', 'enqueued_at', ${sqlLiteral(seedTime)}),
      ('public.refs_grammar_owed', 'enqueued_at', ${sqlLiteral(seedTime)}),
      ('public.search_term_queue', 'xid', ${sqlLiteral(xid)})`,
    `create function pg_temp.normalize_seed_row(name text, row_value jsonb) returns jsonb
     language sql stable as $$
       select row_value || coalesce((
         select jsonb_object_agg(field, jsonb_build_object('seedInput', field))
         from seed_inputs where relation = name and row_value ->> field = own_value
       ), '{}'::jsonb)
     $$`
  );
  const raw = await db.query(corpusSnapshot);
  const inputs = JSON.parse(
    await db.query(`
    select jsonb_agg(jsonb_build_array(i.relation, i.field,
      (select count(*) from jsonb_array_elements(c.data) entry
       where entry -> i.field = jsonb_build_object('seedInput', i.field))
    ) order by i.relation, i.field)
    from seed_inputs i join corpus c using (relation)
  `)
  ) as [string, string, number][];
  expect(inputs).toHaveLength(5);
  for (const [relation, field, matches] of inputs) {
    expect(matches, `${relation}.${field} contains the recorded seed transaction's value`).toBe(
      2 * count
    );
  }
  const result = new Map<string, string>();
  for (const line of raw.split("\n")) {
    if (!line.startsWith("[")) continue;
    const [name, total, rows] = JSON.parse(line) as RelationRows;
    expect(result.has(name), name).toBe(false);
    result.set(name, JSON.stringify([total, rows]));
  }
  expect(result.size, "all stored relations and sequences").toBeGreaterThan(400);
  return result;
}

async function fixtureArm(
  server: string,
  label: string,
  witness: string,
  count: number
): Promise<Map<string, string>> {
  const name = `dismissed_probe_${label}`;
  const started = performance.now();
  await sqlAt(server, [`create database ${name} template dismissed_probe_baseline`]);
  const db = openPsql(withDatabase(server, name));
  try {
    await db.query("begin");
    const [stamp, xid] = JSON.parse(
      await db.query("select jsonb_build_array(now(), pg_current_xact_id()::xid::text)")
    ) as [string, string];
    if (label === "indexed") await db.query("set local enable_seqscan = off");
    await db.query(witness);
    if (label === "indexed") await db.query("set local plan_cache_mode = force_generic_plan");
    await db.query("commit");
    const marks = JSON.parse(
      await db.query(`
      select jsonb_build_array(
        (select count(*) from comments where issue_key = 'CORE-1'),
        (select count(*) from user_threads where issue_key = 'CORE-1' and login = 'alice'),
        (select count(*) from comment_list_marks where issue_key = 'CORE-1'),
        (select seq from comment_watermarks where issue_key = 'CORE-1')
      )
    `)
    ) as number[];
    expect(marks, `${label} seed comments, threads, marks and watermark`).toEqual([
      2 * count,
      count,
      2 * count,
      3 * count,
    ]);
    if (label === "indexed") {
      await db.query("set session_replication_role = replica");
      const changed = await db.query(`
          update comment_list_marks m set seq = w.seq + 1
          from comments c, comment_watermarks w
          where (m.comment_id, m.issue_key) = (c.id, c.issue_key) and w.issue_key = c.issue_key
            and c.issue_key = 'CORE-1' and c.body = 'Mirror root 1'
          returning m.seq
        `);
      expect(changed.split("\n")[0]).toBe(String(3 * count + 1));
      await db.query("reset session_replication_role");
    }
    const rows = await readFixtureSnapshot(db, stamp, xid, count);
    console.log(
      `Dismissed fixture ${label} equivalence setup ${(performance.now() - started).toFixed(0)} ms`
    );
    return rows;
  } finally {
    db.close();
    await dropDatabase(server, name);
  }
}

async function compareDismissedFixture(
  server: string,
  insert: string,
  count: number
): Promise<void> {
  const witness = stableComparisonInsert(insert);
  expect(witness).toContain("select md5('dismissed-root:'");
  expect(witness).toContain("select md5('dismissed-reply:'");
  await createServerDatabase(server, "dismissed_probe_baseline");
  try {
    await sqlAt(withDatabase(server, "dismissed_probe_baseline"), [
      "insert into projects(key, name, default_assignee) values ('CORE', 'Core', 'alice')",
      `insert into issues(key, project_key, number, title, rank, created_by)
       values ('CORE-1','CORE',1,'Mirror retries','U','{"kind":"user","id":"alice"}')`,
    ]);
    const plain = await fixtureArm(server, "plain", witness, count);
    const indexed = await fixtureArm(server, "indexed", witness, count);
    expect([...indexed.keys()]).toEqual([...plain.keys()]);
    const differing = [...plain.keys()].filter((name) => plain.get(name) !== indexed.get(name));
    expect(differing, "the indexed Dismissed seed matches every stored row").toEqual([]);
    console.log(`Dismissed fixture verified ${plain.size} stored relations and sequences`);
  } finally {
    await dropDatabase(server, "dismissed_probe_baseline");
  }
}

export async function seedDismissedThreads({
  count,
  issueKey,
  login = "alice",
  olderThan = 0,
  prefix,
  observe,
  reuseDeferredPlans = false,
  verifyIndexSeed = false,
}: {
  count: number;
  issueKey: string;
  login?: string;
  olderThan?: number;
  prefix: string;
  observe?:
    | ((phase: "before seed" | "before dismiss" | "after dismiss") => Promise<void>)
    | undefined;
  reuseDeferredPlans?: boolean;
  verifyIndexSeed?: boolean;
}): Promise<void> {
  if (observe) await observe("before seed");
  if (verifyIndexSeed) {
    const url = stackValue(process.env, "DATABASE_URL");
    if (url === undefined) throw new Error("the Dismissed fixture probe needs its worker Postgres");
    await compareDismissedFixture(
      withDatabase(url, "postgres"),
      bulkReplyThreadsInsert({ count, issueKey: "CORE-1", login, olderThan, prefix }),
      count
    );
  }
  await seedBulkReplyThreads({
    count,
    issueKey,
    login,
    olderThan,
    prefix,
    reuseDeferredPlans,
    preferSeedIndexes: verifyIndexSeed,
  });
  if (observe) await observe("before dismiss");
  const { dismissed } = await dismissInbox(
    { dismiss_through: new Date().toISOString(), issue: issueKey },
    { login }
  );
  if (observe) await observe("after dismiss");
  if (dismissed !== count) {
    throw new Error(`the dismissal of ${issueKey}'s ${count} threads changed ${dismissed}`);
  }
}

export function dismissedPageQuery(request: Request): URLSearchParams | null {
  const url = new URL(request.url());
  return request.method() === "GET" &&
    url.pathname === "/api/v1/me/replies" &&
    url.searchParams.get("state") === "dismissed"
    ? url.searchParams
    : null;
}

export function isDismissedPage(response: Response, cursor?: string): boolean {
  return dismissedPageQuery(response.request())?.get("cursor") === (cursor ?? null);
}

export function pageIds(answer: MyRepliesResponse): string[] {
  return (answer.rows ?? []).map((row) =>
    row.kind === "agent" ? agentRowId(row.thread_id) : replyRowId(row.thread_id)
  );
}

export async function countDismissedThreads(login = "alice"): Promise<number> {
  let counted = 0;
  let cursor: string | undefined;
  do {
    const page = await listMyReplies(
      { kind: INBOX_THREAD_KINDS, state: "dismissed", ...(cursor === undefined ? {} : { cursor }) },
      { login }
    );
    counted += page.rows?.length ?? 0;
    cursor = page.next_cursor ?? undefined;
  } while (cursor !== undefined);
  return counted;
}
