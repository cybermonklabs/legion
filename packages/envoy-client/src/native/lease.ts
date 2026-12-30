import type {
  RoleCallUnavailable,
  RoleClaimAnswer,
  RoleClaimMode,
  RoleEndAnswer,
  RoleLeaseHolder,
  RoleLeaseRead,
  RoleReleaseMode,
} from "@legion/contracts/envoy-native";
import type { HoldNotice } from "./host";
import {
  ask,
  claimPause,
  hurried,
  pause,
  REPEAT_FIRST_MS,
  recall,
  startAgain,
  type Wait,
} from "./wait";

const CLAIM_CAN_ARRIVE_MS = 12 * 60_000;
const QUIET_MS = 60_000;
const HOLDER_BY_MS = 5_000;
const PLACE_MS = REPEAT_FIRST_MS;
const NEVER = Number.NEGATIVE_INFINITY;

const TAKEN_MARGIN_MS = 5_000;
const END_MARGIN_MS = 10_000;

export type Definite<T> = Exclude<T, RoleCallUnavailable>;

export type LeaseCall =
  | {
      readonly verb: "claim";
      readonly mode: RoleClaimMode;
      readonly seen?: bigint;
      readonly previous?: string;
    }
  | { readonly verb: "read" }
  | { readonly verb: "release"; readonly epoch: bigint; readonly mode: RoleReleaseMode };

export type LeaseVerb = LeaseCall["verb"];

const READ: LeaseCall = { verb: "read" };

interface Word {
  readonly number: number;
  readonly wishedSince: number;
  readonly kind: "want" | "take" | "let-go" | "away";
  readonly seen: bigint | undefined;
  readonly isAnswered: boolean;
  readonly isTold: boolean;
}

export interface SentClaim {
  readonly call: number;
  readonly at: number;
  readonly word: number;
  readonly isOpen: boolean;
  readonly isSettled: boolean;
  readonly isOld?: true;
}

interface SentRead {
  readonly call: number;
  readonly at: number;
}

interface OpenRead extends SentRead {
  readonly couldWin: readonly number[];
}

interface Find {
  readonly epoch: bigint;
  readonly by: readonly number[];
}

interface SentRelease {
  readonly call: number;
  readonly at: number;
  readonly epoch: bigint;
}

type Known =
  | { readonly kind: "ours"; readonly epoch: bigint }
  | { readonly kind: "other"; readonly session: string | undefined }
  | { readonly kind: "nobody" | "unknown" };

interface Heard {
  readonly epoch: bigint;
  readonly after: number;
  readonly by: number;
}

type Reason = "loss" | "refusal" | "beat" | "question";

interface DueClaim {
  readonly at: number;
  readonly after: number;
  readonly isAfterLoss: boolean;
}

interface Said {
  readonly notice: HoldNotice;
  readonly word: number;
}

export interface Lease {
  readonly me: { readonly session: string; readonly process: string };
  readonly word: Word;
  readonly letGoBy: RoleReleaseMode;
  readonly isRefused: boolean;
  readonly isRefusedSince: boolean;
  readonly previous: string | undefined;
  readonly wasHeld: boolean;
  readonly known: Known;
  readonly heard: Heard;
  readonly over: bigint;
  readonly claims: readonly SentClaim[];
  readonly lastClaim: number;
  readonly finds: readonly Find[];
  readonly reads: readonly OpenRead[];
  readonly releases: readonly SentRelease[];
  readonly tried: { readonly epoch: bigint; readonly call: number } | undefined;
  readonly lastCall: number;
  readonly cutAfter: number;
  readonly lastRead: SentRead;
  readonly lookedAt: number;
  readonly looks: Readonly<Partial<Record<Reason, number>>>;
  readonly superseded: { readonly after: number; readonly until: number } | undefined;
  readonly toldLostBy: number | undefined;
  readonly claim: DueClaim | undefined;
  readonly streak: { readonly length: number; readonly at: number };
  readonly pendings: number;
  readonly claimedAt: number;
  readonly rightsAt: number;
  readonly rests: Readonly<Record<LeaseVerb, number>>;
  readonly waits: Readonly<Partial<Record<LeaseVerb, Wait>>>;
  readonly said: Said | undefined;
  readonly endedAfter: number | undefined;
}

export interface LeaseChange {
  readonly lease: Lease;
  readonly tell: readonly HoldNotice[];
  readonly mail?: "lose" | "drop";
}

export interface Beside {
  readonly isClear: boolean;
  readonly isOwing: boolean;
  readonly lateAt: number;
  readonly askEvery?: number;
}

interface Due {
  readonly call: LeaseCall;
  readonly at: number;
  readonly passes?: boolean;
}

