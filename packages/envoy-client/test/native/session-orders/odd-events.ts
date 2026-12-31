import { SEEN } from "../session-judge/context";
import type { SessionAnswer } from "../session-judge/types";
import { endsSession } from "./ending";
import { says, takesModes } from "./host-side";
import { stores } from "./stored";
import { wayOf } from "./ways";
import type { World } from "./world";
import { answersAgain, answersWith, receive } from "./world-wire";

const LONG_WAIT_MS = 60_000;
const SHORT_BOUND_MS = 1_000;
const MODE = "steer";
const OTHER_MODES = ["btw"];
const UNKNOWN_STORE = "mailbox-3";

/** @internal What a right service answers seldom or never, and what a host does seldom. */
export const ODD_EVENTS = [
  "mail is refused as malformed",
  "list is refused as malformed",
  "an older list is refused as malformed",
  "receipt is refused as malformed",
  "refuse is refused as malformed",
  "mail finds no list",
  "list finds no list",
  "mail has to wait for a minute",
  "refuse has to wait for a minute",
  "a refusal gets a second answer",
  "an unreadable copy of the connection before comes",
  "a message for a mode comes live",
  "a late live copy comes with a damaged header",
  "the host takes other modes",
  "the host handles the oldest and gives the end a second",
  "the host refuses the oldest and gives the end a second",
  "the host handles the oldest and gives the stop a second",
  "the host refuses the oldest and gives the stop a second",
  "the program stops",
] as const;

type Refusal = Extract<SessionAnswer, { readonly refusal: unknown }>["refusal"];

const UNFIT: Refusal = { code: "bad_request" };
const LATER: Refusal = { code: "unavailable", retry_after_ms: LONG_WAIT_MS };

/** @internal Plays one of these events, or gives nothing where the event is another one. */
export function playOdd(world: World, event: string): boolean | undefined {
  switch (event) {
    case "mail is refused as malformed":
      return refuses(world, "mail", UNFIT);
    case "list is refused as malformed":
      return refuses(world, "list", UNFIT);
    case "an older list is refused as malformed":
      return (
        wayOf(world, "request", "list", true) !== wayOf(world, "request", "list") &&
        refuses(world, "list", UNFIT, true)
      );
    case "receipt is refused as malformed":
      return refuses(world, "receipt", UNFIT);
    case "refuse is refused as malformed":
      return refuses(world, "refuse", UNFIT);
    case "mail finds no list":
      return refuses(world, "mail", { code: "no_list" });
    case "list finds no list": {
      const at = wayOf(world, "request", "list");
      const way = world.ways[at];
      if (way === undefined || way.kind === "live" || way.verb !== "list") return false;
      const { request } = way.request;
      if (!("whole" in request) || request.whole) return false;
      answersWith(world, at, "no list");
      return true;
    }
    case "mail has to wait for a minute":
      return refuses(world, "mail", LATER);
    case "refuse has to wait for a minute":
      return refuses(world, "refuse", LATER);
    case "a refusal gets a second answer":
      return answersAgain(world);
    case "an unreadable copy of the connection before comes": {
      if (world.old === undefined) return false;
      const { version: connection } = world.old;
      const mailbox = { id: UNKNOWN_STORE, seq: 1n };
      world.take({ kind: "live-unreadable", own: true, mailbox, connection });
      world.settle();
      return true;
    }
    case "a late live copy comes with a damaged header":
      return receivesDamaged(world);
    case "a message for a mode comes live":
      stores(world, SEEN, "comes", MODE);
      return true;
    case "the host takes other modes":
      if (!world.host.modes.includes(MODE)) return false;
      takesModes(world, OTHER_MODES);
      return true;
    case "the host handles the oldest and gives the end a second":
      return endsWith(world, "handled", false);
    case "the host refuses the oldest and gives the end a second":
      return endsWith(world, "never", false);
    case "the host handles the oldest and gives the stop a second":
      return endsWith(world, "handled", true);
    case "the host refuses the oldest and gives the stop a second":
      return endsWith(world, "never", true);
    case "the program stops":
      return endsSession(world, true);
    default:
      return undefined;
  }
}

/** @internal Its mailbox and its number can be read, and nothing else. */
function receivesDamaged(world: World): boolean {
  const at = world.ways.findIndex(({ kind }) => kind === "live");
  if (at === -1) return false;
  receive(world, at, true);
  return true;
}

function refuses(
  world: World,
  verb: "mail" | "list" | "receipt" | "refuse",
  refusal: Refusal,
  isOldest = false
): boolean {
  const at = wayOf(world, "request", verb, isOldest);
  if (at === -1) return false;
  answersWith(world, at, refusal);
  return true;
}

/** @internal Both words of the host come before the library acts on either. */
function endsWith(world: World, word: "handled" | "never", isStop: boolean): boolean {
  const item = world.host.open[0]?.item;
  if (world.ended !== undefined || item === undefined) return false;
  if (word === "never" && item.kind !== "message") return false;
  says(world, 0, word, false);
  return endsSession(world, isStop, SHORT_BOUND_MS);
}
