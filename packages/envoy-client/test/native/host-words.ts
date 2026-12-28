import { type CanonicalScope, tokenAnswerContextId } from "@legion/contracts/envoy-native";
import { Bench, MINUTE, OTHER_SESSION, REVIEWER, rightsTo, SESSION } from "./role-bench";
import type { Asked, Fault, Verb } from "./role-service";

const WORDS = ["soft", "force", "release", "back"] as const;
const EVENTS = ["break", "new connection", "other rights", "no rights"] as const;
type Word = (typeof WORDS)[number];
type Event = (typeof EVENTS)[number];
type Step = Word | Event;

export const STARTS = ["nobody holds it", "another session holds it", "this one holds it"] as const;
type Start = (typeof STARTS)[number];

const UNAVAILABLE = '{"protocol":1,"result":"unavailable","retry_after_ms":20000}';
const FAULTS: Readonly<Record<string, Fault>> = {
  "request lost": { request: "lost" },
  "answer lost": { answer: "lost" },
  "request late": { request: { lateBy: 3_000 } },
  "answer late": { answer: { lateBy: 3_000 } },
  unavailable: { answer: { raw: UNAVAILABLE } },
};
const LEASE_CALLS: readonly Verb[] = ["claim", "read", "release"];
const GAPS = [0, 1, 5] as const;
const HOP_MS = 10;
const PAUSE_MS = 400;

const SEEING = [rightsTo("ACME"), rightsTo("ACME", "QA")] as const;
const BLIND = rightsTo("OPS");

/** What the host says about one role, with a lost connection or new rights among it. */
export interface Play {
  readonly start: Start;
  readonly steps: readonly Step[];
  /** The seconds after each step. */
  readonly gap: number;
  /** Whether a claim by force names the epoch that the host has seen. */
  readonly names: boolean;
  readonly fault?: { readonly name: string; readonly call: number };
}

export function titleOf({ start, steps, gap, names, fault }: Play): string {
  const by = steps.includes("force") && !names ? ", no epoch" : "";
  const at = fault === undefined ? "" : `, ${fault.name} at call ${fault.call}`;
  return `${start}: ${steps.join(", ")}, each ${gap} s${by}${at}`;
}

const isWord = (step: Step): step is Word => (WORDS as readonly Step[]).includes(step);

function sequences(most: number): Word[][] {
  let last: Word[][] = [[]];
  const all: Word[][] = [];
  for (let length = 1; length <= most; length += 1) {
    last = last.flatMap((words) => WORDS.map((word) => [...words, word]));
    all.push(...last);
  }
  return all;
}

const withOneEvent = (steps: readonly Step[], from = 0): Step[][] =>
  Array.from({ length: steps.length + 1 - from }, (_, i) => i + from).flatMap((at) =>
    EVENTS.map((event) => [...steps.slice(0, at), event, ...steps.slice(at)])
  );

function withTwoEvents(words: readonly Word[]): Step[][] {
  return withOneEvent(words).flatMap((steps) =>
    withOneEvent(steps, steps.findIndex((step) => !isWord(step)) + 1)
  );
}

function* faultsAt(calls: number, names: readonly string[]): Generator<Play["fault"]> {
  yield undefined;
  for (const name of names) for (let call = 1; call <= calls; call += 1) yield { name, call };
}

function* playsOf(
  start: Start,
  all: readonly (readonly Step[])[],
  calls: number,
  faults: readonly string[],
  isFull: boolean
): Generator<Play> {
  let drawn = 0;
  for (const steps of all) {
    for (const fault of faultsAt(calls, faults)) {
      const how = GAPS.flatMap((gap) => [true, false].map((names) => ({ gap, names }))).filter(
        ({ names }) => names || steps.includes("force")
      );
      drawn += 1;
      const some = isFull ? how : [how[drawn % how.length] ?? how[0]];
      for (const each of some) {
        if (each !== undefined) yield { start, steps, ...each, ...(fault && { fault }) };
      }
    }
  }
}

/** The plays of the host's words alone: up to two in the ordinary set, up to four in the full. */
export function wordPlays(start: Start, isFull: boolean): Iterable<Play> {
  return playsOf(start, sequences(isFull ? 4 : 2), 4, Object.keys(FAULTS), isFull);
}

/** Those with a lost connection or new rights at each place among the words. */
export function eventPlays(start: Start, isFull: boolean): Iterable<Play> {
  const one = sequences(isFull ? 3 : 1).flatMap((words) => withOneEvent(words));
  const two = isFull ? sequences(2).flatMap(withTwoEvents) : [];
  const faults = ["request lost", "answer lost", "answer late", "unavailable"];
  return playsOf(start, [...one, ...two], 3, faults, false);
}

