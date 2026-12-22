import { awaitsDecision } from "@legion/contracts/dispatch-api-constants";
import type { MeInboxCounts } from "@legion/contracts/dispatch-api-v2";
import {
  hashKey,
  type NotifyOnChangeProps,
  useIsFetching,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useCallback, useContext, useSyncExternalStore } from "react";
import { UNSAFE_LocationContext } from "react-router-dom";

import {
  inboxKey,
  inboxQuery,
  inboxThreadsQuery,
  myInboxCountQuery,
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
import { routeIsInbox } from "../refs/page-routes";
import { INBOX_WAITING_ON_ANYONE } from "./one-read";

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

/** The one number the Inbox entry carries: the one read's `needs_you` - the open asks waiting on
 *  the reader, by `waitingOnYou`'s rule, and the threads they have not read, agent conversations
 *  among them - and the credential requests they may still decide (`awaitsDecision`: an expired
 *  one is listed until somebody dismisses it, but waits on nobody). `inbox-counts.test.ts` holds
 *  it over the table of cases the server's counts are held to. */
export function inboxNumber(
  needsYou: number,
  credentialRequests: readonly Pick<CredentialPendingRow, "state">[]
): number {
  return needsYou + credentialRequests.filter(awaitsDecision).length;
}

/** The Inbox number from its two reads' answers (`inboxNumber`): undefined while either is not
 *  there, so a sum that counted an unread list as empty is never drawn. */
function inboxCountOf(
  counts: MeInboxCounts | undefined,
  credentials: CredentialRequests
): number | undefined {
  if (counts === undefined || credentials.status !== "listed") return undefined;
  return inboxNumber(counts.needs_you, credentials.requests);
}

/**
 * Whether the Inbox's list is drawn by the reads that every event moving the number reads again:
 * the threads half (`inboxThreadsQuery`) and the reader's own asks or every open ask
 * (`inboxQuery()`, `inboxQuery(INBOX_WAITING_ON_ANYONE)`), each with an observer that fetches.
 * While they are, each of their reads writes the counts it answered (`readMyInbox`) and the count
 * read is not made. Anywhere else - another page, the drawer closed, and on the Inbox in Done,
 * Blocked on you or an agent narrowing (which read no threads) or on one other person's asks
 * (which hold none of the reader's) - the count read is made. It holds the counts the list wrote
 * and goes stale by no clock, so it sends nothing until an event marks it stale. On the Inbox's
 * own route before the count holds any answer the list is about to draw, so a cold load of the
 * Inbox sends one request. The route is read from the router where there is one; a caller drawn
 * outside any router (a unit test's lone rail) has only the reads' rule.
 */
function useInboxListDrawn(): boolean {
  const client = useQueryClient();
  const pathname = useContext(UNSAFE_LocationContext)?.location.pathname;
  const subscribe = useCallback(
    (onChange: () => void) => {
      // The four reads the snapshot below reads, and no other: an inline option of any read
      // (`refetchOnWindowFocus` here, a `select` elsewhere) sends `observerOptionsUpdated` on
      // each render of the read that holds it, across the whole app.
      const watched = new Set([
        hashKey(inboxThreadsQuery().queryKey),
        hashKey(inboxQuery().queryKey),
        hashKey(inboxQuery(INBOX_WAITING_ON_ANYONE).queryKey),
        hashKey(myInboxCountQuery().queryKey),
      ]);
      return client.getQueryCache().subscribe((event) => {
        // A switch to Done or Blocked on you turns the threads half off by its options alone.
        if (
          watched.has(event.query.queryHash) &&
          (event.type === "observerAdded" ||
            event.type === "observerRemoved" ||
            event.type === "observerOptionsUpdated" ||
            event.type === "added" ||
            event.type === "removed" ||
            event.type === "updated")
        ) {
          onChange();
        }
      });
    },
    [client]
  );
  return useSyncExternalStore(subscribe, () => {
    const cache = client.getQueryCache();
    const fetching = (queryKey: readonly unknown[]) =>
      cache.find({ exact: true, queryKey })?.isActive() === true;
    if (
      fetching(inboxThreadsQuery().queryKey) &&
      (fetching(inboxQuery().queryKey) || fetching(inboxQuery(INBOX_WAITING_ON_ANYONE).queryKey))
    ) {
      return true;
    }
    return (
      pathname !== undefined &&
      routeIsInbox(pathname) &&
      client.getQueryData(myInboxCountQuery().queryKey) === undefined
    );
  });
}

/** The Inbox number's three reads. The sign-in read gates the count read, exactly as `useIsHuman`
 *  does, and the count read is made only while the Inbox's list is not drawn
 *  (`useInboxListDrawn`). With no overrides, these reads fetch and the credential list keeps its
 *  query's poll; `READER_ONLY` leaves that work to the shell (`useInboxCountReads`). Return the
 *  reads without reading fetch state, so only a caller drawing a pending mark subscribes to it. */
function useInboxReads(reader: Partial<typeof READER_ONLY> = {}) {
  const viewer = useQuery({ ...whoAmIQuery(), ...reader });
  const human = isHuman(viewer.data);
  const listDrawn = useInboxListDrawn();
  const counts = useQuery({ ...myInboxCountQuery(), enabled: human && !listDrawn, ...reader });
  const credentials = useQuery({ ...credentialPendingQuery(), ...reader });
  return { counts, credentials, viewer };
}

/** Holds the Inbox number's reads on every page: fetches them and keeps the credential list's
 *  poll. The shell calls it from a component that draws nothing (`app.tsx`'s `ShellReads`), so an
 *  answer of theirs draws that component again and not the shell; each element that shows the
 *  number reads it itself, as a reader only. */
export function useInboxCountReads(): void {
  useInboxReads();
}

/** The one number the Inbox entry carries, wherever it is drawn - the sidebar's rail and the
 *  compact header's link (`inboxNumber`). Its two parts come from two reads: the one Inbox read's
 *  counts (`myInboxCountQuery`, asked only for a person, whose sign-in holds the scope it needs,
 *  and written by the Inbox's list reads while the list is drawn) and the credential list
 *  (`credentialPendingQuery`, with `credentialRequestsOf`'s reading). `useInboxReads` opens these
 *  and their sign-in gate once. Each site draws its own badge; the number is this one. A site
 *  that draws it reads it with its mark (`useDrawnInboxCount`); this hook is for a reader of the
 *  number alone, as the issue frame's icon rail is, whose Inbox name carries no mark. Its reads
 *  are readers only (`READER_ONLY`): the shell holds them (`useInboxCountReads`). It is undefined
 *  while either has not answered or its first read failed, and a site then draws the entry
 *  without a number. A read that answered once keeps its answer through a later refresh that
 *  fails. A snooze that ends moves the number at the next read, not at its moment: the server
 *  applies its own clock when it is read. */
export function useInboxCount(): number | undefined {
  const { counts, credentials } = useInboxReads(READER_ONLY);
  return inboxCountOf(counts.data, credentialRequestsOf(credentials));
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
 *  readers only (`READER_ONLY`); `useInboxReads` opens the same reads and takes the count read's
 *  gate from the sign-in read for both hooks. While the Inbox's list is drawn, the list's own
 *  reads are what move the number, so their fetches mark it too. The shell holds the reads on
 *  every page (`useInboxCountReads`), fetches them and polls the credential list.
 *
 *  The mark is each read's own fetch state, with no timer. A read's first fetch, which a mount
 *  starts, marks the number from that render; any other fetch - an invalidation, the credential
 *  list's poll, a refetch on focus or on another observer's mount - reaches the reads a scheduler
 *  tick after it starts, so its mark is on from the render that follows. The mark goes in the
 *  commit that draws the number the reads answered. A read that failed is not fetching, so it
 *  leaves no mark behind. */
export function useDrawnInboxCount(): { count: number | undefined; pending: boolean } {
  const { viewer, counts, credentials } = useInboxReads(READER_ONLY);
  const listFetching = useIsFetching({ queryKey: inboxKey }) > 0;
  const count = inboxCountOf(counts.data, credentialRequestsOf(credentials));
  const pending = viewer.isFetching || counts.isFetching || credentials.isFetching || listFetching;
  return { count, pending };
}
