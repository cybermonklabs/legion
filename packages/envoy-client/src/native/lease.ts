import type {
  RoleCallUnavailable,
  RoleClaimAnswer,
  RoleClaimMode,
  RoleLeaseHolder,
  RoleLeaseRead,
  RoleReleaseMode,
} from "@legion/contracts/envoy-native";
import type { HoldNotice } from "./host";
import { claimPause, REPEAT_FIRST_MS } from "./wait";

const CLAIM_CAN_ARRIVE_MS = 12 * 60_000;
const QUIET_MS = 60_000;
const HOLDER_BY_MS = 5_000;
const NEVER = Number.NEGATIVE_INFINITY;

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

const READ: LeaseCall = { verb: "read" };

interface DueClaim {
  readonly at: number;
  readonly follows?: "loss" | "pending";
}

interface Wish {
  readonly kind: "wish";
  readonly state: "due" | "out" | "answered";
  readonly force?: { readonly seen: bigint | undefined };
}

interface NoWish {
  readonly kind: "none";
  readonly goesBy: RoleReleaseMode;
}

const NO_WISH: NoWish = { kind: "none", goesBy: "release" };

interface LastRelease {
  readonly epoch: bigint;
  readonly mode: RoleReleaseMode;
  readonly unanswered: number;
}

export interface Lease {
  readonly me: { readonly session: string; readonly process: string };
  readonly host: Wish | NoWish;
  readonly previous: string | undefined;
  readonly wasHeld: boolean;
  readonly isRefused: boolean;
  readonly isClosing: boolean;
  readonly epoch: bigint | undefined;
  readonly over: bigint | undefined;
  readonly standing: "held" | "kept" | "lost";
  readonly leaving: RoleReleaseMode | undefined;
  readonly stray: bigint | undefined;
  readonly lastRelease: LastRelease | undefined;
  readonly claim: DueClaim | undefined;
  readonly streak: { readonly length: number; readonly at: number };
  readonly pendings: number;
  readonly readDue: boolean;
  readonly isUnsure: boolean;
  readonly holderBy: number | undefined;
  readonly open: LeaseCall | undefined;
  readonly unansweredClaims: number;
  readonly claimedAt: number;
  readonly lookedAt: number;
  readonly rightsAt: number;
  readonly said: HoldNotice | undefined;
}

export interface LeaseChange {
  readonly lease: Lease;
  readonly tell: readonly HoldNotice[];
  readonly mail?: "hold" | "lose" | "drop";
}

export function newLease(me: Lease["me"]): Lease {
  return {
    me,
    host: NO_WISH,
    previous: undefined,
    wasHeld: false,
    isRefused: false,
    isClosing: false,
    epoch: undefined,
    over: undefined,
    standing: "held",
    leaving: undefined,
    stray: undefined,
    lastRelease: undefined,
    claim: undefined,
    streak: { length: 0, at: NEVER },
    pendings: 0,
    readDue: false,
    isUnsure: false,
    holderBy: undefined,
    open: undefined,
    unansweredClaims: 0,
    claimedAt: NEVER,
    lookedAt: NEVER,
    rightsAt: NEVER,
    said: undefined,
  };
}

export function want(lease: Lease, now: number, previous?: string): Lease {
  return {
    ...wished(lease),
    previous: previous ?? lease.previous,
    claim: renewal(lease, now),
    said: lease.epoch === undefined ? undefined : lease.said,
  };
}

export function take(lease: Lease, seen: bigint | undefined): Lease {
  return { ...wished(lease, { seen }), said: undefined };
}

function wished(lease: Lease, force?: Wish["force"]): Lease {
  return {
    ...lease,
    host: { kind: "wish", state: "due", ...(force === undefined ? {} : { force }) },
  };
}

export function giveUp(lease: Lease, mode: RoleReleaseMode): Lease {
  return {
    ...lease,
    host: { kind: "none", goesBy: mode },
    standing: lease.standing === "lost" ? "lost" : "held",
    leaving: lease.epoch === undefined ? undefined : mode,
    lastRelease: lease.lastRelease && { ...lease.lastRelease, mode },
    claim: undefined,
    holderBy: undefined,
    said: undefined,
  };
}

export function closing(lease: Lease): Lease {
  const standing = lease.standing === "kept" ? "held" : lease.standing;
  return { ...withWish(lease, "answered"), isClosing: true, claim: undefined, standing };
}

