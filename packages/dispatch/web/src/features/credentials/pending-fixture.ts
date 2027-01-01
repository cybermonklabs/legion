import { awaitsDecision } from "@legion/contracts/dispatch-api-constants";

import type {
  CredentialPendingRow,
  CredentialRequestsV2,
  CredentialRequestsWaitingCountV2,
} from "../../api/types";

export function credentialPage(
  items: CredentialPendingRow[],
  next_after?: string
): CredentialRequestsV2 {
  return {
    items,
    limit: 50,
    offset: 0,
    total: null,
    ...(next_after === undefined ? {} : { next_after }),
  };
}

export function waitingCountOf(
  rows: readonly CredentialPendingRow[]
): CredentialRequestsWaitingCountV2 {
  const since = rows
    .filter(awaitsDecision)
    .map((row) => row.requested_at)
    .sort();
  const [oldest] = since;
  return {
    count: since.length,
    ...(oldest === undefined ? {} : { oldest_requested_at: oldest }),
  };
}
