import { wayOf } from "./ways";
import type { World } from "./world";

export const COPY_VERBS = ["mail", "receipt", "refuse", "heartbeat"] as const;
export type CopyVerb = (typeof COPY_VERBS)[number];

const UNKNOWN_STORE = "mailbox-3";

/** @internal Two copies of the service differ. The one that this call reaches has the mailbox in force that the library has left last,
 * or one that it has never seen, and the next call reaches the other copy again. */
export function servesOtherCopy(world: World, verb: CopyVerb, isLate = false): boolean {
  if (verb === "heartbeat") {
    if (world.link === undefined || world.ended?.isGone) return false;
    world.beat();
  }
  const at = wayOf(world, "request", verb);
  const way = world.ways[at];
  if (way === undefined || way.kind === "live") return false;
  if (way.verb !== "heartbeat") {
    const { request, verb: asked } = way.request;
    if (asked === "list" || !("mailbox_id" in request) || request.mailbox_id !== world.store)
      return false;
  }
  const { own } = world;
  const { fanout, log, mailboxes, records } = own.plain;
  const id = [...world.leftStores].filter((store) => store !== world.store).at(-1) ?? UNKNOWN_STORE;
  own.becomes({ ...own.plain, mailboxes: { ...mailboxes, id } });
  world.arrives(at);
  own.becomes({ ...own.plain, fanout, log, mailboxes, records });
  if (!isLate) world.comes(world.ways.length - 1);
  return true;
}
