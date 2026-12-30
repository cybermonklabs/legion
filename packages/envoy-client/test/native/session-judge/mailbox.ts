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
    droppedThrough: 0,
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

/** @internal An answer that names another mailbox leads there, also one to an older try. To one that was left before only a page
 * leads back, so a read asks which one stands. */
export const namesStore = (facts: Facts, store: string): Facts =>
  facts.left.has(store) ? doubtedBy(facts, store) : movesTo(facts, store);

/** @internal A mailbox that was left is named again, so a read has to ask which one stands. */
export const doubtedBy = (facts: Facts, store: string): Facts => ({
  ...facts,
  doubts: new Map(facts.doubts).set(store, facts.newest),
  isStoreOpen: true,
});

/** @internal The library has gone on to another mailbox, and no page of it has come yet. */
export const isUnread = ({ left, pagedAt }: Pick<Facts, "left" | "pagedAt">): boolean =>
  left.size > 0 && pagedAt === 0;

/** @internal A number above every one that a confirmation has passed makes the receipt of its message owed again. */
export function takenAgain(
  { taken, highestById }: Pick<Facts, "taken" | "highestById">,
  id: string,
  { store, seq }: { readonly store: string; readonly seq: bigint }
): Facts["taken"] {
  const known = taken.get(id);
  const highest = highestById.get(id);
  const passed = highest?.store === store ? highest.seq : (known?.seq ?? 0n);
  if (known?.confirmed === undefined || known.store !== store || seq <= passed) return taken;
  return new Map(taken).set(id, { store, seq, link: known.link });
}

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
