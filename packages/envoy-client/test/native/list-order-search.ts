import { EVENTS, type Event } from "./list-order-events";
import { ONWARD, THEMES, WHILE_ASKED, WHILE_REMOVED } from "./list-order-themes";
import { ListOrder } from "./list-orders";

const ALL = Object.keys(EVENTS) as Event[];

/** The shortest order that breaks a statement, and the seed that found it. */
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
  const order = events.filter((event) => one.faults.length === 0 && one.play(EVENTS[event]));
  if (one.faults.length === 0) one.heals();
  return { order, faults: one.faults };
}

function without(
  order: readonly Event[],
  fault: string,
  isLeftOut: (index: number) => boolean
): readonly Event[] | undefined {
  const next = playOrder(order.filter((_event, index) => !isLeftOut(index)));
  return next.faults[0] === fault ? next.order : undefined;
}

function withoutBlocks(order: readonly Event[], fault: string): readonly Event[] {
  let best = order;
  for (let size = Math.ceil(order.length / 2); size > 1; size = Math.floor(size / 2))
    for (let from = 0; from < best.length; ) {
      const next = without(best, fault, (index) => index >= from && index < from + size);
      if (next === undefined) from += size;
      else best = next;
    }
  return best;
}

function withoutPair(order: readonly Event[], fault: string): readonly Event[] | undefined {
  for (let a = 0; a < order.length; a += 1)
    for (let b = a; b < order.length; b += 1) {
      const next = without(order, fault, (index) => index === a || index === b);
      if (next !== undefined) return next;
    }
  return undefined;
}

/**
 * The order without each event, and each pair of events, that its fault does not need. The fault stays the first one:
 * behind another fault it would show the cause of that one.
 */
export function reduced(order: readonly Event[], fault: string): readonly Event[] {
  let best = withoutBlocks(order, fault);
  for (let next = withoutPair(best, fault); next !== undefined; next = withoutPair(best, fault))
    best = next;
  return best;
}

/** One random order: its events, and the first statement that it breaks. */
export function drawOrder(
  seed: number,
  steps: number
): { readonly order: readonly Event[]; readonly faults: readonly string[] } {
  const pick = random(seed);
  const one = new ListOrder();
  const order: Event[] = [];
  const {
    start,
    often,
    whileRemoved = WHILE_REMOVED,
  } = THEMES[Math.floor(pick() * THEMES.length)] ?? { start: [], often: ONWARD };
  const plays = (event: Event | undefined): void => {
    if (event !== undefined && one.play(EVENTS[event])) order.push(event);
  };
  for (const event of start.slice(0, Math.floor(pick() * (start.length + 1))))
    if (one.faults.length === 0) plays(event);
  while (order.length < steps && one.faults.length === 0) {
    const now = one.isHostAsked ? WHILE_ASKED : one.isRemovalTold ? whileRemoved : often;
    const events = pick() < 0.6 ? now : ALL;
    plays(events[Math.floor(pick() * events.length)]);
  }
  if (one.faults.length === 0) one.heals();
  return { order, faults: one.faults };
}

/** The shortest order for each statement that is the first to break. */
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
  for (let at = seed; at < seed + count; at += 1) {
    const {
      order,
      faults: [fault],
    } = drawOrder(at, steps);
    if (fault === undefined) continue;
    const short = reduced(order, fault);
    if (short.length < (found.get(fault)?.order.length ?? Infinity))
      found.set(fault, { seed: at, order: short });
  }
  return found;
}
