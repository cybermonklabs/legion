import type { RoleLeaseHolder } from "@legion/contracts/envoy-native";
import type { RoleAnswer, RoleRequest } from "../../../src/native/role";
import { envelopeText, KNOWN } from "../envelope-text";
import { scatteredFrom } from "../random";
import type { Verb } from "./calls";
import { HOLDS_IT, ME, ROLE } from "./service";
import type { OrderLibrary } from "./world";

const START_MS = 1_800_000_000_000;
const PLAY_MS = 10 * 60_000;
const GIVEN_UP_PLAY_MS = 33 * 60_000;
const QUICK_LOOKS_MS = 12 * 60_000;
const SLOW_LOOK_MS = 5 * 60_000;
const HEARTBEAT_MS = 90_000;
/** A call about the holder that has no answer gives way to the next one after this time. */
const GIVES_WAY_MS = 5_000;
const QUESTION_MS = 1_000;
const SETTLES_IN_MS = 2_000;
const TRIP_MS = 20;
const CLAIM_IS_LATE_MS = 61_000;
const ANSWER_IS_LATE_MS = 3_000;
const NAMED_MS = 60_000;
const LONGEST_PAUSE_MS = 60_000;
const REPEATS_MS = [5_000, 10_000, 20_000];
const LONGEST_REPEAT_MS = 24_000;
const PAUSES_MS = [0, 5_000, 10_000, 20_000, 40_000];
const MOST_STEPS_AT_ONCE = 100;
const MOST_CALLS = 4_000;
const OLD_EPOCH = 1n;
const FIRST_EPOCH = 100n;

const heldBy = (session: string, process: string, handedBack = false): RoleLeaseHolder => ({
  ...HOLDS_IT,
  session,
  client_instance_id: process,
  handed_back: handedBack,
});
const OTHER = heldBy("s2", "x");
const EARLIER = heldBy(ME.session, "p0");
const UNAVAILABLE = { result: "unavailable", retry_after_ms: NAMED_MS } as const;

const refusedFor = (holder: RoleLeaseHolder) => (): RoleAnswer => ({
  result: "refused",
  reason: "held_by_other",
  holder,
});
const leaseOf =
  (holder: RoleLeaseHolder | null, epochAt: (newest: bigint) => bigint) =>
  (newest: bigint): RoleAnswer => ({ result: "lease", holder, holder_epoch: epochAt(newest) });
const old = () => OLD_EPOCH;
const newest = (epoch: bigint) => epoch;
const higher = (epoch: bigint) => epoch + 1n;

const pageOf = (hasMessage: boolean): RoleAnswer => ({
  result: "page",
  next: 1n,
  more: false,
  gap_at: null,
  copies: hasMessage
    ? [
        {
          copy: "m1",
          seq: 1n,
          first_at: 1,
          repeat: false,
          publication_digest: "d",
          origin_subject: "o",
          origin_project: ROLE.project,
          body: envelopeText("m1"),
        },
      ]
    : [],
});

const ENDS = {
  done: () => ({ result: "done" }),
  superseded: () => ({ result: "superseded" }),
  "claim again": () => ({ result: "claim_again" }),
  "wait a minute": () => UNAVAILABLE,
  nothing: undefined,
} as const satisfies Answers;

type Answers = Readonly<Record<string, ((newest: bigint) => RoleAnswer) | undefined>>;

const KINDS: Readonly<Record<Verb, Answers>> = {
  claim: {
    "held anew": (epoch) => ({ result: "held", holder_epoch: epoch }),
    "held as before": () => ({ result: "held", holder_epoch: FIRST_EPOCH }),
    "held with an old epoch": () => ({ result: "held", holder_epoch: OLD_EPOCH }),
    "refused for another session": refusedFor(OTHER),
    "refused for the process before": refusedFor(EARLIER),
    "refused in its own name": refusedFor(HOLDS_IT),
    "refused without a name": () => ({ result: "refused", reason: "held_by_other" }),
    "not allowed": () => ({ result: "refused", reason: "not_allowed" }),
    "wait a minute": () => UNAVAILABLE,
    nothing: undefined,
  },
  read: {
    "no lease": () => ({ result: "no_lease" }),
    "nobody, old": leaseOf(null, old),
    "nobody, newest": leaseOf(null, newest),
    "this process, old": leaseOf(HOLDS_IT, old),
    "this process, newest": leaseOf(HOLDS_IT, newest),
    "this process, handed back": leaseOf(heldBy(ME.session, ME.process, true), newest),
    "the process before, old": leaseOf(EARLIER, old),
    "the process before, higher": leaseOf(EARLIER, higher),
    "another session, old": leaseOf(OTHER, old),
    "another session, newest": leaseOf(OTHER, newest),
    "another session, higher": leaseOf(OTHER, higher),
    "not allowed": () => ({ result: "not_allowed" }),
    "wait a minute": () => UNAVAILABLE,
    nothing: undefined,
  },
  catchup: {
    "a page": () => pageOf(false),
    "a page with a message": () => pageOf(true),
    "not allowed": () => ({ result: "not_allowed" }),
    superseded: ENDS.superseded,
    "claim again": ENDS["claim again"],
    "wait a minute": ENDS["wait a minute"],
    nothing: undefined,
  },
  release: ENDS,
  receipt: ENDS,
  refuse: ENDS,
};

