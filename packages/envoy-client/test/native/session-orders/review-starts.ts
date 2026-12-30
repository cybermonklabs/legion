import { newSession } from "../../../src/native/session";
import { SESSION } from "../session-judge/context";
import { type OrderEvent, play } from "./events";
import { HOST_CALLS, isLateWith } from "./host-side";
import { anotherProgramStores } from "./other-program";
import { FIRST_TOPIC, THIRD_TOPIC } from "./topic-events";
import { World } from "./world";

export const REVIEW_STARTS = [
  "a marked wish without a saved list",
  "a marked whole-list retry",
  "a restored-topic save already finished",
  "the first page on its way",
] as const;

function played(world: World, ...events: readonly OrderEvent[]): World {
  for (const event of events) {
    if (world.judge.faults.length > 0) break;
    if (!play(world, event)) throw new Error(`${event} cannot come at the start`);
  }
  return world;
}

function marked(withList: boolean): World {
  const world = new World();
  if (withList) {
    world.host = { ...world.host, topics: [THIRD_TOPIC] };
    anotherProgramStores(world);
  }
  world.host = {
    ...world.host,
    topics: withList ? [] : [FIRST_TOPIC],
    isAsked: true,
    words: 1,
    changes: [{ id: "c1", topic: FIRST_TOPIC, kind: "follow", wasFollowed: true }],
    wish: new Set([FIRST_TOPIC]),
  };
  world.judge.startsAnew(world.host);
  world.state = newSession({
    session: SESSION,
    options: {
      changes: world.host.changes,
      isNew: false,
      listConfirmedAt: world.now,
      listWasAsked: true,
    },
    limits: { hostCalls: HOST_CALLS },
  });
  world.take({ kind: "capabilities", capabilities: ["steer"] });
  world.connects();
  world.moment = world.service.moment();
  return world;
}

export function reviewStart(name: string): World | undefined {
  if (name === "a marked wish without a saved list") {
    const world = marked(true);
    isLateWith(world, "save", "whole");
    return world;
  }
  if (name === "a marked whole-list retry") {
    const world = marked(false);
    played(world, "list is answered");
    const topics = world.host.topics;
    world.host = { ...world.host, topics: [THIRD_TOPIC] };
    anotherProgramStores(world);
    world.host = { ...world.host, topics };
    const lists = () =>
      world.ways.filter((way) => way.kind === "request" && way.verb === "list").length;
    while (lists() < 2) {
      if (world.judge.faults.length > 0) return world;
      const next = world.next();
      if (next === undefined) throw new Error("no retry of the whole list");
      world.passes(next);
    }
    isLateWith(world, "save");
    return world;
  }
  if (name === "a restored-topic save already finished") {
    const world = reviewStart("a marked whole-list retry");
    if (world === undefined) throw new Error("no recovery start");
    played(world, "an older list is answered", "the host has saved");
    isLateWith(world, "save");
    return world;
  }
  if (name === "the first page on its way") {
    const world = new World();
    world.connects();
    while (!world.ways.some((way) => way.kind === "request" && way.verb === "mail")) {
      if (world.judge.faults.length > 0) return world;
      const at = world.ways.findIndex((way) => way.kind === "request" && way.verb === "list");
      if (at < 0) throw new Error("no first list");
      world.serves(at);
    }
    world.moment = world.service.moment();
    return played(world, "mail is answered late");
  }
  return undefined;
}
