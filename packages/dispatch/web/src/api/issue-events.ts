import { infiniteQueryOptions, replaceEqualDeep } from "@tanstack/react-query";
import { api } from "./client";
import { type EventPages, mergeEventPages } from "./event-feed";

export function issueEventsQuery(issueKey: string) {
  return infiniteQueryOptions({
    initialPageParam: null as number | null,
    queryKey: ["events", issueKey],
    queryFn: ({ pageParam }) =>
      api.getIssueEvents(
        issueKey,
        pageParam === null ? { limit: 200, order: "desc" } : { before: pageParam, limit: 200 }
      ),
    getNextPageParam: (page): number | null | undefined =>
      page.length >= 200 ? page.at(-1)?.seq : undefined,
    structuralSharing: (current, incoming) =>
      replaceEqualDeep(
        current,
        mergeEventPages(current as EventPages | undefined, incoming as EventPages)
      ),
  });
}
