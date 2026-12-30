import type { SessionRequest } from "../../../src/native/session";
import { changes, hostAnswers, says } from "./host-side";
import {
  hasList,
  holdsFanout,
  readsFanout,
  RESTORES,
  restores,
  stores,
  storesAgain,
  storesGap,
} from "./stored";
import { HIDDEN, KEPT, RIGHTS, SEEN, sees } from "../session-judge/context";
import type { World } from "./world";
import { anotherProgramStores, anotherProgramHandles } from "./other-program";
import { servesBehind, servesOne, servesWait } from "./page-events";

export const FIRST_TOPIC = "notifications.dispatch.ACME-1.>";
export const NEXT_TOPIC = "notifications.dispatch.ACME-2.>";
export const THIRD_TOPIC = "notifications.dispatch.ACME-3.>";
const LATER_MS = 3_000;

const VERBS = ["mail", "list", "receipt", "refuse", "heartbeat"] as const;
const FATES = ["is answered", "is answered late", "gets its late answer"] as const;

const OTHER_EVENTS = [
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
  "an older mail is answered",
  "an older list is answered",
  "list is answered, and its topics have to wait",
  "list is answered late, and its topics have to wait",
  "list is answered, and its first topic is refused",
  "the host handles the oldest",
  "the host handles the newest",
  "the host puts off the oldest",
  "the host puts off the newest",
  "the host refuses the oldest",
  "the host changes a topic",
  "the host changes another topic",
  "the connection breaks",
  "another program has stored a list",
  "another program has handled a copy",
  "a connection stands",
  "a new connection takes the place of the old one",
  "the rights grow",
  "the rights shrink",
  "time passes",
  "the program starts anew",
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
  | `${(typeof RESTORES)[number]} are restored`;

export const EVENTS: readonly OrderEvent[] = [
  ...OTHER_EVENTS,
  ...VERBS.flatMap((verb) => FATES.map((fate) => `${verb} ${fate}` as const)),
  ...RESTORES.map((what) => `${what} are restored` as const),
];

const ENTRIES: ReadonlySet<OrderEvent> = new Set<OrderEvent>([
  "a copy comes live",
  "a copy is stored, and its live copy is lost",
  "a copy is stored, and its live copy is late",
  "a copy of another project is stored",
  "a message gets a second number",
  "a handled message gets a second number",
  "a gap is stored",
]);

function wayOf(world: World, kind: "request" | "answer", verb: string, isOldest = false): number {
  const fits = world.ways.flatMap((way, at) =>
    way.kind === kind &&
    way.verb === verb &&
    (kind === "answer" || way.link.name === world.link?.name)
      ? [at]
      : []
  );
  return (isOldest || kind === "answer" ? fits[0] : fits.at(-1)) ?? -1;
}

/** @internal Plays one event in this world, or says that it cannot come now. */
export function play(world: World, event: OrderEvent): boolean {
  const { host, link, level } = world;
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
    case "an older mail is answered":
      return servesOlder(world, "mail");
    case "an older list is answered":
      return servesOlder(world, "list");
    case "list is answered, and its topics have to wait": {
      const at = wayOf(world, "request", "list");
      if (at === -1) return false;
      judgesTopics(world, false);
      world.serves(at);
      return true;
    }
    case "list is answered late, and its topics have to wait": {
      const at = wayOf(world, "request", "list");
      if (at === -1) return false;
      judgesTopics(world, false);
      world.arrives(at);
      return true;
    }
    case "list is answered, and its first topic is refused": {
      const at = wayOf(world, "request", "list");
      return at !== -1 && servesRefused(world, at);
    }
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
    case "the host changes a topic":
      changes(world, NEXT_TOPIC);
      return true;
    case "the host changes another topic":
      changes(world, THIRD_TOPIC);
      return true;
    case "the connection breaks":
      if (link === undefined) return false;
      world.breaks();
      return true;
    case "another program has stored a list":
      return anotherProgramStores(world);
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
      world.startsAnew();
      return true;
    case "the host has saved":
      return hostAnswers(world, "save");
    case "the host cannot save":
      return hostAnswers(world, "save", false);
    case "the host names its whole list":
      return hostAnswers(world, "whole");
    case "the host cannot name its list":
      return hostAnswers(world, "whole", false);
    default:
      return playFrame(world, event);
  }
}

function servesOlder(world: World, verb: "mail" | "list"): boolean {
  const at = wayOf(world, "request", verb, true);
  if (at === wayOf(world, "request", verb)) return false;
  world.serves(at);
  return true;
}

function servesRefused(world: World, at: number): boolean {
  const way = world.ways[at];
  if (way === undefined || way.kind === "live" || way.verb !== "list") return false;
  const { request } = way.request as Extract<SessionRequest, { verb: "list" }>;
  const topic = "add" in request ? request.add[0] : undefined;
  if (topic === undefined) return false;
  world.service.topic(topic, { refused: "not_allowed" });
  world.serves(at);
  world.service.topic(topic, world.canJudgeTopics ? undefined : { later: LATER_MS });
  return true;
}

function playFrame(world: World, event: OrderEvent): boolean {
  const what = RESTORES.find((what) => event === `${what} are restored`);
  if (what !== undefined) {
    if (world.restored.length > 0) return false;
    restores(world, what);
    return true;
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
    if (world.link === undefined) return false;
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

/** @internal While it cannot judge them, the service puts each topic that a list names anew into `later`. */
export function judgesTopics(world: World, isAble: boolean): void {
  if (world.canJudgeTopics === isAble) return;
  world.canJudgeTopics = isAble;
  for (const topic of [FIRST_TOPIC, NEXT_TOPIC, THIRD_TOPIC]) {
    world.service.topic(topic, isAble ? undefined : { later: LATER_MS });
  }
}
