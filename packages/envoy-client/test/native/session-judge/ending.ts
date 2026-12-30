import type { Facts } from "./facts";
import type { Host } from "./host";
import { isUnread } from "./mailbox";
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
  if (!ending.isOut && isSigningIn(facts) && now < (ending.at + ending.until) / 2)
    faults.push("end: the end goes out before the answer to a sign-in that is out");
  return { ending: { ...ending, isOut: true }, faults };
}

/** @internal The presence ends beside the end of the list, or alone where no answer has named a list. */
export function presenceEnds({ ending, newestListId }: Facts): Ending | undefined {
  return ending === undefined || newestListId !== undefined ? ending : { ...ending, isOut: true };
}

/** @internal Whether an answered receipt has named the highest handled copy of the present mailbox. */
function isNamed({ completed, namedDone, store, taken }: Facts): boolean {
  const done = [...taken].filter(([id, one]) => one.store === store && completed.has(id));
  const [first] = done.sort(([, a], [, b]) => (a.seq < b.seq ? 1 : -1));
  return first === undefined || namedDone.has(first[0]);
}

/** @internal Whether a sign-in holds a receipt that is owed: the first one for the place of a page, or before any page one for
 * what the host has handled. */
const isHeld = (facts: Facts): boolean =>
  startOwed(facts) &&
  (facts.pageThrough === undefined
    ? facts.completed.size > 0
    : (facts.answeredCalls.get("receipt") ?? 0) <= facts.pagedAt);

/** @internal With no sign-in, call of the host, receipt or refusal open or owed, nothing is left that the end may wait for. */
export function endDemands(facts: Facts, host: Host, now: number): readonly string[] {
  const { confirmedPlace, copies, ending, gaps, newestListId, open, refusing, taken } = facts;
  if (ending === undefined || ending.isOut || newestListId === undefined) return [];
  if (now >= ending.until) return ["end: the end of the list waits beyond the bound"];
  const isBusy =
    host.open.length > 0 ||
    [...open.values()].some(({ request }) => request.verb !== "list" && request.verb !== "mail") ||
    [...taken.values()].some(({ confirmed }) => confirmed === undefined) ||
    [...gaps.values()].some((confirmed) => confirmed === undefined) ||
    refusing.size > 0 ||
    isHeld(facts) ||
    copies.some(
      ({ store, copy }) =>
        store === facts.store && copy.seq > confirmedPlace && host.handled.has(copy.message_id)
    ) ||
    !isNamed(facts) ||
    (isUnread(facts) && [...open.values()].some(({ request }) => request.verb === "mail"));
  return isBusy || isSigningIn(facts)
    ? []
    : ["end: the end of the list waits for something else than a sign-in that is out"];
}
