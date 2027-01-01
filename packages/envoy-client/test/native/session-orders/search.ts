import { EVENTS, type OrderEvent, play } from "./events";
import { type StartName, startAt } from "./starts";
import { WayOut } from "./way-out";
import { type Reach, World } from "./world";

export interface OrderSearch {
  readonly orders: number;
  readonly states: number;
  readonly moves: number;
  readonly found: ReadonlyMap<string, string>;
  readonly reached: ReadonlyMap<Reach, number>;
}

type Order = readonly OrderEvent[];

interface Front {
  readonly world: World;
  readonly order: Order;
}

export function* branches(
  { world, order }: Front,
  events: Iterable<OrderEvent> = EVENTS
): Generator<Front & { readonly event: OrderEvent }> {
  for (const event of events) {
    const branch = new World(world);
    if (play(branch, event)) yield { world: branch, order: [...order, event], event };
  }
}

/** @internal One share of the orders of a start, by their first event, and by their second one too where there are more shares than
 * events: `of` is a multiple of the number of events then. All shares together leave none out. */
export interface Share {
  readonly part: number;
  readonly of: number;
}

/** @internal Plays every order of up to `depth` events after one start, over states and the nearest first. A state of the
 * last level but one is not kept: it is made once more from the state before it, so the memory grows with the level
 * before that. */
export function searchOrders(
  start: StartName,
  depth: number,
  { part, of }: Share = { part: 1, of: 1 }
): OrderSearch {
  const found = new Map<string, string>();
  const seen = new Set<bigint>();
  const wayOut = new WayOut();
  let orders = 0;
  const finds = (faults: readonly string[], order: Order, end = ""): void => {
    for (const fault of faults)
      if (!found.has(fault)) {
        found.set(
          fault,
          [...order, end].filter((word) => word !== "").join(" → ") || "at the start"
        );
      }
  };
  const isNew = ({ world, order }: Front): boolean => {
    orders += 1;
    finds(world.judge.faults, order);
    if (world.judge.faults.length > 0) return false;
    const key = Bun.hash.wyhash(world.key());
    if (seen.has(key)) return false;
    seen.add(key);
    finds(wayOut.faultsOf(new World(world)), order, "all is healed");
    return true;
  };
  const first: Front = { world: startAt(start), order: [] };
  const firsts = Math.min(of, EVENTS.length);
  const own = [
    EVENTS.filter((_event, at) => at % firsts === (part - 1) % firsts),
    EVENTS.filter((_event, at) => at % (of / firsts) === Math.floor((part - 1) / firsts)),
  ];
  const next = (before: Front) => [...branches(before, own[before.order.length])].filter(isNew);
  let front: readonly Front[] = [first].filter(isNew);
  for (let level = 1; level < depth - 1; level += 1) {
    front = front.flatMap((before) =>
      next(before).map(({ world, order }) => ({ world: new World(world), order }))
    );
  }
  const last = front.map((before) => ({
    ...before,
    events: next(before).map(({ event }) => event),
  }));
  if (depth > 1) {
    for (const { world, order, events } of last) {
      for (const event of events) {
        const again = new World(world);
        play(again, event);
        next({ world: again, order: [...order, event] });
      }
    }
  }
  return {
    orders: orders - 1,
    states: seen.size,
    moves: wayOut.moves,
    found,
    reached: first.world.reached,
  };
}
