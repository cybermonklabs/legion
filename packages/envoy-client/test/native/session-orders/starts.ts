import { FIRST_TOPIC, type OrderEvent, play } from "./events";
import { losesLists } from "./stored";
import { SESSION } from "./wire";
import { World } from "./world";

export const STARTS = [
  "idle",
  "a full row",
  "a page half given",
  "just connected",
  "a read for a gap",
  "a read beside a lost list",
] as const;
export type StartName = (typeof STARTS)[number];

const LIVE = "a copy comes live";
const LOST = "a copy is stored, and its live copy is lost";

/** @internal Stops at a fault, so a library that is wrong from the first call on is found and does not go round for good. */
function played(world: World, ...order: readonly OrderEvent[]): World {
  for (const event of order) {
    if (world.judge.faults.length > 0) return world;
    if (!play(world, event)) throw new Error(`"${event}" cannot come at the start`);
  }
  return world;
}

function signedIn(): World {
  const world = new World();
  world.connects();
  world.changes(FIRST_TOPIC);
  while (world.ways.length > 0 && world.judge.faults.length === 0) world.serves(0);
  return world;
}

/** @internal Behind each start lie one message that is over and a list that is newer than what a restore brings back. */
function base(...open: readonly OrderEvent[]): World {
  const world = signedIn();
  played(world, LIVE, "the host handles the oldest", "receipt is answered", ...open);
  world.moment = world.service.moment();
  return played(world, "the host changes a topic", "list is answered");
}

function made(name: StartName): World {
  switch (name) {
    case "idle":
      return played(base(), LIVE, "the host handles the oldest", "receipt is answered");
    case "a full row":
      return played(base(LIVE), LIVE);
    case "a page half given":
      return played(
        base(LIVE, LIVE, LOST, LOST),
        LOST,
        "heartbeat is answered",
        "the host handles the oldest",
        "receipt is answered",
        "mail is answered"
      );
    case "just connected":
      return played(base(LIVE), "the connection breaks", LOST, "a connection stands");
    case "a read for a gap": {
      const world = played(base(LIVE), LIVE, "the host handles the newest", "receipt is answered");
      world.service.noteGap(SESSION);
      return played(world, "heartbeat is answered");
    }
    case "a read beside a lost list": {
      const world = signedIn();
      played(world, LIVE, "the host handles the oldest", "receipt is answered", LIVE);
      world.service.noteGap(SESSION);
      played(world, "heartbeat is answered", "mail is answered late", "the host changes a topic");
      world.passes(world.now + 1);
      losesLists(world);
      world.moment = world.service.moment();
      return world;
    }
  }
}

export function startAt(name: StartName): World {
  const world = made(name);
  world.reached.clear();
  return world;
}
