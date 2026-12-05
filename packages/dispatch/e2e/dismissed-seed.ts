import type { Response } from "@playwright/test";

import type { MeInboxResponse } from "../web/src/api/types";
import { dismissInbox } from "./api";
import { agentRowId, replyRowId, seedBulkReplyThreads } from "./inbox-threads";

/**
 * The reader's dismissed threads at a person's scale: thousands of them, seeded in one batch.
 *
 * The threads are written as every bulk seed of Reply threads writes them: one statement into
 * `comments`, whose triggers write the reader's `user_threads` rows (`seedBulkReplyThreads`).
 * They are dismissed by the server's own writer, in one request: the Inbox's Dismiss under the
 * list's own narrowing, one issue and a mark (`POST /api/v1/me/inbox/dismiss`), which is what
 * **Select all** and Dismiss send. So each row carries the dismissal and the read mark that route
 * writes, and the store holds the dismissed and read tuples it states, as a person's own
 * dismissals leave them. A request per thread would be thousands of writes through the API, which
 * the suite's one worker cannot pay for.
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
  const { dismissed } = await dismissInbox(
    { dismiss_through: new Date().toISOString(), issue: issueKey },
    { login }
  );
  if (dismissed !== count) {
    throw new Error(`the dismissal of ${issueKey}'s ${count} threads changed ${dismissed}`);
  }
}

/** Whether `response` answers the Dismissed view's first page read: the one read's `dismissed`
 *  state with no cursor. */
export function isDismissedPage(response: Response): boolean {
  const url = new URL(response.url());
  return (
    url.pathname === "/api/v1/me/inbox" &&
    url.searchParams.get("state") === "dismissed" &&
    url.searchParams.get("cursor") === null
  );
}

/** The row ids one page of the Dismissed view's read answers, in its order: each entry's Reply
 *  or Agent row. */
export function pageIds(answer: MeInboxResponse): string[] {
  return (answer.entries ?? []).flatMap((entry) => {
    if (entry.thread !== undefined) return [replyRowId(entry.thread.thread_id)];
    return entry.agent === undefined ? [] : [agentRowId(entry.agent.thread_id)];
  });
}
