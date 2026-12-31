import { SESSION } from "../session-judge/context";
import { startsAnew } from "./ending";
import { type OrderEvent, played } from "./events";
import { isLateWith } from "./host-side";
import { observesLists } from "./list-stores";
import { holdsFanout, losesLists, readsFanout, restores } from "./stored";
import { FIRST_TOPIC } from "./topic-events";
import type { World } from "./world";

/** @internal What the service says of a list that is lost, or that stands for another one. */
export const LOSS_STARTS = [
  "a gap that came with the whole list",
  "a gap that came with a changed list",
  "a program whose saved list no store has any more",
  "another list under the number of the saved one",
  "a list that lacks a project beside new rights",
  "a whole list after a move",
  "a full record before the first page",
] as const;
export type LossStart = (typeof LOSS_STARTS)[number];

const LOST = "a copy is stored, and its live copy is lost";

export function lossStart(name: string, rested: () => World): World | undefined {
  switch (LOSS_STARTS.find((start) => start === name)) {
    case "a gap that came with the whole list": {
      const world = rested();
      world.passes(world.now + 1);
      losesLists(world);
      played(world, "heartbeat is answered", "list is answered");
      isLateWith(world, "save");
      return played(world, "list is answered");
    }
    case "a gap that came with a changed list": {
      const world = otherList(rested());
      isLateWith(world, "save");
      return played(world, "the host changes another topic", "list is answered");
    }
    case "a program whose saved list no store has any more": {
      const world = rested();
      world.passes(world.now + 1);
      restores(world, "the log and the records");
      startsAnew(world);
      world.connects();
      return world;
    }
    case "another list under the number of the saved one":
      return otherList(rested());
    case "a list that lacks a project beside new rights":
      return played(
        rested(),
        "the rights shrink",
        "a connection stands",
        "another program has stored a list",
        "the rights grow",
        "a connection stands"
      );
    case "a whole list after a move":
      return played(
        rested(),
        "the session moves on its path",
        LOST,
        "the connection breaks",
        "a connection stands",
        "heartbeat is answered"
      );
    case "a full record before the first page": {
      const again: readonly OrderEvent[] = [LOST, "a connection stands"];
      const world = played(rested(), "the connection breaks", ...again);
      world.service.noteGap(SESSION);
      return played(world, "mail is answered from a full record");
    }
    default:
      return undefined;
  }
}

/** @internal The log and the records have lost the list that the host saved last, before fan-out read it. Another program then
 * stores one that gets its number. */
function otherList(world: World): World {
  holdsFanout(world);
  const { log, records } = world.service.moment();
  played(world, "the host changes a topic", "list is answered");
  world.service.restore({ log, records });
  observesLists(world);
  world.judge.restored(world.store, world.service.place(SESSION).seq);
  played(world, "another program has stored a list");
  readsFanout(world);
  if (world.service.list(SESSION)?.topics.includes(FIRST_TOPIC) !== true)
    throw new Error("another program has stored no list");
  return world;
}
