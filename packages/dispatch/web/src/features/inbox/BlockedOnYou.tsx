import { awaitsDecision } from "@legion/contracts/dispatch-api-constants";

import type { CredentialPendingRow, InboxRow } from "../../api/types";
import { compareTimestamps, isTimestamp } from "../../lib/timestamps";
import type { CredentialRequests } from "../credentials/pending";
import { formatAskAge } from "./ask-age";
import { readsOnePerson } from "./one-read";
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
  return `Blocked on you: ${items}${oldest === undefined ? "" : `, oldest ${formatAskAge(oldest)}`}`;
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

/** What the Inbox switch's **Blocked on you** counts beside the list read for `waitingOn`, or
 *  undefined where it draws no number: before the credential requests are listed, while nothing
 *  waits, and beside one other person's asks until a read has answered the reader's count. The
 *  reader's own list and every open ask both hold each ask waiting on the reader, so that list is
 *  counted (`needsYou`). A list of one other person's asks (`readsOnePerson`) holds none of them,
 *  so the reader's asks are counted by the one read's count of them (`asksWaiting`, by the same
 *  rule, `inbox-counts.test.ts`), which every read answers whoever the list is of, plus the
 *  requests they may decide; the oldest comes from the reader's own asks the cache still holds
 *  (`ownAsks`, none on a load straight onto such a list) and the requests. */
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
