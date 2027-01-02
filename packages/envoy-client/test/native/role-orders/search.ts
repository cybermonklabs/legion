import {
  EVENTS,
  MAY_REFUSE_AFTER_A_CHANGE,
  type OrderEvent,
  type OrderLibrary,
  OrderWorld,
} from "./world";

export type Order = readonly OrderEvent[];

const HELD: Order = ["want", "claim served"];
const HANDLED: Order = [...HELD, "handled"];
const PASSED_ON: Order = [...HELD, "other takes", "push", "read served"];
const ASKED: Order = ["ask", "time", "read served"];

const OTHER_KNOWN: Order = ["other takes", "ask", "read served"];

const TWO_WISHES: Order = ["want", "claim arrives", "want", "time"];

const LATE_ANSWERS: readonly Order[] = [
  ["other takes", "want", "claim arrives", "time"],
  [...HELD, "want", "time", "claim newest arrives", "other takes"],
  [...PASSED_ON, "beat", "read arrives", "other takes", "want", "time"],
  [...PASSED_ON, "want", "ask", "time", "read arrives", "other takes"],
  ["other takes", "ask", "read arrives", "other hands back", "want", "time"],
  [...OTHER_KNOWN, "want", "time", "ask", "time", "read arrives", "other hands back"],
  [...TWO_WISHES, "pages are slow", "other takes", "other hands back", "claim served"],
];
const FORCE_THAT_WAITS: readonly Order[] = [
  ["want", "claim told to wait", "take blind", "read served"],
  ["take blind", "read served", "claim told to wait"],
];
const REFUSED_WITHOUT_A_NAME: Order = [
  "hidden session holds",
  "take blind",
  "read served",
  "claim served",
];
const HIDDEN_HOLDERS: readonly Order[] = [
  REFUSED_WITHOUT_A_NAME,
  ["take blind", "read served"],
  [...HELD, "hidden session holds", "take blind", "read served"],
  [...REFUSED_WITHOUT_A_NAME, "claim answer lost", "time", "read served"],
  [...REFUSED_WITHOUT_A_NAME, "claim lost", "time", "read served", "claim served"],
];
const HELD_OPEN: readonly Order[] = [
  [...PASSED_ON, "other takes", "want", "connection", "claim served"],
  [...HELD, "want", "connection", "other takes", "claim told to wait long", "ask", "read served"],
];
const AFTER_ANOTHER: Order = ["other takes", "other releases", ...HELD];
const OLDER_LEASES: readonly Order[] = [
  [...AFTER_ANOTHER, "the lease before comes back"],
  [...AFTER_ANOTHER, "the lease before comes back", "other releases"],
  [...AFTER_ANOTHER, "other takes", "push", "read served", "other releases"],
  [...PASSED_ON, "other takes", "beat", "read served", "the lease before comes back"],
  [
    ...HELD,
    "leases are lost",
    ...HELD,
    "the lease before comes back",
    "want",
    "claim arrives",
    "release",
    "time",
    "release lost",
    "claim served",
  ],
];
const RESTORED: readonly Order[] = [
  [...PASSED_ON, "an old lease comes back"],
  [...HELD, "leases are lost", "beat", "read served", "an old lease comes back"],
];
const WANTED_AGAIN: Order = [...PASSED_ON, "an old lease comes back", "want"];
const OLD_RELEASES: readonly Order[] = [
  [...WANTED_AGAIN, "connection", "claim served", "other takes"],
  [...WANTED_AGAIN, "claim served", "release told to wait long"],
  [
    ...WANTED_AGAIN,
    "claim arrives",
    "time",
    "claim newest served",
    "release served",
    "claim newest served",
    "claim served",
  ],
];
const UNPROVED_RIGHTS: Order = [
  "earlier process holds",
  "want",
  "rights go",
  "claim served",
  "rights come",
  "rights go",
  "claim told to wait",
];
const LATER = "a quarter of an hour";
const TAKEN_IN: Order = [...HANDLED, "receipt served"];
const LET_GO: Order = [...TAKEN_IN, "release", "release served", LATER];
const RESTORED_UNSEEN: Order = [
  "release",
  "release arrives",
  "an old lease comes back",
  "time",
  "a second",
  ...ASKED,
];
export const SLOW_STARTS: readonly Order[] = [
  LET_GO,
  [...LET_GO, "an old lease comes back"],
  [...LET_GO, "a slow look"],
  [...LET_GO, "a slow look", "beat"],
  [...LET_GO, "a slow look", "read lost"],
  [...LET_GO, "a slow look", "an old lease comes back", "read arrives"],
  [...TAKEN_IN, LATER, ...RESTORED_UNSEEN],
  [...TAKEN_IN, LATER, "leases are lost", ...RESTORED_UNSEEN],
  [
    ...HELD,
    LATER,
    "handled",
    "leases are lost",
    "release",
    "receipt arrives",
    "an old lease comes back",
    ...ASKED,
  ],
  [...TAKEN_IN, LATER, "ask", "release", "time", "release served", "an old lease comes back"],
  ["want", "claim answer lost", "other takes", "time", "claim served", LATER],
  [...PASSED_ON, LATER],
  [...HELD, "rights go", "claim served", LATER],
];
const TWO_CLAIMS: readonly Order[] = [
  ["want", "time", "release", "ends"],
  ["want", ...ASKED, "claim answer lost", ...ASKED, "release"],
];

