import { newSession } from "../../../src/native/session";
import { SESSION } from "../session-judge/context";
import { HOST_CALLS, NOT_LATE, takesModes } from "./host-side";
import type { World } from "./world";
import { closeLink } from "./world-wire";

const BOUND_MS = 10_000;

/** @internal `isStop` says that only the program stops, and `isGone` is true once the presence has ended: no heartbeat goes after it. */
export interface Ended {
  readonly until: number;
  readonly isStop: boolean;
  readonly isGone: boolean;
}

/** @internal The host ends the session, or stops the program. A stop that is finished takes an end no more. */
export function endsSession(world: World, isStop = false, withinMs = BOUND_MS): boolean {
  const { ended, now } = world;
  if (ended !== undefined && (isStop || !ended.isStop || !ended.isGone)) return false;
  if (ended === undefined) {
    world.ended = { until: now + withinMs, isStop, isGone: false };
    world.judge.ends(now, now + withinMs, isStop);
  } else world.ended = { ...ended, isStop: false };
  world.take({ kind: isStop ? "close" : "end", withinMs });
  world.take({ kind: "roles-ended" });
  world.settle();
  return true;
}

export function endsPresence(world: World): void {
  if (world.ended === undefined) return;
  world.ended = { ...world.ended, isGone: true };
  world.beatBy = undefined;
  world.judge.presenceEnds(world);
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
  world.regularAt = undefined;
  world.heardStore = "";
  world.leftStores = new Set();
  world.refusalLinks = new Map();
  world.judge.startsAnew(world.host, world.now);
  const { at, topics, changes, isAsked, pathChangeSaved, projectRecord } = host;
  const options = {
    changes,
    isNew: at === undefined && !isAsked && changes.every((word) => !word.wasFollowed),
    listConfirmedAt: world.now,
    listWasAsked: isAsked,
    ...(at === undefined ? {} : { savedList: { at, topics } }),
    ...(pathChangeSaved === undefined ? {} : { pathChangeSaved }),
    ...(projectRecord === undefined ? {} : { projectRecord }),
  };
  const fresh = newSession({ session: SESSION, options, limits: { hostCalls: HOST_CALLS } });
  world.state = { ...fresh, calls: world.state.calls };
  takesModes(world, world.host.modes);
}