function mayClaim({ host, isRefused, isClosing }: Lease): boolean {
  return host.kind === "wish" && !isClosing && !(isRefused && host.state === "answered");
}

function dueWish({ host }: Lease): Wish | undefined {
  return host.kind === "wish" && host.state === "due" ? host : undefined;
}

function outWish({ host }: Lease): Wish | undefined {
  return host.kind === "wish" && host.state === "out" ? host : undefined;
}

function withWish(lease: Lease, state: Wish["state"], force?: Wish["force"]): Lease {
  const { host } = lease;
  if (host.kind === "none") return lease;
  const { force: _, ...soft } = host;
  return { ...lease, host: { ...soft, state, ...(force === undefined ? {} : { force }) } };
}

export function isGone({
  epoch,
  stray,
  unansweredClaims,
  isUnsure,
  readDue,
  open,
}: Lease): boolean {
  const isAsking = isUnsure && (readDue || open?.verb === "read");
  return epoch === undefined && stray === undefined && unansweredClaims === 0 && !isAsking;
}

export function isGivenBack(lease: Lease): boolean {
  return lease.host.kind === "wish" || (isGone(lease) && !lease.isUnsure);
}

export function canStillHold(lease: Lease): boolean {
  const isLost = lease.standing === "lost" && lease.unansweredClaims === 0;
  const isDue = lease.isClosing ? lease.isUnsure : lease.claim !== undefined;
  return !(isLost || isGone(lease)) || isDue || lease.open !== undefined;
}

export type Rests = Readonly<Record<LeaseCall["verb"], number>>;

export const NO_RESTS: Rests = { claim: 0, read: 0, release: 0 };

export interface NextCall {
  readonly call?: LeaseCall;
  readonly at?: number;
  readonly rest?: number;
}

export function nextCall(
  lease: Lease,
  now: number,
  settled: boolean,
  rests: Rests = NO_RESTS
): NextCall {
  const { calls, at } = dueCalls(lease, now, settled);
  const call = calls.find(({ verb }) => now >= rests[verb]);
  if (call !== undefined) return { call };
  const rest = Math.min(...calls.map(({ verb }) => rests[verb]));
  return { ...(at === undefined ? {} : { at }), ...(calls.length === 0 ? {} : { rest }) };
}

function dueCalls(
  lease: Lease,
  now: number,
  settled: boolean
): { readonly calls: readonly LeaseCall[]; readonly at?: number } {
  const { epoch, stray, leaving, standing, claim, readDue } = lease;
  if (stray !== undefined) return { calls: [release(lease, stray)] };
  if (leaving !== undefined && epoch !== undefined) {
    if (standing === "lost") return { calls: [READ] };
    return { calls: settled ? [release(lease, epoch)] : [] };
  }
  if (lease.isClosing) {
    const isKnown = epoch !== undefined && standing === "held";
    const isAsking = lease.isUnsure || lease.unansweredClaims > 0;
    return { calls: isAsking && !isKnown ? [READ] : [] };
  }
  const isNamed = lease.previous !== undefined && !lease.wasHeld;
  const previous = isNamed ? { previous: lease.previous } : {};
  const reads = readDue ? [READ] : [];
  const force = dueWish(lease)?.force;
  if (force !== undefined) {
    const seen = force.seen === undefined ? {} : { seen: force.seen };
    return { calls: [{ verb: "claim", mode: "hard", ...seen, ...previous }, ...reads] };
  }
  const isPassedOn = lease.holderBy !== undefined && dueWish(lease) === undefined;
  if (claim === undefined || isPassedOn) return { calls: reads };
  if (now < claim.at) return { calls: reads, at: claim.at };
  return { calls: [...reads, { verb: "claim", mode: "soft", ...previous }] };
}

function release(lease: Lease, epoch: bigint): LeaseCall {
  return { verb: "release", epoch, mode: lease.isRefused ? "release" : wordOn(lease, epoch) };
}

function wordOn(
  { lastRelease, leaving, epoch: held, host }: Lease,
  epoch: bigint
): RoleReleaseMode {
  if (lastRelease?.epoch === epoch) return lastRelease.mode;
  if (leaving !== undefined && epoch === held) return leaving;
  return host.kind === "none" ? host.goesBy : "release";
}

