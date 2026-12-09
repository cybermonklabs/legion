import { infiniteQueryOptions, queryOptions, replaceEqualDeep } from "@tanstack/react-query";

import { api } from "../../api/client";
import { type EventPages, mergeEventPages } from "../../api/event-feed";
import { HISTORY_EXCLUDED_TYPES } from "./history-model";

/** The history's own filtered log of an issue, under its own key so it never shares Activity's
 *  unfiltered cache. */
export function historyLogKey(issueKey: string): readonly ["events", string, "history"] {
  return ["events", issueKey, "history"];
}

/** The history's filtered pages, shared by the opening click and the mounted history. */
export function historyLogQuery(issueKey: string) {
  const pageSize = 200;
  return infiniteQueryOptions({
    initialPageParam: null as number | null,
    queryKey: historyLogKey(issueKey),
    queryFn: ({ pageParam }) =>
      api.getIssueEvents(
        issueKey,
        pageParam === null
          ? { exclude_types: HISTORY_EXCLUDED_TYPES, limit: pageSize, order: "desc" }
          : { before: pageParam, exclude_types: HISTORY_EXCLUDED_TYPES, limit: pageSize }
      ),
    getNextPageParam: (page) => (page.length >= pageSize ? page.at(-1)?.seq : undefined),
    structuralSharing: (current, incoming) =>
      replaceEqualDeep(
        current,
        mergeEventPages(current as EventPages | undefined, incoming as EventPages)
      ),
  });
}

/** The first event of the whole log past the reader's read mark, under the same query key the
 *  Conversation tab reads so the cache is shared without changing that tab: its time tells
 *  whether a thread is new, since the filtered log leaves out the events that write a post, and
 *  so the event of every thread's first turn. */
export function issueUnreadBoundaryQuery(issueKey: string, lastReadSeq: number) {
  return queryOptions({
    queryKey: ["events", issueKey, "unread-boundary", lastReadSeq] as const,
    queryFn: () => api.getIssueEvents(issueKey, { after: lastReadSeq, limit: 1 }),
  });
}
