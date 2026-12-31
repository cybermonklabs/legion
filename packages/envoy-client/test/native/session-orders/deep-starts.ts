import { HIDDEN, SESSION } from "../session-judge/context";
import { type OrderEvent, played } from "./events";
import { servesOtherCopy } from "./other-copy";
import { servesWait } from "./page-events";
import { wayOf } from "./ways";
import type { World } from "./world";

/** @internal What a few events more show from here lies deeper than a search from the other starts goes. */
export const DEEP_STARTS = [
  "a put-off message behind a mailbox that came and went",
  "a refusal beside a mailbox that came and went",
  "a refusal that has to wait",
  "a handled message before the first page of a new connection",
  "a change that was overtaken twice beside a sign-in",
  "a change beside the sign-in that takes its place",
  "a change that has found no list twice",
  "a read that has found no list twice",
  "a refused read whose mail has all come",
  "an end beside a follow that waited for two minutes",
  "two pages that each name a wait",
  "a message whose mode the host takes no more",
  "a gap behind new rights and an open copy",
  "a connection after another one",
  "a read that waits since it named a mailbox",
  "a message that was hidden from the page that went over it",
] as const;
export type DeepStart = (typeof DEEP_STARTS)[number];

const LOST = "a copy is stored, and its live copy is lost";
const LATE = "a copy is stored, and its live copy is late";
const ELSEWHERE = "heartbeat is answered by another copy of the service";
const NEARLY_MS = 119_000;
const LONGER_WAIT_MS = 60_000;
const LONG_WAIT_MS = 30_000;

/** @internal Time passes, and only heartbeats have their answer. */
function passes(world: World, ms: number): World {
  for (const until = world.now + ms; world.judge.faults.length === 0; ) {
    if (wayOf(world, "request", "heartbeat") !== -1) played(world, "heartbeat is answered");
    world.passes(Math.min(world.next() ?? until, until));
    if (world.now === until) return world;
  }
  return world;
}

/** @internal Time passes until a call of this kind goes out. */
function untilGoes(world: World, verb: "list" | "mail"): World {
  const before = wayOf(world, "request", verb);
  while (wayOf(world, "request", verb) === before && world.judge.faults.length === 0) {
    const next = world.next();
    if (next === undefined) throw new Error(`no ${verb} goes out any more`);
    world.passes(next);
  }
  return world;
}

export function deepStart(
  name: string,
  from: (start: "idle" | "a full row") => World
): World | undefined {
  const start = DEEP_STARTS.find((start) => start === name);
  switch (start) {
    case "a put-off message behind a mailbox that came and went":
      return played(
        from("idle"),
        LATE,
        "heartbeat is answered",
        "mail is answered",
        "the host puts off the oldest",
        ELSEWHERE,
        "mail is answered",
        "mail is answered from behind"
      );
    case "a refusal beside a mailbox that came and went":
      return played(
        from("a full row"),
        ELSEWHERE,
        "mail is answered",
        "mail is answered",
        "the host refuses the oldest"
      );
    case "a refusal that has to wait":
      return played(
        from("a full row"),
        "the host refuses the oldest",
        "refuse has to wait for a minute"
      );
    case "a handled message before the first page of a new connection":
      return played(
        from("a full row"),
        "the host handles the oldest",
        "a new connection takes the place of the old one"
      );
    case "a change that was overtaken twice beside a sign-in":
      return overtakenTwice(from("idle"));
    case "a change beside the sign-in that takes its place": {
      const world = played(from("idle"), "the host changes a topic", "the log are restored");
      return untilGoes(played(world, "heartbeat is answered"), "list");
    }
    case "a change that has found no list twice": {
      const again: readonly OrderEvent[] = ["list finds no list", "list is answered"];
      const world = played(from("idle"), "the host changes a topic", ...again);
      played(world, "list is answered", ...again);
      return played(untilGoes(world, "list"), "list is answered");
    }
    case "a read that has found no list twice": {
      const world = played(from("idle"), LOST, "heartbeat is answered");
      const again: readonly OrderEvent[] = ["mail finds no list", "list finds no list"];
      const signsIn: readonly OrderEvent[] = ["list is answered", "list is answered"];
      return played(world, ...again, ...signsIn, ...again, "list is answered");
    }
    case "a refused read whose mail has all come": {
      const world = passes(played(from("idle"), LATE, "heartbeat is answered"), NEARLY_MS - 9_000);
      return played(
        world,
        "mail is refused as malformed",
        "a late live copy comes",
        "the host handles the oldest",
        "receipt is answered"
      );
    }
    case "an end beside a follow that waited for two minutes": {
      const world = passes(played(from("idle"), "the host changes a topic"), NEARLY_MS);
      return played(world, "the host changes a topic");
    }
    case "two pages that each name a wait":
      return twoWaits(from("idle"));
    case "a message whose mode the host takes no more":
      return played(from("idle"), "a message for a mode comes live", "the host takes other modes");
    case "a gap behind new rights and an open copy":
      return played(
        from("idle"),
        "a copy of another project is stored",
        "a copy comes live",
        "mail is answered",
        "a gap is stored",
        "the rights grow",
        "a connection stands",
        "list is answered"
      );
    case "a connection after another one":
      return played(
        from("idle"),
        "a new connection takes the place of the old one",
        "mail is answered"
      );
    case "a read that waits since it named a mailbox":
      return played(
        from("idle"),
        LOST,
        "heartbeat is answered",
        "mail is answered by another copy of the service",
        "mail is answered from behind",
        "heartbeat is answered"
      );
    case "a message that was hidden from the page that went over it":
      return hiddenFor(from("idle"), [
        "a copy comes live",
        "mail is answered",
        "the host handles the oldest",
        "receipt is answered",
      ]);
    case undefined:
      return undefined;
  }
}

/** @internal While these events come, the service shows a message to nobody, and the place goes over it. Its live copy is late. */
function hiddenFor(world: World, events: readonly OrderEvent[]): World {
  played(world, LATE);
  const copy = world.copies.at(-1);
  if (copy === undefined) throw new Error("no copy to hide");
  world.service.hide(SESSION, copy.seq, true);
  world.copies = [...world.copies.slice(0, -1), { ...copy, project: HIDDEN }];
  played(world, ...events);
  world.service.hide(SESSION, copy.seq, false);
  world.copies = world.copies.map((one) => (one.id === copy.id ? copy : one));
  return world;
}

function overtakenTwice(world: World): World {
  const overtaken: readonly OrderEvent[] = [
    "another program has stored a list",
    "list is answered",
  ];
  played(world, "the host changes a topic", ...overtaken, ...overtaken);
  untilGoes(played(world, "the log are restored", "heartbeat is answered"), "list");
  untilGoes(played(world, "list is answered"), "list");
  return played(world, "list is answered");
}

/** @internal Two tries of one read are answered with a wait each, and between them went a heartbeat whose answer names the mailbox of before. */
function twoWaits(world: World): World {
  played(world, "the mailboxes are restored", LOST, "heartbeat is answered");
  untilGoes(world, "mail");
  servesWait(world, wayOf(world, "request", "mail", true), LONGER_WAIT_MS);
  servesOtherCopy(world, "heartbeat", true);
  servesWait(world, wayOf(world, "request", "mail"), LONG_WAIT_MS);
  return world;
}
