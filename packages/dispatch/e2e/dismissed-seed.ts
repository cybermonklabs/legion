import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";
import type { MyThreadsV2 } from "@legion/contracts/dispatch-api-v2";
import type { Request, Response } from "@playwright/test";

import { listMyReplies, patchMarks } from "./api";
import { agentRowId, replyRowId, seedBulkReplyThreads } from "./inbox-threads";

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
  await seedBulkReplyThreads({ count, issueKey, login, olderThan, prefix });
  const { updated } = await patchMarks(
    { filter: { issue: issueKey }, set: { dismissed_through: new Date().toISOString() } },
    { login }
  );
  if (updated !== count) {
    throw new Error(`the dismissal of ${issueKey}'s ${count} threads changed ${updated}`);
  }
}

export function dismissedPageQuery(request: Request): URLSearchParams | null {
  const url = new URL(request.url());
  return request.method() === "GET" &&
    url.pathname === "/api/v2/me/threads" &&
    url.searchParams.get("state") === "dismissed"
    ? url.searchParams
    : null;
}

export function isDismissedPage(response: Response, before?: string): boolean {
  const query = dismissedPageQuery(response.request());
  return query !== null && query.get("before") === (before ?? null);
}

export function pageIds({ items }: MyThreadsV2): string[] {
  return (items ?? []).map((row) =>
    row.kind === "agent" ? agentRowId(row.thread_id) : replyRowId(row.thread_id)
  );
}

export async function countDismissedThreads(login = "alice"): Promise<number> {
  return (await listMyReplies({ kind: INBOX_THREAD_KINDS, state: "dismissed" }, { login })).total;
}
