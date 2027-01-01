import { sees } from "./context";
import type { Facts } from "./facts";
import type { Host } from "./host";
import type { Seen } from "./judge";
import { OTHER_MAILBOX } from "./mailbox";
import { NOTHING } from "./nothing";
import { begins, CONNECTION } from "./standstill";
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
    if (isGap && facts.gaps.has(name)) return facts;
    const known = facts.taken.get(name);
    const through = known?.link !== facts.link ? (facts.pageThrough?.seq ?? 0n) : 0n;
    const isGone =
      known?.link === OTHER_MAILBOX &&
      !facts.copies.some(({ copy, isPast }) => copy.message_id === name && !isPast);
    const isElsewhere =
      (known?.from ?? facts.store) !== facts.store && facts.pageThrough === undefined;
    const isDropping =
      known !== undefined &&
      !isElsewhere &&
      known.store === facts.store &&
      (known.link === facts.link
        ? isFromBefore && facts.droppedThrough > 0
        : !isGone || isFromBefore);
    return {
      ...facts,
      putOff: new Map(facts.putOff).set(name, now),
      copies: facts.copies.map((one) =>
        one.copy.message_id === name ? { ...one, isPutOff: isDropping } : one
      ),
      ...(isDropping
        ? { droppedThrough: facts.newest + 1, forgottenThrough: facts.newest + 1 }
        : {}),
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

/** @internal The host puts off a copy from before the library left this mailbox, and nothing has shown it since. The library may know
 * its number still and begin the reading anew, or hold the "not now" for the message alone. The same holds for any copy while a
 * read from the start is owed: the library may begin that reading anew once more, and drop the page of a read that is out. */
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

/** @internal Another program starts with what the host has saved. What the service has said to the one before is lost. It has no
 * connection yet, and its mail stands still from now on. */
export function restartFacts(facts: Facts, { at, isAsked, topics }: Host, now: number): Facts {
  const { rights, place, passed, progress, causes, newest, link } = facts;
  const { confirmedList, gapsAtChange, lacking, lostLists, listStores } = facts;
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
    stands: begins(NOTHING.stands, CONNECTION, now),
    slept: { ...NOTHING.slept, isLost: isAsked },
    lacking: { open: lacking.saved, saved: lacking.saved, due: [] },
    logHeard: at?.logId,
    holdsList: at !== undefined,
    ownList:
      at === undefined ? null : { log_id: at.logId, list_seq: at.listSeq, write: at.write, topics },
  };
}
