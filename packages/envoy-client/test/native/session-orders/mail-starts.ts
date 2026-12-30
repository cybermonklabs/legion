import { type OrderEvent, play } from "./events";
import { changes, isLateWith } from "./host-side";
import { observesLists } from "./list-stores";
import { anotherProgramReads, anotherProgramStores } from "./other-program";
import { standsAgain } from "./stored";
import { FIRST_TOPIC } from "./topic-events";
import { wayOf } from "./ways";
import { World } from "./world";

export const MAIL_STARTS = [
  "a handled copy beside two open ones",
  "a read service behind open mail",
  "a lower list with its fan-out row",
  "a late first page beside a newer try",
  "a copy of a mailbox that stands again beside its first read",
  "a second word on a mailbox that stands again behind an older page",
  "a mailbox that stands again behind mail from before the connection",
] as const;

/** @internal These starts need the library's comparison of list rights before they can finish. */
export const RIGHTS_STARTS = ["a lower list under the rights of before"] as const;

function played(world: World, ...events: readonly OrderEvent[]): World {
  for (const event of events) {
    if (world.judge.faults.length > 0) break;
    if (!play(world, event)) throw new Error(`${event} cannot come at the start`);
  }
  return world;
}

function quiet(world: World): void {
  while (world.ways.length > 0 && world.judge.faults.length === 0) world.serves(0);
}

function signed(): World {
  const world = new World();
  world.connects();
  changes(world, FIRST_TOPIC);
  quiet(world);
  return world;
}

const handled = (): World =>
  played(signed(), "a copy comes live", "the host handles the oldest", "receipt is answered");

export function mailStart(name: string): World | undefined {
  if (name === "a lower list under the rights of before") {
    const world = new World();
    world.connects();
    quiet(world);
    const lower = world.service.moment();
    world.service.growLog(lower.log.last + 1_000_010n);
    played(world, "the rights grow", "a connection stands");
    quiet(world);
    world.moment = world.service.moment();
    world.service.restore({ log: lower.log, records: lower.records, fanout: lower.fanout });
    observesLists(world);
    isLateWith(world, "whole");
    return played(world, "heartbeat is answered");
  }
  if (name === "a lower list with its fan-out row") {
    const world = new World();
    anotherProgramStores(world);
    const lower = world.service.moment();
    world.service.growLog(lower.log.last + 1_000_010n);
    world.connects();
    quiet(world);
    world.moment = world.service.moment();
    const { last } = world.moment.log;
    world.service.restore({ log: lower.log, records: lower.records, fanout: lower.fanout });
    observesLists(world);
    isLateWith(world, "whole");
    played(world, "heartbeat is answered", "list is answered");
    world.service.growLog(last);
    return world;
  }
  if (name === "a late first page beside a newer try") {
    const world = new World();
    world.connects();
    changes(world, FIRST_TOPIC);
    while (wayOf(world, "request", "mail") === -1) world.serves(0);
    world.moment = world.service.moment();
    played(world, "a copy is stored, and its live copy is lost", "mail is answered late");
    const { reads } = world;
    for (let next = world.next(); world.reads === reads && next !== undefined; next = world.next())
      world.passes(next);
    anotherProgramReads(world);
    return world;
  }
  if (name === "a copy of a mailbox that stands again beside its first read") {
    const world = handled();
    world.moment = world.service.moment();
    played(world, "the mailboxes are restored", "heartbeat is answered");
    quiet(world);
    standsAgain(world, world.moment);
    return played(world, "heartbeat is answered", "mail is answered late", "a copy comes live");
  }
  if (
    name === "a second word on a mailbox that stands again behind an older page" ||
    name === "a mailbox that stands again behind mail from before the connection"
  ) {
    const world = handled();
    if (name === "a mailbox that stands again behind mail from before the connection") {
      world.moment = world.service.moment();
      played(world, "the mailboxes are restored", "heartbeat is answered");
      quiet(world);
      played(world, "a copy comes live", "a new connection takes the place of the old one");
      quiet(world);
      standsAgain(world, world.moment);
      return world;
    }
    played(world, "a copy is stored, and its live copy is late");
    world.moment = world.service.moment();
    played(world, "the mailboxes are restored", "heartbeat is answered", "mail is answered");
    played(world, "a late live copy comes", "mail is answered late");
    standsAgain(world, world.moment);
    return played(world, "heartbeat is answered");
  }
  if (name !== "a handled copy beside two open ones" && name !== "a read service behind open mail")
    return undefined;
  const world = handled();
  world.moment = world.service.moment();
  if (name === "a handled copy beside two open ones") {
    return played(
      world,
      "a copy comes live",
      "the host handles the oldest",
      "a copy comes live",
      "a copy comes live"
    );
  }
  return played(
    world,
    "a copy comes live",
    "a copy comes live",
    "the connection breaks",
    "a connection stands",
    "mail is answered from behind"
  );
}
