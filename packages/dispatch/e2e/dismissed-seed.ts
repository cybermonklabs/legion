import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";
import type { Request, Response } from "@playwright/test";

import type { MyRepliesResponse } from "../web/src/api/types";
import { dismissInbox, listMyReplies } from "./api";
import { agentRowId, replyRowId, seedBulkReplyThreads } from "./inbox-threads";
import { sql } from "./psql";

export function u1prof(step: string, since: number): number {
  const now = Date.now();
  console.log(`U1PROF ${step} ${now - since} ms`);
  return now;
}

export async function u1snapshot(at: string): Promise<void> {
  const started = Date.now();
  const active = await sql(
    `select coalesce(application_name, '') || ' | ' || state || ' | ' || left(regexp_replace(query, '\\s+', ' ', 'g'), 140) from pg_stat_activity where datname = current_database() and state <> 'idle' and pid <> pg_backend_pid()`
  );
  const tables = await sql(
    `select relname || ' live=' || n_live_tup || ' ins=' || n_tup_ins || ' del=' || n_tup_del from pg_stat_user_tables where n_tup_ins + n_tup_del > 0 order by n_tup_ins + n_tup_del desc limit 30`
  );
  console.log(`U1PROF snapshot ${at} (${Date.now() - started} ms)\nactive:\n${active}\ntables:\n${tables}`);
}

export async function seedDismissedThreads({
  count,
  issueKey,
  login = "alice",
  olderThan = 0,
  prefix,
}: {
  count: number;
  issueKey: string;
  login?: string;
  olderThan?: number;
  prefix: string;
}): Promise<void> {
  let at = Date.now();
  await seedBulkReplyThreads({ count, issueKey, login, olderThan, prefix });
  at = u1prof(`insert ${count} threads`, at);
  await u1snapshot("after insert");
  at = Date.now();
  const { dismissed } = await dismissInbox(
    { dismiss_through: new Date().toISOString(), issue: issueKey },
    { login }
  );
  u1prof(`dismiss ${count} threads`, at);
  await u1snapshot("after dismiss");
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
  let pages = 0;
  const all = Date.now();
  do {
    const at = Date.now();
    const page = await listMyReplies(
      { kind: INBOX_THREAD_KINDS, state: "dismissed", ...(cursor === undefined ? {} : { cursor }) },
      { login }
    );
    counted += page.rows?.length ?? 0;
    cursor = page.next_cursor ?? undefined;
    pages += 1;
    u1prof(`count page ${pages} (${page.rows?.length ?? 0} rows)`, at);
    if (pages === 1 || pages === 13) await u1snapshot(`count page ${pages}`);
  } while (cursor !== undefined);
  u1prof(`count ${pages} pages, ${counted} rows`, all);
  return counted;
}