const BRINGS_NO_HOLD = ["refused in its own name", "held with an old epoch"];
const FINDS_NOBODY = ["no lease", "nobody, old", "nobody, newest", "this process, handed back"];

type Step = "want" | "take" | "take blind" | "release" | "rights" | "connection";

const WISHES: readonly Step[] = ["want", "take", "take blind"];

interface Start {
  readonly words: readonly Step[];
  readonly first?: string;
}

const STARTS: Readonly<Record<string, Start>> = {
  "the host wants the role": { words: ["want"] },
  "the host claims by force": { words: ["take blind"] },
  "the host claims by force with an epoch": { words: ["take"] },
  "the session holds the role": { words: ["want"], first: "held as before" },
  "the session holds the role, and the connection is new": {
    words: ["want", "connection"],
    first: "held as before",
  },
  "the session holds the role, and the rights are new": {
    words: ["want", "rights"],
    first: "held as before",
  },
  "the session holds the role, and the host claims by force": {
    words: ["want", "take blind"],
    first: "held as before",
  },
  "the host has let the role go": { words: ["want", "release"], first: "held as before" },
  "the host has let go what it asked for": { words: ["want", "release"] },
  "the role is pending": { words: ["want"], first: "refused for the process before" },
  "the role was lost": { words: ["want", "want"], first: "refused for another session" },
};

const DELAYS = ["at once", "a claim after 61 seconds", "each after 3 seconds"] as const;
const RANDOMS = ["shortest", "drawn", "longest"] as const;
const PACES = [
  ["at once", "shortest"],
  ["a claim after 61 seconds", "longest"],
  ["each after 3 seconds", "drawn"],
] as const satisfies readonly (readonly [(typeof DELAYS)[number], (typeof RANDOMS)[number]])[];
const WITH_A_MESSAGE = { catchup: ["a page with a message"] };
const QUESTIONS = ["no questions", "a question each second"] as const;
const WORDS = ["handled", "not-now"] as const;
const ANSWERED: readonly Verb[] = ["claim", "read", "catchup", "release", "receipt"];

export interface Steady {
  readonly start: string;
  readonly delay: (typeof DELAYS)[number];
  readonly random: (typeof RANDOMS)[number];
  readonly questions: (typeof QUESTIONS)[number];
  readonly word: (typeof WORDS)[number];
  readonly answers: Readonly<Partial<Record<Verb, readonly string[]>>>;
}

interface Went {
  readonly at: number;
  readonly epoch: bigint | undefined;
  readonly isRepeat: boolean;
  readonly isOfNewEpoch: boolean;
  readonly isPending: boolean;
  readonly isLastOpen: boolean;
}

interface Played {
  readonly faults: readonly string[];
  readonly asked: readonly Verb[];
  readonly claims: readonly number[];
}

interface Look {
  readonly at: number;
  isAnswered: boolean;
}

interface GivenUp {
  readonly looks: readonly Look[];
  readonly beats: readonly number[];
  readonly calls: readonly Went[];
  readonly claims: readonly Went[];
  readonly heardAt: readonly number[];
}

interface Out {
  readonly verb: Verb;
  readonly from: number;
  until: number;
}

interface Timer {
  readonly at: number;
  readonly run: () => void;
}

interface Row {
  readonly length: number;
  readonly at: number;
}

interface Rows {
  readonly tries: number;
  readonly last: number | undefined;
  readonly rows: readonly Row[];
}

const NO_ROWS: Rows = {
  tries: 0,
  last: undefined,
  rows: [1, 2].map(() => ({ length: 0, at: Number.NEGATIVE_INFINITY })),
};

