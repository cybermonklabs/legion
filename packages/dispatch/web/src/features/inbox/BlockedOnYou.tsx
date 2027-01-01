import type { InboxRow } from "@legion/contracts";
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
  if (needs === undefined) return "Blocked on you";
  const { count, oldest } = needs;
  const items = `${count} ${count === 1 ? "item" : "items"}`;
  return `Blocked on you: ${items}${oldest === undefined ? "" : `, oldest ${compactAgeWords(oldest)}`}`;
}

export function needsYou(
  asks: readonly InboxRow[],
  credentials: NeedsYou | null,
  viewer: string | undefined
): NeedsYou {
  const own = waitingOnYou(asks, viewer);
  const count = own.length + (credentials?.count ?? 0);
  if (credentials !== null && credentials.count > 0 && credentials.oldest === undefined) {
    return { count, oldest: undefined };
  }
  const since = own.map((ask) => ask.created_at);
  if (credentials?.oldest !== undefined) since.push(credentials.oldest);
  const oldest = since
    .filter(isTimestamp)
    .reduce<string | undefined>(
      (earlier, at) => (earlier === undefined || compareTimestamps(at, earlier) < 0 ? at : earlier),
      undefined
    );
  return { count, oldest };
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
  readonly credentials: NeedsYou | null | undefined;
  readonly list: readonly InboxRow[];
  readonly ownAsks: readonly InboxRow[];
  readonly viewer: string | undefined;
  readonly waitingOn: string;
}): NeedsYou | undefined {
  if (credentials === undefined) return undefined;
  let waiting: NeedsYou | undefined;
  if (!readsOnePerson(waitingOn)) {
    waiting = needsYou(list, credentials, viewer);
  } else if (asksWaiting !== undefined) {
    waiting = {
      count: asksWaiting + (credentials?.count ?? 0),
      oldest: needsYou(ownAsks, credentials, viewer).oldest,
    };
  }
  return waiting !== undefined && waiting.count > 0 ? waiting : undefined;
}
