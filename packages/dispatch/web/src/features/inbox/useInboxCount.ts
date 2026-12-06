import { awaitsDecision } from "@legion/contracts/dispatch-api-constants";
import { useQuery } from "@tanstack/react-query";

import {
  asksWaitingCountQuery,
  myRepliesCountQuery,
  sessionAskCountsQuery,
} from "../../api/queries";
import type { CredentialPendingRow, SessionAskCount } from "../../api/types";
import { useIsHuman } from "../../hooks/useIsHuman";
import { useCredentialRequests } from "../credentials/pending";

/** How many of the Inbox's thread rows are unread: the `total` of
 *  `GET /api/v1/me/replies?kind=reply,agent&limit=1`, which the sidebar's and the compact
 *  header's one Inbox number adds to the work waiting on the reader. One request per page load,
 *  never the Inbox's own unpaged read. The route needs the `person` scope, which a signed-in
 *  browser holds, so nothing without it asks. Undefined until that read answers, and after a
 *  first read that failed. Its own module, so the shell reads it without loading the Inbox. */
export function useUnreadThreadCount(): number | undefined {
  return useQuery({ ...myRepliesCountQuery(), enabled: useIsHuman() }).data;
}

/** Each session's counts of the open asks it wrote that the Inbox lists, and their issue keys
 *  (`GET /api/v1/me/asks/by-session`), which the Agents page and a machine page draw: a count
 *  read with no ask row, asked only for a person, whose sign-in holds the scope it needs.
 *  Undefined until it answers, and after a first read that failed. */
export function useSessionAskCounts(): readonly SessionAskCount[] | undefined {
  return useQuery({ ...sessionAskCountsQuery(), enabled: useIsHuman() }).data;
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

/** The one number the Inbox entry carries, wherever it is drawn - the sidebar's rail and the
 *  compact header's link (`inboxNumber`). Its three parts come from three reads, none of them the
 *  Inbox's own: the count of asks waiting on the reader (`asksWaitingCountQuery`, asked only for a
 *  person, whose sign-in holds the scope it needs), the credential requests from the view the
 *  shell holds (`useCredentialRequests`), and the unread threads (`useUnreadThreadCount`). Each
 *  site draws its own badge; the number is this one. It is undefined while any of the three has
 *  not answered or its first read failed, and a site then draws the entry without a number: a sum
 *  that counted an unread list as empty would be a number that is not the reader's. A read that
 *  answered once keeps its answer through a later refresh that fails. A snooze that ends moves the
 *  number at the next count read, not at its moment: the server applies its own clock when it is
 *  read. */
export function useInboxCount(): number | undefined {
  const human = useIsHuman();
  const waiting = useQuery({ ...asksWaitingCountQuery(), enabled: human }).data;
  const credentials = useCredentialRequests();
  const unread = useUnreadThreadCount();
  if (waiting === undefined || credentials.status !== "listed" || unread === undefined) {
    return undefined;
  }
  return inboxNumber(waiting, credentials.requests, unread);
}