export interface NextCall {
  readonly call?: LeaseCall;
  readonly at?: number;
  readonly due: ReadonlySet<LeaseVerb>;
}

export function newLease(me: Lease["me"]): Lease {
  return {
    me,
    word: {
      number: 0,
      wishedSince: 0,
      kind: "away",
      seen: undefined,
      isAnswered: true,
      isTold: true,
    },
    letGoBy: "release",
    isRefused: false,
    isRefusedSince: false,
    previous: undefined,
    wasHeld: false,
    known: { kind: "nobody" },
    heard: { epoch: 0n, after: 0, by: 0 },
    over: 0n,
    claims: [],
    lastClaim: 0,
    finds: [],
    reads: [],
    releases: [],
    tried: undefined,
    lastCall: 0,
    cutAfter: 0,
    lastRead: { call: 0, at: NEVER },
    lookedAt: NEVER,
    looks: {},
    superseded: undefined,
    toldLostBy: undefined,
    claim: undefined,
    streak: { length: 0, at: NEVER },
    pendings: 0,
    claimedAt: NEVER,
    rightsAt: NEVER,
    rests: { claim: 0, read: 0, release: 0 },
    waits: {},
    said: undefined,
    endedAfter: undefined,
  };
}

export function isWanted({ word }: Lease): boolean {
  return word.kind === "want" || word.kind === "take";
}

export function epochOf({ known }: Lease): bigint | undefined {
  return known.kind === "ours" ? known.epoch : undefined;
}

export function epochInUse(lease: Lease): bigint | undefined {
  return lease.isRefused ? undefined : epochOf(lease);
}

export function isLeaving(lease: Lease): boolean {
  if (epochInUse(lease) === undefined) return false;
  return !isWanted(lease) || lease.releases.length > 0;
}

export function isStaying(lease: Lease): boolean {
  return epochInUse(lease) !== undefined && !isLeaving(lease);
}

export function hasHeardHeld(lease: Lease): boolean {
  return hasHeard(lease, "held");
}

function hasHeard({ said, word }: Lease, kind: HoldNotice["kind"]): boolean {
  return said?.notice.kind === kind && said.word >= word.wishedSince;
}

export function canStillWin(
  claims: readonly SentClaim[],
  lookedAt: number,
  marginMs: number
): boolean {
  return claims.some(({ at, isSettled }) => !isSettled && lookedAt < at + marginMs);
}

export function isGivenBack(lease: Lease): boolean {
  return (
    epochOf(lease) === undefined && !canStillWin(lease.claims, lease.lookedAt, marginOf(lease))
  );
}

function marginOf({ endedAfter }: Lease): number {
  return endedAfter === undefined ? TAKEN_MARGIN_MS : END_MARGIN_MS;
}

export function canStillHold(lease: Lease): boolean {
  if (lease.known.kind === "unknown" || !isGivenBack(lease)) return true;
  return lease.endedAfter === undefined && isWanted(lease) && !isBarred(lease);
}

export function openCalls({ claims, reads, releases, cutAfter }: Lease): readonly number[] {
  const answerable = claims.filter(({ isOld }) => !isOld);
  return [...answerable, ...reads, ...releases].map(({ call }) => call).filter((n) => n > cutAfter);
}

export function verbOf(lease: Lease, call: number): LeaseVerb | undefined {
  if (call <= lease.cutAfter) return undefined;
  const isIt = (sent: { readonly call: number }) => sent.call === call;
  if (lease.claims.some((claim) => !claim.isOld && isIt(claim))) return "claim";
  if (lease.reads.some(isIt)) return "read";
  return lease.releases.some(isIt) ? "release" : undefined;
}

export function want(lease: Lease, now: number, previous?: string): Lease {
  const next = spoken(lease, "want", now);
  const isTold = isStaying(lease);
  return { ...next, word: { ...next.word, isTold }, previous: previous ?? lease.previous };
}

export function take(lease: Lease, now: number, seen: bigint | undefined): Lease {
  const isOurs = seen !== undefined && seen === epochOf(lease);
  return isOurs ? spoken(lease, "want", now) : spoken(lease, "take", now, seen);
}

export function giveUp(lease: Lease, now: number, mode: RoleReleaseMode): Lease {
  return {
    ...spoken(lease, "let-go", now),
    letGoBy: mode,
    isRefusedSince: false,
    looks: { ...lease.looks, loss: undefined },
    toldLostBy: undefined,
  };
}

export function asked(lease: Lease, after: number): Lease {
  return { ...lease, looks: { ...lease.looks, question: after } };
}

