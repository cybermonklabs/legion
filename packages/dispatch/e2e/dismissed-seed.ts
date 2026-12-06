import type { Response } from "@playwright/test";

import type { MyThreadsV2 } from "../web/src/api/types";
import { patchMarks } from "./api";
import { agentRowId, replyRowId, seedBulkReplyThreads } from "./inbox-threads";

/**
 * The reader's dismissed threads at a person's scale: thousands of them, seeded in one batch.
 *
 * The threads are written as every bulk seed of Reply threads writes them: one statement into
 * `comments`, whose triggers write the reader's `user_threads` rows (`seedBulkReplyThreads`).
 * They are dismissed by the server's own writer, in one request: `PATCH /api/v2/me/marks` under
 * one issue's narrowing as `filter`, with `set.dismissed_through`. That is the filter body the
 * Inbox sends only for Move to Inbox from the paged Dismissed view, under **Select all** (with
 * `set.dismissed: false` beside the mark); a Dismiss on the page sends its rows as `items`. So
 * each row carries the dismissal and the read mark that route writes, and the store holds the
 * dismissed and read tuples it states, as a person's own dismissals leave them. A request per
 * thread would be thousands of writes through the API, which the suite's one worker cannot pay
 * for.
 */

/** Seeds `count` threads on `issueKey` for `login` and dismisses all of them in one request.
 *  `olderThan` and `prefix` are `seedBulkReplyThreads`' own. Fails unless the route dismissed
 *  exactly `count` threads, so the issue must hold no other thread in the reader's Inbox. */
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

/** Whether `response` answers the Dismissed view's first page read. */
export function isDismissedPage(response: Response): boolean {
  const url = new URL(response.url());
  return (
    url.pathname === "/api/v2/me/threads" &&
    url.searchParams.get("state") === "dismissed" &&
    url.searchParams.get("before") === null
  );
}

/** The row ids one page of the Dismissed view's read answers, in its order. */
export function pageIds(answer: MyThreadsV2): string[] {
  return (answer.items ?? []).map((row) =>
    row.kind === "agent" ? agentRowId(row.thread_id) : replyRowId(row.thread_id)
  );
}