export function sent(lease: Lease, call: LeaseCall, now: number): Lease {
  if (call.verb === "read") return { ...lease, open: call, readDue: false, lookedAt: now };
  if (call.verb === "release") {
    const { epoch } = call;
    const unanswered = unansweredOf(lease, epoch) + 1;
    const lastRelease = { epoch, mode: wordOn(lease, epoch), unanswered };
    return { ...lease, open: call, lastRelease };
  }
  const due = dueWish(lease);
  return {
    ...(due === undefined ? lease : withWish(lease, "out", due.force)),
    open: call,
    unansweredClaims: lease.unansweredClaims + 1,
    claimedAt: now,
    claim: undefined,
    streak:
      lease.claim?.follows === "loss" ? { length: lease.streak.length + 1, at: now } : lease.streak,
  };
}

export function putOff(lease: Lease, now: number): Lease {
  const { open, lastRelease } = lease;
  const closed: Lease = { ...lease, open: undefined };
  switch (open?.verb) {
    case "read":
      return { ...closed, readDue: true };
    case "release":
      return lastRelease === undefined
        ? closed
        : { ...closed, lastRelease: { ...lastRelease, unanswered: lastRelease.unanswered - 1 } };
    case "claim": {
      const out = outWish(lease);
      const unansweredClaims = lease.unansweredClaims - 1;
      const isBlind = open.mode === "hard" && open.seen === undefined;
      if (out !== undefined && isBlind) return { ...closed, unansweredClaims, readDue: true };
      const due = out === undefined ? closed : withWish(closed, "due", out.force);
      const claim = mayClaim(due) ? renewal(lease, now) : lease.claim;
      return { ...due, claim, unansweredClaims };
    }
    case undefined:
      return closed;
  }
}

function unansweredOf({ lastRelease }: Lease, epoch: bigint): number {
  return lastRelease?.epoch === epoch ? lastRelease.unanswered : 0;
}

export function again(
  open: LeaseCall,
  lease: Lease,
  now: number,
  settled: boolean
): LeaseCall | undefined {
  const { call } = nextCall(lease, now, settled);
  if (open.verb === "release") {
    return lease.standing === "lost" && call !== undefined ? call : release(lease, open.epoch);
  }
  if (call?.verb === "release") return call;
  if (open.verb === "read") return open;
  if (dueWish(lease) !== undefined) return call ?? { verb: "read" };
  const blind = open.mode === "hard" && open.seen === undefined;
  if (mayClaim(lease)) return blind ? { verb: "read" } : open;
  return lease.unansweredClaims > 0 && !lease.isClosing ? READ : call;
}

export function claimAnswered(
  before: Lease,
  answer: Definite<RoleClaimAnswer>,
  now: number,
  random: () => number
): LeaseChange {
  const isLast = before.claimedAt - before.rightsAt >= CLAIM_CAN_ARRIVE_MS;
  const lease: Lease = {
    ...before,
    open: undefined,
    unansweredClaims: 0,
    isUnsure: answer.result === "held" && answer.holder_epoch === before.over && before.isUnsure,
    rightsAt: isLast ? NEVER : before.rightsAt,
  };
  if (answer.result === "held") {
    const { holder_epoch: epoch } = answer;
    if (epoch === lease.over) {
      const named = { ...lease, host: granted(lease.host), wasHeld: true };
      const isWaiting = lease.standing === "lost" && lease.leaving === undefined;
      return change(isWaiting ? claimSoon(named, now, random) : named);
    }
    const due = dueWish(lease);
    const held: Lease = {
      ...lease,
      host: granted(lease.host),
      wasHeld: true,
      isRefused: false,
      claim: due === undefined ? undefined : lease.claim,
      readDue: false,
      standing: "held",
    };
    const mail = epoch !== lease.epoch || lease.standing !== "held" ? "hold" : undefined;
    if (lease.leaving !== undefined) return change({ ...held, epoch }, undefined, mail);
    if (lease.host.kind === "none") return turnsUp(held, epoch, lease.host.goesBy);
    return change({ ...held, epoch }, { kind: "held" }, mail);
  }
  if (answer.reason === "not_allowed") return deny(lease, true);
  return heldByOther(lease, answer.holder, now, random);
}