function spoken(lease: Lease, kind: Word["kind"], now: number, seen?: bigint): Lease {
  const { claim } = lease.waits;
  const number = lease.word.number + 1;
  const wishedSince = isWanted(lease) ? lease.word.wishedSince : number;
  const isLeaving =
    lease.isRefused || (lease.tried !== undefined && lease.tried.epoch === epochOf(lease));
  return {
    ...lease,
    letGoBy: isLeaving ? lease.letGoBy : "release",
    word: { number, wishedSince, kind, seen, isAnswered: kind === "let-go", isTold: false },
    claim: undefined,
    waits: { ...lease.waits, claim: claim && recall(claim, now) },
  };
}

export function closing(lease: Lease, now: number): Lease {
  const { release } = lease.waits;
  const waits = { ...lease.waits, release: release && hurried(release, now) };
  return { ...lease, waits, claim: undefined, endedAfter: lease.endedAfter ?? lease.lastCall };
}

export function nextCall(lease: Lease, now: number, beside: Beside): NextCall {
  const dues = duesOf(lease, now, beside);
  const due = new Set(dues.filter(({ at }) => at <= now).map(({ call }) => call.verb));
  const goes = dues.map((one) => ({ call: one.call, at: goesAt(lease, one) }));
  const { toldLostBy } = lease;
  const times = [
    ...goes.map(({ at }) => at),
    toldLostBy ?? 0,
    isLeaving(lease) ? beside.lateAt : 0,
  ].filter((at) => at > now && Number.isFinite(at));
  const call = goes.find(({ at }) => at <= now)?.call;
  return { due, ...(call && { call }), ...(times.length > 0 && { at: Math.min(...times) }) };
}

export function canStillSend(lease: Lease, now: number, beside: Beside, by: number): boolean {
  return duesOf(lease, now, beside).some((due) => goesAt(lease, due) <= by);
}

function goesAt(lease: Lease, { call, at, passes }: Due): number {
  const rest = Math.max(at, lease.rests[call.verb]);
  if (passes && call.verb === "read") return rest;
  const pausedUntil = lease.waits[call.verb]?.until ?? 0;
  return Math.max(rest, pausedUntil, passes ? 0 : placeUntil(lease));
}

function placeUntil({ claims, reads, releases, cutAfter }: Lease): number {
  const open = [...claims.filter(({ isOpen }) => isOpen), ...reads, ...releases];
  return Math.max(0, ...open.map(({ call, at }) => (call > cutAfter ? at + PLACE_MS : 0)));
}

function duesOf(lease: Lease, now: number, beside: Beside): readonly Due[] {
  const read = lease.endedAfter === undefined ? readDue(lease, now) : endRead(lease, now, beside);
  const release = releaseDue(lease, now, beside);
  const claim = claimDue(lease, now);
  const { loss, refusal, question } = lease.looks;
  const isMereLook = (loss ?? refusal ?? question) === undefined;
  const isRepeat = (lease.waits.read?.tries ?? 0) > 0;
  const isWished = !lease.word.isAnswered && (isMereLook || lease.word.kind === "take");
  const order = isWished || isRepeat ? [release, claim, read] : [release, read, claim];
  return order.filter((due) => due !== undefined);
}

function releaseDue(lease: Lease, now: number, beside: Beside): Due | undefined {
  const epoch = epochOf(lease);
  if (epoch === undefined) return undefined;
  const { isRefused, releases, tried, endedAfter, cutAfter } = lease;
  const isAgain = tried?.epoch === epoch && (tried.call > cutAfter || !beside.isOwing);
  const isEnding = endedAfter !== undefined;
  const isTime = isAgain || now >= beside.lateAt || beside.isClear;
  const goes = isRefused || (isWanted(lease) ? releases.length > 0 && !isEnding : isTime);
  if (!goes) return undefined;
  return { call: { verb: "release", epoch, mode: modeOf(lease) }, at: now, passes: isEnding };
}

function modeOf({ word, letGoBy, isRefusedSince }: Lease): RoleReleaseMode {
  return isRefusedSince || word.kind === "away" ? "release" : letGoBy;
}

function claimDue(lease: Lease, now: number): Due | undefined {
  const { word, claim, previous, wasHeld, releases, endedAfter } = lease;
  const isKept = isWanted(lease) && releases.length === 0 && endedAfter === undefined;
  if (!isKept || (lease.isRefused && epochOf(lease) !== undefined)) return undefined;
  const last = previous === undefined || wasHeld ? {} : { previous };
  if (word.isAnswered) {
    if (claim === undefined || isBarred(lease)) return undefined;
    return { call: { verb: "claim", mode: "soft", ...last }, at: claim.at };
  }
  if (word.kind === "want") return { call: { verb: "claim", mode: "soft", ...last }, at: now };
  if (blindOut(lease) !== undefined) return undefined;
  const seen = word.seen === undefined ? {} : { seen: word.seen };
  return { call: { verb: "claim", mode: "hard", ...seen, ...last }, at: now };
}