/** Claims after a lost lease and waits for a pending role are two rows, and while the role is
 *  pending a claim does not say to which it belongs. So this asks whether any reading of the
 *  claims gives each one its pause. */
function havePauses(claims: readonly Went[], isFree: (claim: Went) => boolean): boolean {
  let readings: readonly Rows[] = [NO_ROWS];
  claims.forEach((claim, index) => {
    const { at, isLastOpen, isPending } = claim;
    const gap = at - (claims[index - 1]?.at ?? Number.NEGATIVE_INFINITY);
    const next = new Map<string, Rows>();
    for (const { tries, last, rows } of readings) {
      const inRow = (nth: number | undefined, length?: number): readonly Row[] =>
        rows.map((row, i) => (i === nth ? { length: length ?? row.length, at } : row));
      const may: Rows[] = [];
      if (isFree(claim)) may.push({ tries: 1, last: undefined, rows });
      if (isLastOpen && gap >= (REPEATS_MS[tries - 1] ?? LONGEST_REPEAT_MS)) {
        may.push({ tries: Math.min(tries + 1, REPEATS_MS.length + 1), last, rows: inRow(last) });
      }
      rows.slice(0, isPending ? 2 : 1).forEach((row, nth) => {
        const isQuiet = at - row.at >= LONGEST_PAUSE_MS;
        const length = isQuiet ? 0 : row.length;
        if (!isQuiet && at - row.at < (PAUSES_MS[length] ?? LONGEST_PAUSE_MS)) return;
        may.push({ tries: 1, last: nth, rows: inRow(nth, Math.min(length + 1, PAUSES_MS.length)) });
      });
      for (const one of may) next.set(JSON.stringify(one), one);
    }
    readings = [...next.values()];
  });
  return readings.length > 0;
}

function faultsOfSlowLooks({ looks, beats, calls, claims, heardAt }: GivenUp): readonly string[] {
  const from = (claims.at(-1)?.at ?? Number.POSITIVE_INFINITY) + QUICK_LOOKS_MS;
  const last = looks.find(({ at, isAnswered }) => isAnswered && at >= from);
  if (last === undefined || calls.some(({ at }) => at >= last.at)) return [];
  const slow = looks.filter(({ at }) => at > last.at);
  const answeredBefore = (now: number) =>
    looks.filter(({ at, isAnswered }) => isAnswered && at < now).at(-1)?.at ?? now;
  const isOfBeat = (at: number, beat: number) => at >= beat && at < beat + GIVES_WAY_MS;
  const isEarly = ({ at }: Look) =>
    at - answeredBefore(at) < SLOW_LOOK_MS || !beats.some((beat) => isOfBeat(at, beat));
  const isOwed = (beat: number) =>
    beat > last.at &&
    beat - answeredBefore(beat) >= SLOW_LOOK_MS &&
    slow.filter(({ at }) => isOfBeat(at, beat)).length !== 1;
  return [
    ...(slow.some(isEarly) ? ["a slow look goes before its time"] : []),
    ...(beats.some(isOwed) ? ["not one slow look goes with a heartbeat that owes it"] : []),
    ...(heardAt.some((at) => at > last.at + GIVES_WAY_MS)
      ? ["the host hears something of a role that it has given up"]
      : []),
  ];
}

