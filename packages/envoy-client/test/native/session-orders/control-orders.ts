import { EVENTS, type OrderEvent, play } from "./events";
import { mailStart, RIGHTS_STARTS } from "./mail-starts";
import { STARTS, startAt } from "./starts";
import { wayOutAlone } from "./way-out";
import { wayOf } from "./ways";
import type { World } from "./world";
import { answersWith } from "./world-wire";

const NO_EVENTS: Readonly<Record<string, true>> = { "at the start": true, "all is healed": true };

function plays(world: World, ...order: readonly OrderEvent[]): World {
  for (const event of order) {
    if (world.judge.faults.length > 0) return world;
    if (!play(world, event)) throw new Error(`"${event}" cannot come`);
  }
  return world;
}

function hasToWait(verb: "receipt" | "refuse", ms: number, ...order: readonly OrderEvent[]): World {
  const world = plays(startAt("idle"), ...order);
  const at = wayOf(world, "request", verb);
  answersWith(world, at, { code: "unavailable", retry_after_ms: ms });
  return world;
}

/** @internal No event of the search names these waits. */
const WAITING_STARTS: Readonly<Record<string, () => World>> = {
  "a refusal by the library itself that has to wait for a second": () =>
    hasToWait("refuse", 1_000, "the host takes other modes", "a message for a mode comes live"),
  "a receipt that has to wait for a minute": () =>
    hasToWait("receipt", 60_000, "a copy comes live", "the host handles the oldest"),
};

function begins(start: string): World {
  const waiting = WAITING_STARTS[start]?.();
  if (waiting !== undefined) return waiting;
  const later = RIGHTS_STARTS.find((name) => name === start);
  const world = later === undefined ? undefined : mailStart(later);
  if (world !== undefined) return world;
  const name = STARTS.find((name) => name === start);
  if (name === undefined) throw new Error(`no start is ${start}`);
  return startAt(name);
}

function eventsOf(order: string): readonly OrderEvent[] {
  return order
    .split(" → ")
    .filter((word) => !NO_EVENTS[word])
    .map((word) => {
      const event = EVENTS.find((event) => event === word);
      if (event === undefined) throw new Error(`no event is ${word}`);
      return event;
    });
}

/** @internal Plays one order as the search writes it, and its way out where no statement has found a fault before. */
export function faultsOfOrder(start: string, order: string): readonly string[] {
  const world = plays(begins(start), ...eventsOf(order));
  if (world.judge.faults.length === 0) wayOutAlone(world);
  return world.judge.faults;
}
