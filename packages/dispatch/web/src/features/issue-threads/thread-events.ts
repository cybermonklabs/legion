import type { DispatchEvent } from "@legion/contracts";
import { infiniteQueryOptions, replaceEqualDeep } from "@tanstack/react-query";
import { api } from "../../api/client";
import { type EventPages, mergeEventPages } from "../../api/event-feed";

export const EVENTS_PAGE = 200;

export const threadEventsQuery = (key: string) =>
  infiniteQueryOptions({
    initialPageParam: null as number | null,
    queryKey: ["events", key],
    queryFn: ({ pageParam }) =>
      api.getIssueEvents(
        key,
        pageParam === null
          ? { limit: EVENTS_PAGE, order: "desc" }
          : { before: pageParam, limit: EVENTS_PAGE }
      ),
    getNextPageParam: (page) => (page.length >= EVENTS_PAGE ? page.at(-1)?.seq : undefined),
    structuralSharing: (current, incoming) =>
      replaceEqualDeep(
        current,
        mergeEventPages(current as EventPages | undefined, incoming as EventPages)
      ),
  });

export function writtenEntry(event: DispatchEvent): string | undefined {
  if (
    event.type === "ask.answered" ||
    event.type === "ask.opened" ||
    event.type === "ask.resolved" ||
    event.type === "comment.answered" ||
    event.type === "comment.created" ||
    event.type === "message.answered" ||
    event.type === "message.created"
  ) {
    return event.payload.id;
  }
  return undefined;
}
