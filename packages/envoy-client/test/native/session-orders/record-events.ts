import type { SessionMailPage } from "@legion/contracts/envoy-native";
import { SESSION } from "../session-judge/context";
import { observesLists } from "./list-stores";
import { wayOf } from "./ways";
import type { World } from "./world";
import { receivesChanged } from "./world-wire";

const PAGE_WAIT_MS = 1_000;
const GIVEN_BEFORE_MS = 60_000;

/** @internal What a page can say of the record of the session, or bring once more. A full record answers only a read that names its
 * number: the library does not confirm the gaps of one before its first normal page yet. */
export const RECORD_EVENTS = [
  "mail is answered from a full record",
  "mail is answered with a message that is given again",
  "mail is answered with a copy from below its number",
  "the session moves on its path",
  "the old stay ends, and the session moves on its path",
] as const;

/** @internal Plays one of these events, or gives nothing where the event is another one. */
export function playRecord(world: World, event: string): boolean | undefined {
  switch (event) {
    case "mail is answered from a full record":
      return (
        askedFrom(world) !== undefined &&
        changesPage(world, (page) => ({
          mailbox_id: page.mailbox_id,
          log_id: page.log_id,
          through: new Map(),
          more: false,
          gaps: page.gaps,
          given_again: [],
          copies: [],
          retry_after_ms: PAGE_WAIT_MS,
          gaps_full: true,
        }))
      );
    case "mail is answered with a message that is given again": {
      const copy = earlier(world);
      return (
        copy !== undefined &&
        changesPage(world, (page) => ({
          ...page,
          given_again: [{ ...copy, given_at: world.now - GIVEN_BEFORE_MS }],
        }))
      );
    }
    case "mail is answered with a copy from below its number": {
      const from = askedFrom(world);
      const copy = from === undefined ? undefined : earlier(world, from);
      return (
        copy !== undefined &&
        changesPage(world, (page) => ({ ...page, copies: [copy, ...page.copies] }))
      );
    }
    case "the session moves on its path":
      return moves(world);
    case "the old stay ends, and the session moves on its path":
      if (world.own.plain.cameBy.has(SESSION)) return false;
      world.service.endStay(SESSION);
      observesLists(world);
      return moves(world);
    default:
      return undefined;
  }
}

function moves(world: World): boolean {
  const { cameBy, log } = world.own.plain;
  if (cameBy.has(SESSION) || log.last === 0n) return false;
  world.service.move(SESSION, log.last);
  observesLists(world);
  return true;
}

/** @internal The number that the read on its way names for the present mailbox. */
function askedFrom(world: World): bigint | undefined {
  const way = world.ways[wayOf(world, "request", "mail")];
  if (way === undefined || way.kind === "live" || way.verb === "heartbeat") return undefined;
  const { request } = way.request;
  return "after" in request && request.mailbox_id === world.store
    ? request.after.get(SESSION)
    : undefined;
}

/** @internal The newest copy of a message that the host has handled, as far as this number goes. */
function earlier({ host, own, store }: World, through?: bigint) {
  const { entries, id } = own.plain.mailboxes;
  if (id !== store) return undefined;
  const all = (entries.get(SESSION) ?? []).flatMap((entry) =>
    entry.type === "copy" &&
    host.handled.has(entry.copy.message_id) &&
    (through === undefined || entry.seq <= through)
      ? [entry]
      : []
  );
  const last = all.at(-1);
  if (last === undefined) return undefined;
  const { message_id, log_id, log_seq } = last.copy;
  const kind = "unreadable" as const;
  return { kind, session: SESSION, seq: last.seq, log_id, log_seq, message_id, fault: "a copy" };
}

function changesPage(world: World, change: (page: SessionMailPage) => SessionMailPage): boolean {
  const at = wayOf(world, "request", "mail");
  const way = world.ways[at];
  if (way === undefined || way.kind === "live" || way.verb === "heartbeat") return false;
  const { request } = way.request;
  if ("mailbox_id" in request && request.mailbox_id !== world.store) return false;
  world.arrives(at);
  receivesChanged(world, world.ways.length - 1, change);
  return true;
}
