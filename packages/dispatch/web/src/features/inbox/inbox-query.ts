import { api } from "../../api/client";
import { type LiveList, projectedReadQuery, useListView } from "../../api/live-list-projection";
import type { InboxRow } from "../../api/types";
import { beginInboxFetch, finishInboxFetch } from "./ask-thread-freshness";

/** The Inbox as a list view (INFRA-7334): the `inbox` view, which Dispatch reads again for each
 *  write that can move one of its rows, projected into the Inbox's read (`inboxQuery`). Each
 *  answer of the read - a frame's landing, or the route's read once a process of an older build
 *  refused the view (`GET /api/v1/inbox`, read once for each run of refusals) - is one of the
 *  Inbox's reads for the threads its rows seed (`beginInboxFetch`): an ask event heard while one
 *  is out marks the threads that read may seed from a body older than the event. */
const inboxList: LiveList<"asks", InboxRow[]> = {
  view: { kind: "inbox" },
  list: "asks",
  bodyQuery: { queryKey: ["live", "inbox"] },
  readQuery: { queryKey: ["inbox"] },
  toRead: (_body, rows) => rows,
  rowsOf: (read) => read,
  fallback: () => api.getInbox(),
  answering: async (client, answer) => {
    const fetch = beginInboxFetch(client);
    let asks: InboxRow[] | undefined;
    try {
      asks = await answer();
      return asks;
    } finally {
      finishInboxFetch(client, fetch, asks);
    }
  },
};

/** Every ask the viewer can see, as the Inbox lists them: the read of the Inbox's view, which the
 *  Inbox page and its drawer hold while they are open (`useInboxView`). Each frame lands in it,
 *  and nothing reads it again on an event, a write or a timer: a writer's patch of a row stays
 *  until a frame carries that row. Nothing else reads it: a surface that counts asks reads a
 *  count read under `myAsksKey`. */
export const inboxQuery = () => projectedReadQuery(inboxList);

/** Holds the Inbox's view: the Inbox page, and the drawer while it is open. */
export function useInboxView(): void {
  useListView(inboxList);
}
