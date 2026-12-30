import { sees } from "./context";
import type { Facts } from "./facts";
import type { Host } from "./host";
import type { Seen } from "./judge";
import { OTHER_MAILBOX } from "./mailbox";
import { NOTHING } from "./nothing";

import type { Ways } from "./ways";

function saidFacts(
  facts: Facts,
  name: string,
  word: "done" | "not-now",
  isGap: boolean,
  now: number,
  isFromBefore = false
): Facts {
  if (word === "not-now") {
    const known = facts.taken.get(name);
    const through = known?.link !== facts.link ? (facts.pageThrough?.seq ?? 0n) : 0n;
    const isAnew = known?.link === OTHER_MAILBOX && facts.pageThrough === undefined;
    const isShown =
      isFromBefore ||
      known?.link !== OTHER_MAILBOX ||
      (facts.heard.get(name)?.call ?? 0) >= facts.storeFrom;
    const isDropping =
      known !== undefined &&
      known.link !== facts.link &&
      known.store === facts.store &&
      isShown &&
      !isAnew;
    return {
      ...facts,
      putOff: new Map(facts.putOff).set(name, now),
      copies: facts.copies.map((one) =>
        one.copy.message_id === name ? { ...one, isPutOff: isDropping } : one
      ),
      droppedThrough: isDropping ? facts.newest + 1 : facts.droppedThrough,
      resetReach: through > facts.resetReach ? through : facts.resetReach,
    };
  }
  return {
    ...facts,
    progress: facts.progress + 1,
    completed: isGap ? facts.completed : new Set([...facts.completed, name]),
    gaps: isGap && !facts.gaps.has(name) ? new Map(facts.gaps).set(name, false) : facts.gaps,
  };
}

/** @internal The host puts off a copy from before the library left this mailbox, and no page has shown it since. The library may know
 * its number still and begin the reading anew, or hold the "not now" for the message alone. */
export function saidIn(
  facts: Facts,
  name: string,
  word: "done" | "not-now",
  isGap: boolean,
  now: number
): Ways {
  const plain = saidFacts(facts, name, word, isGap, now);
  const again = saidFacts(facts, name, word, isGap, now, true);
  return again.droppedThrough === plain.droppedThrough ? [plain] : [plain, again];
}

export function placedFacts(
  facts: Facts,
  seq: bigint,
  level: number,
  { host, copies, store }: Seen
): { readonly facts: Facts; readonly faults: readonly string[] } {
  const { place } = facts;
  if (place.store === store && place.seq === seq) return { facts, faults: [] };
  const faults: string[] = [];
  if (place.store === store && seq < place.seq) faults.push("4: the place goes back");
  const passed = new Set(facts.passed);
  for (const copy of copies) {
    if (copy.store !== store || copy.seq > seq || copy.seq <= place.seq) continue;
    if (!sees(level, copy.project)) passed.add(copy.id);
    else if (!host.handled.has(copy.id) && !host.refused.has(copy.id) && !passed.has(copy.id))
      faults.push("4: the place passes a copy that is neither handled nor refused");
  }
  return { facts: { ...facts, passed, place: { store, seq } }, faults };
}

/** @internal Another program starts with what the host has saved. What the service has said to the one before is lost. */
export function restartFacts(facts: Facts, { at, isAsked, topics }: Host): Facts {
  const { rights, place, passed, progress, causes, newest, link } = facts;
  const { confirmedList, gapsAtChange, lostLists, listStores } = facts;
  return {
    ...NOTHING,
    rights,
    place,
    passed,
    progress,
    causes,
    newest,
    link,
    confirmedList,
    lostLists,
    listStores,
    gapsAtChange,
    slept: { ...NOTHING.slept, isLost: isAsked },
    logHeard: at?.logId,
    holdsList: at !== undefined,
    ownList: at === undefined ? null : { log_id: at.logId, list_seq: at.listSeq, topics },
  };
}