function isBarred({ isRefused, word }: Lease): boolean {
  return isRefused && word.isAnswered;
}

function blindOut({ word, claims }: Lease): SentClaim | undefined {
  const isBlind = word.kind === "take" && word.seen === undefined && !word.isAnswered;
  return isBlind ? claims.find((claim) => claim.word === word.number) : undefined;
}

function readDue(lease: Lease, now: number): Due | undefined {
  const { superseded, lastRead, looks, claims, lookedAt } = lease;
  if (Object.values(looks).some((after) => after !== undefined) || blindOut(lease) !== undefined) {
    const isFirst = superseded !== undefined && lastRead.call <= superseded.after;
    const passes = isFirst && now < superseded.until;
    return { call: READ, at: now, passes };
  }
  if (lease.word.kind !== "let-go" || epochOf(lease) !== undefined) return undefined;
  const last = claims.filter((claim) => canStillWin([claim], lookedAt, TAKEN_MARGIN_MS)).at(-1);
  if (last === undefined) return undefined;
  return { call: READ, at: lastRead.call > last.call ? last.at + TAKEN_MARGIN_MS : now };
}

function endRead(lease: Lease, now: number, beside: Beside): Due | undefined {
  const { endedAfter = 0, known, lastRead, cutAfter } = lease;
  const isOpen = beside.isOwing || !isWanted(lease);
  const isUnsure =
    known.kind === "unknown" || canStillWin(lease.claims, lease.lookedAt, END_MARGIN_MS);
  if (!isOpen || !isUnsure) return undefined;
  const isFirst = lastRead.call <= Math.max(endedAfter, cutAfter);
  const every = beside.askEvery ?? 0;
  return { call: READ, at: isFirst ? now : lastRead.at + every, passes: true };
}

export function sent(
  lease: Lease,
  call: LeaseCall,
  number: number,
  now: number,
  random: () => number
): Lease {
  const { verb } = call;
  const next: Lease = {
    ...lease,
    lastCall: number,
    waits: { ...lease.waits, [verb]: ask(number, now, random, lease.waits[verb]) },
  };
  const { word, claim, streak } = lease;
  switch (verb) {
    case "read": {
      const read = { call: number, at: now };
      const open = { ...read, couldWin: couldWin(lease) };
      return {
        ...next,
        reads: lease.endedAfter === undefined ? [open] : [...lease.reads, open],
        lastRead: read,
      };
    }
    case "release":
      return {
        ...next,
        releases: [...lease.releases, { call: number, at: now, epoch: call.epoch }],
        tried: { epoch: call.epoch, call: number },
      };
    case "claim": {
      const isYoung = ({ at }: SentClaim) => now - at < CLAIM_CAN_ARRIVE_MS;
      const old = lease.claims
        .filter((claim) => !isYoung(claim) && canStillWin([claim], lease.lookedAt, END_MARGIN_MS))
        .at(-1);
      const claims = lease.claims.filter(isYoung);
      const isKept = (one: number) => claims.some(({ call }) => call === one);
      const finds = lease.finds.filter(({ by }) => by.every(isKept));
      if (old !== undefined) claims.unshift({ ...old, isOpen: false, isOld: true });
      const isCounted = word.isAnswered && claim?.isAfterLoss;
      return {
        ...next,
        claims: [
          ...claims,
          { call: number, at: now, word: word.number, isOpen: true, isSettled: false },
        ],
        lastClaim: number,
        finds,
        claim: claim && { ...claim, isAfterLoss: false },
        streak: isCounted ? { length: streak.length + 1, at: now } : streak,
        claimedAt: now,
      };
    }
  }
}

export function putOff(
  lease: Lease,
  call: number,
  ms: number,
  now: number,
  random: () => number
): Lease {
  const verb = verbOf(lease, call);
  if (verb === undefined) return lease;
  const others = <T extends { readonly call: number }>(sent: readonly T[]) =>
    sent.filter((one) => one.call !== call);
  const wait = pause(ms, now, random, lease.waits[verb]);
  return {
    ...lease,
    claims: lease.claims.map((one) => (one.call === call ? { ...one, isOpen: false } : one)),
    reads: others(lease.reads),
    releases: others(lease.releases),
    rests: { ...lease.rests, [verb]: Math.max(lease.rests[verb], wait.until) },
    waits: { ...lease.waits, [verb]: wait },
  };
}

function answered(lease: Lease, call: number, verb: LeaseVerb): Lease {
  const isNewest = lease.waits[verb]?.call === call;
  return isNewest ? { ...lease, waits: { ...lease.waits, [verb]: undefined } } : lease;
}