/** Holds the answers of each call steady and counts what the library sends. */
export function playSteady(library: OrderLibrary, steady: Steady): Played {
  const { start, delay, random, questions, word } = steady;
  const { words, first } = STARTS[start] ?? { words: [] };
  const faults = new Set<string>();
  const went = new Map<Verb, Went[]>();
  const nth = new Map<Verb, number>();
  const isMissing = new Set<Verb>();
  const openTry = new Set<Verb>();
  const inVain = new Map<Verb, number>();
  const pausedUntil = new Map<Verb, number>();
  const named = new Set<bigint>();
  const foundAt: number[] = [];
  const heard: string[] = [];
  const heardAt: number[] = [];
  const looks: Look[] = [];
  const beats: number[] = [];
  const outs: Out[] = [];
  const timers = new Set<Timer>();
  const draw = scatteredFrom(7);
  let now = START_MS;
  let epoch = FIRST_EPOCH;
  let isSteady = false;
  let isPending = false;
  let asks = 0;
  const of = (verb: Verb): Went[] => {
    const known = went.get(verb) ?? [];
    if (!went.has(verb)) went.set(verb, known);
    return known;
  };

  const setTimer = (ms: number, run: () => void): (() => void) => {
    const timer = { at: now + Math.max(0, ms), run };
    timers.add(timer);
    return () => timers.delete(timer);
  };
  const answerTo = (verb: Verb): RoleAnswer | undefined => {
    const usual = [Object.keys(KINDS[verb])[0] ?? ""];
    if (!isSteady && first !== undefined) {
      const kind = verb === "claim" ? first : usual[0];
      return KINDS[verb][kind ?? ""]?.(epoch);
    }
    const kinds = steady.answers[verb] ?? usual;
    const turn = nth.get(verb) ?? 0;
    nth.set(verb, turn + 1);
    const answer = KINDS[verb][kinds[turn % kinds.length] ?? ""];
    if (verb === "claim" && kinds[turn % kinds.length] === "held anew") epoch += 1n;
    return answer?.(epoch);
  };
  const send = (
    { verb, request }: RoleRequest,
    answer: (answer: RoleAnswer) => void
  ): (() => void) => {
    const before = of(verb);
    const last = before.at(-1);
    const epochOfCall = "holder_epoch" in request ? request.holder_epoch : undefined;
    const isOfNewEpoch = last !== undefined && last.epoch !== epochOfCall;
    const isRepeat = isMissing.has(verb) && !isOfNewEpoch;
    if (before.length >= MOST_CALLS) {
      faults.add(`${verb} calls go round without a pause`);
      return () => {};
    }
    const repeats = isRepeat ? (inVain.get(verb) ?? 0) + 1 : 0;
    inVain.set(verb, repeats);
    const least = REPEATS_MS[verb === "claim" ? 0 : repeats - 1] ?? LONGEST_REPEAT_MS;
    const isSoon = isRepeat && last !== undefined && now - last.at < least;
    if (isSoon && isSteady && verb !== "read") {
      faults.add(`a ${verb} without an answer goes again before its pause is over`);
    }
    if (now < (pausedUntil.get(verb) ?? 0))
      faults.add(`a ${verb} goes in a pause that is named for it`);
    const { length } = before;
    const isLastOpen = openTry.has(verb);
    before.push({ at: now, epoch: epochOfCall, isRepeat, isOfNewEpoch, isPending, isLastOpen });
    openTry.add(verb);
    isMissing.add(verb);
    const look = { at: now, isAnswered: false };
    if (verb === "read") looks.push(look);
    const isOfHolder = verb === "claim" || verb === "read" || verb === "release";
    const out = { verb, from: now, until: verb === "claim" ? Infinity : now + GIVES_WAY_MS };
    if (isOfHolder) outs.push(out);
    const isLateClaim = isSteady && delay === "a claim after 61 seconds" && verb === "claim";
    if (isLateClaim && isRepeat) return () => {};
    const given = answerTo(verb);
    if (given === undefined) return () => {};
    const isSlow = isSteady && delay === "each after 3 seconds";
    const ms = isLateClaim ? CLAIM_IS_LATE_MS : isSlow ? ANSWER_IS_LATE_MS : TRIP_MS;
    return setTimer(ms, () => {
      const isOfLastTry = before.length === length + 1;
      for (const one of verb === "claim" ? outs : [out]) {
        if (one.verb === verb) one.until = Math.min(one.until, now);
      }
      if (isOfLastTry) openTry.delete(verb);
      if (isOfLastTry || given.result !== "refused") isMissing.delete(verb);
      if (given.result === "held" || given.result === "lease") isMissing.delete("release");
      const isOurs = given.result === "lease" && given.holder === HOLDS_IT;
      if (isOurs && !named.has(given.holder_epoch)) foundAt.push(now);
      if ("holder_epoch" in given) named.add(given.holder_epoch);
      if (given.result === "unavailable") pausedUntil.set(verb, now + given.retry_after_ms);
      else look.isAnswered = true;
      answer(given);
    });
  };
  const actor = new library.RoleActor({
    name: ROLE,
    me: ME,
    read: () => KNOWN,
    shows: () => true,
    random: () => (random === "shortest" ? 0 : random === "longest" ? 0.999_999 : draw()),
    end: () => undefined,
    clock: { now: () => now, setTimer },
    host: {
      give: (given) => {
        setTimer(0, () => given.answer(word));
      },
      tell: (_, { kind }) => {
        heard.push(kind);
        heardAt.push(now);
        if (kind !== "silent" && kind !== "answers") isPending = kind === "pending";
      },
      tellSession: () => {},
    },
    send,
    holder: () => {},
    moved: () => {},
    line: () => {},
    failed: (what, error) => faults.add(`${what} failed: ${String(error)}`),
  });
  const says = (step: Step): void => {
    switch (step) {
      case "want":
        actor.on({ kind: "want" });
        break;
      case "take":
        actor.on({ kind: "take", seen: OLD_EPOCH });
        break;
      case "take blind":
        actor.on({ kind: "take" });
        break;
      case "release":
        actor.on({ kind: "let-go", mode: "release" });
        break;
      case "rights":
      case "connection":
        isMissing.clear();
        actor.on({ kind: "down" });
        actor.on({ kind: step === "rights" ? "rights" : "up" });
        break;
    }
  };
  const every = (ms: number, run: () => void): void => {
    setTimer(ms, () => {
      run();
      every(ms, run);
    });
  };

  let steps = 0;
  const runTo = (until: number): void => {
    for (;;) {
      let next: Timer | undefined;
      for (const timer of timers) if (next === undefined || timer.at < next.at) next = timer;
      if (next === undefined || next.at > until) break;
      steps = next.at > now ? 0 : steps + 1;
      if (steps > MOST_STEPS_AT_ONCE) {
        faults.add("the library does not come to rest");
        return;
      }
      timers.delete(next);
      now = Math.max(now, next.at);
      next.run();
    }
    now = until;
  };

  actor.on({ kind: "up" });
  const [firstWord, ...otherWords] = words;
  if (firstWord !== undefined) says(firstWord);
  if (first !== undefined) runTo(now + SETTLES_IN_MS);
  isSteady = true;
  const from = now;
  for (const step of otherWords) says(step);
  every(HEARTBEAT_MS, () => {
    asks += 1;
    beats.push(now);
    actor.on({ kind: "beat" });
  });
  if (questions === "a question each second") {
    every(QUESTION_MS, () => {
      asks += 1;
      actor.on({ kind: "who", ask: asks });
    });
  }
  runTo(from + PLAY_MS);
  const claims = went.get("claim") ?? [];
  const lastHeard = heard.filter((kind) => kind !== "silent" && kind !== "answers").at(-1);
  const isGivenUp = words.at(-1) === "release" || ["lost", "not-allowed"].includes(lastHeard ?? "");
  if (isGivenUp && questions === "no questions") {
    runTo(from + GIVEN_UP_PLAY_MS);
    const calls = [...went].flatMap(([verb, all]) => (verb === "read" ? [] : all));
    for (const fault of faultsOfSlowLooks({ looks, beats, calls, claims, heardAt })) {
      faults.add(fault);
    }
  }
  for (const drop of actor.end()) drop();

  const hasNewRights = words.includes("rights");
  const isOfBeat = ({ at }: Went) => {
    const beat = at - ((at - from) % HEARTBEAT_MS);
    if (!hasNewRights || beat <= from) return false;
    if (claims.some((one) => one.at >= beat && one.at < at)) return false;
    let isOutUntil = beat;
    for (const { from: went, until } of outs) {
      if (went <= isOutUntil && went < at) isOutUntil = Math.max(isOutUntil, until);
    }
    return isOutUntil >= at;
  };
  const isWish = first === undefined || otherWords.some((step) => WISHES.includes(step));
  const ofWord = isWish ? claims.find(({ at }) => at >= from) : undefined;
  const isOfNewHold = ({ at }: Went) => {
    const last = claims.filter((claim) => claim.at < at).at(-1)?.at ?? from;
    return foundAt.some((found) => found >= last && found <= at);
  };
  const isFree = (claim: Went) =>
    claim.at <= from || claim === ofWord || isOfBeat(claim) || isOfNewHold(claim);
  if (!havePauses(claims, isFree)) faults.add("claims go on without a pause that grows");
  const isUnpaused = ({ at, isRepeat, isOfNewEpoch }: Went, before?: Went) => {
    const isSoon = before !== undefined && at - before.at < LONGEST_REPEAT_MS;
    return isSoon && !isRepeat && !isOfNewEpoch;
  };
  const atMost = (verb: Verb, most: number): void => {
    const all = went.get(verb) ?? [];
    const unpaused = all.filter((one, index) => isUnpaused(one, all[index - 1]));
    if (unpaused.length > most + PAUSES_MS.length) {
      faults.add(`more ${verb} calls go than anything has asked for`);
    }
  };
  const count = (...verbs: readonly Verb[]) =>
    verbs.reduce((sum, verb) => sum + (went.get(verb)?.length ?? 0), 0);
  atMost("read", asks + count("claim", "catchup", "receipt"));
  atMost("catchup", count("claim"));
  atMost("release", count("claim", "read"));
  atMost("receipt", count("claim", "catchup"));
  const { claim: won = [], read: found = FINDS_NOBODY } = steady.answers;
  const isInVain =
    first === undefined &&
    words.slice(-1).some((step) => WISHES.includes(step)) &&
    won.length > 0 &&
    won.every((kind) => BRINGS_NO_HOLD.includes(kind)) &&
    found.every((kind) => FINDS_NOBODY.includes(kind));
  const isOver = heard.includes("lost") || heard.includes("not-allowed");
  const stills = heard.filter((kind) => kind === "silent" || kind === "answers");
  if (isInVain && !isOver && stills.join() !== "silent") {
    faults.add("the host does not hear once, and only once, that the role stands still");
  }
  return {
    faults: [...faults],
    asked: [...went.keys()],
    claims: claims.map(({ at }) => at - from),
  };
}

