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

export const TAKEN_MARGIN_MS = 5_000;
export const END_MARGIN_MS = 10_000;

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
  readonly kind: "want" | "take" | "let-go" | "away";
  readonly seen: bigint | undefined;
  readonly isAnswered: boolean;
  readonly wentAs: number | undefined;
}

export interface SentClaim {
  readonly call: number;
  readonly at: number;
  readonly word: number;
  readonly isSettled: boolean;
}

interface SentRead {
  readonly call: number;
  readonly at: number;
}

interface SentRelease {
  readonly call: number;
  readonly epoch: bigint;
}

type Known =
  | { readonly kind: "ours"; readonly epoch: bigint }
  | { readonly kind: "other"; readonly session: string | undefined }
  | { readonly kind: "nobody" | "unknown" };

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
  readonly mode: RoleReleaseMode;
  readonly previous: string | undefined;
  readonly wasHeld: boolean;
  readonly isRefused: boolean;
  readonly known: Known;
  readonly knownAfter: number;
  readonly over: bigint;
  readonly mailEpoch: bigint | undefined;
  readonly claims: readonly SentClaim[];
  readonly reads: readonly SentRead[];
  readonly releases: readonly SentRelease[];
  readonly place: { readonly call: number; readonly until: number } | undefined;
  readonly lastCall: number;
  readonly cutAfter: number;
  readonly lastRead: SentRead;
  readonly lookedAt: number;
  readonly readAfter: number | undefined;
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
  readonly end: { readonly after: number; readonly every: number } | undefined;
}

export interface LeaseChange {
  readonly lease: Lease;
  readonly tell: readonly HoldNotice[];
  readonly mail?: "hold" | "lose" | "drop";
}

