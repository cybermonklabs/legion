/**
 * The Conversation's read of the issue's comments (dispatch://INFRA-7630): every page of the paged
 * comments route (`GET /api/v1/issues/{key}/comments?order=activity`, `{threads, before,
 * remaining}`), walked by the tab from the newest activity down, so the tab draws the newest
 * threads while the older pages are still out rather than waiting for one read of every comment.
 * The route answers no comment on an ask: those are the ask's, and come with the asks read
 * (`thread.replies`).
 */
import type { CommentThreadPage, CommentThreadRow } from "@legion/contracts";
import { MAX_THREAD_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";
import { type InfiniteData, infiniteQueryOptions, replaceEqualDeep } from "@tanstack/react-query";

import { api } from "../../api/client";
import { queryRetry } from "../../api/query-client";
import type { CommentWithTrees } from "../../api/types";
import { isOlderBuild } from "../issue-page/threads/thread-reads";
import { EVENT_FRESH } from "../refs/reference-target";

/** The pages the read holds, each `before` the parameter of the page under it. */
export type ConversationCommentPages = InfiniteData<CommentThreadPage>;

/** A page read is retried as every read of the page is (`queryRetry`), but an older build's bare
 *  list, which a read again would reach as likely as not (`isOlderBuild`). */
function pageRetry(failureCount: number, error: unknown): boolean {
  return !isOlderBuild(error) && queryRetry(failureCount, error);
}

/** Every comment `pages` holds, by id: each thread's root and its replies. */
function commentsById(pages: ConversationCommentPages): Map<string, CommentWithTrees> {
  const byId = new Map<string, CommentWithTrees>();
  for (const page of pages.pages) {
    for (const row of page.threads ?? []) {
      byId.set(row.comment.id, row.comment);
      for (const reply of row.replies ?? []) byId.set(reply.id, reply);
    }
  }
  return byId;
}

/** Whether two lists hold the same objects in the same places. */
function sameMembers<T>(previous: readonly T[] | null, next: readonly T[] | null): boolean {
  if (previous === next) return true;
  if (previous === null || next === null || previous.length !== next.length) return false;
  return next.every((item, index) => item === previous[index]);
}

/**
 * The structural sharing of the Conversation's pages, by comment id rather than by place. The
 * pages are the newest activity first, so a new comment moves every thread under it down by one,
 * and TanStack's own sharing, which matches the old answer to the new one place by place, would
 * hand every comment a new object and draw every card again. Here each comment, root or reply,
 * whose new value is deep-equal to the one the read held under its id keeps that object, a
 * thread whose root and replies are all kept keeps its row, a page of kept rows keeps its page,
 * and an answer of kept pages is the answer the read held.
 */
export function shareCommentsById(previous: unknown, next: unknown): unknown {
  const before = previous as ConversationCommentPages | undefined;
  const after = next as ConversationCommentPages;
  if (before === undefined || before === after) return after;
  const kept = commentsById(before);
  const keep = (comment: CommentWithTrees): CommentWithTrees => {
    const old = kept.get(comment.id);
    return old === undefined ? comment : replaceEqualDeep(old, comment);
  };
  const rows = new Map<string, CommentThreadRow>();
  for (const page of before.pages) {
    for (const row of page.threads ?? []) rows.set(row.comment.id, row);
  }
  const pages = after.pages.map((page, index): CommentThreadPage => {
    const threads =
      page.threads === null
        ? null
        : page.threads.map((row): CommentThreadRow => {
            const comment = keep(row.comment);
            const replies = row.replies === null ? null : row.replies.map(keep);
            const old = rows.get(row.comment.id);
            return old !== undefined &&
              old.comment === comment &&
              old.last_activity_at === row.last_activity_at &&
              sameMembers(old.replies, replies)
              ? old
              : { ...row, comment, replies };
          });
    const old = before.pages[index];
    return old !== undefined &&
      old.before === page.before &&
      old.remaining === page.remaining &&
      sameMembers(old.threads, threads)
      ? old
      : { ...page, threads };
  });
  return sameMembers(before.pages, pages) && sameMembers(before.pageParams, after.pageParams)
    ? before
    : { pageParams: after.pageParams, pages };
}

/** The issue's flat list of comments by id, for each list the cache has held. */
const flatListsById = new WeakMap<readonly CommentWithTrees[], Map<string, CommentWithTrees>>();

/**
 * `page`, with each comment, root or reply, that is deep-equal to the one of its id the issue's
 * flat list holds as that list's object. The flat list is the margin's read (`useMarginItems`,
 * `["comments", key]` exact), which the issue's default tab draws before the reader opens the
 * Conversation, and the route shapes a page's comments as it shapes the list's (`CommentWithTrees`
 * in both), so without this the page holds every comment and its display trees a second time
 * beside the list's: on the largest issue, thousands of them (dispatch://INFRA-7630). A comment
 * that differs from the list's keeps the page's values (`replaceEqualDeep`, which shares only
 * the parts the two hold alike), and with no list in the cache the page is kept as read.
 */
function shareWithFlatList(page: CommentThreadPage, flat: unknown): CommentThreadPage {
  if (!Array.isArray(flat) || flat.length === 0 || page.threads === null) return page;
  const list = flat as readonly CommentWithTrees[];
  const byId = flatListsById.get(list) ?? new Map(list.map((comment) => [comment.id, comment]));
  flatListsById.set(list, byId);
  const keep = (comment: CommentWithTrees): CommentWithTrees => {
    const listed = byId.get(comment.id);
    return listed === undefined ? comment : replaceEqualDeep(listed, comment);
  };
  return {
    ...page,
    threads: page.threads.map(
      (row): CommentThreadRow => ({
        ...row,
        comment: keep(row.comment),
        replies: row.replies === null ? null : row.replies.map(keep),
      })
    ),
  };
}

/** The Conversation's read of `issueKey`'s comment threads, every thread whoever wrote in it, the
 *  most a page holds (`MAX_THREAD_PAGE_LIMIT`), so the largest issue's walk is a dozen requests:
 *  each page's parameter is the `before` of the page above it. Each page shares its comments with
 *  the issue's flat list where the two hold them alike (`shareWithFlatList`). Under
 *  `["comments", key]`, so every refresh of the issue's comments (`api/event-refresh.ts`, a
 *  write's own) reads it again, and a correction writes into its pages (`THREADS_PAGE_FAMILIES`,
 *  `api/corrected-post.ts`). */
export const conversationCommentsQuery = (issueKey: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["comments", issueKey, "threads", { view: "conversation" }],
    queryFn: async ({ client, pageParam }) =>
      shareWithFlatList(
        await api.listCommentThreads(issueKey, {
          before: pageParam ?? undefined,
          limit: MAX_THREAD_PAGE_LIMIT,
        }),
        client.getQueryData(["comments", issueKey])
      ),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
    structuralSharing: shareCommentsById,
  });

/** Every comment the pages hold, as the issue's flat list reads them: each thread's root, then its
 *  replies. */
export function pagedComments(pages: ConversationCommentPages | undefined): CommentWithTrees[] {
  return (pages?.pages ?? []).flatMap((page) =>
    (page.threads ?? []).flatMap((row) => [row.comment, ...(row.replies ?? [])])
  );
}

/**
 * The newest activity the pages have not read past: while another page follows and the last read
 * of a next page did not fail, the `last_activity_at` of the last thread of the last page read,
 * else undefined. Every thread the route has not answered yet is at or before it, so a card at or
 * after it is in its place for good, and the next page only adds cards below it.
 */
export function activityFrontier(
  pages: ConversationCommentPages | undefined,
  nextPageFailed: boolean
): string | undefined {
  const last = pages?.pages.at(-1);
  if (last === undefined || last.before === null || nextPageFailed) return undefined;
  for (let index = (pages?.pages.length ?? 0) - 1; index >= 0; index -= 1) {
    const thread = pages?.pages[index]?.threads?.at(-1);
    if (thread !== undefined) return thread.last_activity_at;
  }
  return undefined;
}
