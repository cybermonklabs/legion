import { answerFacts } from "./answers";
import { type Facts, GIVEN_UP_MS } from "./facts";
import type { Seen } from "./judge";
import { callKey, type SessionAnswer } from "./types";

/** @internal What a step of the judge makes of the facts, and what it finds wrong. */
export interface Outcome {
  readonly facts: Facts;
  readonly faults: readonly string[];
}

/** @internal Where the rules leave the library two ways, both go on side by side, and the first is the plain one. */
export type Ways = readonly [Facts, ...Facts[]];

const MOST_WAYS = 16;

function mayBeLost(
  { answeredCalls, movedAt, open, settled }: Facts,
  call: number,
  answer: SessionAnswer,
  now: number
): boolean {
  const asked = open.get(call);
  const isPast = asked !== undefined && (answeredCalls.get(callKey(asked.request)) ?? 0) > call;
  const isElsewhere = "refusal" in answer && answer.refusal.code === "other_mailbox";
  const isOld = asked !== undefined && now - asked.at >= GIVEN_UP_MS;
  if (isElsewhere && isOld && (isPast || asked.request.verb === "receipt")) return true;
  if (asked?.target !== undefined && settled.has(asked.target)) return false;
  const verb = asked?.request.verb;
  const isNoList = "refusal" in answer && answer.refusal.code === "no_list";
  return call <= movedAt && (verb === "refuse" ? "result" in answer : verb === "mail" && isNoList);
}

/** @internal Five answers can count or not: `bad_request` to a receipt for a mailbox that was left, `no_list` to a read from before a sign-in that is out, since that sign-in serves for it, or
 * another one takes its place, the definite answer to an older try of a refusal, one to a call from before the present mailbox, and
 * `other_mailbox` after two minutes to a receipt, or to a try whose call has its answer. */
export function heardIn(
  facts: Facts,
  call: number,
  answer: SessionAnswer,
  reads: readonly number[],
  seen: Seen
): Ways {
  const plain = answerFacts(facts, call, answer, reads, seen);
  const taken = answerFacts(facts, call, answer, reads, seen, true);
  const isSame =
    taken.startNeededAfter === plain.startNeededAfter &&
    taken.invalidatedThrough === plain.invalidatedThrough &&
    taken.settled === plain.settled &&
    taken.bad.size === plain.bad.size;
  const lost = {
    ...facts,
    progress: plain.progress,
    open: new Map([...facts.open].filter(([other]) => other !== call)),
  };
  const isHeard = !plain.open.has(call);
  const mayGetLost = isHeard && mayBeLost(facts, call, answer, seen.now);
  return [plain, ...(isSame ? [] : [taken]), ...(mayGetLost ? [lost] : [])];
}

/** @internal A heartbeat or a live copy names another log than that of the newest list once more: that begins nothing, or the sign-in
 * anew. */
export function namedIn(
  facts: Facts,
  log: string | undefined,
  hears: (facts: Facts) => Facts
): Ways {
  const plain = hears(facts);
  if (log === undefined || facts.logHeard !== log || facts.ownList?.log_id === log) return [plain];
  const again = hears({ ...facts, logHeard: undefined, holdsList: true });
  return again.holdsList ? [plain] : [plain, again];
}

/** @internal Plays each step on every way that the rules leave open. A way with a fault is none, as long as another one is clean.
 * Where each has one, the plain way says what is wrong. */
export class Sides {
  readonly faults: string[] = [];

  constructor(protected ways: Ways) {}

  protected get plain(): Facts {
    return this.ways[0];
  }

  get isListed(): boolean {
    return this.plain.storedList?.rights === this.plain.rights;
  }

  /** @internal A page of a new reading can lead back to a mailbox that was left. */
  standsAt(store: string): boolean {
    return this.plain.store === store;
  }

  isLiveThrough(seq: bigint): boolean {
    return this.plain.liveThrough?.seq === seq;
  }

  /** @internal A first read that names no mailbox, answered by another one than the library has heard since: neither is newer. */
  isAmbiguous(call: number, store: string): boolean {
    const { open, store: heard } = this.plain;
    return open.get(call)?.store === "" && heard !== "" && heard !== store;
  }

  fail(fault: string): void {
    if (!this.faults.includes(fault)) this.faults.push(fault);
  }

  protected turns(run: (facts: Facts) => Facts): void {
    this.parts((facts) => [run(facts)]);
  }

  protected parts(run: (facts: Facts) => Ways): void {
    const [plain, ...others] = this.ways;
    const ways: Ways = [...run(plain), ...others.flatMap(run)];
    this.ways = ways.length === 1 ? ways : this.#apart(ways);
  }

  #apart([plain, ...others]: Ways): Ways {
    const apart: [Facts, ...Facts[]] = [plain];
    for (const way of others) if (!apart.some((one) => Bun.deepEquals(one, way))) apart.push(way);
    if (apart.length > MOST_WAYS)
      this.fail(`judge: more than ${MOST_WAYS} ways stay open side by side`);
    return apart;
  }

  protected plays(run: (facts: Facts) => Outcome): void {
    const outcomes = this.ways.map(run);
    const [first, ...rest] = outcomes.filter(({ faults }) => faults.length === 0);
    if (first !== undefined) {
      this.ways = [first.facts, ...rest.map(({ facts }) => facts)];
      return;
    }
    for (const { facts, faults } of outcomes.slice(0, 1)) {
      this.ways = [facts];
      for (const fault of faults) this.fail(fault);
    }
  }

  /** @internal What is missing: as long as one way lacks nothing, nothing is. */
  protected least<T>(run: (facts: Facts) => readonly T[]): readonly T[] {
    return this.ways.map(run).reduce((least, one) => (one.length < least.length ? one : least));
  }
}
