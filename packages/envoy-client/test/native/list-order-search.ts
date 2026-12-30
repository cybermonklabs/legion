import { EVENTS, type Event } from "./list-order-events";
import { ONWARD, THEMES, type Theme, WHILE_ASKED, WHILE_REMOVED } from "./list-order-themes";
import { ListOrder } from "./list-orders";
import { scatteredFrom } from "./random";
import { shorterOrder } from "./shorter-order";

const ALL = Object.keys(EVENTS) as Event[];
const ONLY_ONWARD: Theme = { start: [], often: ONWARD };
const PACES = [0.1, 0.5, 1] as const;
const OF_HOST = new Set<Event>(["the save succeeds", "the host gives its whole list"]);
const OF_LIST = new Set<Event>(["the list is answered", "the newest try is answered"]);
const OF_BEAT = new Set<Event>(["the heartbeat is answered", "the newest heartbeat is answered"]);
const TIME: readonly Event[] = [
  "one second passes",
  "five seconds pass",
  "thirty seconds pass",
  "one minute passes",
];

/** The host, the list and the heartbeats are slow or fast apart from each other. */
const drawnPace = (pick: () => number): number => PACES[Math.floor(pick() * PACES.length)] ?? 1;

/** Some events come often together, whichever they are. */
function drawnTheme(pick: () => number): Theme {
  const some = ALL.filter(() => pick() < 0.12);
  return { start: [], often: [...ONWARD, ...some], whileRemoved: [...ONWARD, ...some] };
}

/** The shortest order that breaks a statement, and the seed that found it. */
export interface Find {
  readonly seed: number;
  readonly order: readonly Event[];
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

/**
 * The order without each event, and each pair of events, that its fault does not need. The fault stays the first one:
 * behind another fault it would show the cause of that one.
 */
export function reduced(order: readonly Event[], fault: string): readonly Event[] {
  return shorterOrder(order, (events) => {
    const { order: played, faults } = playOrder(events);
    return faults[0] === fault ? played : undefined;
  });
}

/** One random order: its events, and the first statement that it breaks. */
export function drawOrder(
  seed: number,
  steps: number
): { readonly order: readonly Event[]; readonly faults: readonly string[] } {
  const pick = scatteredFrom(seed);
  const one = new ListOrder();
  const order: Event[] = [];
  const [host, list, beat] = [drawnPace(pick), drawnPace(pick), drawnPace(pick)];
  const paceOf = (event: Event): number =>
    OF_HOST.has(event) ? host : OF_LIST.has(event) ? list : OF_BEAT.has(event) ? beat : 1;
  const {
    start,
    often,
    whileRemoved = WHILE_REMOVED,
  } = pick() < 0.5 ? drawnTheme(pick) : (THEMES[Math.floor(pick() * THEMES.length)] ?? ONLY_ONWARD);
  const plays = (event: Event | undefined): void => {
    if (event !== undefined && one.play(EVENTS[event])) order.push(event);
  };
  for (const event of start.slice(0, Math.floor(pick() * (start.length + 1))))
    if (one.faults.length === 0) plays(event);
  while (order.length < steps && one.faults.length === 0) {
    const now = one.isHostAsked ? WHILE_ASKED : one.isRemovalTold ? whileRemoved : often;
    const events = pick() < 0.1 ? TIME : pick() < 0.6 ? now : ALL;
    const event = events[Math.floor(pick() * events.length)];
    if (event !== undefined && pick() < paceOf(event)) plays(event);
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
