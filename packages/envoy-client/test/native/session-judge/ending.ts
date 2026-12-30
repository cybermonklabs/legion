import { callKey, type Facts } from "./facts";
import type { Host } from "./host";
import { isUnread } from "./mailbox";
import { ownPlace } from "./receipts";
import { startOwed } from "./restoration";
import type { SessionRequest } from "./types";

/** @internal The host has ended the session for good: when it said so, and by when its bound is over. `isOut` is true once the
 * end of the list has gone out, or the end of the presence where no list can be named. */
export interface Ending {
  readonly at: number;
  readonly until: number;
  readonly isOut: boolean;
}

const isSigningIn = ({ open }: Facts): boolean =>
  [...open.values()].some(
    ({ request }) => request.verb === "list" && !("end" in request.request) && request.request.start
  );

/** @internal The receipts and refusals that are out. The answer to a newer receipt settles the older ones, and any answer that
 * a message is refused settles each refusal of it. */
const unsettled = ({ answeredCalls, open, refusing }: Facts) =>
  [...open]
    .filter(([call, { request }]) =>
      request.verb === "refuse"
        ? refusing.has(callKey(request))
        : request.verb === "receipt" && call > (answeredCalls.get(callKey(request)) ?? 0)
    )
    .map(([, { request }]) => request.request);

/** @internal Whether a receipt or a refusal for the present mailbox is out, or a receipt is owed that this connection can still
 * take: for the place once its first page has come, and before that for any message that no answered place has passed. */
function hasReceiptLeft(facts: Facts): boolean {
  const { completed, confirmedPlace, pageThrough, store, taken } = facts;
  if (unsettled(facts).some((request) => "mailbox_id" in request && request.mailbox_id === store))
    return true;
  if (pageThrough !== undefined) return ownPlace(facts) > confirmedPlace;
  return (
    !startOwed(facts) &&
    [...taken].some(([id, { confirmed }]) => confirmed === undefined && completed.has(id))
  );
}

export function endingFaults(
  facts: Facts,
  request: SessionRequest,
  now: number
): { readonly ending: Ending | undefined; readonly faults: readonly string[] } {
  const { ending, newestListId } = facts;
  if (ending === undefined) return { ending, faults: [] };
  if (request.verb !== "list")
    return {
      ending,
      faults: ending.isOut ? ["end: another call goes out after the end of the session"] : [],
    };
  if (!("end" in request.request))
    return { ending, faults: ["end: a list goes out after the host has ended the session"] };
  const faults: string[] = [];
  if (request.request.list_id !== newestListId)
    faults.push("end: the end names another list than the newest that an answer has named");
  const isEarly = !ending.isOut && now < (ending.at + ending.until) / 2;
  if (isEarly && isSigningIn(facts))
    faults.push("end: the end goes out before the answer to a sign-in that is out");
  if (isEarly && hasReceiptLeft(facts))
    faults.push("end: the end goes out before a receipt or a refusal that can still go");
  return { ending: { ...ending, isOut: true }, faults };
}

/** @internal The presence ends beside the end of the list, or alone where no answer has named a list. */
export function presenceEnds({ ending, newestListId }: Facts): Ending | undefined {
  return ending === undefined || newestListId !== undefined ? ending : { ...ending, isOut: true };
}

/** @internal Whether answered receipts have named the highest handled copy of each mailbox: what the host has handled last
 * outlives its mailbox. */
function isNamed({ completed, namedDone, taken }: Facts): boolean {
  const last = new Map<string, readonly [string, bigint]>();
  for (const [id, { seq, store }] of taken)
    if (completed.has(id) && seq > (last.get(store)?.[1] ?? -1n)) last.set(store, [id, seq]);
  return [...last.values()].every(([id]) => namedDone.has(id));
}

/** @internal Whether a receipt or a refusal is owed that can go: only the first page of the connection holds them, and while a
 * sign-in is owed none comes. */
function owesReceipt(facts: Facts, host: Host): boolean {
  const { confirmedPlace, copies, gaps, pageThrough, receipts, refusing, store, taken } = facts;
  if (pageThrough === undefined && startOwed(facts)) return false;
  return (
    [...taken.values()].some(({ confirmed }) => confirmed === undefined) ||
    [...gaps.values()].includes(false) ||
    refusing.size > 0 ||
    receipts.low !== undefined ||
    copies.some(
      ({ store: other, copy }) =>
        other === store && copy.seq > confirmedPlace && host.handled.has(copy.message_id)
    ) ||
    !isNamed(facts)
  );
}

/** @internal With no sign-in, call of the host, receipt or refusal open or owed, nothing is left that the end may wait for. */
export function endDemands(facts: Facts, host: Host, now: number): readonly string[] {
  const { ending, newestListId, open } = facts;
  if (ending === undefined || ending.isOut || newestListId === undefined) return [];
  if (now >= ending.until) return ["end: the end of the list waits beyond the bound"];
  const isBusy =
    host.open.length > 0 ||
    unsettled(facts).length > 0 ||
    owesReceipt(facts, host) ||
    (isUnread(facts) && [...open.values()].some(({ request }) => request.verb === "mail"));
  return isBusy || isSigningIn(facts)
    ? []
    : ["end: the end of the list waits for something else than a sign-in that is out"];
}