export interface Beside {
  readonly isSettled: boolean;
  readonly isLate: boolean;
  readonly isOwing: boolean;
  readonly isAsked: boolean;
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
    word: { number: 0, kind: "away", seen: undefined, isAnswered: true, wentAs: undefined },
    mode: "release",
    previous: undefined,
    wasHeld: false,
    isRefused: false,
    known: { kind: "nobody" },
    knownAfter: 0,
    over: 0n,
    mailEpoch: undefined,
    claims: [],
    reads: [],
    releases: [],
    place: undefined,
    lastCall: 0,
    cutAfter: 0,
    lastRead: { call: 0, at: NEVER },
    lookedAt: NEVER,
    readAfter: undefined,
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
    end: undefined,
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

export function canStillWin(
  claims: readonly SentClaim[],
  lookedAt: number,
  marginMs: number
): boolean {
  return claims.some(({ at, isSettled }) => !isSettled && lookedAt < at + marginMs);
}

export function isGivenBack(lease: Lease): boolean {
  if (epochOf(lease) !== undefined) return false;
  const marginMs = lease.end === undefined ? TAKEN_MARGIN_MS : END_MARGIN_MS;
  return !canStillWin(lease.claims, lease.lookedAt, marginMs);
}

export function isDone(lease: Lease): boolean {
  return isWanted(lease) || isGivenBack(lease);
}

export function canStillHold(lease: Lease): boolean {
  if (lease.known.kind === "unknown" || !isGivenBack(lease)) return true;
  return lease.end === undefined && isWanted(lease) && !isBarred(lease);
}

export function openCalls({ claims, reads, releases, cutAfter }: Lease): readonly number[] {
  return [...claims, ...reads, ...releases].map(({ call }) => call).filter((n) => n > cutAfter);
}

export function verbOf(lease: Lease, call: number): LeaseVerb | undefined {
  if (call <= lease.cutAfter) return undefined;
  const isIt = (sent: { readonly call: number }) => sent.call === call;
  if (lease.claims.some(isIt)) return "claim";
  if (lease.reads.some(isIt)) return "read";
  return lease.releases.some(isIt) ? "release" : undefined;
}

export function want(lease: Lease, now: number, previous?: string): Lease {
  const next = spoken(lease, "want", now);
  const { said } = lease;
  const isKept = epochOf(lease) !== undefined && said?.notice.kind === "held";
  return {
    ...next,
    previous: previous ?? lease.previous,
    said: isKept ? { ...said, word: next.word.number } : said,
  };
}

export function take(lease: Lease, now: number, seen: bigint | undefined): Lease {
  return spoken(lease, "take", now, seen);
}

export function giveUp(lease: Lease, now: number, mode: RoleReleaseMode): Lease {
  const { readAfter } = lease;
  return {
    ...spoken(lease, "let-go", now),
    mode,
    readAfter: readAfter === lease.superseded?.after ? undefined : readAfter,
    toldLostBy: undefined,
    said: undefined,
  };
}

function spoken(lease: Lease, kind: Word["kind"], now: number, seen?: bigint): Lease {
  const { claim } = lease.waits;
  const isAnswered = kind === "let-go" || kind === "away";
  return {
    ...lease,
    word: { number: lease.word.number + 1, kind, seen, isAnswered, wentAs: undefined },
    mode: lease.releases.length === 0 ? "release" : lease.mode,
    claim: undefined,
    waits: { ...lease.waits, claim: claim && recall(claim, now) },
  };
}

export function closing(lease: Lease, now: number, every: number): Lease {
  const { release } = lease.waits;
  const waits = { ...lease.waits, release: release && hurried(release, now) };
  return { ...lease, waits, claim: undefined, end: { after: lease.lastCall, every } };
}

export function nextCall(lease: Lease, now: number, beside: Beside): NextCall {
  const dues = duesOf(lease, now, beside);
  const due = new Set(dues.filter(({ at }) => at <= now).map(({ call }) => call.verb));
  const times = dues.map((one) => ({ call: one.call, at: goesAt(lease, one) }));
  const next = times.find(({ at }) => at <= now);
  if (next !== undefined) return { call: next.call, due };
  return times.length === 0 ? { due } : { at: Math.min(...times.map(({ at }) => at)), due };
}

function goesAt({ place, rests, waits }: Lease, { call, at, passes }: Due): number {
  const rest = Math.max(at, rests[call.verb]);
  const pausedUntil = passes && call.verb === "read" ? 0 : (waits[call.verb]?.until ?? 0);
  return Math.max(rest, pausedUntil, passes ? 0 : (place?.until ?? 0));
}

function duesOf(lease: Lease, now: number, beside: Beside): readonly Due[] {
  const read = lease.end === undefined ? readDue(lease, now, beside) : endRead(lease, now, beside);
  const release = releaseDue(lease, now, beside);
  const claim = claimDue(lease, now);
  const isForced = claim?.call.verb === "claim" && claim.call.mode === "hard";
  const isRepeat = (lease.waits.read?.tries ?? 0) > 0;
  const order = read?.passes
    ? [read, release, claim]
    : isForced || isRepeat
      ? [release, claim, read]
      : [release, read, claim];
  return order.filter((due) => due !== undefined);
}

function releaseDue(lease: Lease, now: number, beside: Beside): Due | undefined {
  const epoch = epochOf(lease);
  if (epoch === undefined) return undefined;
  const isOut = lease.releases.length > 0;
  const isWaiting = lease.end !== undefined && !isOut && canWinInTheEnd(lease);
  const isTime = beside.isLate || (beside.isSettled && !isWaiting);
  const isAgain = isOut && lease.end === undefined;
  const goes = lease.isRefused || (isWanted(lease) ? isAgain : isTime);
  if (!goes) return undefined;
  const mode = isWanted(lease) && !isOut ? "release" : lease.mode;
  return { call: { verb: "release", epoch, mode }, at: now, passes: lease.end !== undefined };
}

function canWinInTheEnd(lease: Lease): boolean {
  return canStillWin(lease.claims, lease.lookedAt, END_MARGIN_MS);
}

function claimDue(lease: Lease, now: number): Due | undefined {
  const { word, claim, previous, wasHeld, releases, end } = lease;
  const isKept = isWanted(lease) && releases.length === 0 && end === undefined;
  if (!isKept || (lease.isRefused && epochOf(lease) !== undefined)) return undefined;
  const last = previous === undefined || wasHeld ? {} : { previous };
  if (word.isAnswered) {
    if (claim === undefined || isBarred(lease)) return undefined;
    return { call: { verb: "claim", mode: "soft", ...last }, at: claim.at };
  }
  if (word.kind === "want") return { call: { verb: "claim", mode: "soft", ...last }, at: now };
  if (isBlindOut(lease)) return undefined;
  const seen = word.seen === undefined ? {} : { seen: word.seen };
  return { call: { verb: "claim", mode: "hard", ...seen, ...last }, at: now };
}

function isBarred({ isRefused, word }: Lease): boolean {
  return isRefused && word.isAnswered;
}

function isBlindOut({ word }: Lease): boolean {
  const isBlind = word.kind === "take" && word.seen === undefined;
  return isBlind && !word.isAnswered && word.wentAs !== undefined;
}

function readDue(lease: Lease, now: number, { isAsked }: Beside): Due | undefined {
  const { superseded, lastRead, readAfter, claims, lookedAt } = lease;
  if (readAfter !== undefined || isAsked || isBlindOut(lease)) {
    const passes = superseded && lastRead.call <= superseded.after && now < superseded.until;
    return { call: READ, at: now, passes };
  }
  if (lease.word.kind !== "let-go" || epochOf(lease) !== undefined) return undefined;
  if (!canStillWin(claims, lookedAt, TAKEN_MARGIN_MS)) return undefined;
  const last = claims.filter(({ isSettled }) => !isSettled).at(-1);
  if (last === undefined) return undefined;
  const hasLooked = lastRead.call > last.call && lastRead.call >= lease.knownAfter;
  return { call: READ, at: hasLooked ? last.at + TAKEN_MARGIN_MS : now };
}

function endRead(lease: Lease, now: number, beside: Beside): Due | undefined {
  const { end, known, lastRead, cutAfter } = lease;
  const isOpen = beside.isOwing || !isWanted(lease);
  const isUnsure = known.kind === "unknown" || canWinInTheEnd(lease);
  if (end === undefined || !(beside.isAsked || (isOpen && isUnsure))) return undefined;
  return {
    call: READ,
    at: lastRead.call <= Math.max(end.after, cutAfter) ? now : lastRead.at + end.every,
    passes: true,
  };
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
    place: { call: number, until: now + PLACE_MS },
    lastCall: number,
    waits: { ...lease.waits, [verb]: ask(number, now, random, lease.waits[verb]) },
  };
  const { word, claim, streak } = lease;
  switch (verb) {
    case "read": {
      const read = { call: number, at: now };
      return {
        ...next,
        reads: lease.end === undefined ? [read] : [...lease.reads, read],
        lastRead: read,
      };
    }
    case "release":
      return { ...next, releases: [...lease.releases, { call: number, epoch: call.epoch }] };
    case "claim": {
      const isYoung = ({ at }: SentClaim) => now - at < CLAIM_CAN_ARRIVE_MS;
      const isCounted = word.isAnswered && claim?.isAfterLoss;
      return {
        ...next,
        claims: [
          ...lease.claims.filter(isYoung),
          { call: number, at: now, word: word.number, isSettled: false },
        ],
        word: word.isAnswered ? word : { ...word, wentAs: number },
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
    ...freed(lease, call),
    reads: others(lease.reads),
    releases: others(lease.releases),
    rests: { ...lease.rests, [verb]: Math.max(lease.rests[verb], wait.until) },
    waits: { ...lease.waits, [verb]: wait },
  };
}

function freed(lease: Lease, call: number): Lease {
  return lease.place?.call === call ? { ...lease, place: undefined } : lease;
}

function answered(lease: Lease, call: number, verb: LeaseVerb): Lease {
  const isNewest = lease.waits[verb]?.call === call;
  const { [verb]: wait, ...others } = lease.waits;
  return { ...freed(lease, call), waits: isNewest || wait === undefined ? others : lease.waits };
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
  const isOfWord = isWanted(before) && claim.word === before.word.number;
  const lease: Lease = {
    ...answered(before, call, "claim"),
    claims: before.claims.filter((one) => one !== claim),
    word: isOfWord ? { ...before.word, isAnswered: true } : before.word,
    claim: before.claim !== undefined && call > before.claim.after ? undefined : before.claim,
    rightsAt: claim.at - before.rightsAt >= CLAIM_CAN_ARRIVE_MS ? NEVER : before.rightsAt,
  };
  if (answer.result === "held") {
    const { holder_epoch: epoch } = answer;
    const held = { ...lease, wasHeld: true };
    if (epoch <= lease.over) return concluded(held, now, random);
    const isRefused = lease.isRefused && epoch === epochOf(lease);
    const readAfter = isRefused ? lease.readAfter : undefined;
    return holds({ ...held, isRefused, readAfter }, epoch, now, random);
  }
  if (answer.reason === "not_allowed") return notAllowed(lease, now, random);
  const isOld = call <= lease.knownAfter && lease.known.kind !== "unknown";
  if (isOld) return concluded(lease, now, random);
  const named: Lease = { ...lease, readAfter: undefined };
  return heldByOther(named, answer.holder ?? undefined, now, random, true);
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
  const { readAfter, claimedAt } = before;
  const lease: Lease = {
    ...answered(before, call, "read"),
    reads: before.reads.filter((one) => one !== read),
    lookedAt: Math.max(before.lookedAt, read.at),
    readAfter: readAfter !== undefined && call > readAfter ? undefined : readAfter,
    claimedAt: read.at - claimedAt >= CLAIM_CAN_ARRIVE_MS ? NEVER : claimedAt,
  };
  if (answer.result === "not_allowed") return refused(lease, call, now, random);
  if (answer.result === "no_lease") {
    if (call <= lease.knownAfter) return concluded(lease, now, random);
    return heldByNobody(endBlind(lease, call, "nobody"), epochOf(lease) ?? 0n, now, random);
  }
  const { holder, holder_epoch: epoch } = answer;
  const own = epochOf(lease);
  const isStale = epoch < lease.over || (own !== undefined && epoch < own);
  if (!isHeldBy(lease.me, holder)) {
    if (isStale) return concluded(lease, now, random);
    if (holder !== null) {
      const known = { ...endBlind(lease, call, "other"), over: atLeast(lease.over, epoch) };
      return heldByOther(known, holder, now, random);
    }
    return heldByNobody(endBlind(lease, call, "nobody"), epoch, now, random);
  }
  const mine = { ...lease, wasHeld: true };
  if (holder.handed_back) {
    if (isStale) return concluded(mine, now, random);
    return heldByNobody(endBlind(mine, call, "nobody"), epoch, now, random);
  }
  if (epoch <= lease.over) return concluded(mine, now, random);
  const named = endBlind(mine, call, "ours");
  if (epoch === own) return holds(named, epoch, now, random);
  const isClaimed = isWanted(lease) && !lease.isRefused;
  return holds(
    {
      ...named,
      claims: settledBy(lease.claims, before.lookedAt, call),
      claim: isClaimed ? { at: now, after: lease.lastCall, isAfterLoss: false } : undefined,
    },
    epoch,
    now,
    random
  );
}

function settledBy(
  claims: readonly SentClaim[],
  lookedAt: number,
  read: number
): readonly SentClaim[] {
  const out = claims.filter((claim) => canStillWin([claim], lookedAt, END_MARGIN_MS));
  const [only] = out;
  if (only === undefined || out.length > 1 || only.call > read) return claims;
  return claims.map((claim) => (claim === only ? { ...claim, isSettled: true } : claim));
}

function endBlind(lease: Lease, read: number, holder: Known["kind"]): Lease {
  const { word } = lease;
  if (!isBlindOut(lease) || word.wentAs === undefined || read < word.wentAs) return lease;
  if (holder === "nobody") return { ...lease, word: { ...word, kind: "want" } };
  return { ...lease, word: { ...word, isAnswered: true } };
}

function isHeldBy(me: Lease["me"], holder: RoleLeaseHolder | null): holder is RoleLeaseHolder {
  return holder?.session === me.session && holder.client_instance_id === me.process;
}

function atLeast(over: bigint, epoch: bigint): bigint {
  return epoch > over ? epoch : over;
}

function knows(lease: Lease, known: Known): Lease {
  return { ...lease, known, knownAfter: lease.lastCall };
}

function ends(lease: Lease, epoch: bigint): Lease {
  const over = atLeast(lease.over, epoch);
  const isOver = (release: SentRelease) => release.epoch <= over;
  const isFree = lease.releases.some((one) => isOver(one) && one.call === lease.place?.call);
  return {
    ...lease,
    over,
    releases: lease.releases.filter((one) => !isOver(one)),
    place: isFree ? undefined : lease.place,
  };
}

function holds(lease: Lease, epoch: bigint, now: number, random: () => number): LeaseChange {
  const held = knows(
    { ...ends(lease, epoch - 1n), toldLostBy: undefined },
    { kind: "ours", epoch }
  );
  return concluded(held, now, random, undefined, true);
}

function heldByNobody(lease: Lease, epoch: bigint, now: number, random: () => number): LeaseChange {
  const own = epochOf(lease);
  const isTaken = own !== undefined && epoch > own;
  const isBetween = isTaken && isWanted(lease) && lease.word.isAnswered;
  const free = knows(ends(lease, epoch), { kind: "nobody" });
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
  const known = knows(ended, { kind: "other", session: holder?.session });
  return concluded(known, now, random, "drop", isRefusal);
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
  const free = ends(answered(lease, call, "release"), release.epoch);
  if (own !== release.epoch) return concluded(free, now, random);
  const kind = answer.result === "done" ? "nobody" : "unknown";
  return concluded(knows(free, { kind }), now, random, "lose");
}

export function claimAgain(lease: Lease, now: number, random: () => number): LeaseChange {
  const free = knows(ends(lease, epochOf(lease) ?? 0n), { kind: "unknown" });
  return concluded(free, now, random);
}

export function superseded(lease: Lease, now: number, random: () => number): LeaseChange {
  const { lastCall: after, known, knownAfter } = lease;
  const until = now + HOLDER_BY_MS;
  const isAsked = known.kind === "unknown" && lease.superseded?.after === knownAfter;
  if (known.kind === "other" || isAsked) return concluded(lease, now, random);
  const own = epochOf(lease);
  const free = knows(own === undefined ? lease : ends(lease, own), { kind: "unknown" });
  const canWin = canStillWin(lease.claims, lease.lookedAt, TAKEN_MARGIN_MS);
  const lost: Lease = {
    ...free,
    superseded: { after, until },
    readAfter: isWanted(lease) || canWin ? after : lease.readAfter,
    toldLostBy: isWanted(lease) ? until : undefined,
    claim: undefined,
  };
  return concluded(lost, now, random, "lose");
}

export function notAllowed(lease: Lease, now: number, random: () => number): LeaseChange {
  const barred = barredBy({ ...lease, mode: "release", readAfter: lease.lastCall });
  return concluded(barred, now, random);
}

function refused(lease: Lease, read: number, now: number, random: () => number): LeaseChange {
  const isOurs = epochOf(lease) !== undefined;
  const known = isOurs || read <= lease.knownAfter ? lease : knows(lease, { kind: "nobody" });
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
  const isLooking = epochOf(lease) === undefined && lease.claimedAt !== NEVER;
  if (!isHeld && !isLooking) return lease;
  const [open] = lease.reads;
  const readAfter = lease.readAfter ?? (open === undefined ? lease.lastCall : open.call - 1);
  return { ...lease, readAfter };
}

function claimedNow(lease: Lease, now: number): Lease {
  const { claim, lastCall, word } = lease;
  if (!word.isAnswered && !isBlindOut(lease)) return lease;
  return { ...lease, claim: { isAfterLoss: false, ...claim, at: now, after: lastCall } };
}

export function cutOff(lease: Lease, now: number): Lease {
  const { lastCall: cutAfter } = lease;
  return { ...recalled(lease, now), reads: [], place: undefined, cutAfter };
}

function recalled(lease: Lease, now: number): Lease {
  return withWaits(lease, (wait) => recall(wait, now));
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
  const lease: Lease = { ...cutOff(before, now), isRefused: false, rightsAt: now };
  if (!isWanted(before) || before.end !== undefined) return looksOrClaims(lease, now);
  if (isBarred(before)) return { ...spoken(lease, "want", now), mode: before.mode };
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
  isNamed = false
): LeaseChange {
  const { known, word, toldLostBy, said, isRefused } = lease;
  if (!isWanted(lease)) return change(lease, mail, renamed(lease));
  if (isRefused) {
    return change(lease, mail, word.isAnswered ? once(lease, { kind: "not-allowed" }) : undefined);
  }
  const wasHeld = said?.notice.kind === "held";
  if (known.kind === "ours") {
    if (lease.releases.length > 0) return change(lease, mail);
    const isDue = wasHeld ? word.isAnswered : isNamed || word.isAnswered;
    return change(lease, mail, isDue ? once(lease, { kind: "held" }) : undefined);
  }
  if (known.kind === "other") {
    if (!word.isAnswered && toldLostBy === undefined && !isNamed) return change(lease, mail);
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

function change(
  lease: Lease,
  mail: LeaseChange["mail"],
  notice?: HoldNotice,
  word = lease.word.number
): LeaseChange {
  const epoch = epochInUse(lease);
  const { mailEpoch } = lease;
  const isGivenUp = epoch === undefined && (lease.isRefused || !isWanted(lease));
  const isNew = epoch !== undefined && epoch !== mailEpoch;
  const isLost = mail === "lose" || (mail === undefined && isGivenUp);
  const next = isNew ? "hold" : isLost ? (mailEpoch === undefined ? undefined : "lose") : mail;
  const said = notice === undefined ? lease.said : { notice, word };
  return {
    lease: {
      ...lease,
      said,
      mailEpoch: next === undefined || isNew ? (epoch ?? mailEpoch) : undefined,
    },
    tell: notice === undefined ? [] : [notice],
    ...(next === undefined ? {} : { mail: next }),
  };
}

function once({ said, word }: Lease, notice: HoldNotice): HoldNotice | undefined {
  const isSame =
    said?.notice.kind === notice.kind && (said.word === word.number || !word.isAnswered);
  return isSame ? undefined : notice;
}

function renamed({ known, word, said }: Lease): HoldNotice | undefined {
  if (word.kind !== "away" || known.kind !== "other" || said?.notice.kind !== "lost") return;
  const { holder } = said.notice;
  const isNews = holder !== undefined && known.session !== undefined && known.session !== holder;
  return isNews ? { kind: "lost", holder: known.session } : undefined;
}

function lost(lease: Lease, holder: string | undefined, mail: LeaseChange["mail"]): LeaseChange {
  const { word } = lease;
  const notice: HoldNotice = { kind: "lost", ...(holder === undefined ? {} : { holder }) };
  const isAway = word.isAnswered && lease.end === undefined;
  const told = once(lease, notice) ?? renamed({ ...lease, word: { ...word, kind: "away" } });
  const next: Lease = { ...lease, toldLostBy: undefined, claim: undefined };
  const changed = change(next, mail, told, word.isAnswered ? word.number : word.number - 1);
  if (!isAway) return changed;
  const away: Lease = { ...changed.lease, word: { ...word, kind: "away" }, mode: "release" };
  return { ...changed, lease: away };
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
  const pendings = (lease.said?.notice.kind === "pending" ? lease.pendings : 0) + 1;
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
