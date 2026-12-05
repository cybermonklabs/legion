import type { Page } from "@playwright/test";

import type { LandingResponse, MyRepliesResponse } from "../web/src/api/types";
import { dismissInbox } from "./api";
import { agentRowId, replyRowId, seedBulkReplyThreads } from "./inbox-threads";
import { isLanding } from "./landing";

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

/** The Dismissed view's first page as a cold load of `/?show=dismissed` reads it: the landing's
 *  `page.inbox.dismissed`, which the page seeds as that page (`web/src/api/queries.ts`,
 *  `seedInboxPage`), so it sends no read of that page of its own. */
export async function firstDismissedPage(page: Page): Promise<MyRepliesResponse> {
  const landed = page.waitForResponse((response) => isLanding(new URL(response.url())));
  await page.goto("/?show=dismissed");
  const answer = (await (await landed).json()) as LandingResponse;
  const dismissed = answer.page.inbox?.dismissed ?? null;
  if (dismissed === null) {
    throw new Error("the landing of /?show=dismissed carries no first page of the Dismissed view");
  }
  return dismissed;
}

/** The row ids one page of the Dismissed view's read answers, in its order. */
export function pageIds(answer: MyRepliesResponse): string[] {
  return (answer.rows ?? []).map((row) =>
    row.kind === "agent" ? agentRowId(row.thread_id) : replyRowId(row.thread_id)
  );
}
