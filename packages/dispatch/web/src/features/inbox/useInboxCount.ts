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
} from "../credentials/pending";

/** The options of a read that starts no fetch on mount while its query holds data, and sets no
 *  poll of its own. */
const READER_ONLY = { refetchInterval: false, refetchOnMount: false } as const;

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

/** The Inbox number from its three reads' answers (`inboxNumber`): undefined while any of them is
 *  not there, so a sum that counted an unread list as empty is never drawn. */
function inboxCountOf(
  waiting: number | undefined,
  credentials: CredentialRequests,
  unread: number | undefined
): number | undefined {
  if (waiting === undefined || credentials.status !== "listed" || unread === undefined) {
    return undefined;
  }
  return inboxNumber(waiting, credentials.requests, unread);
}

/** The Inbox number's four reads. The sign-in read gates the waiting count and unread total,
 *  exactly as `useIsHuman` does. With no overrides, these reads fetch and the credential list
 *  keeps its query's poll; `READER_ONLY` leaves that work to the shell (`useInboxCountReads`).
 *  Return the reads without reading fetch state, so only a caller drawing a pending mark
 *  subscribes to it. */
function useInboxReads(reader: Partial<typeof READER_ONLY> = {}) {
  const viewer = useQuery({ ...whoAmIQuery(), ...reader });
  const human = isHuman(viewer.data);
  const waiting = useQuery({ ...asksWaitingCountQuery(), enabled: human, ...reader });
  const credentials = useQuery({ ...credentialPendingQuery(), ...reader });
  const unread = useQuery({ ...myRepliesCountQuery(), enabled: human, ...reader });
  return { viewer, waiting, credentials, unread };
}

/** Holds the Inbox number's reads on every page: fetches them and keeps the credential list's
 *  poll. The shell calls it from a component that draws nothing (`app.tsx`'s `ShellReads`), so an
 *  answer of theirs draws that component again and not the shell; each element that shows the
 *  number reads it itself, as a reader only. */
export function useInboxCountReads(): void {
  useInboxReads();
}

/** The one number the Inbox entry carries, wherever it is drawn - the sidebar's rail and the
 *  compact header's link (`inboxNumber`). Its three parts come from three reads, none of them the
 *  Inbox's own: the count of asks waiting on the reader (`asksWaitingCountQuery`, asked only for a
 *  person, whose sign-in holds the scope it needs), the credential list (`credentialPendingQuery`,
 *  with `credentialRequestsOf`'s reading), and the unread total (`myRepliesCountQuery`).
 *  `useInboxReads` opens these and their sign-in gate once. Each site draws its own badge; the
 *  number is this one. A site that draws it reads it with its mark
 *  (`useDrawnInboxCount`); this hook is for a reader of the number alone, as the issue frame's
 *  icon rail is, whose Inbox name carries no mark. Its reads are readers only (`READER_ONLY`): the
 *  shell holds them (`useInboxCountReads`). It is undefined while any of the three has not
 *  answered or its first read failed, and a site then draws the entry without a number: a sum
 *  that counted an unread list as empty would be a number that is not the reader's. A read that
 *  answered once keeps its answer through a later refresh that fails. A snooze that ends moves
 *  the number at the next count read, not at its moment: the server applies its own clock when it
 *  is read. */
export function useInboxCount(): number | undefined {
  const { waiting, credentials, unread } = useInboxReads(READER_ONLY);
  return inboxCountOf(waiting.data, credentialRequestsOf(credentials), unread.data);
}

/** The Inbox number for an element that draws it: `count`, the number `useInboxCount` answers,
 *  and `pending`, whether it is not final yet - true while any read it adds up, or the sign-in
 *  read that gates two of them, is being fetched, its first read and every refetch alike. Both
 *  come from one set of the reads, in one render. Every element that draws the number - the
 *  rail's Inbox link (`Sidebar.tsx`), the compact top bar's badge (`app.tsx`) and the Inbox's
 *  phone bar (`PhoneInboxBar.tsx`) - marks it `data-inbox-count-pending` while `pending` holds,
 *  as a Markdown body is marked `data-markdown-pending` while its formatting is owed, so a reader
 *  of the page can tell a number that may still change from a settled one (the layout rows'
 *  settle wait, `e2e/review-routes.ts`). Only those elements read the fetch state: TanStack
 *  Query draws a caller again for every property of a read it has read, so the reads' fetches
 *  draw again only what marks the number, never a caller of `useInboxCount`. Its reads are
 *  readers only (`READER_ONLY`); `useInboxReads` opens the same four reads and takes the waiting
 *  count's and unread total's gate from their sign-in read for both hooks. The shell holds them
 *  on every page (`useInboxCountReads`), fetches them and polls the credential list.
 *
 *  The mark is each read's own fetch state, with no timer. A read's first fetch, which a mount
 *  starts, marks the number from that render; any other fetch - an invalidation, the credential
 *  list's poll, a refetch on focus or on another observer's mount - reaches the reads a scheduler
 *  tick after it starts, so its mark is on from the render that follows. The mark goes in the
 *  commit that draws the number the reads answered. A read that failed is not fetching, so it
 *  leaves no mark behind. */
export function useDrawnInboxCount(): { count: number | undefined; pending: boolean } {
  const { viewer, waiting, credentials, unread } = useInboxReads(READER_ONLY);
  const count = inboxCountOf(waiting.data, credentialRequestsOf(credentials), unread.data);
  const pending =
    viewer.isFetching || waiting.isFetching || credentials.isFetching || unread.isFetching;
  return { count, pending };
}
