import { type OrderEvent, play } from "./events";
import { changes } from "./host-side";
import { servesLower } from "./lower-place";
import { FIRST_TOPIC } from "./topic-events";
import { wayOf } from "./ways";
import { World } from "./world";

export const SILENCE_STARTS = [
  "reads without an answer beside a place that is answered lower",
  "a place whose tries before the last are answered lower",
] as const;

const NEARLY_MS = 110_000;

function played(world: World, ...events: readonly OrderEvent[]): World {
  for (const event of events) {
    if (world.judge.faults.length > 0) break;
    if (!play(world, event)) throw new Error(`${event} cannot come at the start`);
  }
  return world;
}

const receiptsOut = ({ ways }: World): number =>
  ways.filter((way) => way.kind === "request" && way.verb === "receipt").length;

/** @internal Time passes until just before two minutes are over. Heartbeats have their answer, and of the receipts at most
 * `most` have none. */
function passesNearly(world: World, most: number): World {
  for (const until = world.now + NEARLY_MS; world.judge.faults.length === 0; ) {
    while (receiptsOut(world) > most) servesLower(world, wayOf(world, "request", "receipt", true));
    if (wayOf(world, "request", "heartbeat") !== -1) played(world, "heartbeat is answered");
    const next = world.next();
    if (next === undefined || next > until) break;
    world.passes(next);
  }
  return world;
}

/** @internal In both the service has lost the place each time that it answers a receipt. Beside the reads, what a restore brings
 * back is from before the first list. */
export function silenceStart(name: string): World | undefined {
  const isRead = name === "reads without an answer beside a place that is answered lower";
  if (!isRead && name !== "a place whose tries before the last are answered lower")
    return undefined;
  const world = new World();
  world.connects();
  const { log, records } = world.service.moment();
  changes(world, FIRST_TOPIC);
  while (world.ways.length > 0 && world.judge.faults.length === 0) world.serves(0);
  world.moment = { ...world.service.moment(), ...(isRead ? { log, records } : {}) };
  played(world, "a copy comes live", "the host handles the oldest");
  if (isRead) played(world, "a copy is stored, and its live copy is lost", "heartbeat is answered");
  return passesNearly(world, isRead ? 0 : 1);
}
