import type { CredentialPendingRow, InboxRow } from "@legion/contracts";
import { awaitsDecision } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import type { CredentialRequests } from "../../api/credential-pending";
import { readsOnePerson } from "../../api/inbox-one-read";
import { compactAgeWords } from "../../components/list/relative-time";
import { compareTimestamps, isTimestamp } from "../../lib/timestamps";
import { isMine } from "./sections";
import { isSnoozed } from "./snooze";

export function waitingOnHuman<
  T extends Pick<InboxRow, "waiting_on"> & Partial<Pick<InboxRow, "snoozed_until">>,
>(asks: readonly T[]): T[] {
  return asks.filter((ask) => ask.waiting_on === "human" && !isSnoozed(ask));
}

export function waitingOnYou(asks: readonly InboxRow[], viewer: string | undefined): InboxRow[] {
  if (viewer === undefined) return [];
  return waitingOnHuman(asks).filter((ask) => isMine({ ask, kind: "ask" }, viewer));
}

export interface NeedsYou {
  readonly count: number;
  readonly oldest: string | undefined;
}

export function blockedOnYouText(needs: NeedsYou | undefined): string {
  if (needs === undefined) return DISPATCH_NAMES.asks_waiting_on_you;
  const { count, oldest } = needs;
  const items = `${count} ${count === 1 ? "item" : "items"}`;
  return `${DISPATCH_NAMES.asks_waiting_on_you}: ${items}${oldest === undefined ? "" : `, oldest ${compactAgeWords(oldest)}`}`;
}

export function needsYou(
  asks: readonly InboxRow[],
  credentialRequests: readonly CredentialPendingRow[],
  viewer: string | undefined
): NeedsYou {
  const since = [
    ...waitingOnYou(asks, viewer).map((ask) => ask.created_at),
    ...credentialRequests.filter(awaitsDecision).map((request) => request.requested_at),
  ];
  const oldest = since
    .filter(isTimestamp)
    .reduce<string | undefined>(
      (earlier, at) => (earlier === undefined || compareTimestamps(at, earlier) < 0 ? at : earlier),
      undefined
    );
  return { count: since.length, oldest };
}

export function blockedOnYouCount({
  asksWaiting,
  credentials,
  list,
  ownAsks,
  viewer,
  waitingOn,
}: {
  readonly asksWaiting: number | undefined;
  readonly credentials: CredentialRequests;
  readonly list: readonly InboxRow[];
  readonly ownAsks: readonly InboxRow[];
  readonly viewer: string | undefined;
  readonly waitingOn: string;
}): NeedsYou | undefined {
  if (credentials.status !== "listed") return undefined;
  let waiting: NeedsYou | undefined;
  if (!readsOnePerson(waitingOn)) {
    waiting = needsYou(list, credentials.requests, viewer);
  } else if (asksWaiting !== undefined) {
    waiting = {
      count: asksWaiting + credentials.requests.filter(awaitsDecision).length,
      oldest: needsYou(ownAsks, credentials.requests, viewer).oldest,
    };
  }
  return waiting !== undefined && waiting.count > 0 ? waiting : undefined;
}
