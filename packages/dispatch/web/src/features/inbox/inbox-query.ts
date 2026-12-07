import type { InboxLiveBody } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";

import { api } from "../../api/client";
import { type LiveList, listViewQuery, projectedReadQuery } from "../../api/live-list-projection";
import type { InboxRow } from "../../api/types";
import { beginInboxFetch, finishInboxFetch } from "./ask-thread-freshness";

/** The Inbox as a list view: the `inbox` view, which Dispatch reads again for each
 *  write that can move one of its rows, projected into the Inbox's read (`inboxQuery`). A process
 *  that refuses the view has the route (`GET /api/v1/inbox`) read once for each run of refusals
 *  in a row, whatever their codes, which the view's next frame ends, and the read fails from the
 *  refusal until that frame, holding the route's rows, which the Inbox marks as not current.
 *  Each answer of the read - a frame's landing, or that route read - is one of the Inbox's reads
 *  for the threads its rows seed (`beginInboxFetch`): an ask event heard while one is out marks
 *  the threads that read may seed from a body older than the event. */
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

/** What the Inbox's view holds of a list longer than its bound (500 rows): how many rows it
 *  sends, the first of the list in the Inbox's order, and how many past them it leaves out
 *  (`total` less the rows), at least one. */
export interface InboxOmitted {
  readonly listed: number;
  readonly omitted: number;
}

/** The view's body as `InboxOmitted`, or undefined while it leaves no row out: a frame of a list
 *  that fits its bound then changes nothing the view's holder is told of, and the query keeps the
 *  same object while both numbers stay (its structural sharing of `select`). */
function omittedOf(body: InboxLiveBody): InboxOmitted | undefined {
  const omitted = body.total - body.asks.length;
  return omitted > 0 ? { listed: body.asks.length, omitted } : undefined;
}

/** Holds the Inbox's view: the Inbox page, and the drawer while it is open. Answers what the view
 *  leaves out of a list longer than its bound (`InboxOmitted`), read from the body the view
 *  already holds, so it costs no read and no subscription of its own; undefined while the list
 *  fits the bound, and while the view has no body: before its snapshot, or once a process refused
 *  it and the route answered the read. The holder renders again only when those numbers change,
 *  so no frame of a list that fits its bound renders it. */
export function useInboxView(): InboxOmitted | undefined {
  return useQuery({ ...listViewQuery(inboxList), select: omittedOf }).data;
}
