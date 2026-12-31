import { SESSION } from "../session-judge/context";
import { answersBehind } from "./page-events";
import { wayOf } from "./ways";
import type { World } from "./world";
import { answersWith, receivesChanged } from "./world-wire";

const UNKNOWN_STORE = "mailbox-3";

/** @internal What the service must never answer. */
export const WRONG_ANSWERS = [
  "mail ends below the number that it asked for",
  "mail is answered for another mailbox than it names",
  "mail names no mailbox and hears of another one",
  "mail hears of the mailbox that it names",
  "receipt hears of the mailbox that it names",
  "refuse hears of the mailbox that it names",
  "list is stored behind a removal",
] as const;

/** @internal Plays one of these answers, or gives nothing where the event is another one. */
export function playWrong(world: World, event: string): boolean | undefined {
  switch (event) {
    case "mail ends below the number that it asked for": {
      const at = wayOf(world, "request", "mail");
      const way = world.ways[at];
      if (way === undefined || way.kind === "live" || way.verb !== "mail") return false;
      const { request } = way.request;
      if (!("reach" in request) || !answersBehind(world, at)) return false;
      receivesChanged(world, world.ways.length - 1, ({ retry_after_ms: _, ...page }) => ({
        ...page,
        more: false,
      }));
      return true;
    }
    case "mail is answered for another mailbox than it names": {
      const at = wayOf(world, "request", "mail");
      if (namedBy(world, at) !== world.store) return false;
      world.arrives(at);
      receivesChanged(world, world.ways.length - 1, (page) => ({
        ...page,
        mailbox_id: UNKNOWN_STORE,
      }));
      return true;
    }
    case "mail names no mailbox and hears of another one": {
      const at = wayOf(world, "request", "mail");
      if (at === -1 || namedBy(world, at) !== undefined) return false;
      answersWith(world, at, { code: "other_mailbox", mailbox_id: UNKNOWN_STORE });
      return true;
    }
    case "mail hears of the mailbox that it names":
      return hearsOfItsOwn(world, "mail");
    case "receipt hears of the mailbox that it names":
      return hearsOfItsOwn(world, "receipt");
    case "refuse hears of the mailbox that it names":
      return hearsOfItsOwn(world, "refuse");
    case "list is stored behind a removal":
      return storesOlder(world);
    default:
      return undefined;
  }
}

/** @internal The answer has the number of the list that the call was based on, and names the removals of the newer list that stands. */
function storesOlder(world: World): boolean {
  const at = wayOf(world, "request", "list");
  const way = world.ways[at];
  const list = world.service.list(SESSION);
  if (way === undefined || !("request" in way) || way.request.verb !== "list") return false;
  const { request } = way.request;
  if (list === undefined || !("base" in request) || request.base === null) return false;
  const { add, base, remove, start, whole } = request;
  if (start || whole || add.length + remove.length > 0 || list.taken_off.size === 0) return false;
  if (base.log_id !== list.log_id || base.list_seq >= list.list_seq) return false;
  answersWith(world, at, {
    status: "stored",
    list: { ...list, ...base },
    added: [],
    refused: [],
  });
  return true;
}

function namedBy(world: World, at: number): string | undefined {
  const way = world.ways[at];
  if (way === undefined || way.kind === "live" || way.verb === "heartbeat") return undefined;
  const { request } = way.request;
  return "mailbox_id" in request ? request.mailbox_id : undefined;
}

function hearsOfItsOwn(world: World, verb: "mail" | "receipt" | "refuse"): boolean {
  const at = wayOf(world, "request", verb);
  const mailbox_id = namedBy(world, at);
  if (mailbox_id === undefined) return false;
  answersWith(world, at, { code: "other_mailbox", mailbox_id });
  return true;
}
