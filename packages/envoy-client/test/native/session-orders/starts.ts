import { SESSION } from "../session-judge/context";
import { DEEP_STARTS, deepStart } from "./deep-starts";
import { type OrderEvent, played } from "./events";
import { changes, hostAnswers, isLateWith } from "./host-side";
import { LOSS_STARTS, lossStart } from "./loss-starts";
import { MAIL_STARTS, mailStart } from "./mail-starts";
import { REVIEW_STARTS, reviewStart } from "./review-starts";
import { SILENCE_STARTS, silenceStart } from "./silence-starts";
import { losesLists } from "./stored";
import { FIRST_TOPIC } from "./topic-events";
import { TOPIC_STARTS, topicStart } from "./topic-starts";
import { wayOf } from "./ways";
import { World } from "./world";

export const STARTS = [
  "idle",
  "a full row",
  "a page half given",
  "just connected",
  "a read for a gap",
  "a read beside a lost list",
  "a sign-in beside all else",
  "an ask for the list beside all else",
  "a whole list beside all else",
  "an ask for the list beside a whole one",
  "a removal to save beside an ask for the list",
  "a remembered list on its way",
  "a remembered list beside two unsaved ones",
  ...REVIEW_STARTS,
  ...MAIL_STARTS,
  ...TOPIC_STARTS,
  "a long wait beside a later try",
  ...SILENCE_STARTS,
  ...DEEP_STARTS,
  ...LOSS_STARTS,
] as const;
export type StartName = (typeof STARTS)[number];

/** @internal They hold what can be open at once, each two of it in one of them. What a run has to reach is for the others. */
export const PAIR_STARTS: ReadonlySet<StartName> = new Set<StartName>([
  "a sign-in beside all else",
  "an ask for the list beside all else",
  "a whole list beside all else",
  "an ask for the list beside a whole one",
  "a removal to save beside an ask for the list",
]);

const LIVE = "a copy comes live";
const LOST = "a copy is stored, and its live copy is lost";
const LONG_WAIT_MS = 60_000;

function signedIn(): World {
  const world = new World();
  world.connects();
  changes(world, FIRST_TOPIC);
  while (world.ways.length > 0 && world.judge.faults.length === 0) world.serves(0);
  return world;
}

/** @internal Behind each start lie one message that is over and a list that is newer than what a restore brings back. */
function base(...open: readonly OrderEvent[]): World {
  const world = signedIn();
  played(world, LIVE, "the host handles the oldest", "receipt is answered", ...open);
  world.moment = world.service.moment();
  return played(world, "the host changes a topic", "list is answered");
}

/** @internal Time passes until a list goes out beside the ones that have no answer yet. The pauses between them grow. */
function untilListGoes(world: World): void {
  const lists = () => world.ways.filter((way) => way.kind === "request" && way.verb === "list");
  for (const before = lists().length; lists().length === before; ) {
    if (world.judge.faults.length > 0) return;
    const next = world.next();
    if (next === undefined) throw new Error("no list goes out any more");
    world.passes(next);
  }
}

/** @internal The first of two lists for new rights stays without an answer to the end, so whatever opens later is open beside
 * it: a save, a receipt, a list with changes, a read, a call at the host, and at last the sign-in after both stores have
 * lost the list. */
function signsIn(): World {
  const world = base(LIVE);
  played(world, LIVE, "the rights grow", "a connection stands");
  untilListGoes(world);
  isLateWith(world, "save");
  played(world, "list is answered", "the host handles the oldest", "mail is answered");
  played(world, "the host changes another topic");
  world.service.noteGap(SESSION);
  played(world, "heartbeat is answered");
  world.passes(world.now + 1);
  losesLists(world);
  played(world, "heartbeat is answered");
  untilListGoes(world);
  return world;
}

function asksBesideAll(): World {
  const world = signsIn();
  isLateWith(world, "whole");
  untilListGoes(world);
  played(world, "list is answered");
  if (!world.late.isAsked) hostAnswers(world, "save");
  return world;
}

function made(name: StartName): World {
  switch (name) {
    case "idle":
      return played(base(), LIVE, "the host handles the oldest", "receipt is answered");
    case "a long wait beside a later try": {
      const world = made("idle");
      played(world, "the host changes a topic");
      untilListGoes(world);
      world.service.settings.unavailable = LONG_WAIT_MS;
      world.serves(wayOf(world, "request", "list", true));
      delete world.service.settings.unavailable;
      return world;
    }
    case "a full row":
      return played(base(LIVE), LIVE);
    case "a page half given":
      return played(
        base(LIVE, LIVE, LOST, LOST),
        LOST,
        "heartbeat is answered",
        "the host handles the oldest",
        "receipt is answered",
        "mail is answered"
      );
    case "just connected":
      return played(base(LIVE), "the connection breaks", LOST, "a connection stands");
    case "a read for a gap": {
      const world = played(base(LIVE), LIVE, "the host handles the newest", "receipt is answered");
      world.service.noteGap(SESSION);
      return played(world, "heartbeat is answered");
    }
    case "a read beside a lost list": {
      const world = signedIn();
      played(world, LIVE, "the host handles the oldest", "receipt is answered", LIVE);
      world.service.noteGap(SESSION);
      played(world, "heartbeat is answered", "mail is answered late", "the host changes a topic");
      world.passes(world.now + 1);
      losesLists(world);
      return world;
    }
    case "a sign-in beside all else":
      return signsIn();
    case "an ask for the list beside all else":
      return asksBesideAll();
    case "a whole list beside all else":
      return played(asksBesideAll(), "the host names its whole list");
    case "an ask for the list beside a whole one": {
      const world = made("a read beside a lost list");
      isLateWith(world, "whole");
      played(world, "list is answered", "list is answered late");
      untilListGoes(world);
      untilListGoes(world);
      played(world, "an older list is answered");
      isLateWith(world, "save");
      return world;
    }
    case "a removal to save beside an ask for the list":
      return played(
        made("an ask for the list beside a whole one"),
        "the service takes a topic off",
        "heartbeat is answered"
      );
    case "a remembered list on its way":
      return played(
        made("idle"),
        "the newest list in both are restored",
        "the host changes a topic",
        "list is answered"
      );
    case "a remembered list beside two unsaved ones": {
      const world = made("idle");
      losesLists(world);
      played(world, "the host follows its topic once more", "list is answered");
      isLateWith(world, "save");
      return played(
        world,
        "list is answered",
        "list is answered",
        "the newest list in both are restored",
        "mail is answered",
        "list is answered"
      );
    }
    default: {
      const world =
        reviewStart(name) ??
        mailStart(name) ??
        silenceStart(name) ??
        lossStart(name, () => made("idle")) ??
        deepStart(name, made) ??
        topicStart(name, () => made("idle"));
      if (world === undefined) throw new Error(`no start is ${name}`);
      return world;
    }
  }
}

export function startAt(name: StartName): World {
  const world = made(name);
  world.reached.clear();
  return world;
}
