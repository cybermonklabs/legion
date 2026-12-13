import { infiniteQueryOptions, replaceEqualDeep } from "@tanstack/react-query";

import { api } from "../../api/client";
import { type EventPages, mergeEventPages } from "../../api/event-feed";

/** The event types that write a post of a comment or message thread: its creation, an edit, a
 *  delete, an answer, and a message taken as an agent's turn. None is a line of the history,
 *  whichever thread it is of: a thread the history holds is drawn from its comments and
 *  messages, each turn whole with its marks, and the outline draws every other thread. */
export const POST_WRITE_TYPES = [
  "comment.answered",
  "comment.created",
  "comment.deleted",
  "comment.edited",
  "message.accepted",
  "message.answered",
  "message.created",
  "message.deleted",
  "message.edited",
] as const;

/** The event types the history's read of the log leaves out (`exclude_types`): the post writes,
 *  so a page of the log holds 200 events the history can draw, and a log of thousands of
 *  comments is read in one request. */
export const HISTORY_EXCLUDED_TYPES = POST_WRITE_TYPES.join(",");

/** How many events a page of the log holds, as the server answers it. */
const PAGE = 200;

/** The history's own filtered log of an issue, under its own key so it never shares Activity's
 *  unfiltered cache. */
export function historyLogKey(issueKey: string): readonly ["events", string, "history"] {
  return ["events", issueKey, "history"];
}

/** The history's log, shared with the reads started before Details' code arrives. */
export const historyLogQuery = (issueKey: string) =>
  infiniteQueryOptions({
    initialPageParam: null as number | null,
    queryKey: historyLogKey(issueKey),
    queryFn: ({ pageParam }) =>
      api.getIssueEvents(
        issueKey,
        pageParam === null
          ? { exclude_types: HISTORY_EXCLUDED_TYPES, limit: PAGE, order: "desc" }
          : { before: pageParam, exclude_types: HISTORY_EXCLUDED_TYPES, limit: PAGE }
      ),
    // A page can hold more than the server's 200 once a read of this key's own log sits above a
    // full response (mergeEventPages); it is still a full page with older events beneath it.
    getNextPageParam: (page) => (page.length >= PAGE ? page.at(-1)?.seq : undefined),
    // A refetch whose read predates an event held in page 0 must not take that event back.
    structuralSharing: (current, incoming) =>
      replaceEqualDeep(
        current,
        mergeEventPages(current as EventPages | undefined, incoming as EventPages)
      ),
  });
