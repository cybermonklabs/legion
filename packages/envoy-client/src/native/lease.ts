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
  NO_STREAK,
  pause,
  REPEAT_FIRST_MS,
  recall,
  type Streak,
  saidNothing,
  startAgain,
  streakAt,
  streakPause,
  type Wait,
} from "./wait";

const CLAIM_CAN_ARRIVE_MS = 12 * 60_000;
const SLOW_LOOK_MS = 5 * 60_000;
const HOLDER_BY_MS = 5_000;
const PLACE_MS = REPEAT_FIRST_MS;
const HOLDS_OPEN_MS = 5_000;
const NEVER = Number.NEGATIVE_INFINITY;

export const TAKEN_MARGIN_MS = 5_000;
export const END_MARGIN_MS = 10_000;

export type Definite<T> = Exclude<T, RoleCallUnavailable>;

type ReadPutOff = Extract<RoleLeaseRead, { readonly result: "unavailable" }>;

export type RoleHolder = Definite<RoleLeaseRead> | Required<ReadPutOff> | "not-known";

export type LeaseCall =
  | {
      readonly verb: "claim";
      readonly mode: RoleClaimMode;
      readonly seen?: bigint;
      readonly previous?: string;
    }
  | { readonly verb: "read"; readonly isSlowLook?: true }
  | { readonly verb: "release"; readonly epoch: bigint; readonly mode: RoleReleaseMode };

export type LeaseVerb = LeaseCall["verb"];

const READ: LeaseCall = { verb: "read" };
const SLOW_LOOK: LeaseCall = { verb: "read", isSlowLook: true };

interface Word {
  readonly number: number;
  readonly after: number;
  readonly wishedSince: number;
  readonly kind: "want" | "take" | "let-go" | "away";
  readonly seen: bigint | undefined;
  readonly isAnswered: boolean;
  readonly isLeftToKnown: boolean;
  readonly wasGranted: boolean;
  readonly isTold: boolean;
  readonly isByForce: boolean;
  readonly isForced: boolean;
  readonly free: Free | undefined;
}

interface Free {
  readonly by: number;
  readonly epoch: bigint | undefined;
}

type Known =
  | { readonly kind: "ours"; readonly epoch: bigint }
  | {
      readonly kind: "other";
      readonly session: string | undefined;
      readonly keeps: boolean;
      readonly isGivingBack: boolean;
    }
  | { readonly kind: "nobody" | "unknown" };

interface Knowledge {
  readonly known: Known;
  readonly newest: bigint;
  readonly named: bigint;
}

interface Sent {
  readonly call: number;
  readonly then: Knowledge;
}

export interface SentClaim extends Sent {
  readonly at: number;
  readonly mode: RoleClaimMode;
  readonly isOpen: boolean;
  readonly isSettled: boolean;
  readonly isOld?: true;
  readonly putOffBy?: number;
}

interface SentRead {
  readonly call: number;
  readonly at: number;
}

interface OpenRead extends SentRead, Sent {
  readonly couldWin: readonly number[];
  readonly isSlowLook: boolean;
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

interface Answer {
  readonly known: Known;
  readonly epoch?: bigint;
  readonly isClaim: boolean;
}

interface Holding {
  readonly says: "holder";
  readonly known: Known;
  readonly epoch: bigint;
  readonly by: number;
}

type Source = "look" | "claim of the wish" | "older claim";

interface LeftOver {
  readonly epoch: bigint;
  readonly after: number;
  readonly isLate: boolean;
}

type Judgement =
  | Holding
  | { readonly says: "left-over"; readonly epoch: bigint; readonly isLate: boolean }
  | { readonly says: "superseded" | "claim-again" | "in-doubt" | "nothing" };

type Reason = "loss" | "refusal" | "beat" | "question";

interface DueClaim {
  readonly at: number;
  readonly after: number;
  readonly isAfterLoss: boolean;
  readonly isCounted?: boolean | undefined;
}

interface Said {
  readonly notice: HoldNotice;
  readonly word: number;
}

export interface Lease extends Knowledge {
  readonly me: { readonly session: string; readonly process: string };
  readonly word: Word;
  readonly letGoBy: RoleReleaseMode;
  readonly isRefused: boolean;
  readonly isRefusedSince: boolean;
  readonly isUnproved: boolean;
  readonly previous: string | undefined;
  readonly wasHeld: boolean;
  readonly toldBy: number;
  readonly refusedBy: number;
  readonly askedInVain: Knowledge | undefined;
  readonly leftOver: LeftOver | undefined;
  readonly claims: readonly SentClaim[];
  readonly lastClaim: number;
  readonly finds: readonly Find[];
  readonly reads: readonly OpenRead[];
  readonly releases: readonly SentRelease[];
  readonly overtaken: SentRelease | undefined;
  readonly tried: { readonly epoch: bigint; readonly call: number } | undefined;
  readonly lastCall: number;
  readonly cutAfter: number;
  readonly lastRead: SentRead;
  readonly looked: SentRead;
  readonly shown: SentRead;
  readonly looks: Readonly<Partial<Record<Reason, number | undefined>>>;
  readonly slowLookAfter: number | undefined;
  readonly superseded: { readonly after: number; readonly until: number } | undefined;
  readonly toldLostBy: number | undefined;
  readonly isLossUntold: boolean;
  readonly stillSince: number | undefined;
  readonly claim: DueClaim | undefined;
  readonly streak: Streak;
  readonly pendings: Streak;
  readonly claimedAt: number;
  readonly rightsAt: number;
  readonly rests: Readonly<Record<LeaseVerb, number>>;
  readonly waits: Readonly<Partial<Record<LeaseVerb, Wait | undefined>>>;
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
      after: 0,
      wishedSince: 0,
      kind: "away",
      seen: undefined,
      isAnswered: true,
      isLeftToKnown: false,
      wasGranted: false,
      isTold: true,
      isByForce: false,
      isForced: false,
      free: undefined,
    },
    letGoBy: "release",
    isRefused: false,
    isRefusedSince: false,
    isUnproved: false,
    previous: undefined,
    wasHeld: false,
    known: { kind: "nobody" },
    newest: 0n,
    named: 0n,
    toldBy: 0,
    refusedBy: 0,
    askedInVain: undefined,
    leftOver: undefined,
    claims: [],
    lastClaim: 0,
    finds: [],
    reads: [],
    releases: [],
    overtaken: undefined,
    tried: undefined,
    lastCall: 0,
    cutAfter: 0,
    lastRead: { call: 0, at: NEVER },
    looked: { call: 0, at: NEVER },
    shown: { call: 0, at: NEVER },
    looks: {},
    slowLookAfter: undefined,
    superseded: undefined,
    toldLostBy: undefined,
    isLossUntold: false,
    stillSince: undefined,
    claim: undefined,
    streak: NO_STREAK,
    pendings: NO_STREAK,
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

export function epochOf({ known }: Pick<Lease, "known">): bigint | undefined {
  return known.kind === "ours" ? known.epoch : undefined;
}

export function epochInUse(lease: Lease): bigint | undefined {
  return lease.isRefused ? undefined : epochOf(lease);
}

export function isClaimPaused(lease: Lease, now: number): boolean {
  const { rests } = lease;
  return rests.claim > now || (isReleasing(lease) && rests.release > now);
}

export function isLeaving(lease: Lease): boolean {
  if (epochInUse(lease) === undefined) return false;
  return !isWanted(lease) || isReleasing(lease);
}

export function isReleasing(lease: Lease): boolean {
  const { releases, leftOver } = lease;
  const own = epochOf(lease);
  const isRepeated = (epoch: bigint) =>
    epoch === own || (epoch === leftOver?.epoch && !leftOver.isLate);
  return releases.some(({ epoch }) => isRepeated(epoch));
}

function isHeldBack({ leftOver }: Lease): boolean {
  return leftOver !== undefined && !leftOver.isLate;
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
  claims: readonly Pick<SentClaim, "at" | "isSettled" | "putOffBy">[],
  answered: SentRead,
  marginMs: number
): boolean {
  return claims.some((claim) => !claim.isSettled && isYounger(claim, answered, marginMs));
}

function isYounger(
  { at, putOffBy }: Pick<SentClaim, "at" | "putOffBy">,
  answered: SentRead,
  marginMs: number
): boolean {
  return answered.at < at + marginMs && answered.call <= (putOffBy ?? answered.call);
}

export function isGivenBack(lease: Lease): boolean {
  const isKnown = epochOf(lease) !== undefined || lease.leftOver !== undefined;
  const margin = lease.endedAfter === undefined ? TAKEN_MARGIN_MS : END_MARGIN_MS;
  return !isKnown && !canStillWin(lease.claims, lease.looked, margin);
}

export function canStillHold(lease: Lease): boolean {
  if (lease.known.kind === "unknown" || !isGivenBack(lease)) return true;
  return lease.endedAfter === undefined && isWanted(lease) && !isBarred(lease);
}

export function openCalls(lease: Lease): readonly number[] {
  const { claims, reads, cutAfter } = lease;
  const answerable = claims.filter(({ isOld }) => !isOld);
  return [...answerable, ...reads, ...releasesOut(lease)]
    .map(({ call }) => call)
    .filter((n) => n > cutAfter);
}

export function verbOf(lease: Lease, call: number): LeaseVerb | undefined {
  if (call <= lease.cutAfter) return undefined;
  const isIt = (sent: { readonly call: number }) => sent.call === call;
  if (lease.claims.some((claim) => !claim.isOld && isIt(claim))) return "claim";
  if (lease.reads.some(isIt)) return "read";
  return releasesOut(lease).some(isIt) ? "release" : undefined;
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
    toldLostBy: undefined,
    isLossUntold: false,
  };
}

