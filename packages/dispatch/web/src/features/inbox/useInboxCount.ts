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

const READER_ONLY = { refetchOnMount: false } as const;

/** The Agents page also observes fetch state for its grouping hold; a machine page needs only
 *  data. Both use the same count query, gated by the route's person scope. */
export function useSessionAskCounts(notifyOnChangeProps?: NotifyOnChangeProps) {
  return useQuery({ ...sessionAskCountsQuery(), enabled: useIsHuman(), notifyOnChangeProps });
}

/** Expired credential requests stay listed until dismissed, but no longer wait on the reader. */
export function inboxNumber(
  waiting: number,
  credentialRequests: readonly Pick<CredentialPendingRow, "state">[],
  unread: number
): number {
  return waiting + credentialRequests.filter(awaitsDecision).length + unread;
}

function inboxCountOf(
  waiting: number | undefined,
  credentials: CredentialRequests,
  unread: number | undefined
): number | undefined {
  // The badge cannot mark retained credential rows as stale, unlike the Inbox's request list.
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

/** Keep fetch-state reads in the drawn badge's caller, so background refreshes do not redraw
 *  the shell's number-only reader (`useInboxCountReads` holds the reads). The credential query
 *  observes the shell's live view. */
function useInboxReads(reader: Partial<typeof READER_ONLY> = {}) {
  const viewer = useQuery({ ...whoAmIQuery(), ...reader });
  const human = isHuman(viewer.data);
  const waiting = useQuery({ ...asksWaitingCountQuery(), enabled: human, ...reader });
  const credentials = useQuery({ ...credentialPendingQuery(), ...reader });
  const unread = useQuery({ ...myRepliesCountQuery(), enabled: human, ...reader });
  return { viewer, waiting, credentials, unread };
}

/** Holds the Inbox number's reads on every page: fetches them, the credential list's among them,
 *  whose view the shell holds. The shell calls it from a component that draws nothing (`app.tsx`'s
 *  `ShellReads`), so an answer of theirs draws that component again and not the shell; each
 *  element that shows the number reads it itself, as a reader only. */
export function useInboxCountReads(): void {
  useInboxReads();
}

/** The shell holds these count reads on every page; no count reader opens the Inbox row view.
 *  A snooze ending changes the count at the next read, under the server's clock. */
export function useInboxCount(): number | undefined {
  const { waiting, credentials, unread } = useInboxReads(READER_ONLY);
  return inboxCountOf(waiting.data, credentialRequestsOf(credentials), unread.data);
}

/** Drawn copies leave fetching to the shell, and mark every fetch until its answer is drawn.
 *  A failed fetch leaves no pending mark; non-current credentials suppress the number instead. */
export function useDrawnInboxCount(): { count: number | undefined; pending: boolean } {
  const { viewer, waiting, credentials, unread } = useInboxReads(READER_ONLY);
  const count = inboxCountOf(waiting.data, credentialRequestsOf(credentials), unread.data);
  const pending =
    viewer.isFetching || waiting.isFetching || credentials.isFetching || unread.isFetching;
  return { count, pending };
}