interface Since<T> {
  readonly at: number;
  readonly is: T;
}

/** What stood at `at`: the newest, and each that came at that very moment. */
function standing<T>(list: readonly Since<T>[], at: number): T[] {
  const before = list.filter((each) => each.at < at).at(-1);
  const now = list.filter((each) => each.at === at);
  return [...(before === undefined ? [] : [before]), ...now].map(({ is }) => is);
}

/** Each call that went again without a pause and without a cause: a step of the play, or, for one
 * other than a claim, a claim. A cause allows one repeat. */
function spinning(asked: readonly Asked[], steps: readonly number[]): string[] {
  const claims = asked.filter(({ verb }) => verb === "claim").map(({ at }) => at);
  const last = new Map<string, { at: number; used: number; seen: number }>();
  const found = new Set<string>();
  for (const { at, verb, text } of asked) {
    if (verb === "heartbeat") continue;
    const all = verb === "claim" ? steps : [...steps, ...claims];
    const causes = all.filter((cause) => cause <= at).length;
    const before = last.get(text);
    const isSoon = before !== undefined && at - before.at < PAUSE_MS;
    const used = isSoon ? before.used + 1 : (before?.seen ?? 0);
    if (isSoon && used > causes) found.add(`${text} goes again, and nothing has moved`);
    last.set(text, { at, used, seen: causes });
  }
  return [...found];
}

/** The refusals whose answer reached the library: no cut of the connection lay between. */
function refusalsHeard(
  asked: readonly Asked[],
  cuts: readonly number[]
): { sentAt: number; heardAt: number; under: string }[] {
  return asked.flatMap(({ at, said, saidAt, context }) => {
    if (saidAt === undefined || !said?.includes('"not_allowed"')) return [];
    const [sentAt, heardAt] = [at - HOP_MS, saidAt + HOP_MS];
    const isCut = cuts.some((cut) => cut >= sentAt && cut <= heardAt);
    return isCut ? [] : [{ sentAt, heardAt, under: context }];
  });
}

