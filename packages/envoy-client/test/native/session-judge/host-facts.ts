import type { Facts } from "./facts";
import { sees } from "./context";
import type { Host } from "./host";
import type { Seen } from "./judge";
import { newsFaults } from "./news";
import type { SessionNews } from "./types";

export function savedFaults(
  facts: Facts,
  news: SessionNews,
  before: Host,
  after: Host
): readonly string[] {
  const faults = [...newsFaults(before, news, after)];
  if (news.refused.some(({ topic }) => !facts.refusedTopics.has(topic)))
    faults.push("follows: the host hears of a refusal that the service did not say");
  const isGapOwed =
    facts.slept.gaps.size > 0 && ![...facts.slept.gaps.keys()].some((name) => after.gaps.has(name));
  if (news.listAskIsOver && (facts.slept.isLost || facts.slept.after !== undefined || isGapOwed))
    faults.push("follows: the ask for the list is over before a page without a gap has shown it");
  return faults;
}

export function saidFacts(
  facts: Facts,
  name: string,
  word: "done" | "not-now",
  isGap: boolean,
  now: number
): Facts {
  if (word === "not-now") {
    const through =
      facts.taken.get(name)?.link !== facts.link ? (facts.pageThrough?.seq ?? 0n) : 0n;
    return {
      ...facts,
      putOff: new Map(facts.putOff).set(name, now),
      resetReach: through > facts.resetReach ? through : facts.resetReach,
    };
  }
  return {
    ...facts,
    progress: facts.progress + 1,
    completed: isGap ? facts.completed : new Set([...facts.completed, name]),
    gaps: isGap && !facts.gaps.has(name) ? new Map(facts.gaps).set(name, undefined) : facts.gaps,
  };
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
