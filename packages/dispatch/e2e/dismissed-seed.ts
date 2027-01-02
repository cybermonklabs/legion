import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";
import type { MyThreadsV2 } from "@legion/contracts/dispatch-api-v2";
import type { Request, Response } from "@playwright/test";
import { dismissInbox, listMyThreads } from "./api";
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

export function dismissedPageQuery(request: Request): URLSearchParams | null {
  const url = new URL(request.url());
  return request.method() === "GET" &&
    url.pathname === "/api/v2/me/threads" &&
    url.searchParams.get("state") === "dismissed"
    ? url.searchParams
    : null;
}

export function isDismissedPage(response: Response, before?: string): boolean {
  return dismissedPageQuery(response.request())?.get("before") === (before ?? null);
}

/** The `before` that reads the page below this one; undefined when this page is not full. */
export function pageBelow({ items, limit }: MyThreadsV2): string | undefined {
  const last = items?.length === limit ? items.at(-1) : undefined;
  return last === undefined ? undefined : `${last.dismissed_at},${last.thread_id}`;
}

export function pageIds(answer: MyThreadsV2): string[] {
  return (answer.items ?? []).map((row) =>
    row.kind === "agent" ? agentRowId(row.thread_id) : replyRowId(row.thread_id)
  );
}

export async function countDismissedThreads(login = "alice"): Promise<number> {
  let counted = 0;
  let before: string | undefined;
  do {
    const page = await listMyThreads(
      { before, kind: INBOX_THREAD_KINDS, state: "dismissed" },
      { login }
    );
    counted += page.items?.length ?? 0;
    before = pageBelow(page);
  } while (before !== undefined);
  return counted;
}
