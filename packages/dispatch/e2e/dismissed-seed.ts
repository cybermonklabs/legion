import type { MyRepliesResponse } from "@legion/contracts";
import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";
import type { MyThreadsV2 } from "@legion/contracts/dispatch-api-v2";
import type { Request, Response } from "@playwright/test";
import { dismissInbox, listMyReplies } from "./api";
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
  const { dismissed } = await dismissInbox(
    { dismiss_through: new Date().toISOString(), issue: issueKey },
    { login }
  );
  if (dismissed !== count) {
    throw new Error(`the dismissal of ${issueKey}'s ${count} threads changed ${dismissed}`);
  }
}

export const DISMISSED_READS = /\/api\/v2\/me\/threads(?:\?|$)/;

export function dismissedPageQuery(request: Request): URLSearchParams | null {
  const url = new URL(request.url());
  return request.method() === "GET" &&
    url.pathname === "/api/v2/me/threads" &&
    url.searchParams.get("state") === "dismissed"
    ? url.searchParams
    : null;
}

export function dismissedCursor(request: Request): string | null | undefined {
  return dismissedPageQuery(request)?.get("before");
}

export function isDismissedPage(response: Response, cursor?: string): boolean {
  return dismissedCursor(response.request()) === (cursor ?? null);
}

export async function readDismissedPage(response: Response): Promise<MyRepliesResponse> {
  const page: MyThreadsV2 = await response.json();
  const rows = page.items ?? [];
  const last = rows.at(-1);
  const full =
    last !== undefined && rows.length === page.limit && typeof last.dismissed_at === "string";
  return {
    as_of: page.as_of,
    limit: page.limit,
    offset: page.offset,
    rows,
    total: page.total ?? rows.length,
    ...(full ? { next_cursor: `${last.dismissed_at},${last.thread_id}` } : {}),
  };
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