/** Plays one, and says each way in which the library broke the host's word. */
export async function playWords(play: Play): Promise<string[]> {
  const bench = new Bench();
  if (play.start === "another session holds it") bench.service.give("reviewer", OTHER_SESSION);
  const program = bench.start({ roles: play.start === "this one holds it" ? [REVIEWER] : [] });
  await bench.run(1);
  let calls = 0;
  bench.service.faultAt = (verb) => {
    if (!LEASE_CALLS.includes(verb)) return undefined;
    calls += 1;
    return calls === play.fault?.call ? FAULTS[play.fault.name] : undefined;
  };
  const from = bench.service.asked.length;
  const words: Since<Word>[] = play.start === "this one holds it" ? [{ at: 0, is: "soft" }] : [];
  const rights: Since<CanonicalScope>[] = [{ at: 0, is: SEEING[0] }];
  let sees: CanonicalScope = SEEING[0];
  const change = (to: CanonicalScope) => {
    rights.push({ at: bench.clock.now(), is: to });
    program.signInAgain(to);
  };
  bench.hears();
  let saidBefore = 0;
  const steps: number[] = [];
  const cuts: number[] = [];
  for (const step of play.steps) {
    steps.push(bench.clock.now());
    if (isWord(step)) {
      words.push({ at: bench.clock.now(), is: step });
      saidBefore = bench.said.length;
    }
    if (step === "soft") program.mail.want(REVIEWER);
    else if (step === "force") {
      const { holder } = bench.service.role("reviewer");
      program.mail.take(REVIEWER, play.names ? holder?.epoch : undefined);
    } else if (step === "release") void program.mail.release(REVIEWER, "release");
    else if (step === "back") void program.mail.release(REVIEWER, "hand_back");
    else if (step === "break") {
      cuts.push(bench.clock.now());
      program.break();
      await bench.run(0.5);
      steps.push(bench.clock.now());
      program.comeBack();
    } else if (step === "new connection") {
      cuts.push(bench.clock.now());
      program.loseConnection();
    } else if (step === "other rights") {
      sees = sees === SEEING[0] ? SEEING[1] : SEEING[0];
      change(sees);
    } else change(rights.at(-1)?.is === BLIND ? sees : BLIND);
    await bench.run(play.gap);
  }
  await bench.run(MINUTE);
  const storm = spinning(bench.service.asked.slice(from), steps);
  if (storm.length > 0) return storm;
  await bench.run(14 * MINUTE);

  const broken: string[] = [
    ...bench.service.faults,
    ...spinning(bench.service.asked.slice(from), steps),
  ];
  const lastWord = words.at(-1);
  if (lastWord === undefined) throw new Error("the host says nothing");
  let asksAgain = false;
  const lets = words.filter(({ is }) => is === "release" || is === "back");
  const tries = new Map<string, { went: number; goesAs: Word }>();
  const refusals = refusalsHeard(bench.service.asked, cuts);
  for (const { at, verb, text, context, said } of bench.service.asked.slice(from)) {
    const went = at - HOP_MS;
    const under = standing(rights, went).map((each) => tokenAnswerContextId(each, SESSION));
    if (!under.includes(context)) broken.push(`${text} goes out under replaced rights`);
    const asked = standing(words, went);
    const isGivenUp = asked.length > 0 && asked.every((is) => is === "release" || is === "back");
    if (verb === "release") {
      const goesAs = text.includes(" hand_back") ? "back" : "release";
      const refused = refusals.filter(
        ({ sentAt, heardAt, under }) =>
          heardAt <= went &&
          under === context &&
          !rights.some((right) => right.at > sentAt && right.at <= went)
      );
      if (goesAs === "back" && refused.some(({ heardAt }) => heardAt < went)) {
        broken.push("a role that the rights refuse goes by back");
      }
      const isByRefusal = goesAs === "release" && refused.length > 0;
      if (isGivenUp && !asked.includes(goesAs) && !isByRefusal) {
        broken.push(`the role goes by ${goesAs}, not by the last word`);
      }
      const epoch = text.split(" ").at(-1) ?? "";
      const tried = tries.get(epoch);
      if (tried !== undefined) {
        const since = lets.filter((word) => word.at >= tried.went);
        const isOlder = !since.some((word) => word.at > tried.went && word.at < went);
        const modes = [...standing(since, went), ...(isOlder ? [tried.goesAs] : [])];
        if (!modes.includes(goesAs) && !isByRefusal)
          broken.push(`the release goes again by ${goesAs}`);
      }
      tries.set(epoch, { went, goesAs });
    }
    if (said?.includes('"not_allowed"')) tries.clear();
    if (verb !== "claim") continue;
    if (said?.includes('"result":"held"')) tries.clear();
    asksAgain ||= went >= lastWord.at;
    if (text.includes(" hard") && !asked.includes("force")) {
      broken.push("a claim by force goes out that the host no longer asks for");
    }
    if (isGivenUp) broken.push("a claim goes out for a role that the host has given up");
  }

  const { holder } = bench.service.role("reviewer");
  const isHeld = holder !== undefined && !holder.released && !holder.handedBack;
  const isMine = isHeld && holder.session === SESSION;
  const told = bench.said.flatMap((said, i) => {
    const word = /^reviewer (held|lost|pending|not-allowed)/.exec(said)?.[1];
    return word === undefined ? [] : [{ word, isAfter: i >= saidBefore }];
  });
  const heard = told.at(-1)?.word ?? "nothing";
  const isDenied = rights.at(-1)?.is === BLIND;
  if (lastWord.is === "release" || lastWord.is === "back") {
    if (isMine)
      broken.push(`${lastWord.is} is the last word, and the session still holds the role`);
    return broken;
  }
  if (isMine && isDenied) broken.push("the session holds a role that its rights do not allow");
  if (isMine) {
    if (heard !== "held") broken.push(`the role is held, and the host last heard ${heard}`);
    return broken;
  }
  const wasDenied = told.some(({ word, isAfter }) => isAfter && word === "not-allowed");
  if (!asksAgain && !wasDenied) broken.push("no claim goes out for the host's last word");
  if (isDenied) {
    const isTold = told.some(({ word, isAfter }) => isAfter && word !== "held");
    if (!isTold || heard === "held") broken.push(`the rights deny it, the host heard ${heard}`);
    return broken;
  }
  if (!isHeld) broken.push(`nobody holds a role that the host asks for, and it heard ${heard}`);
  else if (heard !== "lost") broken.push(`another session holds it, and the host heard ${heard}`);
  const isUnclear = !play.names && (play.fault !== undefined || !play.steps.every(isWord));
  if (lastWord.is === "force" && !wasDenied && !isUnclear) {
    broken.push("the host claims by force, and another session holds the role");
  }
  return broken;
}