function hears(lease: Lease, call: number, epoch = 0n): Lease {
  const { heard, lastCall } = lease;
  const newest = epoch > heard.epoch ? { epoch, after: lastCall } : heard;
  return { ...lease, heard: { ...heard, ...newest, by: Math.max(heard.by, call) } };
}

function counts({ heard }: Lease, call: number): boolean {
  return call > heard.after && call > heard.by;
}

export function claimAnswered(
  before: Lease,
  call: number,
  answer: Definite<RoleClaimAnswer>,
  now: number,
  random: () => number
): LeaseChange {
  const claim = before.claims.find((one) => one.call === call);
  if (claim === undefined) return concluded(before, now, random);
  const without: Lease = {
    ...answered(before, call, "claim"),
    claims: before.claims.filter((one) => one !== claim),
    rightsAt: claim.at - before.rightsAt >= CLAIM_CAN_ARRIVE_MS ? NEVER : before.rightsAt,
  };
  const left = settledBy(without, findsAfter(before.finds, call, answer));
  const isRefusal = answer.result === "refused" && answer.reason === "held_by_other";
  if (isRefusal && call < before.lastClaim) return overtaken(left, call, now, random);
  const isOfWord = isWanted(before) && claim.word === before.word.number;
  const settled: Lease = {
    ...left,
    claim: before.claim !== undefined && call > before.claim.after ? undefined : before.claim,
  };
  const { word } = settled;
  const lease = isOfWord ? { ...settled, word: { ...word, isAnswered: true } } : settled;
  const { kind: holder } = settled.known;
  const isOpen = isOfWord && (holder === "nobody" || holder === "unknown");
  const uncounted = isOpen ? { ...settled, word: { ...word, kind: "want" as const } } : lease;
  if (answer.result === "held") {
    const { holder_epoch: epoch } = answer;
    if (epoch <= lease.over) return concluded({ ...uncounted, wasHeld: true }, now, random);
    const held = { ...lease, wasHeld: true };
    const isProved = lease.tried !== undefined && call > lease.tried.call;
    const proved = isProved ? { ...held, tried: undefined } : held;
    return holds(told(proved), call, epoch, now, random);
  }
  if (answer.reason === "not_allowed") return notAllowed(lease, call, now, random);
  if (!counts(lease, call)) return overtaken(uncounted, call, now, random);
  return heldByOther(told(hears(lease, call)), answer.holder ?? undefined, now, random, true);
}

function overtaken(lease: Lease, call: number, now: number, random: () => number): LeaseChange {
  const wasOurs = epochOf(lease) !== undefined && call > lease.heard.after;
  return wasOurs ? superseded(lease, call, now, random) : concluded(lease, now, random);
}

function told(lease: Lease): Lease {
  return { ...lease, looks: { ...lease.looks, loss: undefined, beat: undefined } };
}

export function readAnswered(
  before: Lease,
  call: number,
  answer: Definite<RoleLeaseRead>,
  now: number,
  random: () => number
): LeaseChange {
  const read = before.reads.find((one) => one.call === call);
  if (read === undefined) return concluded(before, now, random);
  const { looks, claimedAt } = before;
  const isDone = (after?: number) => (after !== undefined && call > after ? undefined : after);
  const lease: Lease = {
    ...answered(before, call, "read"),
    reads: before.reads.filter((one) => one !== read),
    lookedAt: Math.max(before.lookedAt, read.at),
    looks: {
      loss: isDone(looks.loss),
      refusal: isDone(looks.refusal),
      beat: isDone(looks.beat),
      question: isDone(looks.question),
    },
    claimedAt: read.at - claimedAt >= CLAIM_CAN_ARRIVE_MS ? NEVER : claimedAt,
  };
  if (answer.result === "not_allowed") return refused(lease, call, now, random);
  if (answer.result === "no_lease") {
    if (!counts(lease, call)) return concluded(lease, now, random);
    const free = hears(endBlind(lease, call, "nobody"), call);
    return heldByNobody(free, epochOf(lease) ?? 0n, now, random);
  }
  const { holder, holder_epoch: epoch } = answer;
  const own = epochOf(lease);
  const isOurs = isHeldBy(lease.me, holder);
  const known = isOurs ? { ...lease, wasHeld: true } : lease;
  const isOlder = epoch === lease.heard.epoch && call < lease.heard.by;
  const isStale = epoch < lease.over || (own !== undefined && epoch < own) || isOlder;
  if (isStale) return concluded(known, now, random);
  if (holder === null || (isOurs && holder.handed_back)) {
    const free = hears(endBlind(known, call, "nobody"), call, epoch);
    return heldByNobody(free, epoch, now, random);
  }
  if (!isOurs) {
    const taken = hears(endBlind(known, call, "other"), call, epoch);
    return heldByOther({ ...taken, over: atLeast(lease.over, epoch) }, holder, now, random);
  }
  if (epoch <= lease.over) return concluded(known, now, random);
  const named = endBlind(known, call, "ours");
  if (epoch === own) return holds(named, call, epoch, now, random);
  const isClaimed = isWanted(lease) && !lease.isRefused;
  const isOut = (one: number) => lease.claims.some((claim) => claim.call === one);
  const by = lease.lastClaim > call ? [] : read.couldWin.filter(isOut);
  const claim = isClaimed ? { at: now, after: lease.lastCall, isAfterLoss: false } : undefined;
  const found = settledBy({ ...named, claim }, [...lease.finds, { epoch, by }]);
  return holds(found, call, epoch, now, random);
}

