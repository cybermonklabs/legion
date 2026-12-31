import { HIDDEN, KEPT, RIGHTS, SEEN, sees } from "../session-judge/context";
import { endsSession, startsAnew } from "./ending";
import { hostAnswers, says } from "./host-side";
import { servesLower } from "./lower-place";
import { ODD_EVENTS, playOdd } from "./odd-events";
import { COPY_VERBS, servesOtherCopy } from "./other-copy";
import { anotherProgramHandles } from "./other-program";
import { servesBehind, servesOne, servesWait } from "./page-events";
import { playRecord, RECORD_EVENTS } from "./record-events";
import {
  hasList,
  holdsFanout,
  RESTORES,
  readsFanout,
  restores,
  stores,
  storesAgain,
  storesGap,
} from "./stored";
import { judgesTopics, playTopic, TOPIC_EVENTS } from "./topic-events";
import { wayOf } from "./ways";
import type { World } from "./world";
import { playWrong, WRONG_ANSWERS } from "./wrong-answers";

const VERBS = ["mail", "list", "receipt", "refuse", "heartbeat"] as const;
const FATES = ["is answered", "is answered late", "gets its late answer"] as const;

const OTHER_EVENTS = [
  ...TOPIC_EVENTS,
  ...ODD_EVENTS,
  ...WRONG_ANSWERS,
  ...RECORD_EVENTS,
  "a copy comes live",
  "a copy is stored, and its live copy is lost",
  "a copy is stored, and its live copy is late",
  "a late live copy comes",
  "a copy of another project is stored",
  "a message gets a second number",
  "a handled message gets a second number",
  "a gap is stored",
  "mail is answered with more",
  "mail is answered with a wait",
  "mail is answered from behind",
  "receipt is answered with a lower place",
  "an older mail is answered",
  "an older list is answered",
  "the host handles the oldest",
  "the host handles the newest",
  "the host puts off the oldest",
  "the host puts off the newest",
  "the host refuses the oldest",
  "the connection breaks",
  "another program has handled a copy",
  "a connection stands",
  "a new connection takes the place of the old one",
  "the rights grow",
  "the rights shrink",
  "time passes",
  "the program starts anew",
  "the host ends the session",
  "the host has saved",
  "the host cannot save",
  "the host names its whole list",
  "the host cannot name its list",
  "fan-out stops reading",
  "fan-out reads",
] as const;

export type OrderEvent =
  | (typeof OTHER_EVENTS)[number]
  | `${(typeof VERBS)[number]} ${(typeof FATES)[number]}`
  | `${(typeof RESTORES)[number]} are restored`
  | `${(typeof COPY_VERBS)[number]} is answered by another copy of the service`;

export const EVENTS: readonly OrderEvent[] = [
  ...OTHER_EVENTS,
  ...VERBS.flatMap((verb) => FATES.map((fate) => `${verb} ${fate}` as const)),
  ...RESTORES.map((what) => `${what} are restored` as const),
  ...COPY_VERBS.map((verb) => `${verb} is answered by another copy of the service` as const),
];

const ENTRIES: ReadonlySet<OrderEvent> = new Set<OrderEvent>([
  "a copy comes live",
  "a copy is stored, and its live copy is lost",
  "a copy is stored, and its live copy is late",
  "a copy of another project is stored",
  "a message gets a second number",
  "a handled message gets a second number",
  "a gap is stored",
  "a message for a mode comes live",
]);

/** @internal What a host does not do once it has ended the session, or what then differs in nothing. */
const NOT_AFTER_THE_END: ReadonlySet<OrderEvent> = new Set<OrderEvent>([
  ...TOPIC_EVENTS.filter((event) => !event.startsWith("list ")),
  "a handled message gets a second number",
  "a message gets a second number",
  "a gap is stored",
  "another program has handled a copy",
  "the program starts anew",
  "fan-out stops reading",
  "fan-out reads",
  "the host takes other modes",
  "the session moves on its path",
  "the old stay ends, and the session moves on its path",
]);

