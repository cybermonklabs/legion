import type {
  RoleCallUnavailable,
  RoleClaimAnswer,
  RoleClaimMode,
  RoleLeaseHolder,
  RoleLeaseRead,
  RoleReleaseMode,
} from "@legion/contracts/envoy-native";
import type { HoldNotice } from "./host";
import { claimPause } from "./wait";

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
  readonly isBarred: boolean;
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
    isBarred: false,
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
  const said = lease.said?.kind === "lost" ? lease.said : undefined;
  return { ...wished(lease, { seen }), said };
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
    isBarred: false,
    ...(lease.standing === "lost" ? { over: lease.epoch } : { standing: "held" }),
    leaving: lease.epoch === undefined ? undefined : mode,
    lastRelease: lease.lastRelease && { ...lease.lastRelease, mode },
    claim: undefined,
    holderBy: undefined,
    said: undefined,
  };
}

function mayClaim({ host, isRefused }: Lease): boolean {
  return host.kind === "wish" && !(isRefused && host.state === "answered");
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

export function isGone(lease: Lease): boolean {
  const { epoch, stray, unansweredClaims, claimedAt, readDue, open } = lease;
  const isLooking = claimedAt !== NEVER && (readDue || open?.verb === "read");
  return epoch === undefined && stray === undefined && unansweredClaims === 0 && !isLooking;
}

export function canStillHold(lease: Lease): boolean {
  return !isGone(lease) || lease.claim !== undefined || lease.open !== undefined;
}

export function nextCall(
  lease: Lease,
  now: number,
  settled: boolean
): { readonly call?: LeaseCall; readonly at?: number } {
  if (lease.stray !== undefined) {
    return { call: release(lease, lease.stray) };
  }
  if (lease.leaving !== undefined && lease.epoch !== undefined) {
    if (lease.standing === "lost") return { call: { verb: "read" } };
    return settled ? { call: release(lease, lease.epoch) } : {};
  }
  const isNamed = lease.previous !== undefined && !lease.wasHeld;
  const previous = isNamed ? { previous: lease.previous } : {};
  const force = dueWish(lease)?.force;
  if (force !== undefined) {
    const seen = force.seen === undefined ? {} : { seen: force.seen };
    return { call: { verb: "claim", mode: "hard", ...seen, ...previous } };
  }
  if (lease.readDue) return { call: { verb: "read" } };
  if (lease.claim === undefined) return {};
  if (now < lease.claim.at) return { at: lease.claim.at };
  return { call: { verb: "claim", mode: "soft", ...previous } };
}

function release(lease: Lease, epoch: bigint): LeaseCall {
  const isFreed = lease.isBarred && lease.host.kind === "wish";
  return { verb: "release", epoch, mode: isFreed ? "release" : wordOn(lease, epoch) };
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

export function putOff(lease: Lease): Lease {
  const { open, lastRelease } = lease;
  if (open?.verb === "claim") return { ...lease, unansweredClaims: lease.unansweredClaims - 1 };
  if (open?.verb !== "release" || lastRelease === undefined) return lease;
  return { ...lease, lastRelease: { ...lastRelease, unanswered: lastRelease.unanswered - 1 } };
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
  return lease.unansweredClaims > 0 ? { verb: "read" } : call;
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
    rightsAt: isLast ? NEVER : before.rightsAt,
  };
  if (answer.result === "held") {
    const { holder_epoch: epoch } = answer;
    if (epoch === lease.over) {
      return change({ ...lease, host: granted(lease.host), wasHeld: true });
    }
    const due = dueWish(lease);
    const held: Lease = {
      ...lease,
      host: granted(lease.host),
      wasHeld: true,
      isRefused: false,
      isBarred: false,
      claim: due === undefined ? undefined : lease.claim,
      readDue: false,
      standing: "held",
    };
    const mail = epoch !== lease.epoch || lease.standing !== "held" ? "hold" : undefined;
    if (lease.leaving !== undefined) return change({ ...held, epoch }, undefined, mail);
    if (lease.host.kind === "none") return turnsUp(held, epoch, lease.host.goesBy);
    return change({ ...held, epoch }, { kind: "held" }, mail);
  }
  if (answer.reason === "not_allowed") return notAllowed(lease);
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
    unansweredClaims: 0,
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
      return change(lease, undefined, holder === null ? undefined : "drop");
    }
    if (dueWish(before) !== undefined && (before.holderBy === undefined || holder === null)) {
      return change(withoutHold(lease), undefined, holder === null ? mailOfHold(lease) : "drop");
    }
    const isFree = holder === null && !isLossOpen && (isInPlace || lease.epoch === undefined);
    if (isFree && mayClaim(lease)) {
      return change(claimSoon(withoutHold(lease), now, random), undefined, mailOfHold(lease));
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
  if (lease.host.kind === "none" && !lease.isRefused) {
    return turnsUp(lease, epoch, lease.host.goesBy);
  }
  if (!mayClaim(lease)) return change({ ...lease, stray: epoch });
  return change({ ...renewed, epoch, standing: "kept" }, undefined, "hold");
}

function turnsUp(lease: Lease, epoch: bigint, leaving: RoleReleaseMode): LeaseChange {
  return change({ ...lease, epoch, standing: "held", leaving }, undefined, "hold");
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
    standing: lease.standing === "lost" ? "lost" : "kept",
    leaving: undefined,
    stray: undefined,
    claim: renewal(lease, now),
    open: open?.verb === "release" ? undefined : open,
  });
}