function couldWin({ claims, lookedAt }: Lease): readonly number[] {
  const out = claims.filter((claim) => canStillWin([claim], lookedAt, END_MARGIN_MS));
  return out.some(({ isOld }) => isOld) ? [] : out.map(({ call }) => call);
}

function findsAfter(
  finds: readonly Find[],
  call: number,
  answer: Definite<RoleClaimAnswer>
): readonly Find[] {
  const named = answer.result === "held" ? answer.holder_epoch : undefined;
  return finds
    .filter(({ epoch, by }) => epoch !== named || !by.includes(call))
    .map(({ epoch, by }) => ({ epoch, by: by.filter((one) => one !== call) }));
}

function settledBy(lease: Lease, finds: readonly Find[]): Lease {
  const won = finds.filter(({ by }) => by.length === 1).flatMap(({ by }) => by);
  const isWon = ({ call }: SentClaim) => won.includes(call);
  return {
    ...lease,
    finds: finds.filter(({ by }) => by.length > 1),
    claims: lease.claims.map((claim) => (isWon(claim) ? { ...claim, isSettled: true } : claim)),
  };
}

function endBlind(lease: Lease, read: number, holder: Known["kind"]): Lease {
  const { word } = lease;
  const claim = blindOut(lease);
  if (claim === undefined || read < claim.call) return lease;
  if (holder === "nobody") return { ...lease, word: { ...word, kind: "want" } };
  return { ...lease, word: { ...word, isAnswered: true } };
}

function isHeldBy(me: Lease["me"], holder: RoleLeaseHolder | null): holder is RoleLeaseHolder {
  return holder?.session === me.session && holder.client_instance_id === me.process;
}

function atLeast(over: bigint, epoch: bigint): bigint {
  return epoch > over ? epoch : over;
}

function ends(lease: Lease, epoch: bigint): Lease {
  const over = atLeast(lease.over, epoch);
  const next = { ...lease, over, releases: lease.releases.filter((one) => one.epoch > over) };
  if (lease.tried === undefined || lease.tried.epoch > over) return next;
  return { ...next, tried: undefined, waits: { ...lease.waits, release: undefined } };
}

function holds(
  lease: Lease,
  call: number,
  epoch: bigint,
  now: number,
  random: () => number
): LeaseChange {
  const known: Known = { kind: "ours", epoch };
  const held = { ...hears(ends(lease, epoch - 1n), call, epoch), known, toldLostBy: undefined };
  return concluded(held, now, random);
}

function heldByNobody(lease: Lease, epoch: bigint, now: number, random: () => number): LeaseChange {
  const own = epochOf(lease);
  const isTaken = own !== undefined && epoch > own;
  const isBetween =
    isTaken &&
    isWanted(lease) &&
    (lease.word.isAnswered || hasHeardHeld(lease)) &&
    !lease.isRefused;
  const free: Lease = { ...ends(lease, epoch), known: { kind: "nobody" } };
  const lost = isBetween ? { ...free, toldLostBy: now } : free;
  return concluded(lost, now, random, isTaken ? "lose" : undefined);
}

function heldByOther(
  lease: Lease,
  holder: RoleLeaseHolder | undefined,
  now: number,
  random: () => number,
  isRefusal = false
): LeaseChange {
  const own = epochOf(lease);
  const ended = own === undefined ? lease : ends(lease, own);
  const known: Known = { kind: "other", session: holder?.session };
  return concluded({ ...ended, known }, now, random, "drop", isRefusal);
}

export function released(
  lease: Lease,
  call: number,
  answer: Definite<RoleEndAnswer>,
  now: number,
  random: () => number
): LeaseChange {
  const release = lease.releases.find((one) => one.call === call);
  if (release === undefined) return concluded(lease, now, random);
  const own = epochOf(lease);
  const free = hears(ends(answered(lease, call, "release"), release.epoch), call);
  if (own !== release.epoch) return concluded(free, now, random);
  const kind = answer.result === "done" ? "nobody" : "unknown";
  return concluded({ ...free, known: { kind } }, now, random, "lose");
}

