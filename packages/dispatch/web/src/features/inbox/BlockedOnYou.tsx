import { awaitsDecision } from "@legion/contracts/dispatch-api-constants";

import type { CredentialPendingRow, InboxRow } from "../../api/types";
import { compactAgeWords } from "../../components/list/relative-time";
import { compareTimestamps, isTimestamp } from "../../lib/timestamps";
import type { CredentialRequests } from "../credentials/pending";
import { readsOnePerson } from "./one-read";
import { isMine } from "./sections";
import { isSnoozed } from "./snooze";

/** Open asks whose turn is a person's (`waiting_on === "human"`) and that the viewer has not
 *  deferred. Whose turn it is, not whose question it is: who answers it is the person the ask
 *  waits on, which `needsYou` below adds. An agent's progress note keeps its ask waiting on the
 *  agent, whoever replied last; a snooze keeps its ask off every "needs you" surface - the nav
 *  badge, the sidebar, the Inbox's Blocked on you control - until it returns, because
 *  deferring it is the viewer saying it does not need them now. A row that carries no snooze
 *  at all (an issue header's `open_asks`) is never deferred. */
export function waitingOnHuman<
  T extends Pick<InboxRow, "waiting_on"> & Partial<Pick<InboxRow, "snoozed_until">>,
>(asks: readonly T[]): T[] {
  return asks.filter((ask) => ask.waiting_on === "human" && !isSnoozed(ask));
}

/** The one rule for work waiting on the reader themselves: an open ask whose turn is a
 *  person's and that they have not deferred (`waitingOnHuman`), waiting on them
 *  (`isMine`, the same rule the list's own filter reads, which reads the server's
 *  `waiting_on_person`: the explicit recipient, else the issue's assignee, else the project's
 *  default when the issue holds nobody. A question on a project document follows that default
 *  when it has no explicit recipient). Every project names a default assignee, so every question
 *  is somebody's and
 *  a question nobody waits on is one an older server answered.
 *  Nobody is the reader until the login resolves, so an unknown viewer is waited on by
 *  nothing: a list taken over the whole inbox while the shell loads would not be theirs.
 *  The Inbox's Blocked on you control reads this, and every other count of such work - the
 *  Inbox number, the project page's pill, the Agents page's first card number - reads the
 *  server's count reads, which apply this rule (`asksWaitingOn` in the server's
 *  `api/inbox_counts.go`); one table of cases holds the two (`inbox-counts.json`, read by
 *  `inbox-counts.test.ts`), so they all mean the same thing. */
export function waitingOnYou(asks: readonly InboxRow[], viewer: string | undefined): InboxRow[] {
  if (viewer === undefined) return [];
  return waitingOnHuman(asks).filter((ask) => isMine({ ask, kind: "ask" }, viewer));
}

/** How much waits for the viewer, and since when. */
export interface NeedsYou {
  /** How many things wait for the viewer: asks and credential requests together. */
  readonly count: number;
  /** When the oldest of them began waiting, or undefined where nothing does. */
  readonly oldest: string | undefined;
}

/** What the Inbox switch's **Blocked on you** part is named and titled by, at every width: how
 *  many things wait for the viewer, and how long the oldest of them has waited; its name alone
 *  while a read it counts has not answered (`undefined`), which no number is drawn from. */
export function blockedOnYouText(needs: NeedsYou | undefined): string {
  if (needs === undefined) return "Blocked on you";
  const { count, oldest } = needs;
  const items = `${count} ${count === 1 ? "item" : "items"}`;
  return `Blocked on you: ${items}${oldest === undefined ? "" : `, oldest ${compactAgeWords(oldest)}`}`;
}

/** Everything that waits for the viewer themselves - every ask `waitingOnYou` keeps, and every
 *  pending credential request they may decide, as its approver or as anyone signed in -
 *  counted, with when the oldest of them began waiting (undefined when nothing does). An expired
 *  credential request is listed until somebody dismisses it, but nobody can decide it any more,
 *  so it waits on nobody and is neither counted nor the oldest (`awaitsDecision`). The Inbox
 *  switch reads this one rule, so its count of work waiting on the reader means the same thing
 *  whatever the list on screen is filtered to, and the Inbox number adds the same parts from the
 *  count reads (`inboxNumber`, `useInboxCount.ts`), which `inbox-counts.test.ts` holds to this
 *  sum. An ask is counted only once the login resolves - a number taken over the whole inbox
 *  while the shell loads would not be the reader's - which `waitingOnYou` already does; a
 *  credential request needs no login of the SPA's to scope it, because the list is already the
 *  caller's own: the browser may ask only `?approver=me` and Dispatch resolves it from the auth
 *  token, refusing any other value with `APPROVER_ME_ONLY` (`resolveApproverMe`,
 *  `packages/envoy/internal/dispatch/api/credential_requests.go`). So a request counts from the
 *  moment it is listed, as it did before the asks became the reader's own - a guard here would
 *  have suppressed requests that are the reader's by construction. A time `compareTimestamps`
 *  refuses still counts but is never the oldest: the broker's `requested_at` reaches here
 *  verbatim, and a throw here would take down the Inbox. */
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
