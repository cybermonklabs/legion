import { newSession } from "../../../src/native/session";
import { SESSION } from "../session-judge/context";
import { HOST_CALLS, NOT_LATE } from "./host-side";
import type { World } from "./world";
import { closeLink } from "./world-wire";

const BOUND_MS = 10_000;

/** @internal `isGone` is true once the presence has ended: no heartbeat goes after it. */
export interface Ended {
  readonly until: number;
  readonly isGone: boolean;
}

export function endsSession(world: World): boolean {
  if (world.ended !== undefined) return false;
  const until = world.now + BOUND_MS;
  world.ended = { until, isGone: false };
  world.judge.ends(world.now, until);
  world.take({ kind: "end", withinMs: BOUND_MS });
  world.settle();
  return true;
}

export function endsPresence(world: World): void {
  if (world.ended === undefined) return;
  world.ended = { ...world.ended, isGone: true };
  world.beatBy = undefined;
  world.judge.presenceEnds();
}

function closes(world: World): void {
  for (const link of [world.link, world.old]) if (link !== undefined) closeLink(world, link);
  world.link = undefined;
  world.old = undefined;
}

/** @internal The program stops without a word, and another one starts with what the host has on its disk. */
export function startsAnew(world: World): void {
  closes(world);
  const { host } = world;
  world.host = { ...host, open: [], knowsNoList: false, isGone: false };
  world.late = NOT_LATE;
  world.program = "program-2";
  world.unanswered = new Map();
  world.beatBy = undefined;
  world.heardStore = "";
  world.leftStores = new Set();
  world.refusalLinks = new Map();
  world.judge.startsAnew(world.host);
  const { at, topics, changes, isAsked } = host;
  const options = {
    changes,
    isNew: at === undefined && !isAsked && changes.every((word) => !word.wasFollowed),
    listConfirmedAt: world.now,
    listWasAsked: isAsked,
    ...(at === undefined ? {} : { savedList: { at, topics } }),
  };
  const fresh = newSession({ session: SESSION, options, limits: { hostCalls: HOST_CALLS } });
  world.state = { ...fresh, calls: world.state.calls };
  world.take({ kind: "capabilities", capabilities: ["steer"] });
  world.settle();
}
