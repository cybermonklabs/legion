import { EVENTS, type Event, ListOrder, ONWARD } from "./list-orders";

export interface Find {
  readonly seed: number;
  readonly order: readonly Event[];
}

function random(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

const qualifies = (order:readonly Event[]):boolean => ["the host does not know its list","the heartbeat is answered"].every(event=>order.includes(event as Event));
const isEnough = (faults: readonly string[], only: string | undefined): boolean =>
  only === undefined ? faults.length > 0 : faults.includes(only);

/** The faults of one order. With `only`, the order is played on past each other fault until that one shows. */
export function faultsOf(order: readonly Event[], only?: string): readonly string[] {
  const one = new ListOrder();
  for (const event of order) {
    if (!one.play(event)) return [];
    if (isEnough(one.faults, only) && qualifies(order)) return one.faults;
  }
  one.heals();
  return qualifies(order) ? one.faults : [];
}

function reduced(order: readonly Event[], fault: string, only: string | undefined): readonly Event[] {
  let best = order;
  for (let width = Math.max(1, best.length >> 1); width > 0; width >>= 1)
    for (let at = 0; at < best.length; ) {
      const one = new ListOrder();
      const shorter = best.filter((_event, index) => index < at || index >= at + width);
      const valid = shorter.filter((event) => one.play(event));
      if (qualifies(valid) && faultsOf(valid, only).includes(fault)) {
        best = valid;
        at = 0;
      } else at += 1;
    }
  return best;
}

/** The shortest order found for each fault, in `count` random orders of at most `steps` events from `seed` on. */
export function searchLists({
  seed,
  count,
  steps,
  only,
}: {
  readonly seed: number;
  readonly count: number;
  readonly steps: number;
  readonly only?: string;
}): ReadonlyMap<string, Find> {
  const found = new Map<string, Find>();
  for (let offset = 0; offset < count; offset += 1) {
    const pick = random(seed + offset);
    const one = new ListOrder();
    const order: Event[] = [];
    while (order.length < steps && !(isEnough(one.faults, only) && qualifies(order))) {
      const events = pick() < 0.6 ? ONWARD : EVENTS;
      const event = events[Math.floor(pick() * events.length)];
      if (event !== undefined && one.play(event)) order.push(event);
    }
    if (!isEnough(one.faults, only)) one.heals();
    for (const fault of one.faults) {
      if (!qualifies(order) || (only !== undefined && fault !== only)) continue;
      const short = reduced(order, fault, only);
      if (short.length < (found.get(fault)?.order.length ?? Infinity))
        found.set(fault, { seed: seed + offset, order: short });
      if (only !== undefined) return found;
    }
  }
  return found;
}
