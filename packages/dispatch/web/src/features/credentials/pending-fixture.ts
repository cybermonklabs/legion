import { awaitsDecision } from "@legion/contracts/dispatch-api-constants";
import type {
  CredentialPendingRow,
  CredentialRequestsPageV2,
} from "@legion/contracts/dispatch-api-v2";

export function credentialPage(
  items: CredentialPendingRow[],
  next: string | null = null
): CredentialRequestsPageV2 {
  return { items, next, total: null };
}

function waitingSince(rows: readonly CredentialPendingRow[]): string[] {
  return rows
    .filter(awaitsDecision)
    .map((row) => row.requested_at)
    .sort();
}

export function waitingCountOf(rows: readonly CredentialPendingRow[]): number {
  return waitingSince(rows).length;
}

export function oldestWaitingOf(rows: readonly CredentialPendingRow[]): string | null {
  return waitingSince(rows)[0] ?? null;
}
