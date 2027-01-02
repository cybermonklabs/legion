import { type InfiniteData, infiniteQueryOptions, replaceEqualDeep } from "@tanstack/react-query";
import { useMemo } from "react";

import { type AskThreadPageWithThreads, api } from "../../api/client";
import { pageRetry } from "../../api/query-client";
import { EVENT_FRESH } from "../refs/reference-queries";

// The most questions that a page holds when each comes with its thread.
const ASKS_PAGE = 20;

type AskThread = AskThreadPageWithThreads["threads"][number];

interface ConversationAskThread extends AskThread {
  readonly carried?: true;
}

interface ConversationAskPage extends Omit<AskThreadPageWithThreads, "threads"> {
  readonly threads: readonly ConversationAskThread[];
}

export type ConversationAskPages = InfiniteData<ConversationAskPage>;

// The pages are cut by a thread's last activity, which moves while they are read: forward with a
// reply, and back when a question opens again and its answer is no entry any more. So one read of
// the pages can hold a question twice, and the read after it can miss one.
function eachAskOnce(previous: unknown, next: unknown): unknown {
  const before = previous as ConversationAskPages | undefined;
  const after = next as ConversationAskPages;
  if (before === undefined) return after;
  const unlisted = new Map(
    before.pages.flatMap(({ threads }) => threads.map((ask) => [ask.id, ask] as const))
  );
  const listed = new Set<string>();
  const pages = after.pages
    .toReversed()
    .map((page) => ({
      ...page,
      threads: page.threads.flatMap((ask) => {
        if (ask.carried || listed.has(ask.id)) return [];
        listed.add(ask.id);
        const held = unlisted.get(ask.id);
        unlisted.delete(ask.id);
        return [held === undefined ? ask : replaceEqualDeep(held, ask)];
      }),
    }))
    .toReversed();
  pages
    .at(-1)
    ?.threads.push(...[...unlisted.values()].map((ask) => ({ ...ask, carried: true as const })));
  return replaceEqualDeep(before, { pageParams: after.pageParams, pages });
}

export const conversationAsksQuery = (issueKey: string) =>
  infiniteQueryOptions({
    ...EVENT_FRESH,
    initialPageParam: null as string | null,
    queryKey: ["asks", issueKey, "threads", { view: "conversation" }],
    queryFn: ({ pageParam }): Promise<ConversationAskPage> =>
      api.listAskThreads(issueKey, { before: pageParam ?? undefined, limit: ASKS_PAGE }),
    getNextPageParam: (page) => page.before ?? undefined,
    retry: pageRetry,
    structuralSharing: eachAskOnce,
  });

export function useAskRows(pages: ConversationAskPages | undefined): readonly AskThread[] {
  return useMemo(() => (pages?.pages ?? []).flatMap(({ threads }) => threads), [pages]);
}
