/**
 * The reads of one thread an opened record makes (dispatch://INFRA-6935, S10): the thread's
 * newest 200 replies (`REPLIES_PAGE`), how many stand before them, and each earlier page of 200
 * only when the reader asks for it (`threads/reply-pages.ts`). R12's lookups read the first page
 * under the same keys, so the record a lookup found opens with no second read. Each key stands
 * under a prefix an event of the thread refreshes (`api/event-refresh.ts`): a comment event
 * refreshes `["comment", <its thread's head>]`, an ask event and an ask comment's event
 * `["ask-thread", <ask>]`, and a message event `["issue-message", <issue>]`, so a write that lands
 * reads each page again.
 */
import { queryOptions } from "@tanstack/react-query";

import { api } from "../../../api/client";
import type { AskRead, CommentRead, MessageRead } from "../../../api/types";
import { REPLIES_PAGE, type ReplyPageRead } from "../../threads/reply-pages";
import type { ThreadRecord } from "./thread-records";

/** One page of a thread's replies, as the read of its kind answers it. */
export type RecordPage = AskRead | CommentRead | MessageRead;

/** The newest page of an ask's thread: the ask card's own read under Threads
 *  (`AskCardProps.repliesPage`), which this key shares. */
export const askPageQuery = (id: string | undefined, limit = REPLIES_PAGE) =>
  queryOptions<RecordPage>({
    queryFn: () => api.getAsk(id ?? "", { replies_limit: limit }),
    queryKey: ["ask-thread", id, "replies", limit],
  });

/** The newest page of the replies of the comment `id`. */
export const commentPageQuery = (id: string | undefined, limit = REPLIES_PAGE) =>
  queryOptions<RecordPage>({
    queryFn: () => api.getComment(id ?? "", { replies_limit: limit }),
    queryKey: ["comment", id, "replies", limit],
  });

/** The newest page of the conversation of the message `id`, read by any message id in it, under
 *  the issue's message key. */
export const messagePageQuery = (key: string, id: string | undefined, limit = REPLIES_PAGE) =>
  queryOptions<RecordPage>({
    queryFn: () => api.getMessageThread(id ?? "", { replies_limit: limit }),
    queryKey: ["issue-message", key, "thread", id, "replies", limit],
  });

/** Whether `record` is a record of an ask's thread: the ask's, or one a reply with a quote begins
 *  among the ask's comments. */
function ofAsk(record: ThreadRecord): boolean {
  return record.kind === "ask" || (record.kind === "comment" && record.root.ask_id !== null);
}

/** The newest page of the thread `record` is of, under the issue `key`: its ask's, its first
 *  comment's or its conversation's, by its thread's id. */
export function recordPageQuery(record: ThreadRecord, key: string) {
  if (ofAsk(record)) return askPageQuery(record.thread);
  return record.kind === "message"
    ? messagePageQuery(key, record.thread)
    : commentPageQuery(record.thread);
}

/** The read of the page of `record`'s thread before the position `before` an earlier page of it
 *  answered, under the first page's key with that position after it, kept as long as the first
 *  page is: an event of the thread refreshes both under the one prefix. */
export function recordEarlierPage(
  record: ThreadRecord,
  key: string,
  before: string
): ReplyPageRead<RecordPage> {
  const page = { replies_before: before, replies_limit: REPLIES_PAGE };
  const queryKey = [...recordPageQuery(record, key).queryKey, before];
  const staleTime = Number.POSITIVE_INFINITY;
  if (ofAsk(record)) return { queryFn: () => api.getAsk(record.thread, page), queryKey, staleTime };
  return record.kind === "message"
    ? { queryFn: () => api.getMessageThread(record.thread, page), queryKey, staleTime }
    : { queryFn: () => api.getComment(record.thread, page), queryKey, staleTime };
}