export function asked(lease: Lease, after: number, now: number): Lease {
  const { read } = lease.waits;
  const waits = { ...lease.waits, read: read && { ...read, until: Math.min(read.until, now) } };
  return { ...lease, looks: { ...lease.looks, question: after }, waits };
}

export function unasked(lease: Lease): Lease {
  return { ...lease, looks: { ...lease.looks, question: undefined } };
}

function spoken(lease: Lease, kind: Word["kind"], now: number, seen?: bigint): Lease {
  const { claim, read } = lease.waits;
  const number = lease.word.number + 1;
  const wishedSince = isWanted(lease) ? lease.word.wishedSince : number;
  const isLeaving =
    lease.isRefused || (lease.tried !== undefined && lease.tried.epoch === epochOf(lease));
  const word: Word = {
    number,
    after: lease.lastCall,
    wishedSince,
    kind,
    seen,
    isAnswered: kind === "let-go",
    isLeftToKnown: false,
    wasGranted: false,
    isTold: false,
    isByForce: kind === "take" && seen === undefined,
    isForced: false,
    free: undefined,
  };
  const next: Lease = {
    ...lease,
    letGoBy: isLeaving ? lease.letGoBy : "release",
    word,
    stillSince: undefined,
    claim: undefined,
    pendings: isWanted(lease) ? lease.pendings : NO_STREAK,
    waits: { ...lease.waits, claim: claim && recall(claim, now) },
  };
  if (!isBlind(next)) return next;
  return { ...next, waits: { ...next.waits, read: read && recall(read, now) } };
}

export function closing(lease: Lease, now: number): Lease {
  const { release } = lease.waits;
  const waits = { ...lease.waits, release: release && hurried(release, now) };
  return { ...lease, waits, claim: undefined, endedAfter: lease.endedAfter ?? lease.lastCall };
}

