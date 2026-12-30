import { type Facts, NONE } from "./facts";
import { NO_RECEIPTS } from "./receipts";

/** @internal The library goes on to this mailbox, and back to one that it has left only where a new page `leads` there. */
export function movesTo(facts: Facts, store: string, leads = false): Facts {
  if (facts.store === store || (!leads && facts.left.has(store))) return facts;
  return {
    ...facts,
    store,
    left: new Set([...facts.left, facts.store].filter((one) => one !== "" && one !== store)),
    pageThrough: undefined,
    liveThrough: undefined,
    page: undefined,
    movedAt: facts.store === "" ? facts.movedAt : facts.newest,
    pagedAt: 0,
    highestHeard: 0n,
    resetReach: 0n,
    reached: 0n,
    confirmedPlace: 0n,
    receipts: NO_RECEIPTS,
    had: NONE,
    settled: new Set(),
    refusing: new Map([...facts.refusing].filter(([, one]) => one.store === store)),
    waits: new Map([...facts.waits].filter(([key]) => key !== "page")),
  };
}

/** @internal The library has gone on to another mailbox, and no page of it has come yet. */
export const isUnread = ({ left, pagedAt }: Pick<Facts, "left" | "pagedAt">): boolean =>
  left.size > 0 && pagedAt === 0;

/** @internal What the host has called handled, without this copy where it comes again after its place was confirmed, by a new
 * number or by a read from after that: the library may have forgotten the message, and asks the host once more. */
export function knownDone(
  { completed, taken }: Pick<Facts, "completed" | "taken">,
  id: string,
  { store, seq, call }: { store: string; seq: bigint; call: number | undefined }
): ReadonlySet<string> {
  const known = taken.get(id);
  return known?.confirmed === undefined ||
    (known.store === store &&
      seq <= known.seq &&
      (call === undefined || known.confirmed.reads.includes(call)))
    ? completed
    : new Set([...completed].filter((other) => other !== id));
}
