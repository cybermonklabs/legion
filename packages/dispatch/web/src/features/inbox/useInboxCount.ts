import { awaitsDecision } from "@legion/contracts/dispatch-api-constants";
import { type NotifyOnChangeProps, useQuery } from "@tanstack/react-query";

import {
  asksWaitingCountQuery,
  myRepliesCountQuery,
  sessionAskCountsQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { CredentialPendingRow } from "../../api/types";
import { isHuman, useIsHuman } from "../../hooks/useIsHuman";
import {
  type CredentialRequests,
  credentialPendingQuery,
  credentialRequestsOf,
  useCredentialRequests,
} from "../credentials/pending";

/** The options of a read that starts no fetch on mount while its query holds data, and sets no
 *  poll of its own. */
const READER_ONLY = { refetchInterval: false, refetchOnMount: false } as const;

/** The read of the unread total below, which asks only while `human` holds: while the sign-in
 *  read names a person (`isHuman`), as the route's `person` scope needs. */
function useUnreadThreadRead(human: boolean, reader: Partial<typeof READER_ONLY> = {}) {
  return useQuery({ ...myRepliesCountQuery(), enabled: human, ...reader });
}

/** The read of the count of asks waiting on the reader, which asks only while `human` holds, as
 *  the unread total's does: the route needs the `person` scope too. */
function useAsksWaitingRead(human: boolean, reader: Partial<typeof READER_ONLY> = {}) {
  return useQuery({ ...asksWaitingCountQuery(), enabled: human, ...reader });
}

/** How many of the Inbox's thread rows are unread: the `total` of
 *  `GET /api/v1/me/replies?kind=reply,agent&limit=1`, which the sidebar's and the compact
 *  header's one Inbox number adds to the work waiting on the reader. One request per page load,
 *  never the Inbox's own unpaged read. The route needs the `person` scope, which a signed-in
 *  browser holds, so nothing without it asks. Undefined until that read answers, and after a
 *  first read that failed. Its own module, so the shell reads it without loading the Inbox. */
export function useUnreadThreadCount(): number | undefined {
  return useUnreadThreadRead(useIsHuman()).data;
}

/** The read of each session's counts of the open asks it wrote that the Inbox lists, and their
 *  issue keys (`GET /api/v1/me/asks/by-session`): a count read with no ask row, asked only for a
 *  person, whose sign-in holds the scope it needs. A machine page draws its data, which is
 *  undefined until it answers and after a first read that failed. The Agents page draws it too,
 *  and reads the read's fetch state as well, for the hold on its rows (`useGroupingHold`), so it
 *  names the properties it is drawn again for (`notifyOnChangeProps`); a caller that names none is
 *  drawn again for each property it has read. */
export function useSessionAskCounts(notifyOnChangeProps?: NotifyOnChangeProps) {
  return useQuery({ ...sessionAskCountsQuery(), enabled: useIsHuman(), notifyOnChangeProps });
}

/** The one number the Inbox entry carries: the open asks waiting on the reader (`waiting`, the
 *  count read's answer, by `waitingOnYou`'s rule), the credential requests they may still decide
 *  (`awaitsDecision`: an expired one is listed until somebody dismisses it, but waits on nobody),
 *  and the threads they have not read (`unread`). It is `needsYou(…).count` over the same Inbox
 *  plus the unread threads, which `inbox-counts.test.ts` holds over the table of cases the
 *  server's count read is held to. */
export function inboxNumber(
  waiting: number,
  credentialRequests: readonly Pick<CredentialPendingRow, "state">[],
  unread: number
): number {
  return waiting + credentialRequests.filter(awaitsDecision).length + unread;
}

/** The Inbox number from its three parts: undefined while the count of asks or the unread total
 *  is, while the credential list is not `listed`, and while it is `listed` but not current - its
 *  read in error, holding the rows of an earlier answer (`CredentialRequests.current`). So no sum
 *  that counted an unread list as empty is drawn, and none counted from a list that nothing keeps
 *  current: no element that draws the number marks it as not current. */
function inboxCountOf(
  waiting: number | undefined,
  credentials: CredentialRequests,
  unread: number | undefined
): number | undefined {
  if (
    waiting === undefined ||
    credentials.status !== "listed" ||
    !credentials.current ||
    unread === undefined
  ) {
    return undefined;
  }
  return inboxNumber(waiting, credentials.requests, unread);
}

/** The one number the Inbox entry carries, wherever it is drawn - the sidebar's rail and the
 *  compact header's link (`inboxNumber`). Its three parts come from three reads, none of them the
 *  Inbox's own: the count of asks waiting on the reader (`asksWaitingCountQuery`, asked only for a
 *  person, whose sign-in holds the scope it needs), the credential requests from the view the
 *  shell holds (`useCredentialRequests`), and the unread threads (`useUnreadThreadCount`). Each
 *  site draws its own badge; the number is this one. A site that draws it reads it with its mark
 *  (`useDrawnInboxCount`); this hook is for a reader of the number alone, as the shell is for its
 *  icon rail, whose Inbox name carries no mark. It is undefined while any of the three has not
 *  answered or its first read failed, and a site then draws the entry without a number: a sum
 *  that counted an unread list as empty would be a number that is not the reader's. A count read
 *  that answered once keeps its answer through a later refresh that fails. The credential list
 *  does not count while it is not current (`inboxCountOf`) - from a refusal of its view until the
 *  view's next frame, or while Dispatch's last read of the broker failed - so the number is
 *  undefined then too; the Inbox page still lists those requests, under the line that says they
 *  are not current (`ListNotCurrent`), and its Blocked on you counts them. A snooze that ends
 *  moves the number at the next count read, not at its moment: the server applies its own clock
 *  when it is read. */
export function useInboxCount(): number | undefined {
  const human = useIsHuman();
  const waiting = useAsksWaitingRead(human).data;
  const credentials = useCredentialRequests();
  const unread = useUnreadThreadCount();
  return inboxCountOf(waiting, credentials, unread);
}

/** The Inbox number for an element that draws it: `count`, the number `useInboxCount` answers,
 *  and `pending`, whether it is not final yet - true while any read it adds up is being fetched
 *  (the sign-in read, the count of asks waiting on the reader, the credential requests' read and
 *  the unread total's), its first read and every refetch alike. Both come from one set of the
 *  reads, in one render. Every element that draws the number - the rail's Inbox link
 *  (`Sidebar.tsx`), the compact top bar's badge (`app.tsx`) and the Inbox's phone bar
 *  (`PhoneInboxBar.tsx`) - marks it `data-inbox-count-pending` while `pending` holds, as a
 *  Markdown body is marked `data-markdown-pending` while its formatting is owed, so a reader of
 *  the page can tell a number that may still change from a settled one (the layout rows' settle
 *  wait, `e2e/review-routes.ts`). Only those elements read the fetch state: TanStack Query draws
 *  a caller again for every property of a read it has read, so the reads' fetches draw again only
 *  what marks the number, never a caller of `useInboxCount`. Its reads are readers only
 *  (`READER_ONLY`), and the two count reads' gate is read from the sign-in read among them rather
 *  than from one of its own: the shell's own `useInboxCount` holds the same reads on every page
 *  and fetches them, and the shell holds the credential requests' view
 *  (`useCredentialRequestsView`), whose every frame lands in its read as a fetch.
 *
 *  The mark is each read's own fetch state, with no timer. A read's first fetch, which a mount
 *  starts, marks the number from that render; any other fetch - an invalidation, a frame of the
 *  credential requests' view, a refetch on focus or on another observer's mount - reaches the
 *  reads a scheduler tick after it starts, so its mark is on from the render that follows. The
 *  mark goes in the commit that draws the number the reads answered. A read that failed is not
 *  fetching, so it leaves no mark behind: once the credential requests' read has failed holding
 *  the rows of an earlier answer, an element draws no number (`inboxCountOf`), and that read puts
 *  no mark on it. */
export function useDrawnInboxCount(): { count: number | undefined; pending: boolean } {
  const viewer = useQuery({ ...whoAmIQuery(), ...READER_ONLY });
  const human = isHuman(viewer.data);
  const waiting = useAsksWaitingRead(human, READER_ONLY);
  const credentials = useQuery({ ...credentialPendingQuery(), ...READER_ONLY });
  const unread = useUnreadThreadRead(human, READER_ONLY);
  const count = inboxCountOf(waiting.data, credentialRequestsOf(credentials), unread.data);
  const pending =
    viewer.isFetching || waiting.isFetching || credentials.isFetching || unread.isFetching;
  return { count, pending };
}