export function nextCall(lease: Lease, now: number, beside: Beside): NextCall {
  const dues = duesOf(lease, now, beside);
  const waiting = dues.filter(({ at, call }) => at <= now && !isSlowLook(call));
  const due = new Set(waiting.map(({ call }) => call.verb));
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

function isSlowLook(call: LeaseCall): boolean {
  return call.verb === "read" && call.isSlowLook === true;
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

function releasesOut({ releases, overtaken }: Lease): readonly SentRelease[] {
  return overtaken === undefined ? releases : [...releases, overtaken];
}

function placeUntil(lease: Lease): number {
  const { claims, reads, cutAfter } = lease;
  const open = [...claims.filter(({ isOpen }) => isOpen), ...reads, ...releasesOut(lease)];
  return Math.max(0, ...open.map(({ call, at }) => (call > cutAfter ? at + PLACE_MS : 0)));
}

function duesOf(lease: Lease, now: number, beside: Beside): readonly Due[] {
  const running = () => readDue(lease, now) ?? slowLook(lease, now);
  const read = lease.endedAfter === undefined ? running() : endRead(lease, now, beside);
  const release = releaseDue(lease, now, beside);
  const claim = claimDue(lease, now);
  const { loss, refusal, question } = lease.looks;
  const isMereLook = (loss ?? refusal ?? question) === undefined;
  const isRepeat = (lease.waits.read?.tries ?? 0) > 0;
  const { word, lastRead } = lease;
  const isNext = word.isForced && isJustAnswered(lease, lastRead.call);
  const isFirst = word.kind === "take" && !(question !== undefined && hasClaimOfWord(lease));
  const isWished = !word.isAnswered && (isMereLook || isFirst || isNext);
  const order = isWished || isRepeat ? [release, claim, read] : [release, read, claim];
  return order.filter((due) => due !== undefined);
}

function releaseDue(lease: Lease, now: number, beside: Beside): Due | undefined {
  const { isRefused, tried, endedAfter, cutAfter } = lease;
  const own = epochOf(lease);
  const isFirst = isHeldBack(lease) || isStaying(lease) || own === undefined;
  const leftOver = isFirst ? lease.leftOver : undefined;
  const epoch = leftOver?.epoch ?? own;
  if (epoch === undefined) return undefined;
  const isAgain = tried?.epoch === epoch && (tried.call > cutAfter || !beside.isOwing);
  const isEnding = endedAfter !== undefined;
  const isTime = isAgain || now >= beside.lateAt || beside.isClear;
  const isDue = leftOver !== undefined || (isLeaving(lease) && isTime);
  const goes = isRefused || (isDue && !(isWanted(lease) && isEnding));
  if (!goes) return undefined;
  return { call: { verb: "release", epoch, mode: modeOf(lease) }, at: now, passes: isEnding };
}

function modeOf({ word, letGoBy, isRefusedSince }: Lease): RoleReleaseMode {
  return isRefusedSince || word.kind === "away" ? "release" : letGoBy;
}

function claimDue(lease: Lease, now: number): Due | undefined {
  const { word, claim, previous, wasHeld } = lease;
  if (!mayClaim(lease) || (word.isAnswered && claim === undefined)) return undefined;
  const last = previous === undefined || wasHeld ? {} : { previous };
  const at = claim?.at ?? now;
  const isOwn = word.seen !== undefined && word.seen === epochOf(lease);
  if (word.isAnswered || word.kind === "want" || isOwn) {
    return { call: { verb: "claim", mode: "soft", ...last }, at };
  }
  if (word.seen !== undefined) {
    return { call: { verb: "claim", mode: "hard", seen: word.seen, ...last }, at };
  }
  const { free } = word;
  if (free === undefined || !isJustAnswered(lease, free.by)) return undefined;
  const seen = free.epoch === undefined ? {} : { seen: free.epoch };
  return { call: { verb: "claim", mode: "hard", ...seen, ...last }, at };
}

function isJustAnswered({ lastCall, cutAfter }: Lease, call: number): boolean {
  return call === lastCall && call > cutAfter;
}

function mayClaim(lease: Lease): boolean {
  const { word, isRefused, endedAfter } = lease;
  if (!isWanted(lease) || word.isLeftToKnown || endedAfter !== undefined) return false;
  if (isReleasing(lease) || isHeldBack(lease)) return false;
  return !isRefused || (!word.isAnswered && epochOf(lease) === undefined);
}

function claimsAt(lease: Lease, now: number): number {
  return goesAt(lease, { call: { verb: "claim", mode: "hard" }, at: lease.claim?.at ?? now });
}

function claimsNow(lease: Lease, now: number): boolean {
  return mayClaim(lease) && claimsAt(lease, now) <= now;
}

function isBarred({ isRefused, word }: Lease): boolean {
  return isRefused && word.isAnswered;
}

function isBlind({ word }: Lease): boolean {
  return word.kind === "take" && word.seen === undefined && !word.isAnswered;
}

function readDue(lease: Lease, now: number): Due | undefined {
  const { word, superseded, lastRead, looks, claims, reads, looked } = lease;
  if (Object.values(looks).some((after) => after !== undefined)) {
    const isFirst = superseded !== undefined && lastRead.call <= superseded.after;
    const passes = isFirst && now < superseded.until;
    return { call: READ, at: now, passes };
  }
  const holding = word.isLeftToKnown ? heldOpenBy(lease) : undefined;
  if (holding !== undefined) return { call: READ, at: holding.at + HOLDS_OPEN_MS };
  if (isBlind(lease) && mayClaim(lease)) {
    const isAnswered = lastRead.call > word.after && reads.length === 0;
    return { call: READ, at: isAnswered ? claimsAt(lease, now) : now };
  }
  if (word.kind !== "let-go" || epochOf(lease) !== undefined) return undefined;
  const last = claims.filter((claim) => canStillWin([claim], looked, TAKEN_MARGIN_MS)).at(-1);
  if (last === undefined) return undefined;
  const isAsked = lastRead.call > Math.max(last.call, last.putOffBy ?? 0);
  return { call: READ, at: isAsked ? last.at + TAKEN_MARGIN_MS : now };
}

function slowLook(lease: Lease, now: number): Due | undefined {
  const { slowLookAfter, lastRead } = lease;
  const isOwed = slowLookAfter !== undefined && lastRead.call <= slowLookAfter;
  if (!isOwed || !isSlowLookDue(lease, now)) return undefined;
  return { call: SLOW_LOOK, at: now };
}

function isSlowLookDue(lease: Lease, now: number): boolean {
  const { lastClaim, claimedAt, looked, rests } = lease;
  const isGivenUp = lastClaim > 0 && (!isWanted(lease) || isBarred(lease));
  const isQuiet = claimedAt === NEVER && now - looked.at >= SLOW_LOOK_MS;
  return isGivenUp && isQuiet && rests.read <= now;
}

function endRead(lease: Lease, now: number, beside: Beside): Due | undefined {
  const { endedAfter = 0, known, lastRead, cutAfter, claims, looked } = lease;
  const isOpen = beside.isOwing || !isWanted(lease);
  const isUnsure = known.kind === "unknown" || canStillWin(claims, looked, END_MARGIN_MS);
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
  const { claim, known, newest, named } = lease;
  const then: Knowledge = { known, newest, named };
  switch (verb) {
    case "read": {
      const read = { call: number, at: now };
      const open = { ...read, then, couldWin: couldWin(lease), isSlowLook: isSlowLook(call) };
      return {
        ...next,
        reads: lease.endedAfter === undefined ? [open] : [...lease.reads, open],
        lastRead: read,
        askedInVain: undefined,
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
        .filter((claim) => !isYoung(claim) && canStillWin([claim], lease.looked, END_MARGIN_MS))
        .at(-1);
      const claims = lease.claims.filter(isYoung);
      const isKept = (one: number) => claims.some(({ call }) => call === one);
      const finds = lease.finds.filter(({ by }) => by.every(isKept));
      if (old !== undefined) claims.unshift({ ...old, isOpen: false, isOld: true });
      return {
        ...next,
        claims: [
          ...claims,
          { call: number, at: now, mode: call.mode, then, isOpen: true, isSettled: false },
        ],
        lastClaim: number,
        finds,
        claim: claim && {
          ...claim,
          isAfterLoss: false,
          isCounted: claim.isAfterLoss || claim.isCounted,
        },
        streak: streakWith(lease, now),
        claimedAt: now,
      };
    }
  }
}

function streakWith({ claim, streak }: Lease, now: number): Streak {
  if (claim?.isAfterLoss) return { length: streak.length + 1, at: now };
  return claim?.isCounted ? { ...streak, at: now } : streak;
}

function rested(lease: Lease, call: number, ms: number, now: number, random: () => number): Lease {
  const verb = verbOf(lease, call);
  if (verb === undefined) return lease;
  const others = <T extends { readonly call: number }>(sent: readonly T[]) =>
    sent.filter((one) => one.call !== call);
  const wait = pause(ms, now, random, lease.waits[verb]);
  return {
    ...lease,
    claims: lease.claims.map((one) =>
      one.call === call ? { ...one, isOpen: false, putOffBy: lease.lastCall } : one
    ),
    reads: others(lease.reads),
    releases: others(lease.releases),
    overtaken: lease.overtaken?.call === call ? undefined : lease.overtaken,
    rests: { ...lease.rests, [verb]: Math.max(lease.rests[verb], wait.until) },
    waits: { ...lease.waits, [verb]: wait },
  };
}

export function putOff(
  before: Lease,
  call: number,
  { retry_after_ms, holder_epoch: epoch }: ReadPutOff,
  now: number,
  random: () => number
): Lease {
  const read = before.reads.find((one) => one.call === call);
  const next = rested(before, call, retry_after_ms, now, random);
  if (read === undefined || epoch === undefined) return next;
  const { question } = next.looks;
  const isReplied = question !== undefined && call > question;
  const lease = isReplied ? { ...next, looks: { ...next.looks, question: undefined } } : next;
  const { word } = lease;
  const isOfWish = !word.isAnswered && call > word.after;
  const isOlder = epoch < lease.newest;
  if (!isOfWish || (isOlder && !isBackAt(lease, read, epoch))) return lease;
  const wish = { ...lease, word: { ...word, isByForce: false, isForced: false } };
  if (word.isLeftToKnown || !isBlind(lease)) return wish;
  const own = epochOf(lease);
  if (hasClaimOfWord(lease) || epoch === own || (isOlder && own !== undefined)) return softly(wish);
  return { ...wish, word: { ...wish.word, seen: epoch } };
}

function answered(lease: Lease, call: number, verb: LeaseVerb): Lease {
  const isNewest = lease.waits[verb]?.call === call;
  return isNewest ? { ...lease, waits: { ...lease.waits, [verb]: undefined } } : lease;
}

function hears(lease: Lease, call: number, epoch = lease.newest): Lease {
  const { newest, toldBy } = lease;
  return {
    ...lease,
    newest: epoch < newest ? newest : epoch,
    named: epoch,
    toldBy: Math.max(toldBy, call),
  };
}

function isOver({ known, newest }: Knowledge, epoch: bigint): boolean {
  return epoch <= newest && !(known.kind === "ours" && known.epoch === epoch);
}

function isBackAt(lease: Lease, { call, then }: Sent, epoch: bigint): boolean {
  const { newest, toldBy, refusedBy } = lease;
  return epoch < newest && then.newest === newest && call > Math.max(toldBy, refusedBy);
}

function judged(lease: Lease, { call, then }: Sent, answer: Answer): Judgement {
  const { newest, named, toldBy, lastClaim, lastCall } = lease;
  const { known, epoch = then.newest, isClaim } = answer;
  const own = epochOf(lease);
  const isRefusal = isClaim && known.kind !== "ours";
  if (isRefusal && call < lastClaim) {
    const endsHold = known.kind === "other" && own !== undefined && own === epochOf(then);
    return { says: endsHold ? "superseded" : "nothing" };
  }
  if (known.kind === "unknown") return { says: "claim-again" };
  const isSameHolder = isSame(then.known, known);
  const hasLetGo = lease.known.kind === "nobody" && named === then.named;
  if (isRefusal && isSameHolder && hasLetGo) return { says: "nothing" };
  const isOlder = !isClaim && isBackAt(lease, { call, then }, epoch);
  if (isOlder && own !== undefined) return { says: "in-doubt" };
  if (known.kind === "ours") {
    if (!isOver(lease, epoch)) return { says: "holder", known, epoch, by: call };
    const isLeftOver = isOver(then, epoch) && (isClaim || own === undefined);
    const isLate = own !== undefined && own > then.newest;
    return isLeftOver ? { says: "left-over", epoch, isLate } : { says: "nothing" };
  }
  const isNewcomer = isRefusal && epoch === newest && (named < newest || !isSameHolder);
  const isLater = isOlder || epoch > newest || (epoch === newest && call > toldBy);
  if (!isNewcomer && !isLater) {
    const isAgreed = isSame(known, lease.known) && isKept(lease, lease.known);
    const isOver = isAgreed && isKept(lease, known);
    return { says: isRefusal && !isOver ? "claim-again" : "nothing" };
  }
  return { says: "holder", known, epoch, by: isNewcomer ? lastCall : call };
}

function isKept({ me }: Lease, known: Known): boolean {
  return known.kind === "other" && known.session !== me.session && known.keeps;
}

function isOfSession(known: Known, session: string): boolean {
  return known.kind === "other" && known.session === session;
}

function saidBy(
  lease: Lease,
  answer: Exclude<
    Definite<RoleClaimAnswer> | Definite<RoleLeaseRead>,
    { readonly result: "not_allowed" } | { readonly reason: "not_allowed" }
  >,
  mode?: RoleClaimMode
): Answer {
  const { me } = lease;
  switch (answer.result) {
    case "held": {
      const { holder_epoch: epoch } = answer;
      return { known: { kind: "ours", epoch }, epoch, isClaim: true };
    }
    case "refused": {
      const { holder } = answer;
      const known: Known = isHeldBy(me, holder)
        ? { kind: "unknown" }
        : otherHolder(lease, holder, mode);
      return { known, isClaim: true };
    }
    case "no_lease":
      return { known: { kind: "nobody" }, isClaim: false };
    case "lease": {
      const { holder, holder_epoch: epoch } = answer;
      const isOurs = isHeldBy(me, holder);
      if (holder === null || (isOurs && holder.handed_back)) {
        return { known: { kind: "nobody" }, epoch, isClaim: false };
      }
      const known: Known = isOurs ? { kind: "ours", epoch } : otherHolder(lease, holder);
      return { known, epoch, isClaim: false };
    }
  }
}

function applied(
  lease: Lease,
  call: number,
  judgement: Judgement,
  now: number,
  random: () => number,
  source: Source
): LeaseChange {
  switch (judgement.says) {
    case "holder":
      return heldBy(lease, judgement, now, random, source);
    case "superseded":
      return superseded(lease, call, now, random);
    case "left-over": {
      const { epoch, isLate } = judgement;
      const leftOver = { epoch, isLate, after: lease.lastCall };
      const isHeldOpen = source === "look" && lease.word.isLeftToKnown;
      const free: Lease = isHeldOpen ? heldByNobodyKnown(lease) : lease;
      const next: Lease = { ...free, leftOver, toldLostBy: undefined };
      return isLate ? concluded(next, now, random) : claimsLater(next, now, random);
    }
    case "claim-again": {
      const isHold = epochOf(lease) !== undefined && lease.word.isAnswered;
      if (isHold) return concluded(lease, now, random);
      return claimsLater(lease, now, random, hasHeard(lease, "pending") ? claimPending : claimAnew);
    }
    case "in-doubt":
      return concluded(doubted(lease, call, now, random), now, random);
    case "nothing":
      return concluded(lease, now, random);
  }
}

function heldByNobodyKnown(lease: Lease): Lease {
  const word: Word = { ...lease.word, isLeftToKnown: false, kind: "want" };
  return { ...lease, word, known: { kind: "unknown" } };
}

function doubted(lease: Lease, call: number, now: number, random: () => number): Lease {
  const { word, claims } = lease;
  const isForced = word.kind === "take" && !word.isAnswered;
  const isAsked = claims.some((one) => one.call > call) || isFirstOfWord(lease);
  if (isForced || isAsked || !isStaying(lease)) return lease;
  return claimAnew(lease, now, random);
}

function claimAnew(lease: Lease, now: number, random: () => number): Lease {
  const { claim, claims } = lease;
  const isOut = claims.some((one) => claim !== undefined && one.call > claim.after);
  return claimSoon(isOut ? { ...lease, claim: undefined } : lease, now, random);
}

function hasClaimOfWord({ word, claims }: Lease): boolean {
  return claims.some((claim) => claim.call > word.after);
}

function isFirstOfWord({ word, lastClaim }: Lease): boolean {
  return !word.isAnswered && lastClaim <= word.after;
}

function claimsLater(
  lease: Lease,
  now: number,
  random: () => number,
  claims = claimAnew
): LeaseChange {
  const isPaused = isWanted(lease) && !isFirstOfWord(lease);
  return concluded(isPaused ? claims(lease, now, random) : lease, now, random);
}

function heldBy(
  lease: Lease,
  { known, epoch, by }: Holding,
  now: number,
  random: () => number,
  source: Source
): LeaseChange {
  const { word, isRefused, rests } = lease;
  const own = epochOf(lease);
  const isOurs = known.kind === "ours";
  const ended = ends(lease, isOurs ? epoch - 1n : epoch, isOurs);
  const isLook = source === "look";
  const refusedBy = isLook || isOurs ? lease.refusedBy : lease.lastCall;
  const isWaiting = rests.claim > now;
  const stillSince = isAwaited(lease, known) ? now : lease.stillSince;
  const next: Lease = { ...hears(ended, by, epoch), known, refusedBy, stillSince };
  if (known.kind === "ours") return concluded({ ...next, toldLostBy: undefined }, now, random);
  if (known.kind === "other") {
    const isBeyond = word.seen === undefined || epoch > word.seen;
    const decides = isBlind(lease) || (isWaiting && isBeyond);
    const isOfWord = isLook && by > Math.max(word.after, refusedBy) && !word.isAnswered;
    const isLeftToKnown = word.isLeftToKnown || (isOfWord && decides);
    const isByForce = word.isByForce && (known.session === undefined || by <= word.after);
    const isForced = word.isForced && isByForce;
    const taken: Lease = { ...next, word: { ...word, isLeftToKnown, isByForce, isForced } };
    return concluded(taken, now, random, "drop", source);
  }
  const isTaken = own !== undefined && epoch > own;
  const hasShown = word.isAnswered || hasHeardHeld(lease);
  const isBetween = isTaken && isWanted(lease) && hasShown && !isRefused;
  const isLossUntold = isBetween || lease.isLossUntold;
  const isTold = isLossUntold && (word.isAnswered || isWaiting);
  const free = { ...next, isLossUntold, ...(isTold && { toldLostBy: now }) };
  return concluded(free, now, random, isTaken ? "lose" : undefined);
}

function heldOpenBy({ word, claims, shown }: Lease): SentClaim | undefined {
  if (word.wasGranted) return undefined;
  return claims.filter((one) => !one.isOld && isYounger(one, shown, HOLDS_OPEN_MS)).at(-1);
}

function isLeftToLook(lease: Lease): boolean {
  const { word, known, said } = lease;
  const hasHeardLost = said?.notice.kind === "lost" && said.word === word.number;
  const isSettled = word.isLeftToKnown && isKept(lease, known) && heldOpenBy(lease) === undefined;
  return isSettled && !hasHeardLost;
}

function later(one: SentRead, { call, at }: SentRead): SentRead {
  return call > one.call ? { call, at } : one;
}

function isAwaited({ said, me, word }: Lease, known: Known): boolean {
  if (said?.notice.kind !== "pending" || said.word !== word.number) return false;
  if (known.kind !== "other") return false;
  const { holder } = said.notice;
  if (holder === undefined) return known.session === me.session;
  return known.session === holder && known.isGivingBack;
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
    shown: later(before.shown, claim),
    claims: before.claims.filter((one) => one !== claim),
    rightsAt: claim.at - before.rightsAt >= CLAIM_CAN_ARRIVE_MS ? NEVER : before.rightsAt,
  };
  const settled = settledBy(without, findsAfter(before.finds, call, answer));
  if (answer.result === "refused" && answer.reason === "not_allowed") {
    return notAllowed(settled, call, now, random);
  }
  const isRefusal = answer.result === "refused";
  const said = saidBy(settled, answer, claim.mode);
  const judgement = judged(settled, claim, said);
  const source = call > before.word.after ? "claim of the wish" : "older claim";
  if (isRefusal && call < before.lastClaim) {
    const refusedBy = said.known.kind === "other" ? settled.lastCall : settled.refusedBy;
    return applied({ ...settled, refusedBy }, call, judgement, now, random, source);
  }
  const { claim: due, word, tried, looks } = settled;
  const isKnown = judgement.says === "holder";
  const isOfWish = !word.isAnswered && call > word.after;
  const hidden = isOfWish && word.isForced ? hiddenIn(judgement) : undefined;
  const isEnding = isKnown && hidden === undefined;
  const isLeftToKnown = isOfWish && (isEnding || judgement.says === "nothing");
  const isProved = isKnown && !isRefusal && tried !== undefined && call > tried.call;
  const isStillOut = judgement.says === "nothing" && call < before.lastClaim;
  const isAgain = isOfWish && isRefusal && judgement.says === "claim-again";
  const isOwnName = said.known.kind === "unknown";
  const isForcedAgain = isAgain && isOwnName && isBlind(settled) && word.free?.epoch === undefined;
  const lease: Lease = {
    ...settled,
    claim: due !== undefined && call > due.after && !isStillOut ? undefined : due,
    wasHeld: before.wasHeld || !isRefusal,
    isUnproved: false,
    word: {
      ...word,
      kind: isAgain ? "want" : word.kind,
      isForced: word.isForced || isForcedAgain,
      isLeftToKnown: word.isLeftToKnown || isLeftToKnown,
      wasGranted: word.wasGranted || (isOfWish && !isRefusal && judgement.says !== "left-over"),
    },
    looks: isKnown ? { ...looks, loss: undefined, beat: undefined } : looks,
    tried: isProved ? undefined : tried,
  };
  if (hidden === undefined) return applied(lease, call, judgement, now, random, source);
  const change = applied(lease, call, hidden, now, random, source);
  return { ...change, lease: byForce(change.lease, now) };
}

function hiddenIn(judgement: Judgement): Holding | undefined {
  if (judgement.says !== "holder" || judgement.known.kind !== "other") return undefined;
  const { known } = judgement;
  return known.session === undefined
    ? { ...judgement, known: { ...known, keeps: false } }
    : undefined;
}

function byForce(before: Lease, now: number): Lease {
  const lease: Lease = { ...before, claim: undefined };
  const free = claimsNow(lease, now) ? { by: lease.lastCall, epoch: undefined } : undefined;
  return { ...lease, word: { ...lease.word, kind: "take", isForced: false, free } };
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
  const namesUs = answer.result === "lease" && isHeldBy(before.me, answer.holder);
  const without: Lease = {
    ...answered(before, call, "read"),
    shown: later(before.shown, read),
    reads: before.reads.filter((one) => one !== read),
    looked: later(before.looked, read),
    looks: {
      loss: isDone(looks.loss),
      refusal: isDone(looks.refusal),
      beat: isDone(looks.beat),
      question: isDone(looks.question),
    },
    wasHeld: before.wasHeld || namesUs,
    claimedAt: read.at - claimedAt >= CLAIM_CAN_ARRIVE_MS ? NEVER : claimedAt,
  };
  if (read.isSlowLook && !namesUs) return { lease: without, tell: [] };
  if (answer.result === "not_allowed") return refused(without, read, now, random);
  const said = saidBy(without, answer);
  const isOwn = answer.result === "lease" && answer.holder?.session === before.me.session;
  const isUnproved = without.isUnproved && isOwn;
  const lease = { ...withoutOldRelease(without, call, said), isUnproved };
  const judgement = judged(lease, read, said);
  if (said.known.kind === "nobody" && judgement.says === "nothing" && isLeftToLook(lease)) {
    return claimsLater(forcedAgain(heldByNobodyKnown(lease), said), now, random);
  }
  const found = foundBy(lease, read, judgement, now);
  const change = applied(found, call, judgement, now, random, "look");
  const { word } = change.lease;
  if (word.isLeftToKnown || call <= word.after) return change;
  if (!isBlind(change.lease)) return { ...change, lease: forcedAgain(change.lease, said) };
  const isInDoubt = judgement.says === "in-doubt";
  const { read: wait } = before.waits;
  return { ...change, lease: looked(change.lease, said, read, now, random, isInDoubt, wait) };
}

function forcedAgain(lease: Lease, { known, epoch }: Answer): Lease {
  const { word } = lease;
  if (known.kind !== "nobody" || word.isAnswered) return lease;
  if (epoch !== undefined) return word.isForced ? softly(lease) : lease;
  return word.isByForce && lease.known.kind !== "other" ? softly(lease, true) : lease;
}

function withoutOldRelease(lease: Lease, call: number, { known, epoch }: Answer): Lease {
  const { leftOver } = lease;
  if (leftOver === undefined || call <= leftOver.after) return lease;
  const isStillOurs = known.kind === "ours" && epoch === leftOver.epoch;
  return isStillOurs ? lease : releaseOver(lease, leftOver.epoch);
}

function foundBy(lease: Lease, read: OpenRead, judgement: Judgement, now: number): Lease {
  if (judgement.says !== "holder" || judgement.known.kind !== "ours") return lease;
  const { epoch } = judgement;
  const { word, claims, lastCall, lastClaim } = lease;
  const isOfWish = isWanted(lease) && !word.isAnswered && read.call > word.after;
  const isFound = isOfWish && !releasesOut(lease).some((release) => release.epoch === epoch);
  const isNew = epoch !== epochOf(lease);
  if (!isNew && !isFound) return lease;
  const isClaimed = isWanted(lease) && !lease.isRefused;
  const isPaused = !isNew && lease.claim?.isAfterLoss;
  const follows = isPaused ? lease.claim : { at: now, after: lastCall, isAfterLoss: false };
  const claim = isClaimed ? follows : undefined;
  const isLeftToKnown = word.isLeftToKnown || isFound;
  const named: Lease = { ...lease, word: { ...word, isLeftToKnown }, claim };
  if (!isNew) return named;
  const isOut = (one: number) => claims.some(({ call }) => call === one);
  const by = lastClaim > read.call ? [] : read.couldWin.filter(isOut);
  return settledBy(named, [...lease.finds, { epoch, by }]);
}

function looked(
  lease: Lease,
  { known, epoch }: Answer,
  { call, then }: Sent,
  now: number,
  random: () => number,
  isInDoubt: boolean,
  wait?: Wait
): Lease {
  const { word, waits } = lease;
  if (known.kind === "nobody" && (epoch !== undefined || lease.known.kind === "nobody")) {
    const isForced = epoch === undefined;
    if (isForced && !isFirstOfWord(lease)) return claimAnew(softly(lease, isForced), now, random);
    if (hasClaimOfWord(lease)) return softly(lease);
    if (!claimsNow(lease, now)) return lease;
    return isForced
      ? softly(lease, isForced)
      : { ...lease, word: { ...word, free: { by: call, epoch } } };
  }
  if (isInDoubt) return softly(lease);
  if (wait?.call !== call) return lease;
  return { ...lease, askedInVain: then, waits: { ...waits, read: saidNothing(wait, now) } };
}

function softly(lease: Lease, isForced = false): Lease {
  return { ...lease, word: { ...lease.word, kind: "want", isForced } };
}

function hasLearned({ known, newest }: Lease, then: Knowledge): boolean {
  const isOver = then.known.kind === "ours" && epochOf({ known }) !== then.known.epoch;
  return isOver || newest > then.newest || (known.kind === "other" && !isSame(then.known, known));
}

function couldWin({ claims, looked }: Lease): readonly number[] {
  const out = claims.filter((claim) => canStillWin([claim], looked, END_MARGIN_MS));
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

function isHeldBy(
  me: Lease["me"],
  holder: RoleLeaseHolder | null | undefined
): holder is RoleLeaseHolder {
  return holder?.session === me.session && holder.client_instance_id === me.process;
}

function otherHolder(
  { me, previous, wasHeld }: Lease,
  holder: RoleLeaseHolder | null | undefined,
  mode?: RoleClaimMode
): Known {
  const session = holder?.session;
  const isLive = holder?.holder_state === "live";
  const isHandedBack = holder?.handed_back === true;
  const isGivingBack = isLive && isHandedBack;
  const isLast = !wasHeld && session === previous && holder?.client_instance_id === me.process;
  const keeps = mode === "soft" ? !isGivingBack : isLive && !isHandedBack && !isLast;
  return { kind: "other", session, keeps, isGivingBack };
}

function isSame(one: Known, other: Known): boolean {
  return one.kind === "other" && other.kind === "other" && one.session === other.session;
}

function ends(lease: Lease, epoch: bigint, isGone: boolean): Lease {
  const { tried, releases, waits } = lease;
  const leftOver = isGone ? undefined : lease.leftOver;
  const isOpen = (one: bigint) => one > epoch || one === leftOver?.epoch;
  const next: Lease = {
    ...lease,
    releases: releases.filter((one) => isOpen(one.epoch)),
    overtaken: releases.filter((one) => !isOpen(one.epoch)).at(-1) ?? lease.overtaken,
    leftOver,
  };
  if (tried === undefined || isOpen(tried.epoch)) return next;
  return { ...next, tried: undefined, waits: { ...waits, release: undefined } };
}

function releaseOver(lease: Lease, epoch: bigint): Lease {
  return { ...ends(lease, epoch, true), overtaken: undefined };
}

export function released(
  lease: Lease,
  call: number,
  answer: Definite<RoleEndAnswer>,
  now: number,
  random: () => number
): LeaseChange {
  const release = lease.releases.find((one) => one.call === call);
  if (release === undefined) {
    const isOfOvertaken = call === lease.overtaken?.call;
    return concluded(isOfOvertaken ? { ...lease, overtaken: undefined } : lease, now, random);
  }
  const own = epochOf(lease);
  const isDone = answer.result === "done";
  const heard = answered(lease, call, "release");
  const left: Lease = { ...heard, releases: heard.releases.filter((one) => one !== release) };
  const { leftOver } = lease;
  if (leftOver?.epoch === release.epoch && call <= leftOver.after) {
    return concluded(left, now, random);
  }
  const free = hears(releaseOver(left, release.epoch), call);
  if (own !== release.epoch && !isDone) return concluded(free, now, random);
  if (answer.result === "superseded") return superseded(free, call, now, random);
  const known: Known = { kind: isDone ? "nobody" : "unknown" };
  return concluded({ ...free, known }, now, random, own === undefined ? undefined : "lose");
}

export function claimAgain(
  lease: Lease,
  call: number,
  now: number,
  random: () => number
): LeaseChange {
  const free = hears(ends(lease, epochOf(lease) ?? 0n, false), call);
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
  const isShown = isWanted(lease) && !lease.isRefused && !lease.isUnproved;
  const lost: Lease = {
    ...ends(lease, epochOf(lease) ?? 0n, false),
    known: { kind: "unknown" },
    superseded: { after, until },
    looks: { ...looks, loss: after },
    toldLostBy: isShown ? until : undefined,
    claim: lease.word.isAnswered ? undefined : lease.claim,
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

function refused(lease: Lease, read: Sent, now: number, random: () => number): LeaseChange {
  const { says } = judged(lease, read, { known: { kind: "nobody" }, isClaim: false });
  const isFree = epochOf(lease) === undefined && says === "holder";
  const known: Lease = isFree ? { ...hears(lease, read.call), known: { kind: "nobody" } } : lease;
  return concluded(barredBy(known), now, random);
}

function barredBy(lease: Lease): Lease {
  return {
    ...lease,
    isRefused: true,
    word: { ...lease.word, isAnswered: true, isLeftToKnown: false },
    claim: undefined,
    toldLostBy: undefined,
    isLossUntold: false,
  };
}

export function heartbeat(before: Lease, now: number): Lease {
  const isDue = isSlowLookDue(before, now);
  const lease = isDue ? { ...before, slowLookAfter: before.lastCall } : before;
  const isHeld = isStaying(lease);
  const isWaiting = isWanted(lease) && !isBarred(lease) && isClaimHeldBack(lease, now);
  const isClaiming = isHeld && lease.rightsAt !== NEVER && now >= lease.rests.claim;
  if (isClaiming && !isWaiting) return claimedNow(lease, now);
  const isGoing =
    !isHeld &&
    epochOf(lease) !== undefined &&
    lease.rests.release <= now &&
    lease.tried?.epoch !== epochOf(lease);
  if (!isWaiting && (isGoing || (!isHeld && lease.claimedAt === NEVER))) return lease;
  const [open] = lease.reads;
  const beat = open === undefined ? lease.lastCall : open.call - 1;
  return { ...lease, looks: { ...lease.looks, beat } };
}

function isClaimHeldBack(lease: Lease, now: number): boolean {
  if (isHeldBack(lease)) return true;
  const isOpen = !lease.word.isAnswered || epochOf(lease) === undefined;
  return isOpen && isClaimPaused(lease, now);
}

function claimedNow(lease: Lease, now: number): Lease {
  const { claim, lastCall, word } = lease;
  const isPending = claim !== undefined && hasHeard(lease, "pending");
  if (!word.isAnswered && !isPending && !isBlind(lease)) return lease;
  return { ...lease, claim: { isAfterLoss: false, ...claim, at: now, after: lastCall } };
}

export function cutOff(lease: Lease, now: number): Lease {
  return { ...withWaits(lease, (wait) => recall(wait, now)), reads: [], cutAfter: lease.lastCall };
}

export function standsSince(lease: Lease, since: number): Lease {
  const { stillSince } = lease;
  if (stillSince === undefined) return lease;
  return { ...lease, stillSince: Math.min(stillSince, since) };
}

export function waitedFrom(lease: Lease, now: number): Lease {
  const stillSince = lease.stillSince === undefined ? undefined : now;
  return { ...withWaits(lease, (wait) => startAgain(wait, now)), stillSince };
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
    isUnproved: before.isUnproved || before.isRefused,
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

function decided(lease: Lease, now: number): Lease {
  const { word, known, looks, toldLostBy = now } = lease;
  if (!word.isLeftToKnown) return lease;
  const isAsked = known.kind === "unknown" && looks.loss !== undefined;
  if (isAsked && now < toldLostBy) return lease;
  if (isKept(lease, known) && heldOpenBy(lease) !== undefined) return lease;
  const isOver = known.kind === "ours" || isAsked || isKept(lease, known);
  const next: Word = isOver ? { ...word, isAnswered: true } : { ...word, kind: "want" };
  const ended: Lease = { ...lease, word: { ...next, isLeftToKnown: false } };
  return isAsked ? { ...ended, toldLostBy } : ended;
}

function canWinFrom({ known, me }: Lease): boolean {
  return known.kind === "other" && known.session !== me.session && !known.keeps;
}

export function concluded(
  before: Lease,
  now: number,
  random: () => number,
  mail?: LeaseChange["mail"],
  source: Source = "look"
): LeaseChange {
  const lease = decided(stillPending(awake(before), now), now);
  const { known, word, toldLostBy, isRefused } = lease;
  if (!isWanted(lease))
    return change(lease, now, mail, word.kind === "away" ? renamed(lease) : undefined);
  if (isRefused) {
    const notice = word.isAnswered ? once(lease, { kind: "not-allowed" }) : undefined;
    return change(lease, now, mail, notice);
  }
  if (known.kind === "ours") return change(lease, now, mail, heldNow(lease));
  if (known.kind === "other") {
    const isNews = toldLostBy !== undefined || source === "claim of the wish";
    const isOver = word.isAnswered || hasHeardHeld(lease);
    const isTold = isOver || (isNews && !word.isLeftToKnown && !canWinFrom(lease));
    if (isOfSession(known, lease.me.session)) {
      const isDecided = word.isAnswered || (before.word.isLeftToKnown && !word.isLeftToKnown);
      if (!isTold && !isDecided) return change(lease, now, mail);
      if (lease.isUnproved) {
        const claim = lease.claim ?? { at: now, after: lease.lastCall, isAfterLoss: false };
        return change({ ...lease, toldLostBy: undefined, claim }, now, mail);
      }
      if (isDecided) return pending(claimPending(lease, now, random), now, mail, true);
      return pending(lease, now, mail, false);
    }
    const isGivingBack = known.isGivingBack && source === "claim of the wish" && !word.isAnswered;
    const told = isTold
      ? lost(lease, now, known.session, mail)
      : change({ ...lease, toldLostBy: undefined }, now, mail, renamed(lease));
    return isGivingBack ? givenBackSoon(told, now, random, known.session) : told;
  }
  if (toldLostBy === undefined) {
    const isPending = hasHeard(lease, "pending") && !isFirstOfWord(lease);
    if (!word.isAnswered && !isPending) return change(lease, now, mail);
    const claims = isPending ? claimPending : claimSoon;
    return change(claims(lease, now, random), now, mail);
  }
  const isKnown = known.kind === "nobody" && word.isAnswered;
  return isKnown || now >= toldLostBy
    ? lost(lease, now, undefined, mail)
    : change(lease, now, mail);
}

function givenBackSoon(
  { lease, tell, mail }: LeaseChange,
  now: number,
  random: () => number,
  holder: string | undefined
): LeaseChange {
  const pending = { kind: "pending", ...(holder === undefined ? {} : { holder }) } as const;
  const notice = once(lease, pending, true);
  const next = change(claimPending(lease, now, random), now, mail, notice);
  return { ...next, tell: [...tell, ...next.tell] };
}

function stillPending(lease: Lease, now: number): Lease {
  if (!hasHeard(lease, "pending")) return lease;
  return { ...lease, pendings: { ...lease.pendings, at: now } };
}

function awake(lease: Lease): Lease {
  const { askedInVain, waits } = lease;
  if (askedInVain === undefined || !hasLearned(lease, askedInVain)) return lease;
  return { ...lease, askedInVain: undefined, waits: { ...waits, read: undefined } };
}

function heldNow(lease: Lease): HoldNotice | undefined {
  const { word, tried, said, isUnproved } = lease;
  if (isReleasing(lease) || isUnproved) return undefined;
  const isDue = hasHeardHeld(lease)
    ? word.isAnswered && !word.isTold && said?.word !== word.number
    : word.isAnswered || tried?.epoch !== epochOf(lease);
  return isDue ? { kind: "held" } : undefined;
}

function change(
  lease: Lease,
  now: number,
  mail: LeaseChange["mail"],
  notice?: HoldNotice
): LeaseChange {
  const said = notice === undefined ? lease.said : { notice, word: lease.word.number };
  const isLossUntold = lease.isLossUntold && notice === undefined;
  const stands = isWanted(lease) && !lease.isRefused && epochOf(lease) === undefined;
  const since = notice === undefined ? (lease.stillSince ?? now) : now;
  const stillSince = stands ? since : undefined;
  return {
    lease: { ...lease, said, isLossUntold, stillSince },
    tell: notice === undefined ? [] : [notice],
    ...(mail && { mail }),
  };
}

function once(
  { said, word }: Lease,
  notice: HoldNotice,
  isAnswer = word.isAnswered
): HoldNotice | undefined {
  const isSameHolder =
    said?.notice.kind !== "pending" || holderIn(said.notice) === holderIn(notice);
  const isSame =
    said?.notice.kind === notice.kind && isSameHolder && (said.word === word.number || !isAnswer);
  return isSame ? undefined : notice;
}

function holderIn(notice: HoldNotice): string | undefined {
  return "holder" in notice ? notice.holder : undefined;
}

function renamed(lease: Lease): HoldNotice | undefined {
  const { known, said, word } = lease;
  if (known.kind !== "other" || said?.notice.kind !== "lost") return undefined;
  const isOpen = word.isLeftToKnown || canWinFrom(lease) || standsByForce(lease);
  if (isWanted(lease) && (isOpen || said.word !== word.number)) return undefined;
  const { holder } = said.notice;
  const isNews = holder !== undefined && known.session !== undefined && known.session !== holder;
  return isNews ? { kind: "lost", holder: known.session } : undefined;
}

function standsByForce({ word, newest }: Lease): boolean {
  const isForced = word.kind === "take" && !word.isAnswered;
  return isForced && word.seen !== undefined && newest <= word.seen;
}

function lost(
  lease: Lease,
  now: number,
  holder: string | undefined,
  mail: LeaseChange["mail"]
): LeaseChange {
  const { word, said } = lease;
  const notice: HoldNotice = { kind: "lost", ...(holder === undefined ? {} : { holder }) };
  const claim = word.isAnswered ? undefined : lease.claim;
  const next: Lease = { ...lease, toldLostBy: undefined, claim };
  const wasNameless = said?.notice.kind === "lost" && said.notice.holder === undefined;
  const isNamed = word.isAnswered && holder !== undefined && wasNameless;
  const heard = isNamed ? notice : (once(lease, notice) ?? renamed(lease));
  const changed = change(next, now, mail, heard);
  if (!word.isAnswered) return changed;
  const ended: Lease = { ...changed.lease, word: { ...word, kind: "away" }, stillSince: undefined };
  return { ...changed, lease: ended };
}

function pending(
  lease: Lease,
  now: number,
  mail: LeaseChange["mail"],
  isAnswer: boolean
): LeaseChange {
  const notice = once(lease, { kind: "pending" }, isAnswer);
  return change({ ...lease, toldLostBy: undefined }, now, mail, notice);
}

function claimPending(lease: Lease, now: number, random: () => number): Lease {
  if (lease.claim !== undefined) return lease;
  const length = streakAt(lease.pendings, now).length + 1;
  const at = now + claimPause(length, random);
  const claim = { at, after: lease.lastCall, isAfterLoss: false };
  return { ...lease, pendings: { length, at: now }, claim };
}

function claimSoon(lease: Lease, now: number, random: () => number): Lease {
  const { claim } = lease;
  if (claim?.isAfterLoss) return lease;
  if (claim !== undefined && lease.claims.some(({ call }) => call > claim.after)) return lease;
  const streak = streakAt(lease.streak, now);
  const at = claim?.at ?? now + streakPause(streak, random);
  const due = { at, after: lease.lastCall, isAfterLoss: true };
  return { ...lease, streak, claim: due };
}

export function awaited(lease: Lease, due: ReadonlySet<LeaseVerb>, now: number): Lease {
  const waitOf = (verb: LeaseVerb) => {
    const until = lease.rests[verb];
    if (!due.has(verb) && (verb === "release" || !isBlind(lease))) return undefined;
    const rest = until > now ? { since: now, missingSince: until, tries: 0, until } : undefined;
    return lease.waits[verb] ?? rest;
  };
  const waits = { claim: waitOf("claim"), read: waitOf("read"), release: waitOf("release") };
  return { ...lease, waits };
}
