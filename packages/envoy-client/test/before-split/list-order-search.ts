import { T, U } from "./list-order-service";
import { ListOrder } from "./list-orders";

export const EVENTS = {
  "the program is the first of a new session": (one) => one.startsNew(),
  "the program starts with the mark of an open recovery": (one) => one.startsMarked(),
  "the host follows t": (one) => one.wants(T, "follow"),
  "the host ends t": (one) => one.wants(T, "unfollow"),
  "the host follows u": (one) => one.wants(U, "follow"),
  "the host ends u": (one) => one.wants(U, "unfollow"),
  "the list is asked": (one) => one.asks(false),
  "the list is asked once more": (one) => one.asks(true),
  "the list is judged": (one) => one.judges("oldest"),
  "the newest try is judged": (one) => one.judges("newest"),
  "the list is answered": (one) => one.isAnswered("oldest"),
  "the newest try is answered": (one) => one.isAnswered("second"),
  "a second answer to the same request arrives": (one) => one.isAnsweredAgain(),
  "an answer is lost": (one) => one.loses(),
  "the save goes out": (one) => one.saves(),
  "the save succeeds": (one) => one.hasSaved(),
  "the save fails": (one) => one.hasNotSaved(),
  "the host gives its whole list": (one) => one.gives(true),
  "the host does not know its list": (one) => one.gives(false),
  "the host puts off its whole list": (one) => one.putsOff(),
  "another program signs in": (one) => one.service.anotherSignsIn(),
  "another program follows t": (one) => one.service.anotherChanges(T, true),
  "another program ends t": (one) => one.service.anotherChanges(T, false),
  "another program follows u": (one) => one.service.anotherChanges(U, true),
  "another program ends u": (one) => one.service.anotherChanges(U, false),
  "the service takes t off": (one) => one.service.takesOff(T),
  "t is open again": (one) => one.service.opens(T),
  "t is open again, and another program follows it": (one) =>
    one.service.opens(T) && one.service.anotherChanges(T, true),
  "the service takes u off": (one) => one.service.takesOff(U),
  "u is open again": (one) => one.service.opens(U),
  "t cannot be judged": (one) => one.service.canJudge(T, false),
  "t can be judged": (one) => one.service.canJudge(T, true),
  "u cannot be judged": (one) => one.service.canJudge(U, false),
  "u can be judged": (one) => one.service.canJudge(U, true),
  "a list has room for one topic": (one) => one.service.hasRoomForOne(true),
  "a list has room for all": (one) => one.service.hasRoomForOne(false),
  "the list is lost": (one) => one.service.forgets(),
  "the log goes back by one list": (one) => one.service.goesBack(),
  "the log goes far back": (one) => one.service.goesFarBack(),
  "the log comes back under another name": (one) => one.service.isRenamed(false),
  "both stores come back under another name": (one) => one.service.isRenamed(true),
  "the records of the session are restored": (one) => one.service.restoresRecords(),
  "a heartbeat goes out": (one) => one.beats(),
  "the heartbeat is answered": (one) => one.isBeaten(),
  "a live copy names another log": (one) => one.hearsOtherLog(),
  "the rights change": (one) => one.connects("rights"),
  "the connection breaks": (one) => one.connects("breaks"),
  "the program starts again": (one) => one.startsAgain(true),
  "the program starts again without its saved list": (one) => one.startsAgain(false),
  "a page shows a gap": (one) => one.hasGap(true),
  "the gap is saved": (one) => one.hasGap(false),
  "a page is past the gaps": (one) => one.isPastGaps(),
} satisfies Record<string, (one: ListOrder) => boolean>;

export type Event = keyof typeof EVENTS;

const ALL = Object.keys(EVENTS) as Event[];

const CALL: readonly Event[] = ["the list is asked", "the list is judged", "the list is answered"];
const BEAT: readonly Event[] = ["a heartbeat goes out", "the heartbeat is answered"];
const SAVE: readonly Event[] = ["the save goes out", "the save succeeds"];

const ONWARD: readonly Event[] = [...CALL, ...BEAT, ...SAVE, "the host gives its whole list"];

const WHILE_ASKED: readonly Event[] = [
  ...BEAT,
  ...SAVE,
  "the host follows t",
  "the host ends t",
  "the host follows u",
  "the host ends u",
  "the host gives its whole list",
  "the host does not know its list",
  "the host puts off its whole list",
  "the rights change",
  "another program follows t",
  "the service takes t off",
];

const WHILE_REMOVED: readonly Event[] = [
  ...CALL,
  ...CALL,
  ...BEAT,
  ...BEAT,
  ...SAVE,
  "the save fails",
  "the host follows t",
  "the host follows u",
  "t is open again, and another program follows it",
  "another program follows t",
  "another program ends t",
  "the service takes t off",
  "the connection breaks",
];

const MARKED: readonly Event[] = [
  "the program starts with the mark of an open recovery",
  ...CALL,
  ...SAVE,
  "a page is past the gaps",
  "the log comes back under another name",
  "a live copy names another log",
  "the list is asked",
  "the list is judged",
];

const WHILE_MARKED: readonly Event[] = [
  ...CALL,
  ...SAVE,
  "the save fails",
  "a page is past the gaps",
  "the log comes back under another name",
  "a live copy names another log",
  "another program ends t",
  "the program starts again",
];

