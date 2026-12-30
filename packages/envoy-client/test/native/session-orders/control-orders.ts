import { EVENTS, type OrderEvent, play } from "./events";
import { STARTS, startAt } from "./starts";
import { mailStart, RIGHTS_STARTS } from "./mail-starts";
import { wayOutAlone } from "./way-out";
import type { World } from "./world";

/** @internal The one start that no event of the search makes: the service refuses the first read of a connection as
 * `bad_request` by a plan, and not for a fault of the library. */
export const PLANNED_REFUSAL = "a read refused by a plan";

const NO_EVENTS: Readonly<Record<string, true>> = { "at the start": true, "all is healed": true };

function plays(world: World, ...order: readonly OrderEvent[]): World {
  for (const event of order) {
    if (world.judge.faults.length > 0) return world;
    if (!play(world, event)) throw new Error(`"${event}" cannot come`);
  }
  return world;
}

function begins(start: string): World {
  if (start === PLANNED_REFUSAL) {
    const world = plays(startAt("idle"), "the connection breaks");
    world.isRefusedByPlan = true;
    world.service.plan("mail", { answer: "bad_request" });
    return plays(world, "a connection stands", "mail is answered");
  }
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
