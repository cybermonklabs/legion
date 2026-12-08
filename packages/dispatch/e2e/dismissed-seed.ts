import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";
import type { Page, Request, Response } from "@playwright/test";

import type { LandingResponse, MyRepliesResponse } from "../web/src/api/types";
import { dismissInbox, listMyReplies } from "./api";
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

/** The parameters of a Dismissed page request, or null for another request. */
export function dismissedPageQuery(request: Request): URLSearchParams | null {
  const url = new URL(request.url());
  return request.method() === "GET" &&
    url.pathname === "/api/v1/me/replies" &&
    url.searchParams.get("state") === "dismissed"
    ? url.searchParams
    : null;
}

/** Matches the first page unless a cursor names the next page. */
export function isDismissedPage(response: Response, cursor?: string): boolean {
  return dismissedPageQuery(response.request())?.get("cursor") === (cursor ?? null);
}

/** The matched landing response and its non-null Dismissed first page as a cold load of
 *  `/?show=dismissed` reads it: `page.inbox.dismissed`, which the page seeds as that page
 *  (`web/src/api/queries.ts`, `seedInboxPage`), so it sends no read of that page of its own. */
export async function firstDismissedPage(
  page: Page
): Promise<{ response: Response; answer: MyRepliesResponse }> {
  const landed = page.waitForResponse((response) => isLanding(new URL(response.url())));
  await page.goto("/?show=dismissed");
  const response = await landed;
  const landing = (await response.json()) as LandingResponse;
  const answer = landing.page.inbox?.dismissed ?? null;
  if (answer === null) {
    throw new Error("the landing of /?show=dismissed carries no first page of the Dismissed view");
  }
  return { response, answer };
}

/** The row ids one page of the Dismissed view's read answers, in its order. */
export function pageIds(answer: MyRepliesResponse): string[] {
  return (answer.rows ?? []).map((row) =>
    row.kind === "agent" ? agentRowId(row.thread_id) : replyRowId(row.thread_id)
  );
}

/** Count the reader's dismissed threads through the view's own cursor, without a `limit`. */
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
