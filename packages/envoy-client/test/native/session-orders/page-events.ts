import { SESSION, sees } from "../session-judge/context";
import type { World } from "./world";

const WAIT_MS = 2_000;

function readFrom(world: World, at: number): bigint | undefined {
  const way = world.ways[at];
  if (
    way === undefined ||
    way.kind === "live" ||
    way.verb !== "mail" ||
    way.request.verb !== "mail"
  )
    return undefined;
  const { mailbox_id, after } = way.request.request;
  if (mailbox_id !== undefined && mailbox_id !== world.store) return undefined;
  return after.get(SESSION) ?? world.service.place(SESSION).seq;
}

export function servesOne(world: World, at: number): boolean {
  const { copies, host, level } = world;
  const from = readFrom(world, at);
  if (from === undefined) return false;
  const next = copies.filter(
    ({ id, store, seq, project }) =>
      store === world.store && seq > from && sees(level, project) && !host.refused.has(id)
  );
  if (next.length < 2) return false;
  world.own.gives(1, () => world.serves(at));
  return true;
}

export function servesWait(world: World, at: number, ms = WAIT_MS): boolean {
  const { last, service } = world;
  const from = readFrom(world, at);
  if (from === undefined || last <= from) return false;
  service.hold(last, ms);
  world.arrives(at);
  world.service.hold(last);
  world.comes(world.ways.length - 1);
  return true;
}

/** @internal A copy of the service that is behind has the answer ready. */
export function answersBehind(world: World, at: number): boolean {
  const from = readFrom(world, at);
  if (from === undefined || world.last <= from) return false;
  const { service } = world;
  const previous = service.settings.seesUpTo;
  service.settings.seesUpTo = world.last - 1n;
  world.arrives(at);
  if (previous === undefined) delete world.service.settings.seesUpTo;
  else world.service.settings.seesUpTo = previous;
  return true;
}

export function servesBehind(world: World, at: number): boolean {
  if (!answersBehind(world, at)) return false;
  world.comes(world.ways.length - 1);
  return true;
}
