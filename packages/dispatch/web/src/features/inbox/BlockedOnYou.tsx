import type { CredentialPendingRow, InboxRow } from "@legion/contracts";
import { awaitsDecision } from "@legion/contracts/dispatch-api-constants";
import type { CredentialRequests } from "../../api/credential-pending";
import { readsOnePerson } from "../../api/inbox-one-read";
import type { WaitingPlan } from "../../api/waiting-plans";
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
  if (needs === undefined) return "Blocked on you";
  const { count, oldest } = needs;
  const items = `${count} ${count === 1 ? "item" : "items"}`;
  return `Blocked on you: ${items}${oldest === undefined ? "" : `, oldest ${compactAgeWords(oldest)}`}`;
}

export function needsYou(
  asks: readonly InboxRow[],
  credentialRequests: readonly CredentialPendingRow[],
  viewer: string | undefined,
  plans: readonly Pick<WaitingPlan, "at">[]
): NeedsYou {
  const since = [
    ...waitingOnYou(asks, viewer).map((ask) => ask.created_at),
    ...credentialRequests.filter(awaitsDecision).map((request) => request.requested_at),
    ...plans.map((plan) => plan.at),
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
  plans,
  viewer,
  waitingOn,
}: {
  readonly asksWaiting: number | undefined;
  readonly credentials: CredentialRequests;
  readonly list: readonly InboxRow[];
  readonly ownAsks: readonly InboxRow[];
  readonly plans: readonly Pick<WaitingPlan, "at">[] | undefined;
  readonly viewer: string | undefined;
  readonly waitingOn: string;
}): NeedsYou | undefined {
  if (credentials.status !== "listed" || plans === undefined) return undefined;
  let waiting: NeedsYou | undefined;
  if (!readsOnePerson(waitingOn)) {
    waiting = needsYou(list, credentials.requests, viewer, plans);
  } else if (asksWaiting !== undefined) {
    waiting = {
      count: asksWaiting + credentials.requests.filter(awaitsDecision).length + plans.length,
      oldest: needsYou(ownAsks, credentials.requests, viewer, plans).oldest,
    };
  }
  return waiting !== undefined && waiting.count > 0 ? waiting : undefined;
}