export function readAnswered(
  before: Lease,
  answer: Definite<RoleLeaseRead>,
  now: number,
  random: () => number
): LeaseChange {
  const isInPlace = outWish(before) !== undefined;
  const named = answer.result === "lease" ? answer.holder : null;
  const isMine = isHeldBy(before.me, named);
  const isLast = before.lookedAt - before.claimedAt >= CLAIM_CAN_ARRIVE_MS;
  const lease: Lease = {
    ...(isInPlace ? withWish(before, "due") : before),
    wasHeld: before.wasHeld || isMine,
    open: undefined,
    unansweredClaims: canStillWin(before, answer, now) ? before.unansweredClaims : 0,
    isUnsure: false,
    claimedAt: isLast && (!isMine || named.handed_back) ? NEVER : before.claimedAt,
  };
  const isLossOpen = before.holderBy !== undefined && dueWish(lease) === undefined;
  if (answer.result === "not_allowed") return deny(lease, false);
  if (answer.result === "no_lease") {
    if (isLossOpen) return toldLost(lease);
    if (lease.leaving !== undefined) return change(lostOnTheWayOut(lease));
    if (lease.epoch !== undefined) return change(reclaimed(lease, now, random));
    return change(mayClaim(lease) ? claimSoon(lease, now, random) : lease);
  }
  const { holder, holder_epoch: epoch } = answer;
  if (!isHeldBy(lease.me, holder)) {
    if (lease.epoch === undefined && !mayClaim(lease)) {
      return change(lease, undefined, mailAfter(lease, holder));
    }
    if (dueWish(before) !== undefined && (before.holderBy === undefined || holder === null)) {
      return change(withoutHold(lease), undefined, mailAfter(lease, holder));
    }
    const isFree = holder === null && !isLossOpen && (isInPlace || lease.epoch === undefined);
    if (isFree && mayClaim(lease)) {
      return change(claimSoon(withoutHold(lease), now, random), undefined, mailAfter(lease));
    }
    return heldByOther({ ...lease, host: before.host }, holder ?? undefined, now, random);
  }
  const isNew = epoch !== lease.over && !holder.handed_back;
  const holderBy = isNew ? undefined : lease.holderBy;
  const renewed = { ...lease, holderBy, claim: renewal(lease, now) };
  if (epoch === lease.over) return change(dueWish(lease) === undefined ? lease : renewed);
  if (holder.handed_back) return change(mayClaim(lease) ? renewed : lease);
  if (epoch === lease.epoch) {
    const isUnclaimed =
      mayClaim(lease) && (lease.standing !== "held" || isInPlace) && lease.claim === undefined;
    return change(isUnclaimed ? renewed : lease);
  }
  if (lease.leaving !== undefined) return turnsUp(lease, epoch, lease.leaving);
  if (lease.isClosing && lease.host.kind === "wish" && !lease.isRefused) {
    return turnsUp(lease, epoch, undefined);
  }
  if (lease.host.kind === "none" && !lease.isRefused) {
    return turnsUp(lease, epoch, lease.host.goesBy);
  }
  if (!mayClaim(lease)) return change({ ...lease, stray: epoch });
  return change({ ...renewed, epoch, standing: "kept" }, undefined, "hold");
}

function canStillWin(lease: Lease, { result }: Definite<RoleLeaseRead>, now: number): boolean {
  return lease.isClosing && result === "no_lease" && now - lease.claimedAt < REPEAT_FIRST_MS;
}

function turnsUp(lease: Lease, epoch: bigint, leaving: Lease["leaving"]): LeaseChange {
  const held: Lease = { ...lease, epoch, standing: "held", leaving, holderBy: undefined };
  return change(held, undefined, "hold");
}

function granted(host: Lease["host"]): Lease["host"] {
  return host.kind === "wish" && host.state === "out" ? { kind: "wish", state: "answered" } : host;
}

function isHeldBy(me: Lease["me"], holder: RoleLeaseHolder | null): holder is RoleLeaseHolder {
  return holder?.session === me.session && holder.client_instance_id === me.process;
}

export function released(lease: Lease, now: number): LeaseChange {
  const { open } = lease;
  const dropped: Lease = { ...lease, open: undefined, stray: undefined, lastRelease: undefined };
  if (open?.verb !== "release" || open.epoch !== lease.epoch) return change(dropped);
  return holdOver(dropped, now);
}