export function claimAgain(
  lease: Lease,
  call: number,
  now: number,
  random: () => number
): LeaseChange {
  const free = hears(ends(lease, epochOf(lease) ?? 0n), call);
  return concluded({ ...free, known: { kind: "unknown" } }, now, random);
}

export function superseded(
  before: Lease,
  call: number,
  now: number,
  random: () => number
): LeaseChange {
  const lease = hears(before, call);
  const { lastCall: after, known, looks } = lease;
  const isAsked = known.kind === "unknown" && looks.loss !== undefined;
  if (known.kind === "other" || isAsked) return concluded(lease, now, random);
  const until = now + HOLDER_BY_MS;
  const canWin = canStillWin(lease.claims, lease.lookedAt, TAKEN_MARGIN_MS);
  const lost: Lease = {
    ...ends(lease, epochOf(lease) ?? 0n),
    known: { kind: "unknown" },
    superseded: { after, until },
    looks: { ...looks, loss: isWanted(lease) || canWin ? after : undefined },
    toldLostBy: isWanted(lease) && !lease.isRefused ? until : undefined,
    claim: undefined,
  };
  return concluded(lost, now, random, "lose");
}

export function notAllowed(
  lease: Lease,
  call: number,
  now: number,
  random: () => number
): LeaseChange {
  const { isRefused, looks, lastRead, lastCall } = lease;
  const refusal = isRefused && lastRead.call > call ? looks.refusal : lastCall;
  const barred = barredBy({ ...lease, isRefusedSince: true, looks: { ...looks, refusal } });
  return concluded(barred, now, random);
}

function refused(lease: Lease, read: number, now: number, random: () => number): LeaseChange {
  const isFree = epochOf(lease) === undefined && counts(lease, read);
  const known: Lease = isFree ? { ...hears(lease, read), known: { kind: "nobody" } } : lease;
  return concluded(barredBy(known), now, random);
}

function barredBy(lease: Lease): Lease {
  return {
    ...lease,
    isRefused: true,
    word: { ...lease.word, isAnswered: true },
    claim: undefined,
    toldLostBy: undefined,
  };
}

export function heartbeat(lease: Lease, now: number): Lease {
  const isHeld = isStaying(lease);
  if (isHeld && lease.rightsAt !== NEVER && now >= lease.rests.claim) return claimedNow(lease, now);
  const isGoing =
    !isHeld &&
    epochOf(lease) !== undefined &&
    lease.rests.release <= now &&
    lease.tried?.epoch !== epochOf(lease);
  if (isGoing || (!isHeld && lease.claimedAt === NEVER)) return lease;
  const [open] = lease.reads;
  const beat = open === undefined ? lease.lastCall : open.call - 1;
  return { ...lease, looks: { ...lease.looks, beat } };
}

function claimedNow(lease: Lease, now: number): Lease {
  const { claim, lastCall, word } = lease;
  if (!word.isAnswered && blindOut(lease) === undefined) return lease;
  return { ...lease, claim: { isAfterLoss: false, ...claim, at: now, after: lastCall } };
}

export function cutOff(lease: Lease, now: number): Lease {
  return { ...withWaits(lease, (wait) => recall(wait, now)), reads: [], cutAfter: lease.lastCall };
}

export function waitedFrom(lease: Lease, now: number): Lease {
  return withWaits(lease, (wait) => startAgain(wait, now));
}

function withWaits(lease: Lease, change: (wait: Wait) => Wait): Lease {
  const { claim, read, release } = lease.waits;
  const waits = {
    claim: claim && change(claim),
    read: read && change(read),
    release: release && change(release),
  };
  return { ...lease, waits };
}

export function connected(before: Lease, now: number): Lease {
  const lease = cutOff(before, now);
  const isHeld = isStaying(lease);
  const next = isHeld && lease.claim === undefined ? claimedNow(lease, now) : lease;
  return looksOrClaims(next, now);
}

export function rightsChanged(before: Lease, now: number): Lease {
  const lease: Lease = {
    ...cutOff(before, now),
    isRefused: false,
    isRefusedSince: false,
    looks: { ...before.looks, refusal: undefined },
    rightsAt: now,
  };
  if (!isWanted(before) || before.endedAfter !== undefined) return looksOrClaims(lease, now);
  if (isBarred(before)) return spoken(lease, "want", now);
  return looksOrClaims(before.toldLostBy === undefined ? claimedNow(lease, now) : lease, now);
}

function looksOrClaims(lease: Lease, now: number): Lease {
  const claim = claimDue(lease, now);
  const isClaiming = claim !== undefined && goesAt(lease, claim) <= now;
  return isClaiming ? lease : heartbeat(lease, now);
}

