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
import { type WaitingPlan, waitingPlansQuery } from "./waiting-plans";

const READER_ONLY = { refetchInterval: false, refetchOnMount: false } as const;

export function useSessionAskCounts(notifyOnChangeProps?: NotifyOnChangeProps) {
  return useQuery({ ...sessionAskCountsQuery(), enabled: useIsHuman(), notifyOnChangeProps });
}

export function inboxNumber(
  waiting: number,
  credentialRequests: readonly Pick<CredentialPendingRow, "state">[],
  unread: number,
  plans: readonly unknown[]
): number {
  return waiting + credentialRequests.filter(awaitsDecision).length + unread + plans.length;
}

function inboxCountOf(
  waiting: number | undefined,
  credentials: CredentialRequests,
  unread: number | undefined,
  plans: readonly WaitingPlan[] | undefined
): number | undefined {
  if (
    waiting === undefined ||
    credentials.status !== "listed" ||
    unread === undefined ||
    plans === undefined
  ) {
    return undefined;
  }
  return inboxNumber(waiting, credentials.requests, unread, plans);
}

function useInboxReads(reader: Partial<typeof READER_ONLY> = {}) {
  const viewer = useQuery({ ...whoAmIQuery(), ...reader });
  const human = isHuman(viewer.data);
  const waiting = useQuery({ ...asksWaitingCountQuery(), enabled: human, ...reader });
  const credentials = useQuery({ ...credentialPendingQuery(), ...reader });
  const unread = useQuery({ ...myRepliesCountQuery(), enabled: human, ...reader });
  const plans = useQuery({ ...waitingPlansQuery(), enabled: human, ...reader });
  return { viewer, waiting, credentials, unread, plans };
}

export function useInboxCountReads(): void {
  useInboxReads();
}

export function useInboxCount(): number | undefined {
  const { waiting, credentials, unread, plans } = useInboxReads(READER_ONLY);
  return inboxCountOf(waiting.data, credentialRequestsOf(credentials), unread.data, plans.data);
}

export function useDrawnInboxCount(): { count: number | undefined; pending: boolean } {
  const { viewer, waiting, credentials, unread, plans } = useInboxReads(READER_ONLY);
  const count = inboxCountOf(
    waiting.data,
    credentialRequestsOf(credentials),
    unread.data,
    plans.data
  );
  const pending =
    viewer.isFetching ||
    waiting.isFetching ||
    credentials.isFetching ||
    unread.isFetching ||
    plans.isFetching;
  return { count, pending };
}