export function kept(lease: Lease, now: number): LeaseChange | undefined {
  const { host, open } = lease;
  const epoch = lease.stray ?? (lease.leaving === undefined ? undefined : lease.epoch);
  if (epoch === undefined || host.kind === "none" || lease.isRefused) return undefined;
  if (unansweredOf(lease, epoch) > 0) return undefined;
  const isOwn = host.force?.seen === epoch;
  return change({
    ...(isOwn ? withWish(lease, host.state) : lease),
    epoch,
    over: lease.standing === "lost" ? lease.over : undefined,
    standing: lease.standing === "lost" ? "lost" : lease.isClosing ? "held" : "kept",
    leaving: undefined,
    stray: undefined,
    claim: renewal(lease, now),
    open: open?.verb === "release" ? undefined : open,
  });
}

export function claimAgain(lease: Lease, now: number, random: () => number): LeaseChange {
  if (lease.leaving !== undefined) return change(lostOnTheWayOut({ ...lease, isUnsure: true }));
  return change(reclaimed({ ...lease, isUnsure: true }, now, random));
}

export function superseded(before: Lease, now: number): LeaseChange {
  const { open } = before;
  if (before.leaving !== undefined) {
    return change(lostOnTheWayOut({ ...before, isUnsure: true }));
  }
  const isSoft = open?.verb === "claim" && open.mode === "soft";
  const isAsked = isSoft && outWish(before) !== undefined;
  const asked = isAsked ? { ...withWish(before, "due"), claim: renewal(before, now) } : before;
  const lease = { ...asked, over: before.epoch };
  return {
    lease: {
      ...withoutHold(lease),
      open: isSoft ? undefined : open,
      claim: askedClaim(lease),
      readDue: true,
      isUnsure: true,
      holderBy: now + HOLDER_BY_MS,
    },
    tell: [],
    mail: "lose",
  };
}

export function notAllowed(lease: Lease): LeaseChange {
  return deny(lease, true);
}

export function concluded(lease: Lease, now: number): LeaseChange {
  const { leaving, standing, unansweredClaims } = lease;
  const isAsking = lease.isClosing && lease.isUnsure;
  if (leaving !== undefined && standing === "lost" && unansweredClaims === 0 && !isAsking) {
    return holdOver(lease, now);
  }
  if (lease.holderBy === undefined || now < lease.holderBy) return change(lease);
  return toldLost(lease);
}

export function heartbeat(lease: Lease, now: number): Lease {
  if (lease.standing !== "held" || lease.open?.verb === "read") return lease;
  if (lease.epoch === undefined) {
    return lease.claimedAt === NEVER ? lease : { ...lease, readDue: true };
  }
  if (lease.leaving !== undefined) return lease;
  return lease.rightsAt === NEVER
    ? { ...lease, readDue: true }
    : { ...lease, claim: renewal(lease, now) };
}

export function connected(lease: Lease, now: number): Lease {
  const held =
    lease.epoch !== undefined && lease.leaving === undefined && lease.standing === "held";
  return held && lease.open?.verb !== "claim" ? { ...lease, claim: renewal(lease, now) } : lease;
}

export function claimsOnceConnected(lease: Lease, now: number): boolean {
  return connected(lease, now).claim !== undefined;
}

export function rightsChanged(before: Lease, now: number): Lease {
  const { open, host } = before;
  const out = outWish(before);
  const isBlind =
    (out?.force !== undefined && out.force.seen === undefined) ||
    (open?.verb === "claim" && open.mode === "hard" && open.seen === undefined);
  const isWanted = host.kind === "wish";
  const lease: Lease = {
    ...before,
    open: undefined,
    isRefused: false,
    rightsAt: now,
    readDue:
      before.readDue || open?.verb === "read" || (open?.verb === "claim" && (isBlind || !isWanted)),
  };
  const isBack = isWanted && !mayClaim(before);
  if (!isWanted || before.isClosing || (isBlind && !isBack)) return lease;
  const force = isBlind ? undefined : out?.force;
  const again = isBack || out !== undefined ? withWish(lease, "due", force) : lease;
  return { ...again, claim: renewal(lease, now) };
}