/** @internal Plays one event in this world, or says that it cannot come now. */
export function play(world: World, event: OrderEvent): boolean {
  const { host, link, level } = world;
  if (world.ended !== undefined && NOT_AFTER_THE_END.has(event)) return false;
  if (ENTRIES.has(event) && !hasList(world)) return false;
  if (
    world.service.settings.isFanoutHeld &&
    (event === "a gap is stored" ||
      event === "a message gets a second number" ||
      event === "a handled message gets a second number")
  )
    return false;
  switch (event) {
    case "fan-out stops reading":
      return holdsFanout(world);
    case "fan-out reads":
      return readsFanout(world);
    case "a copy comes live":
      stores(world, sees(level, SEEN) ? SEEN : KEPT, "comes");
      return true;
    case "a copy is stored, and its live copy is lost":
      stores(world, sees(level, SEEN) ? SEEN : KEPT, "lost");
      return true;
    case "a copy is stored, and its live copy is late":
      if (link === undefined) return false;
      stores(world, sees(level, SEEN) ? SEEN : KEPT, "late");
      return true;
    case "a late live copy comes": {
      const at = world.ways.findIndex(({ kind }) => kind === "live");
      if (at === -1) return false;
      world.comes(at);
      return true;
    }
    case "a copy of another project is stored":
      stores(world, HIDDEN, "comes");
      return true;
    case "a message gets a second number":
      return storesAgain(world);
    case "a handled message gets a second number":
      return storesAgain(world, true);
    case "a gap is stored":
      storesGap(world);
      return true;
    case "mail is answered from behind": {
      const at = wayOf(world, "request", "mail");
      return at !== -1 && servesBehind(world, at);
    }
    case "mail is answered with more":
    case "mail is answered with a wait": {
      const at = wayOf(world, "request", "mail");
      if (at === -1) return false;
      return event.endsWith("more") ? servesOne(world, at) : servesWait(world, at);
    }
    case "receipt is answered with a lower place": {
      const at = wayOf(world, "request", "receipt");
      return at !== -1 && servesLower(world, at);
    }
    case "an older mail is answered":
      return servesOlder(world, "mail");
    case "an older list is answered":
      return servesOlder(world, "list");
    case "the host handles the oldest":
      return hostSays(world, 0, "handled");
    case "the host handles the newest":
      return host.open.length > 1 && hostSays(world, host.open.length - 1, "handled");
    case "the host puts off the oldest":
      return hostSays(world, 0, "not-now");
    case "the host puts off the newest":
      return host.open.length > 1 && hostSays(world, host.open.length - 1, "not-now");
    case "the host refuses the oldest":
      return host.open[0]?.item.kind === "message" && hostSays(world, 0, "never");
    case "the connection breaks":
      if (link === undefined) return false;
      world.breaks();
      return true;
    case "another program has handled a copy":
      return anotherProgramHandles(world);
    case "a connection stands":
      if (link !== undefined) return false;
      world.connects();
      return true;
    case "a new connection takes the place of the old one":
      if (link === undefined) return false;
      world.connects();
      return true;
    case "the rights grow":
      if (level + 1 >= RIGHTS.length) return false;
      world.turns(level + 1);
      return true;
    case "the rights shrink":
      if (level === 0) return false;
      world.turns(level - 1);
      return true;
    case "time passes": {
      const at = world.next();
      if (at === undefined) return false;
      world.passes(at);
      return true;
    }
    case "the program starts anew":
      if (world.program !== "program-1") return false;
      startsAnew(world);
      return true;
    case "the host ends the session":
      return endsSession(world);
    case "the host has saved":
      return hostAnswers(world, "save");
    case "the host cannot save":
      return hostAnswers(world, "save", "failed");
    case "the host names its whole list":
      return hostAnswers(world, "whole");
    case "the host cannot name its list":
      return hostAnswers(world, "whole", "failed");
    default:
      return (
        playTopic(world, event) ??
        playOdd(world, event) ??
        playWrong(world, event) ??
        playRecord(world, event) ??
        playFrame(world, event)
      );
  }
}

/** @internal The events of a start. Stops at a fault, so a library that is wrong from the first call on is found and does not go round for
 * good. */
export function played(world: World, ...events: readonly OrderEvent[]): World {
  for (const event of events) {
    if (world.judge.faults.length > 0) return world;
    if (!play(world, event)) throw new Error(`"${event}" cannot come at the start`);
  }
  return world;
}

function servesOlder(world: World, verb: "mail" | "list"): boolean {
  const at = wayOf(world, "request", verb, true);
  if (at === wayOf(world, "request", verb)) return false;
  world.serves(at);
  return true;
}

function playFrame(world: World, event: OrderEvent): boolean {
  const what = RESTORES.find((what) => event === `${what} are restored`);
  if (what !== undefined) {
    if (world.restored.length > 0) return false;
    restores(world, what);
    return true;
  }
  if (event.endsWith("by another copy of the service")) {
    const asked = COPY_VERBS.find((verb) => event.startsWith(`${verb} `));
    return asked !== undefined && servesOtherCopy(world, asked);
  }
  const verb = VERBS.find((verb) => event.startsWith(`${verb} `));
  if (verb === undefined) throw new Error(`no event is ${event}`);
  if (event.endsWith("gets its late answer")) {
    const at = wayOf(world, "answer", verb);
    if (at === -1) return false;
    world.comes(at);
    return true;
  }
  if (verb === "heartbeat") {
    if (world.link === undefined || world.ended?.isGone) return false;
    world.beat();
  }
  const at = wayOf(world, "request", verb);
  if (at === -1) return false;
  if (verb === "list" && !event.endsWith("late")) judgesTopics(world, true);
  if (event.endsWith("late")) world.arrives(at);
  else world.serves(at);
  return true;
}

function hostSays(world: World, at: number, word: Parameters<typeof says>[2]): boolean {
  if (world.host.open.length === 0) return false;
  says(world, at, word);
  return true;
}
