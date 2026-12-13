/**
 * Conversation and the issue margin share this unfiltered non-ask thread walk.
 * A server from before pagination can answer any page with its whole list; that answer replaces
 * the walk rather than duplicating its earlier pages.
 */
import type { CommentThreadPage, CommentThreadRow } from "@legion/contracts";
import { MAX_THREAD_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";
import {
  type InfiniteData,
  infiniteQueryOptions,
  replaceEqualDeep,
  useInfiniteQuery,
} from "@tanstack/react-query";
import { useEffect, useMemo } from "react";

import { api } from "../../api/client";
import { pageRetry } from "../../api/query-client";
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
 * Genuine complete-list consumers can already hold these same bodies and trees. Share equal
 * records by id without making that distinct raw-list cache part of the page walk.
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

/**
 * Under the comments prefix so event refreshes, own edits and corrections reach the shared
 * owner. Cursors and remaining counts stay server-owned.
 */
export const conversationCommentsQuery = (issueKey: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["comments", issueKey, "threads", { view: "conversation" }],
    queryFn: async ({ client, pageParam }): Promise<ConversationCommentPage> =>
      shareWithFlatList(
        await api.listCommentThreads(
          issueKey,
          { before: pageParam ?? undefined, limit: MAX_THREAD_PAGE_LIMIT },
          wholeListPage
        ),
        client.getQueryData(["comments", issueKey])
      ),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
    structuralSharing: shareCommentsById,
  });

export function useConversationComments(issueKey: string | undefined, eventFresh = true) {
  const { refetchOnWindowFocus, staleTime, ...options } = conversationCommentsQuery(issueKey ?? "");
  const query = useInfiniteQuery({
    ...options,
    ...(eventFresh ? { refetchOnWindowFocus, staleTime } : {}),
    enabled: issueKey !== undefined,
  });
  const { fetchNextPage, hasNextPage, isFetching, isFetchNextPageError } = query;
  useEffect(() => {
    // Both observers may advance on the same render; join the outstanding read instead of
    // cancelling it. A refetch or failed next page must finish before another automatic advance.
    if (issueKey !== undefined && hasNextPage && !isFetching && !isFetchNextPageError) {
      void fetchNextPage({ cancelRefetch: false });
    }
  }, [fetchNextPage, hasNextPage, isFetching, isFetchNextPageError, issueKey]);
  return query;
}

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
