/**
 * The Conversation's read of the issue's comments: every page of the paged comments route
 * (`GET /api/v1/issues/{key}/comments?order=activity`, `{threads, before, remaining}`), walked by
 * the tab from the newest activity down, so the tab draws the newest threads while the older
 * pages are still out rather than waiting for one read of every comment.
 * While a release rolls out, a build from before the pages can answer any of those reads, the
 * first or a later one, with the route's bare list, every comment of the issue, which the read
 * holds as its one page (`wholeListPage`, `wholeAlone`).
 * The route answers no comment on an ask: those are the ask's, and come with the asks read
 * (`thread.replies`).
 */
import type { CommentThreadPage, CommentThreadRow } from "@legion/contracts";
import { MAX_THREAD_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";
import { type InfiniteData, infiniteQueryOptions, replaceEqualDeep } from "@tanstack/react-query";
import { useMemo } from "react";

import { pageRetry } from "../../api/query-client";
import { readerOf } from "../../api/read-purpose";
import type { CommentWithTrees } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { EVENT_FRESH } from "../refs/reference-target";
import { commentThreads, sameObjects } from "./conversation-model";

interface ConversationCommentThread extends CommentThreadRow {
  /** A previously read row omitted by the current, non-atomic cursor walk. */
  readonly carried?: true;
}

interface ConversationCommentPage extends CommentThreadPage {
  threads: ConversationCommentThread[] | null;
  /** A page made of a build's bare list (`wholeListPage`): every thread of the issue. */
  readonly whole?: true;
}

/** The pages the read holds, each `before` the parameter of the page under it. */
export type ConversationCommentPages = InfiniteData<ConversationCommentPage>;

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

/** Each comment as the read keeps it: the object `held` holds under its id, with the parts that
 *  differ taken from the comment (`replaceEqualDeep`), or the comment itself where `held` holds
 *  none. */
function keptAs(
  held: ReadonlyMap<string, CommentWithTrees>
): (comment: CommentWithTrees) => CommentWithTrees {
  return (comment) => {
    const old = held.get(comment.id);
    return old === undefined ? comment : replaceEqualDeep(old, comment);
  };
}

/**
 * The one page a build from before the pages answers in place of any page of the walk: its bare
 * list holds every comment of the issue, whatever position the read asked from, so the page holds
 * every thread, grouped as the Conversation groups comments (`commentThreads`), the newest
 * activity first as the route orders a page, and nothing after it. A comment on an ask is left to
 * the asks read, as the route leaves it, and a deleted comment is kept with its marks.
 */
function wholeListPage(comments: readonly CommentWithTrees[]): ConversationCommentPage {
  const rows = commentThreads(comments).map(({ at, replies, root }) => ({
    comment: root,
    last_activity_at: at,
    replies,
  }));
  rows.sort(
    (left, right) =>
      compareTimestamps(right.last_activity_at, left.last_activity_at) ||
      right.comment.id.localeCompare(left.comment.id)
  );
  return { before: null, remaining: 0, threads: rows, whole: true };
}

/**
 * `pages`, or the whole list's page alone where it answered a later page's read
 * (`wholeListPage`): it holds every thread of the pages above it too, which would draw twice
 * beside it, and as the first page it is where the next refresh reads from again.
 */
function wholeAlone(pages: ConversationCommentPages): ConversationCommentPages {
  const index = pages.pages.findIndex((page) => page.whole);
  const whole = pages.pages[index];
  return index <= 0 || whole === undefined
    ? pages
    : { pageParams: pages.pageParams.slice(0, 1), pages: [whole] };
}

/**
 * The structural sharing of the Conversation's pages, by comment id rather than by place. The
 * pages are the newest activity first, so a new comment moves every thread under it down by one,
 * and TanStack's own sharing, which matches the old answer to the new one place by place, would
 * hand every comment a new object and draw every card again. Here each comment, root or reply,
 * whose new value is deep-equal to the one the read held under its id keeps that object, a
 * thread whose root and replies are all kept keeps its row, a page of kept rows keeps its page,
 * and an answer of kept pages is the answer the read held. A whole list that answered a later
 * page stands for every page (`wholeAlone`).
 */
function shareCommentsById(previous: unknown, next: unknown): unknown {
  const before = previous as ConversationCommentPages | undefined;
  const after = wholeAlone(next as ConversationCommentPages);
  if (before === undefined || before === after || after.pages.length === 0) return after;
  const keep = keptAs(commentsById(before));
  const rows = new Map<string, ConversationCommentThread>();
  for (const page of before.pages) {
    for (const row of page.threads ?? []) rows.set(row.comment.id, row);
  }
  const returned = new Set<string>();
  for (const page of after.pages) {
    for (const row of page.threads ?? []) {
      if (!row.carried) returned.add(row.comment.id);
    }
  }
  const present = new Set<string>();
  const pages = after.pages.map((page, index): ConversationCommentPage => {
    if (
      page === before.pages[index] &&
      !(page.threads ?? []).some((row) => row.carried && returned.has(row.comment.id))
    ) {
      for (const row of page.threads ?? []) present.add(row.comment.id);
      return page;
    }
    const threads =
      page.threads === null
        ? null
        : page.threads
            .filter((row) => !row.carried || !returned.has(row.comment.id))
            .map((row): ConversationCommentThread => {
              present.add(row.comment.id);
              const comment = keep(row.comment);
              const replies = row.replies === null ? null : row.replies.map(keep);
              const old = rows.get(row.comment.id);
              return old !== undefined &&
                old.comment === comment &&
                old.last_activity_at === row.last_activity_at &&
                old.carried === row.carried &&
                sameObjects(old.replies, replies)
                ? old
                : { ...row, comment, replies };
            });
    return sameObjects(page.threads, threads) ? page : { ...page, threads };
  });
  // A reply can move a root above a cursor already read, even on a walk ending in before:null.
  // Keep omitted rows in the query's pages so the comments-family correction writer still reaches
  // their bodies, replies and deletion marks. Cursors and remaining counts stay server-owned.
  const missing: ConversationCommentThread[] = [];
  for (const row of rows.values()) {
    if (!present.has(row.comment.id)) missing.push(row.carried ? row : { ...row, carried: true });
  }
  const last = pages.at(-1);
  if (last !== undefined && missing.length > 0) {
    pages[pages.length - 1] = {
      ...last,
      threads: [...(last.threads ?? []), ...missing],
    };
  }
  const shared = pages.map((page, index) => {
    const old = before.pages[index];
    return old !== undefined &&
      old.before === page.before &&
      old.remaining === page.remaining &&
      sameObjects(old.threads, page.threads)
      ? old
      : page;
  });
  return sameObjects(before.pages, shared) && sameObjects(before.pageParams, after.pageParams)
    ? before
    : { pageParams: after.pageParams, pages: shared };
}

const flatListsById = new WeakMap<readonly CommentWithTrees[], Map<string, CommentWithTrees>>();

/**
 * `page`, with each comment, root or reply, that is deep-equal to the one of its id the issue's
 * flat list holds as that list's object. The flat list is the margin's read (`useMarginItems`,
 * `["comments", key]` exact), which the issue's default tab draws before the reader opens the
 * Conversation, and the route shapes a page's comments as it shapes the list's (`CommentWithTrees`
 * in both), so without this the page holds every comment and its display trees a second time
 * beside the list's: on the largest issue, thousands of them. A comment that differs from the
 * list's keeps the page's values (`replaceEqualDeep`, which shares only the parts the two hold
 * alike), and with no list in the cache the page is kept as read.
 */
function shareWithFlatList(page: CommentThreadPage, flat: unknown): CommentThreadPage {
  if (!Array.isArray(flat) || flat.length === 0 || page.threads === null) return page;
  const list = flat as readonly CommentWithTrees[];
  const byId = flatListsById.get(list) ?? new Map(list.map((comment) => [comment.id, comment]));
  flatListsById.set(list, byId);
  const keep = keptAs(byId);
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
 *  each page's parameter is the `before` of the page above it, and each page is read through the
 *  client its fetch is handed (`readerOf`), so it names what its fetch reads for. A build from
 *  before the pages answers a read with every comment, which the read holds as one page
 *  (`wholeListPage`). Each page shares its comments with the issue's flat list where the two hold
 *  them alike (`shareWithFlatList`). Under `["comments", key]`, so every refresh of the issue's
 *  comments (`api/event-refresh.ts`, a write's own) reads it again, and a correction writes into
 *  its pages (`THREADS_PAGE_FAMILIES`, `api/corrected-post.ts`). */
export const conversationCommentsQuery = (issueKey: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["comments", issueKey, "threads", { view: "conversation" }],
    queryFn: async (context): Promise<ConversationCommentPage> =>
      shareWithFlatList(
        await readerOf(context).listCommentThreads(
          issueKey,
          { before: context.pageParam ?? undefined, limit: MAX_THREAD_PAGE_LIMIT },
          wholeListPage
        ),
        context.client.getQueryData(["comments", issueKey])
      ),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
    structuralSharing: shareCommentsById,
  });

/**
 * Flatten once per cached answer. Carried rows live in that answer, not detached component state:
 * a delete must clear their words even while later reads fail or keep omitting them.
 */
export function useCommentRows(pages: ConversationCommentPages | undefined): CommentWithTrees[] {
  return useMemo(
    () =>
      (pages?.pages ?? []).flatMap((page) =>
        (page.threads ?? []).flatMap((thread) => [thread.comment, ...(thread.replies ?? [])])
      ),
    [pages]
  );
}

/**
 * While another page follows and the next-page read has not failed, the `last_activity_at` of
 * the last thread that is not `carried`, scanning pages and their threads from the end.
 * Returns undefined otherwise, or when no such thread exists. The tab uses it to defer older
 * conversations while older pages are out. It is not a bound on unanswered threads: a reply can
 * move a thread above a read cursor in the non-atomic walk, so pages carry omitted rows.
 */
export function activityFrontier(
  pages: ConversationCommentPages | undefined,
  nextPageFailed: boolean
): string | undefined {
  const all = pages?.pages ?? [];
  const last = all.at(-1);
  if (last === undefined || last.before === null || nextPageFailed) return undefined;
  for (let index = all.length - 1; index >= 0; index -= 1) {
    const threads = all[index]?.threads ?? [];
    for (let row = threads.length - 1; row >= 0; row -= 1) {
      const thread = threads[row];
      if (thread !== undefined && !thread.carried) return thread.last_activity_at;
    }
  }
  return undefined;
}