function change(
  lease: Lease,
  notice?: HoldNotice,
  mail?: LeaseChange["mail"],
  isEnd = false
): LeaseChange {
  const isLost = notice?.kind === "lost";
  const isSame = isSameWord(lease.said, notice) && !isEnd;
  const isAsked = dueWish(lease) !== undefined || outWish(lease) !== undefined;
  const isOver = isLost && !isAsked && !lease.isClosing;
  const host = isOver ? NO_WISH : lease.host;
  return {
    lease: notice === undefined ? lease : { ...lease, said: notice, holderBy: undefined, host },
    tell: notice === undefined || isSame ? [] : [notice],
    ...(mail === undefined ? {} : { mail }),
  };
}

function isSameWord(said: HoldNotice | undefined, notice: HoldNotice | undefined): boolean {
  if (said?.kind !== "lost" || notice?.kind !== "lost") return said?.kind === notice?.kind;
  return notice.holder === undefined || notice.holder === said.holder;
}

function withoutHold(lease: Lease): Lease {
  return { ...lease, epoch: undefined, standing: "held", leaving: undefined };
}

function mailAfter(lease: Lease, holder?: RoleLeaseHolder | null): LeaseChange["mail"] {
  if (holder) return "drop";
  return lease.epoch === undefined ? undefined : "lose";
}

function toldLost(lease: Lease): LeaseChange {
  return change(
    { ...withoutHold(lease), claim: askedClaim(lease) },
    { kind: "lost" },
    mailAfter(lease)
  );
}

function heldByOther(
  before: Lease,
  holder: RoleLeaseHolder | undefined,
  now: number,
  random: () => number
): LeaseChange {
  const isEnd = outWish(before) !== undefined;
  const lease = isEnd ? withWish(before, "answered") : before;
  const mail = mailAfter(lease, holder);
  const free = { ...withoutHold(lease), claim: askedClaim(lease) };
  if (lease.host.kind === "none") return change(free, undefined, mail);
  if (holder?.session !== lease.me.session) {
    return change(
      free,
      { kind: "lost", ...(holder === undefined ? {} : { holder: holder.session }) },
      mail,
      isEnd
    );
  }
  const claim = lease.claim?.follows === undefined ? free.claim : lease.claim;
  const counted = lease.said?.kind === "pending" ? lease.pendings : 0;
  const pendings = claim === undefined ? counted + 1 : counted;
  const pending: DueClaim = claim ?? {
    at: now + claimPause(pendings, random),
    follows: "pending",
  };
  return change({ ...free, pendings, claim: pending }, { kind: "pending" }, mail);
}

function deny(lease: Lease, readDue: boolean): LeaseChange {
  return change(
    {
      ...withoutHold(withWish(lease, "answered")),
      over: lease.epoch ?? lease.over,
      isRefused: true,
      claim: undefined,
      readDue,
      isUnsure: readDue,
      stray: lease.standing === "lost" ? lease.stray : (lease.epoch ?? lease.stray),
    },
    lease.host.kind === "none" ? undefined : { kind: "not-allowed" },
    mailAfter(lease)
  );
}

function holdOver(lease: Lease, now: number): LeaseChange {
  const { open } = lease;
  const isRelease = open?.verb === "release" && open.epoch === lease.epoch;
  const free = { ...withoutHold(lease), open: isRelease ? undefined : open };
  const isWanted = lease.host.kind === "wish";
  return change(isWanted ? { ...free, claim: renewal(lease, now) } : free, undefined, "lose");
}

function lostOnTheWayOut(lease: Lease): Lease {
  return { ...lease, standing: "lost", over: lease.epoch };
}

function reclaimed(lease: Lease, now: number, random: () => number): Lease {
  return claimSoon({ ...lease, standing: "lost", over: lease.epoch }, now, random);
}

function claimSoon(lease: Lease, now: number, random: () => number): Lease {
  if (lease.claim?.follows === "loss") return lease;
  const streak = streakAt(lease, now);
  const at =
    lease.claim?.at ?? (streak.length === 0 ? now : now + claimPause(streak.length, random));
  return { ...lease, streak, claim: { at, follows: "loss" } };
}

function streakAt({ streak }: Lease, now: number): Lease["streak"] {
  return now - streak.at >= QUIET_MS ? { ...streak, length: 0 } : streak;
}

function renewal({ claim }: Lease, now: number): DueClaim {
  return { ...claim, at: now };
}

function askedClaim(lease: Lease): DueClaim | undefined {
  return (dueWish(lease) ?? outWish(lease)) === undefined ? undefined : lease.claim;
}