export function concluded(
  lease: Lease,
  now: number,
  random: () => number,
  mail?: LeaseChange["mail"],
  isRefusal = false
): LeaseChange {
  const { known, word, toldLostBy, isRefused } = lease;
  if (!isWanted(lease))
    return change(lease, mail, word.kind === "away" ? renamed(lease) : undefined);
  if (isRefused) {
    return change(lease, mail, word.isAnswered ? once(lease, { kind: "not-allowed" }) : undefined);
  }
  if (known.kind === "ours") return change(lease, mail, heldNow(lease));
  if (known.kind === "other") {
    const isTold = word.isAnswered || toldLostBy !== undefined || isRefusal || hasHeardHeld(lease);
    if (!isTold) return change(lease, mail, renamed(lease));
    return known.session === lease.me.session
      ? pending(lease, now, random, mail)
      : lost(lease, known.session, mail);
  }
  if (toldLostBy === undefined) {
    return change(word.isAnswered ? claimSoon(lease, now, random) : lease, mail);
  }
  const isKnown = known.kind === "nobody" && word.isAnswered;
  return isKnown || now >= toldLostBy ? lost(lease, undefined, mail) : change(lease, mail);
}

function heldNow(lease: Lease): HoldNotice | undefined {
  const { word, releases, tried, said } = lease;
  if (releases.length > 0) return undefined;
  const isDue = hasHeardHeld(lease)
    ? word.isAnswered && !word.isTold && said?.word !== word.number
    : word.isAnswered || tried?.epoch !== epochOf(lease);
  return isDue ? { kind: "held" } : undefined;
}

function change(lease: Lease, mail: LeaseChange["mail"], notice?: HoldNotice): LeaseChange {
  const said = notice === undefined ? lease.said : { notice, word: lease.word.number };
  return {
    lease: { ...lease, said },
    tell: notice === undefined ? [] : [notice],
    ...(mail && { mail }),
  };
}

function once({ said, word }: Lease, notice: HoldNotice): HoldNotice | undefined {
  const isSame =
    said?.notice.kind === notice.kind && (said.word === word.number || !word.isAnswered);
  return isSame ? undefined : notice;
}

function renamed({ known, said }: Lease): HoldNotice | undefined {
  if (known.kind !== "other" || said?.notice.kind !== "lost") return undefined;
  const { holder } = said.notice;
  const isNews = holder !== undefined && known.session !== undefined && known.session !== holder;
  return isNews ? { kind: "lost", holder: known.session } : undefined;
}

function lost(lease: Lease, holder: string | undefined, mail: LeaseChange["mail"]): LeaseChange {
  const { word } = lease;
  const notice: HoldNotice = { kind: "lost", ...(holder === undefined ? {} : { holder }) };
  const next: Lease = { ...lease, toldLostBy: undefined, claim: undefined };
  const changed = change(next, mail, once(lease, notice) ?? renamed(lease));
  if (!word.isAnswered) return changed;
  return { ...changed, lease: { ...changed.lease, word: { ...word, kind: "away" } } };
}

function pending(
  lease: Lease,
  now: number,
  random: () => number,
  mail: LeaseChange["mail"]
): LeaseChange {
  const next: Lease = { ...lease, toldLostBy: undefined };
  const notice = once(lease, { kind: "pending" });
  if (lease.claim !== undefined || !lease.word.isAnswered) return change(next, mail, notice);
  const pendings = (hasHeard(lease, "pending") ? lease.pendings : 0) + 1;
  const at = now + claimPause(pendings, random);
  const claim = { at, after: lease.lastCall, isAfterLoss: false };
  return change({ ...next, pendings, claim }, mail, notice);
}

function claimSoon(lease: Lease, now: number, random: () => number): Lease {
  const { claim } = lease;
  if (claim?.isAfterLoss) return lease;
  if (claim !== undefined && lease.claims.some(({ call }) => call > claim.after)) return lease;
  const isQuiet = now - lease.streak.at >= QUIET_MS;
  const streak = isQuiet ? { ...lease.streak, length: 0 } : lease.streak;
  const at = claim?.at ?? now + (streak.length === 0 ? 0 : claimPause(streak.length, random));
  const due = { at, after: lease.lastCall, isAfterLoss: true };
  return { ...lease, streak, claim: due };
}

export function awaited(lease: Lease, due: ReadonlySet<LeaseVerb>, now: number): Lease {
  const waitOf = (verb: LeaseVerb) => {
    const until = lease.rests[verb];
    if (!due.has(verb)) return undefined;
    const rest = until > now ? { since: now, missingSince: until, tries: 0, until } : undefined;
    return lease.waits[verb] ?? rest;
  };
  const waits = { claim: waitOf("claim"), read: waitOf("read"), release: waitOf("release") };
  return { ...lease, waits };
}
