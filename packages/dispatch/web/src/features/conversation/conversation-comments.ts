import type { CommentThreadPage, CommentThreadRow } from "@legion/contracts";
import { type InfiniteData, infiniteQueryOptions, replaceEqualDeep } from "@tanstack/react-query";
import { useMemo } from "react";

import { ApiError, api } from "../../api/client";
import { pageRetry } from "../../api/query-client";
import type { CommentWithTrees } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { conversationItemId } from "../issue/pins";
import { EVENT_FRESH } from "../refs/reference-target";
import { type ConversationPosition, commentThreads, sameObjects } from "./conversation-model";

export const CONVERSATION_PAGE_SIZE = 25;

export function isConversationOrderNotOffered(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    error.status === 400 &&
    error.code === "INVALID_QUERY" &&
    error.message === "order must be activity"
  );
}

interface ConversationCommentThread extends CommentThreadRow {
  readonly carried?: true;
}

interface ConversationCommentPage extends CommentThreadPage {
  threads: ConversationCommentThread[] | null;
  readonly whole?: true;
}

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

function keptAs(
  held: ReadonlyMap<string, CommentWithTrees>
): (comment: CommentWithTrees) => CommentWithTrees {
  return (comment) => {
    const old = held.get(comment.id);
    return old === undefined ? comment : replaceEqualDeep(old, comment);
  };
}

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

function wholeAlone(pages: ConversationCommentPages): ConversationCommentPages {
  const index = pages.pages.findIndex((page) => page.whole);
  const whole = pages.pages[index];
  return index <= 0 || whole === undefined
    ? pages
    : { pageParams: pages.pageParams.slice(0, 1), pages: [whole] };
}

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

export const conversationCommentsQuery = (issueKey: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["comments", issueKey, "threads", { view: "conversation" }],
    queryFn: async ({ client, pageParam }): Promise<ConversationCommentPage> => {
      try {
        return shareWithFlatList(
          await api.listCommentThreads(
            issueKey,
            {
              before: pageParam ?? undefined,
              limit: CONVERSATION_PAGE_SIZE,
              order: "conversation",
            },
            wholeListPage
          ),
          client.getQueryData(["comments", issueKey])
        );
      } catch (error) {
        if (!isConversationOrderNotOffered(error)) throw error;
        return wholeListPage(await api.listComments(issueKey));
      }
    },
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
    structuralSharing: shareCommentsById,
  });

export function useCommentRows(pages: ConversationCommentPages | undefined): CommentWithTrees[] {
  return useMemo(
    () =>
      (pages?.pages ?? []).flatMap((page) =>
        (page.threads ?? []).flatMap((thread) => [thread.comment, ...(thread.replies ?? [])])
      ),
    [pages]
  );
}

export function activityFrontier(
  pages: ConversationCommentPages | undefined,
  nextPageFailed: boolean
): ConversationPosition | undefined {
  const all = pages?.pages ?? [];
  const last = all.at(-1);
  if (last === undefined || last.before === null || nextPageFailed) return undefined;
  for (let index = all.length - 1; index >= 0; index -= 1) {
    const threads = all[index]?.threads ?? [];
    for (let row = threads.length - 1; row >= 0; row -= 1) {
      const thread = threads[row];
      if (thread !== undefined && !thread.carried) {
        return {
          at: thread.last_activity_at,
          id: conversationItemId("comment", thread.comment.id),
        };
      }
    }
  }
  return undefined;
}