const STARTS: readonly Order[] = [
  [],
  ["want"],
  ["want", "time", "release"],
  ["want", "claim arrives", "claim answer lost"],
  ["want", "claim arrives", "claim answer lost", "time", "release"],
  HELD,
  HANDLED,
  [...HELD, "connection"],
  [...HANDLED, "connection"],
  [...HELD, "take blind"],
  [...HANDLED, "take blind"],
  [...HELD, "ask"],
  [...HELD, "beat", "read lost", "time"],
  [...HELD, "release"],
  [...HELD, "connection", "release"],
  [...HANDLED, "connection", "release"],
  [...HANDLED, "take blind", "release"],
  [...HANDLED, "receipt served", "release", "release served", "beat"],
  [...HELD, "other takes"],
  PASSED_ON,
  [...HANDLED, "other takes", "take blind", "receipt served", "release"],
  [...HELD, "connection", "leases are lost", "claim arrives", "push"],
  ["earlier process holds", ...HELD],
  [...HELD, "connection breaks"],
  [...HANDLED, "connection breaks", "release"],
  [...HELD, "put off", "release", "release told to wait"],
  [...HANDLED, "connection", "release", "ends", "time"],
  [...HELD, "rights go", "claim served"],
];

export const EARLY_STARTS = [
  ...STARTS.slice(0, 14),
  ...TWO_CLAIMS,
  ...FORCE_THAT_WAITS,
  ...HIDDEN_HOLDERS,
];
export const LATER_STARTS = STARTS.slice(14);
export const LATE_STARTS = [
  ...LATE_ANSWERS,
  ...HELD_OPEN,
  ...RESTORED,
  ...OLDER_LEASES,
  ...OLD_RELEASES,
  UNPROVED_RIGHTS,
];

export interface OrderSearch {
  readonly orders: number;
  readonly states: number;
  readonly found: ReadonlyMap<string, Order>;
}

function worldAt(library: OrderLibrary, order: Order): OrderWorld {
  const world = new OrderWorld(library);
  for (const event of order) {
    if (!world.play(event)) throw new Error(`"${event}" cannot come in ${order.join(", ")}`);
  }
  return world;
}

export function playOrder(library: OrderLibrary, order: Order): readonly string[] {
  const world = worldAt(library, order);
  world.rest();
  if (world.isActLeft) throw new Error(`the act inside a word never ran in ${order.join(", ")}`);
  return world.faults;
}

export function searchOrders(
  library: OrderLibrary,
  depth: number,
  starts: readonly Order[]
): OrderSearch {
  const found = new Map<string, Order>();
  const seen = new Set<string>();
  const answered = new Set<string>();
  let orders = 0;
  const judge = (world: OrderWorld, order: Order): boolean => {
    const isSound = world.faults.length === 0;
    world.rest(answered);
    for (const fault of world.faults) if (!found.has(fault)) found.set(fault, order);
    return isSound;
  };
  let front = starts.filter((start) => {
    const world = worldAt(library, start);
    seen.add(world.key());
    return judge(world, start);
  });
  for (let level = 1; level <= depth; level += 1) {
    const next: Order[] = [];
    for (const order of front) {
      let ready: OrderWorld | undefined;
      for (const event of EVENTS) {
        const world: OrderWorld = ready ?? worldAt(library, order);
        ready = undefined;
        if (!world.play(event)) {
          if (!MAY_REFUSE_AFTER_A_CHANGE.has(event)) ready = world;
          continue;
        }
        orders += 1;
        for (const fault of world.faults) {
          if (!found.has(fault)) found.set(fault, [...order, event]);
        }
        const key = world.key();
        if (seen.has(key)) continue;
        seen.add(key);
        if (judge(world, [...order, event])) next.push([...order, event]);
      }
    }
    front = next;
  }
  return { orders, states: seen.size, found };
}
