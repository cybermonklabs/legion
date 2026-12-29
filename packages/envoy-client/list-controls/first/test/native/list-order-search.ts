import { EVENTS, type Event, ListOrder, ONWARD, WHILE_ASKED } from "./list-orders";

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

/** Plays the events that can happen, up to the first fault, and then lets all heal. */
export function playOrder(events: readonly Event[]): {
  readonly order: readonly Event[];
  readonly faults: readonly string[];
} {
  const one = new ListOrder();
  const order = events.filter((event) => one.faults.length === 0 && one.play(event));
  if (one.faults.length === 0) one.heals();
  return { order, faults: one.faults };
}

function shorter(order: readonly Event[], fault: string): readonly Event[] | undefined {
  for (let a = 0; a < order.length; a += 1)
    for (let b = a; b < order.length; b += 1) {
      const next = playOrder(order.filter((_event, index) => index !== a && index !== b));
      if (next.faults.includes(fault)) return next.order;
    }
  return undefined;
}

function reduced(order: readonly Event[], fault: string): readonly Event[] {
  let best = order;
  for (let next = shorter(best, fault); next !== undefined; next = shorter(best, fault))
    best = next;
  return best;
}

export function searchLists({
  seed,
  count,
  steps,
}: {
  readonly seed: number;
  readonly count: number;
  readonly steps: number;
}): ReadonlyMap<string, Find> {
  const found = new Map<string, Find>();
  for (let offset = 0; offset < count; offset += 1) {
    const pick = random(seed + offset);
    const one = new ListOrder();
    const order: Event[] = [];
    while (order.length < steps && one.faults.length === 0) {
      const often = one.isHostAsked ? WHILE_ASKED : ONWARD;
      const events = pick() < 0.6 ? often : EVENTS;
      const event = events[Math.floor(pick() * events.length)];
      if (event !== undefined && one.play(event)) order.push(event);
    }
    if (one.faults.length === 0) one.heals();
    for (const fault of one.faults) {
      const short = reduced(order, fault);
      if (short.length < (found.get(fault)?.order.length ?? Infinity))
        found.set(fault, { seed: seed + offset, order: short });
    }
  }
  return found;
}
