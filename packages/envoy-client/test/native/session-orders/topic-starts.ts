import { type OrderEvent, play } from "./events";
import { isLateWith } from "./host-side";
import { losesLists } from "./stored";
import type { World } from "./world";

export const TOPIC_STARTS = [
  "a removal on its way to the host",
  "a whole list beside an unsaved removal",
] as const;

function played(world: World, ...events: readonly OrderEvent[]): World {
  for (const event of events) {
    if (world.judge.faults.length > 0) break;
    if (!play(world, event)) throw new Error(`${event} cannot come at the start`);
  }
  return world;
}

/** @internal Both begin in a session at rest, whose list has two topics, and the host is late with the save that tells it
 * of the removal. */
export function topicStart(name: string, rested: () => World): World | undefined {
  if (name === "a removal on its way to the host") {
    const world = rested();
    isLateWith(world, "save");
    return played(world, "the service takes a topic off", "heartbeat is answered");
  }
  if (name === "a whole list beside an unsaved removal") {
    const world = rested();
    world.passes(world.now + 1);
    losesLists(world);
    isLateWith(world, "whole");
    played(world, "heartbeat is answered", "list is answered", "another program has stored a list");
    isLateWith(world, "save");
    return played(
      world,
      "the service takes a topic off",
      "heartbeat is answered",
      "the host changes a topic",
      "the host changes a topic",
      "the host names its whole list"
    );
  }
  return undefined;
}
