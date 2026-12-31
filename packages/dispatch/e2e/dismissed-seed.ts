import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";
import type { Request, Response } from "@playwright/test";

import type { MyRepliesResponse } from "../web/src/api/types";
import { dismissInbox, listMyReplies } from "./api";
import { agentRowId, replyRowId, seedBulkReplyThreads } from "./inbox-threads";

const THREADS_IN_A_STATEMENT = 1_000;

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
  const parts: number[] = [];
  for (let written = 0; written < count; written += THREADS_IN_A_STATEMENT) {
    const began = performance.now();
    await seedBulkReplyThreads({
      count: Math.min(THREADS_IN_A_STATEMENT, count - written),
      issueKey,
      login,
      olderThan: olderThan + 2 * written,
      prefix,
    });
    parts.push(Math.round(performance.now() - began));
  }
  if (count === 5_000) {
    const began = performance.now();
    const ended = await seedBulkReplyThreads({ count, issueKey, login, olderThan: 20_000, prefix }).then(
      () => "was written",
      (error: unknown) => `failed: ${String(error).slice(0, 300)}`
    );
    const whole = Math.round(performance.now() - began);
    throw new Error(`TIMES parts ${parts.join(" ")} ms; one whole statement ${ended} in ${whole} ms`);
  }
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
