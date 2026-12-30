import type { SessionRequest } from "../../../src/native/session";
import { SESSION } from "../session-judge/context";
import { changes, hostAnswers } from "./host-side";
import { anotherProgramBeats, anotherProgramStores } from "./other-program";
import { wayOf } from "./ways";
import type { World } from "./world";

export const FIRST_TOPIC = "notifications.dispatch.ACME-1.>";
export const NEXT_TOPIC = "notifications.dispatch.ACME-2.>";
export const THIRD_TOPIC = "notifications.dispatch.ACME-3.>";
const SUBAGENT = `notifications.agent.subagent~${SESSION}~a`;
const LATER_MS = 3_000;
const REFUSED = "not_allowed";

export const TOPIC_EVENTS = [
  "list is answered, and its topics have to wait",
  "list is answered late, and its topics have to wait",
  "list is answered, and its first topic is refused",
  "list is answered as too long",
  "the host changes a topic",
  "the host changes another topic",
  "the host follows its topic once more",
  "the host follows the name of its subagent",
  "the host no longer knows its list",
  "the service takes a topic off",
  "another program has stored a list",
  "another program follows a topic",
  "another program ends a topic",
] as const;

/** @internal Plays an event about the topics of the list, or gives nothing where the event is another one. */
export function playTopic(world: World, event: string): boolean | undefined {
  switch (event) {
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
    case "list is answered as too long": {
      const at = wayOf(world, "request", "list");
      return at !== -1 && servesTooLarge(world, at);
    }
    case "the host changes a topic":
      changes(world, NEXT_TOPIC);
      return true;
    case "the host changes another topic":
      changes(world, THIRD_TOPIC);
      return true;
    case "the host follows its topic once more":
      if (!world.host.wish.has(NEXT_TOPIC)) return false;
      changes(world, NEXT_TOPIC, "follow");
      return true;
    case "the host follows the name of its subagent":
      changes(world, SUBAGENT);
      return true;
    case "the host no longer knows its list":
      return hostAnswers(world, "whole", "not-known");
    case "the service takes a topic off":
      return takesOff(world);
    case "another program has stored a list":
      return anotherProgramStores(world);
    case "another program follows a topic": {
      const topics = topicsOf(world);
      const topic = [NEXT_TOPIC, THIRD_TOPIC].find((topic) => !topics?.includes(topic));
      return (
        topics !== undefined &&
        topic !== undefined &&
        anotherProgramStores(world, { add: [topic], remove: [] })
      );
    }
    case "another program ends a topic": {
      const topic = present(world);
      return topic !== undefined && anotherProgramStores(world, { add: [], remove: [topic] });
    }
    default:
      return undefined;
  }
}

const topicsOf = ({ service }: World): readonly string[] | undefined =>
  service.list(SESSION)?.topics;

/** @internal The topic of the list that the host changes too, or else its first one. */
function present(world: World): string | undefined {
  const topics = topicsOf(world);
  return topics?.includes(NEXT_TOPIC) ? NEXT_TOPIC : topics?.[0];
}

/** @internal The topic is closed for as long as the service needs to take it off, and open to the next follow. */
function takesOff(world: World): boolean {
  const topic = present(world);
  if (topic === undefined) return false;
  world.service.topic(topic, { refused: REFUSED });
  anotherProgramBeats(world);
  opens(world, topic);
  return topicsOf(world)?.includes(topic) === false;
}

function servesRefused(world: World, at: number): boolean {
  const way = world.ways[at];
  if (way === undefined || way.kind === "live" || way.verb !== "list") return false;
  const { request } = way.request as Extract<SessionRequest, { verb: "list" }>;
  const topic = "add" in request ? request.add[0] : undefined;
  if (topic === undefined) return false;
  world.service.topic(topic, { refused: REFUSED });
  world.serves(at);
  opens(world, topic);
  return true;
}

/** @internal A real service says so of long names alone. The answer says nothing of how long, so here it comes to a short call,
 * but never to one that only names saved notices or topics that the list has already, which are part of a list that was not too
 * long, nor to one end alone, which makes that list shorter. A call on another list hears of that list first, unless the names
 * of the call are too long by themselves. */
function servesTooLarge(world: World, at: number): boolean {
  const way = world.ways[at];
  if (way === undefined || way.kind === "live" || way.verb !== "list") return false;
  const { request } = way.request as Extract<SessionRequest, { verb: "list" }>;
  if (!("add" in request) || request.whole) return false;
  const { add, remove, saved } = request;
  const list = world.service.list(SESSION);
  const isOnList =
    request.base?.log_id === list?.log_id && request.base?.list_seq === list?.list_seq;
  if (!isOnList && ![add, remove, saved].some(({ length }) => length > 1)) return false;
  const isLonger = add.some((topic) => list?.topics.includes(topic) !== true);
  if (!isLonger && (remove.length === 0 || remove.length + saved.length === 1)) return false;
  world.own.refuses(at, "list_too_large");
  world.serves(at);
  return true;
}

function opens(world: World, topic: string): void {
  world.service.topic(topic, world.canJudgeTopics ? undefined : { later: LATER_MS });
}

/** @internal While it cannot judge them, the service puts each topic that a list names anew into `later`. */
export function judgesTopics(world: World, isAble: boolean): void {
  if (world.canJudgeTopics === isAble) return;
  world.canJudgeTopics = isAble;
  for (const topic of [FIRST_TOPIC, NEXT_TOPIC, THIRD_TOPIC]) opens(world, topic);
}
