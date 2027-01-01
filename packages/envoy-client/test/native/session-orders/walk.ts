import { EVENTS, type OrderEvent, play } from "./events";
import { STARTS, type StartName, startAt } from "./starts";
import { WayOut } from "./way-out";
import { World } from "./world";

export interface Walk {
  readonly seed: number;
  readonly start: StartName;
  readonly order: readonly OrderEvent[];
  readonly faults: readonly string[];
}

function random(seed: number): () => number {
  let value = seed >>> 0;
  return () => {
    value = (value + 0x6d2b79f5) | 0;
    let mixed = Math.imul(value ^ (value >>> 15), 1 | value);
    mixed = (mixed + Math.imul(mixed ^ (mixed >>> 7), 61 | mixed)) ^ mixed;
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4_294_967_296;
  };
}

export function walkOrders(seed: number, steps: number, wayOut = new WayOut()): Walk {
  const pick = random(seed);
  const start = STARTS[Math.floor(pick() * STARTS.length)];
  if (start === undefined) throw new Error("no start was selected");
  let world = startAt(start);
  const order: OrderEvent[] = [];
  let faults: readonly string[] = world.judge.faults;
  while (order.length < steps && faults.length === 0) {
    const untried = [...EVENTS];
    let next: World | undefined;
    while (next === undefined && untried.length > 0) {
      const at = Math.floor(pick() * untried.length);
      const [event] = untried.splice(at, 1);
      if (event === undefined) throw new Error("no event was selected");
      const branch = new World(world);
      if (play(branch, event)) {
        next = branch;
        order.push(event);
      }
    }
    if (next === undefined) break;
    world = next;
    faults =
      world.judge.faults.length > 0
        ? world.judge.faults
        : order.length % 4 === 0
          ? wayOut.faultsOf(new World(world))
          : [];
  }
  if (faults.length === 0) faults = wayOut.faultsOf(new World(world));
  return { seed, start, order, faults };
}

export function reduceWalk(walk: Walk, fault: string): readonly OrderEvent[] {
  const wayOut = new WayOut();
  const faultsOf = (order: readonly OrderEvent[]) => {
    const world = startAt(walk.start);
    for (const event of order) {
      if (world.judge.faults.length > 0) return world.judge.faults;
      if (!play(world, event)) return [];
    }
    return world.judge.faults.length > 0 ? world.judge.faults : wayOut.faultsOf(world);
  };
  let best = walk.order;
  for (
    let size = Math.ceil(best.length / 2);
    size > 0;
    size = size === 1 ? 0 : Math.ceil(size / 2)
  ) {
    for (let at = 0; at < best.length; ) {
      const shorter = [...best.slice(0, at), ...best.slice(at + size)];
      if (faultsOf(shorter).includes(fault)) best = shorter;
      else at += size;
    }
  }
  return best;
}

if (import.meta.main) {
  const [first = 0, milliseconds = 0, steps = 20, perKind = 2] = process.argv.slice(2).map(Number);
  const until = performance.now() + milliseconds;
  const found = new Map<string, number>();
  const wayOut = new WayOut();
  let walks = 0;
  let played = 0;
  for (let seed = first; performance.now() < until; seed += 1) {
    const walk = walkOrders(seed, steps, wayOut);
    walks += 1;
    played += walk.order.length;
    for (const fault of walk.faults) {
      const count = (found.get(fault) ?? 0) + 1;
      found.set(fault, count);
      if (count <= perKind)
        console.log(
          "WALK",
          JSON.stringify({ seed, start: walk.start, fault, order: reduceWalk(walk, fault) })
        );
    }
  }
  console.log("WALKED", JSON.stringify({ walks, played, found: [...found] }));
}
