import { isOwnName, KEPT, SEEN, SESSION, sees } from "../session-judge/context";
import { atOf, isAt } from "../session-judge/types";
import type { Verb } from "../session-mail/types";
import { hostAnswers, isInTime, says } from "./host-side";
import { readsFanout, stores } from "./stored";
import { judgesTopics } from "./topic-events";
import type { World } from "./world";

const BEAT_MS = 90_000;
const WITHIN_MS = 10 * 60_000;
const LONGEST_WAIT_MS = 5_000;
const ALONE_MS = 60_000;
const REST_MS = 2 * 60_000 + LONGEST_WAIT_MS;
const MOST_BEATS_AT_ONCE = 8;

const FIRST: readonly Verb[] = ["heartbeat", "list", "mail", "refuse", "receipt"];

type Missing = () => readonly string[];

function* drains(world: World, phase: string): Generator<string, void> {
  for (;;) {
    yield phase;
    while (world.host.open.length > 0) says(world, 0, "handled");
    if (hostAnswers(world, "save") || hostAnswers(world, "whole")) continue;
    const at = FIRST.map((verb) =>
      world.ways.findIndex(
        (way) => way.kind === "request" && way.verb === verb && way.link.name === world.link?.name
      )
    ).find((at) => at !== -1);
    if (at === undefined) return;
    world.serves(at);
  }
}

function* rests(world: World, phase: string, missing: Missing): Generator<string, void> {
  const until = world.now + WITHIN_MS;
  let beatAt = world.now;
  let beats = 0;
  for (;;) {
    yield* drains(world, `${phase} ${beatAt - world.now} ${beats}`);
    const left = missing();
    if (left.length === 0 || world.now >= beatAt) {
      const { calls } = world;
      world.beat();
      yield* drains(world, `${phase} beaten ${world.calls === calls} ${beats}`);
      const isQuiet = world.calls === calls;
      if (isQuiet && missing().length === 0) return;
      beats += 1;
      if (isQuiet || beats > MOST_BEATS_AT_ONCE) beatAt = world.now + BEAT_MS;
      if (beats > MOST_BEATS_AT_ONCE && left.length === 0) {
        world.judge.fail("6: calls go out at each heartbeat for nothing new");
        return;
      }
    } else if (world.now < until) {
      beats = 0;
      world.passes(Math.min(world.next() ?? beatAt, beatAt, until));
    } else {
      for (const fault of left) world.judge.fail(fault);
      return;
    }
  }
}

function* alone(world: World): Generator<string, void> {
  if (world.link === undefined || world.service.settings.isFanoutHeld) return;
  for (const until = world.now + ALONE_MS; ; ) {
    yield* drains(world, `no word from outside ${until - world.now}`);
    const owed = world.judge.owed(world);
    if (owed.length === 0) return;
    const next = world.at;
    if (next === undefined || next > until || next <= world.now) {
      for (const fault of owed) world.judge.fail(fault);
      return;
    }
    world.now = next;
    world.own.passes(next);
    world.settle();
  }
}

function listMissing(world: World): readonly string[] {
  const { wish, changes, at, isAsked } = world.host;
  const list = world.service.moment().fanout.rows.get(SESSION)?.list;
  const missing = [...world.judge.untold()];
  const topics = new Set(list?.topics ?? []);
  const wished = [...wish].filter((topic) => !isOwnName(topic));
  if (topics.size !== wished.length || wished.some((topic) => !topics.has(topic))) {
    missing.push("5: the list is not what the host asked for last");
  }
  if (changes.length > 0) missing.push("5: a change of a topic never has an answer");
  if (isAsked) missing.push("follows: the ask for the list is never over");
  if (list === undefined || !isAt(at, atOf(list))) {
    missing.push("5: the host has saved another list than the one in force");
  }
  return missing;
}

/** @internal After the end of the session only its own calls are left, and the time that the host has given. */
function* ends(world: World, bound: number): Generator<string, void> {
  isInTime(world);
  if (world.link === undefined) world.connects();
  const until = Math.max(world.now, bound) + LONGEST_WAIT_MS;
  for (;;) {
    yield* drains(world, `the session ends ${until - world.now}`);
    if (world.now >= until) return;
    world.passes(Math.min(world.next() ?? until, until));
  }
}

const PLACE_SHORT = "way out: the place does not reach the end";

/** @internal Heals every fault but one, and then that one too. The one that stays is a service that cannot judge a topic. A read
 * without an answer has nothing left to bring once the place has reached the end. Late answers and late live copies never come here. */
function* heals(world: World): Generator<string, void> {
  if (world.ended !== undefined) return yield* ends(world, world.ended.until);
  isInTime(world);
  yield* alone(world);
  readsFanout(world);
  if (world.link === undefined) world.connects();
  judgesTopics(world, false);
  let afterCopy = false;
  const mail = () => {
    const missing = world.judge.mailMissing(world, world.service.gaps(SESSION).length);
    const isShort = missing.includes(PLACE_SHORT);
    return [
      ...missing.filter((fault) => afterCopy || fault !== PLACE_SHORT),
      ...[...world.unanswered]
        .filter(([, { until }]) => until === undefined || world.now < until)
        .map(([name]) => name.split(" ")[0])
        .filter((verb) => isShort || verb !== "mail")
        .map((verb) => `6: a ${verb} without an answer never goes again`),
    ];
  };
  yield* rests(world, "one fault left", mail);
  judgesTopics(world, true);
  if (listMissing(world).length > 0) {
    yield* rests(world, "healed", () => [...mail(), ...listMissing(world)]);
  }
  for (const end = world.now + REST_MS; world.now < end; ) {
    world.passes(Math.min(world.next() ?? end, end));
    yield* drains(world, `waits ${end - world.now}`);
  }
  stores(world, sees(world.level, SEEN) ? SEEN : KEPT, "comes");
  afterCopy = true;
  yield* rests(world, "a copy establishes the settled log", mail);
  const { reads } = world;
  stores(world, sees(world.level, SEEN) ? SEEN : KEPT, "comes");
  yield* rests(world, `a copy comes live ${world.reads === reads}`, mail);
  if (world.judge.isLiveThrough(world.last) && world.reads !== reads)
    world.judge.fail("way out: at rest a live copy needs a read");
  world.connects();
  yield* rests(world, "a new connection", mail);
}

/** @internal The whole way out of one state, with nothing taken from another one. */
export function wayOutAlone(world: World): void {
  for (const _ of heals(world)) if (world.judge.faults.length > 0) return;
}

/** @internal Leads a state to its end, or to one from which another state has come to its end already. */
export class WayOut {
  readonly #known = new Set<bigint>();
  moves = 0;

  faultsOf(world: World): readonly string[] {
    const passed: bigint[] = [];
    for (const phase of heals(world)) {
      if (world.judge.faults.length > 0) return world.judge.faults;
      const key = Bun.hash.wyhash(`${phase}\n${world.key(true)}`);
      if (this.#known.has(key)) break;
      passed.push(key);
      this.moves += 1;
    }
    if (world.judge.faults.length === 0) for (const key of passed) this.#known.add(key);
    return world.judge.faults;
  }
}