export function claimAgain(lease: Lease, now: number, random: () => number): LeaseChange {
  if (lease.leaving !== undefined) return change(lostOnTheWayOut(lease));
  return change(reclaimed(lease, now, random));
}

export function superseded(before: Lease, now: number): LeaseChange {
  const { open } = before;
  const isSoft = open?.verb === "claim" && open.mode === "soft";
  const isAsked = isSoft && outWish(before) !== undefined;
  const asked = isAsked ? { ...withWish(before, "due"), claim: renewal(before, now) } : before;
  const lease = { ...asked, over: before.epoch };
  if (lease.leaving !== undefined) return change(lostOnTheWayOut(before));
  return {
    lease: {
      ...withoutHold(lease),
      open: isSoft ? undefined : open,
      claim: askedClaim(lease),
      readDue: true,
      holderBy: now + HOLDER_BY_MS,
    },
    tell: [],
    mail: "lose",
  };
}

export function notAllowed(lease: Lease): LeaseChange {
  const { host, lastRelease } = lease;
  const freed: Lease = {
    ...lease,
    host: host.kind === "none" ? NO_WISH : host,
    isBarred: true,
    lastRelease: lastRelease && { ...lastRelease, mode: "release" },
  };
  return deny(freed, true);
}

export function concluded(lease: Lease, now: number): LeaseChange {
  const { leaving, standing, unansweredClaims } = lease;
  if (leaving !== undefined && standing === "lost" && unansweredClaims === 0) {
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
    isBarred: false,
    rightsAt: now,
    readDue:
      before.readDue || open?.verb === "read" || (open?.verb === "claim" && (isBlind || !isWanted)),
  };
  const isBack = isWanted && !mayClaim(before);
  if (!isWanted || (isBlind && !isBack)) return lease;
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
  const isOver = isLost && dueWish(lease) === undefined && outWish(lease) === undefined;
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

function mailOfHold(lease: Lease): "lose" | undefined {
  return lease.epoch === undefined ? undefined : "lose";
}

function toldLost(lease: Lease): LeaseChange {
  return change(
    { ...withoutHold(lease), claim: askedClaim(lease) },
    { kind: "lost" },
    mailOfHold(lease)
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
  const mail = holder === undefined ? mailOfHold(lease) : "drop";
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
      stray: lease.standing === "lost" ? lease.stray : (lease.epoch ?? lease.stray),
    },
    lease.host.kind === "none" ? undefined : { kind: "not-allowed" },
    mailOfHold(lease)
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
  return claimSoon({ ...lease, standing: "lost" }, now, random);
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