export interface SteadySearch {
  readonly plays: number;
  readonly found: ReadonlyMap<string, Steady>;
}

export interface Share {
  readonly of: number;
  readonly nth: number;
}

function pairsOf(verb: Verb): readonly (readonly string[])[] {
  const kinds = Object.keys(KINDS[verb]);
  return kinds.flatMap((one, index) => kinds.slice(index + 1).map((other) => [one, other]));
}

/** Plays each kind of answer held for ten minutes, longer for a role that the host has given up,
 *  and each pair of one call's answers in turn. */
export function searchSteady(
  library: OrderLibrary,
  share: Share = { of: 1, nth: 0 }
): SteadySearch {
  const found = new Map<string, Steady>();
  let plays = 0;
  let branch = 0;
  const play = (steady: Steady): readonly Verb[] => {
    const { faults, asked } = playSteady(library, steady);
    for (const fault of faults) if (!found.has(fault)) found.set(fault, steady);
    plays += 1;
    return asked;
  };
  const playAll = (steady: Steady, pairs: Verb | undefined, before?: readonly Verb[]): void => {
    const asked = before ?? play(steady);
    const { answers } = steady;
    const open = ANSWERED.find((verb) => asked.includes(verb) && answers[verb] === undefined);
    if (open === undefined) return;
    const singles = Object.keys(KINDS[open]).map((kind) => [kind]);
    (open === pairs ? pairsOf(open) : singles).forEach((kinds, index) => {
      const isPlayed = open !== pairs && index === 0;
      const next = { ...steady, answers: { ...answers, [open]: kinds } };
      playAll(next, pairs, isPlayed ? asked : undefined);
    });
  };
  for (const start of Object.keys(STARTS)) {
    for (const questions of QUESTIONS) {
      for (const [delay, random] of PACES) {
        for (const pairs of [undefined, ...ANSWERED]) {
          branch += 1;
          if (branch % share.of !== share.nth) continue;
          const pace = { start, questions, delay, random };
          playAll({ ...pace, word: "handled", answers: {} }, pairs);
          playAll({ ...pace, word: "not-now", answers: WITH_A_MESSAGE }, pairs);
        }
      }
    }
  }
  return { plays, found };
}

/** Plays a fixed number of the search's plays, drawn from a seed. */
export function drawSteady(library: OrderLibrary, plays: number, seed: number): SteadySearch {
  const found = new Map<string, Steady>();
  const draw = scatteredFrom(seed);
  const oneOf = <T>(all: readonly T[]): T => {
    const one = all[Math.floor(draw() * all.length)];
    if (one === undefined) throw new Error("nothing to draw from");
    return one;
  };
  for (let nth = 0; nth < plays; nth += 1) {
    const pairs = oneOf<Verb | "no call">(["no call", ...ANSWERED]);
    const kindsOf = (verb: Verb): readonly string[] =>
      verb === pairs ? oneOf(pairsOf(verb)) : [oneOf(Object.keys(KINDS[verb]))];
    const steady: Steady = {
      start: oneOf(Object.keys(STARTS)),
      questions: oneOf(QUESTIONS),
      delay: oneOf(DELAYS),
      random: oneOf(RANDOMS),
      word: oneOf(WORDS),
      answers: Object.fromEntries(ANSWERED.map((verb) => [verb, kindsOf(verb)])),
    };
    for (const fault of playSteady(library, steady).faults) {
      if (!found.has(fault)) found.set(fault, steady);
    }
  }
  return { plays, found };
}