const WHILE_STOPPED: readonly Event[] = [
  ...CALL,
  ...BEAT,
  ...SAVE,
  ...SAVE,
  "the program starts again",
  "the program starts again",
  "t is open again, and another program follows it",
  "the service takes t off",
  "the host follows t",
];

const WHILE_TRIED: readonly Event[] = [
  ...CALL,
  ...BEAT,
  ...SAVE,
  "the list is asked once more",
  "the newest try is judged",
  "the newest try is answered",
  "the host follows t",
  "t is open again",
  "the service takes t off",
  "the service takes u off",
  "u is open again",
  "the log comes back under another name",
];

interface Theme {
  readonly start: readonly Event[];
  readonly often: readonly Event[];
  readonly whileRemoved?: readonly Event[];
}

const THEMES: readonly Theme[] = [
  { start: [], often: ONWARD },
  { start: [], often: [...ONWARD, "the service takes t off", "the host follows t"] },
  {
    start: [
      "the service takes t off",
      ...BEAT,
      "t is open again, and another program follows it",
      ...CALL,
      "another program ends t",
      ...CALL,
    ],
    often: ONWARD,
    whileRemoved: [
      ...CALL,
      ...CALL,
      ...CALL,
      ...BEAT,
      "t is open again, and another program follows it",
      "t is open again, and another program follows it",
      "another program ends t",
      "another program ends t",
      "the service takes t off",
      "the host follows t",
      "the connection breaks",
    ],
  },
  {
    start: [...CALL, "the host follows t", "the list is asked"],
    often: [
      ...CALL,
      ...BEAT,
      "the host follows t",
      "the service takes t off",
      "t is open again, and another program follows it",
      "the list is asked once more",
      "an answer is lost",
      "the connection breaks",
    ],
  },
  {
    start: [
      "another program ends t",
      ...CALL,
      "another program follows t",
      ...CALL,
      "another program ends t",
      ...CALL,
    ],
    often: [
      ...CALL,
      ...BEAT,
      "another program ends t",
      "another program follows t",
      "another program follows u",
      "another program ends u",
      "the save goes out",
      "the save fails",
    ],
  },
  {
    start: [
      "the service takes t off",
      ...BEAT,
      ...SAVE,
      "t is open again, and another program follows it",
      "the program starts again",
    ],
    often: ONWARD,
    whileRemoved: WHILE_STOPPED,
  },
  {
    start: [
      ...CALL,
      "the host follows u",
      "the list is asked",
      "the list is judged",
      "the service takes t off",
      ...BEAT,
      ...SAVE,
      ...SAVE,
      "t is open again, and another program follows it",
      "the list is answered",
      ...SAVE,
      "the program starts again",
    ],
    often: ONWARD,
    whileRemoved: WHILE_STOPPED,
  },
  {
    start: [
      ...CALL,
      "the host follows u",
      "the list is asked",
      "the list is judged",
      "the service takes t off",
      ...BEAT,
      ...SAVE,
      ...SAVE,
      "t is open again",
      "the host follows t",
      "the list is asked once more",
    ],
    often: WHILE_TRIED,
    whileRemoved: WHILE_TRIED,
  },
  {
    start: [
      "the host follows u",
      ...CALL,
      ...CALL,
      "the service takes t off",
      ...BEAT,
      ...SAVE,
      ...SAVE,
      ...SAVE,
      "t is open again",
      "the host follows t",
      "the list is asked",
      "the list is judged",
      "the service takes u off",
      ...BEAT,
      "the list is answered",
    ],
    often: WHILE_TRIED,
    whileRemoved: WHILE_TRIED,
  },
  {
    start: [
      "both stores come back under another name",
      ...BEAT,
      ...CALL,
      ...SAVE,
      "the host does not know its list",
      ...SAVE,
      "the program starts again",
    ],
    often: ONWARD,
  },
  {
    start: [
      "the list is asked",
      "the list is judged",
      "both stores come back under another name",
      "the program starts again without its saved list",
      ...CALL,
      ...SAVE,
      "the host ends t",
      "the service takes t off",
      ...BEAT,
      "the host follows t",
      "the host gives its whole list",
      "t is open again, and another program follows it",
      "the list is asked",
      "both stores come back under another name",
      "the list is judged",
      "the list is answered",
    ],
    often: WHILE_TRIED,
    whileRemoved: WHILE_TRIED,
  },
  {
    start: [
      "the list is lost",
      "the program starts again without its saved list",
      ...CALL,
      ...SAVE,
      "the host does not know its list",
      ...SAVE,
      "the list is asked",
      "another program follows t",
      "the list is judged",
      "the list is answered",
    ],
    often: [...ONWARD, "another program follows t", "the host does not know its list"],
  },
  {
    start: [...MARKED, "the save goes out", "the list is answered"],
    often: WHILE_MARKED,
  },
  {
    start: [...MARKED, "the list is answered", "the save goes out"],
    often: WHILE_MARKED,
  },
  {
    start: [...CALL, "the list is lost", "t cannot be judged", ...CALL, ...SAVE],
    often: [...ONWARD, "the list is lost", "t cannot be judged", "u cannot be judged"],
  },
];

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
