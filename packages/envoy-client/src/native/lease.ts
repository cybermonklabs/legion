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
  readonly state: "due" | "out" | "ended";
  readonly force?: { readonly seen: bigint | undefined };
  readonly previous?: string;
}

interface NoWish {
  readonly kind: "none";
  readonly goesBy: RoleReleaseMode;
}

const NO_WISH: NoWish = { kind: "none", goesBy: "release" };

export interface Lease {
  readonly me: { readonly session: string; readonly process: string };
  readonly host: Wish | NoWish;
  readonly isRefused: boolean;
  readonly epoch: bigint | undefined;
  readonly stale: boolean;
  readonly voided: boolean;
  readonly leaving: RoleReleaseMode | undefined;
  readonly stray: bigint | undefined;
  readonly lastRelease: { readonly epoch: bigint; readonly mode: RoleReleaseMode } | undefined;
  readonly claim: DueClaim | undefined;
  readonly streak: { readonly length: number; readonly at: number };
  readonly pendings: number;
  readonly readDue: boolean;
  readonly holderBy: number | undefined;
  readonly open: LeaseCall | undefined;
  readonly claimedAt: number;
  readonly lookedAt: number;
  readonly rightsAt: number;
  readonly said: HoldNotice | undefined;
}

export interface LeaseChange {
  readonly lease: Lease;
  readonly tell: readonly HoldNotice[];
  readonly mail?: "hold" | "lose";
}

export function newLease(me: Lease["me"]): Lease {
  return {
    me,
    host: NO_WISH,
    isRefused: false,
    epoch: undefined,
    stale: false,
    voided: false,
    leaving: undefined,
    stray: undefined,
    lastRelease: undefined,
    claim: undefined,
    streak: { length: 0, at: NEVER },
    pendings: 0,
    readDue: false,
    holderBy: undefined,
    open: undefined,
    claimedAt: NEVER,
    lookedAt: NEVER,
    rightsAt: NEVER,
    said: undefined,
  };
}

export function want(lease: Lease, now: number, previous?: string): Lease {
  return {
    ...wished(lease, { previous }),
    claim: renewal(lease, now),
    said: lease.epoch === undefined ? undefined : lease.said,
  };
}

export function take(lease: Lease, seen: bigint | undefined): Lease {
  return { ...wished(lease, { force: { seen } }), said: undefined };
}

function wished(lease: Lease, wish: Pick<Wish, "force" | "previous">): Lease {
  const before = lease.host.kind === "wish" ? lease.host.previous : undefined;
  return {
    ...lease,
    host: { kind: "wish", state: "due", ...wish, previous: wish.previous ?? before },
    leaving: lease.epoch === undefined ? undefined : lease.leaving,
  };
}

export function giveUp(lease: Lease, mode: RoleReleaseMode): Lease {
  const canBeHeld = lease.epoch !== undefined || lease.open?.verb === "claim";
  return {
    ...lease,
    host: { kind: "none", goesBy: mode },
    leaving: canBeHeld ? mode : undefined,
    lastRelease: lease.lastRelease && { ...lease.lastRelease, mode },
    claim: undefined,
    holderBy: undefined,
    said: undefined,
  };
}

export function claims({ host, isRefused }: Lease): boolean {
  return host.kind === "wish" && !(isRefused && host.state === "ended");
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
  return lease.epoch === undefined && lease.stray === undefined && lease.open?.verb !== "claim";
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
    return settled ? { call: release(lease, lease.epoch) } : {};
  }
  const named = lease.host.kind === "wish" ? lease.host.previous : undefined;
  const previous = named === undefined ? {} : { previous: named };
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
    return { ...lease, open: call, lastRelease: { epoch, mode: wordOn(lease, epoch) } };
  }
  const due = dueWish(lease);
  return {
    ...(due === undefined ? lease : withWish(lease, "out", due.force)),
    open: call,
    claimedAt: now,
    claim: undefined,
    streak:
      lease.claim?.follows === "loss" ? { length: lease.streak.length + 1, at: now } : lease.streak,
  };
}

export function again(open: LeaseCall, lease: Lease, now: number, settled: boolean): LeaseCall {
  if (open.verb === "release") return release(lease, open.epoch);
  const { call } = nextCall(lease, now, settled);
  if (call?.verb === "release") return call;
  if (open.verb === "read") return open;
  if (dueWish(lease) !== undefined) return call ?? { verb: "read" };
  const blind = open.mode === "hard" && open.seen === undefined;
  return claims(lease) && !blind ? open : { verb: "read" };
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
    rightsAt: isLast ? NEVER : before.rightsAt,
  };
  if (answer.result === "held") {
    const { holder_epoch: epoch } = answer;
    const due = dueWish(lease);
    const held: Lease = {
      ...lease,
      host: holds(lease.host),
      isRefused: false,
      claim: due === undefined ? undefined : lease.claim,
      pendings: 0,
      readDue: false,
      stale: false,
      voided: false,
    };
    const mail = epoch !== lease.epoch || lease.stale ? "hold" : undefined;
    if (lease.leaving !== undefined) return change({ ...held, epoch }, undefined, mail);
    if (lease.host.kind === "none") return change({ ...lease, stray: epoch });
    return change({ ...held, epoch }, { kind: "held" }, mail);
  }
  if (answer.reason === "not_allowed") {
    if (lease.host.kind === "wish") return deny(lease, true);
    return change({ ...lease, isRefused: true, readDue: true });
  }
  return heldByOther(lease, answer.holder, now, random);
}

export function readAnswered(
  before: Lease,
  answer: Definite<RoleLeaseRead>,
  now: number,
  random: () => number
): LeaseChange {
  const isInPlace = outWish(before) !== undefined;
  const isMine = answer.result === "lease" && isHeldBy(before.me, answer.holder);
  const isLast = before.lookedAt - before.claimedAt >= CLAIM_CAN_ARRIVE_MS;
  const lease: Lease = {
    ...(isInPlace ? withWish(before, "due") : before),
    open: undefined,
    claimedAt: isLast && !isMine ? NEVER : before.claimedAt,
  };
  const isLossOpen = before.holderBy !== undefined && dueWish(lease) === undefined;
  if (answer.result === "not_allowed") {
    return lease.host.kind === "wish" ? deny(lease, false) : change({ ...lease, isRefused: true });
  }
  if (answer.result === "no_lease") {
    if (isLossOpen) return toldLost(lease);
    if (lease.epoch !== undefined) {
      return change(lease.leaving === undefined ? reclaimed(lease, now, random) : lease);
    }
    return change(claims(lease) ? claimSoon(lease, now, random) : { ...lease, leaving: undefined });
  }
  const { holder, holder_epoch: epoch } = answer;
  if (!isHeldBy(lease.me, holder)) {
    if (lease.epoch === undefined && !claims(lease))
      return change({ ...lease, leaving: undefined });
    if (dueWish(before) !== undefined)
      return change(withoutHold(lease), undefined, mailOfHold(lease));
    const isFree = holder === null && !isLossOpen && (isInPlace || lease.epoch === undefined);
    if (isFree && claims(lease)) {
      return change(claimSoon(withoutHold(lease), now, random), undefined, mailOfHold(lease));
    }
    return heldByOther({ ...lease, host: before.host }, holder ?? undefined, now, random);
  }
  const renewed = { ...lease, claim: renewal(lease, now) };
  if (holder.handed_back) return change(claims(lease) ? renewed : lease);
  if (epoch === lease.epoch) {
    const isUnclaimed = claims(lease) && (lease.stale || isInPlace) && lease.claim === undefined;
    return change(isUnclaimed ? renewed : lease);
  }
  if (lease.leaving !== undefined) return change({ ...lease, epoch }, undefined, "hold");
  if (!claims(lease)) return change({ ...lease, stray: epoch });
  return change({ ...renewed, host: holds(lease.host) });
}

function holds(host: Lease["host"]): Lease["host"] {
  if (host.kind === "none") return host;
  const { previous: _, ...wish } = host;
  return wish.state === "out" ? { kind: "wish", state: "ended" } : wish;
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

export function kept(lease: Lease, epoch: bigint, now: number): LeaseChange {
  const { host, open } = lease;
  const wish = host.kind === "wish" ? host : undefined;
  const seen = wish?.force?.seen;
  const isOfOther = seen !== undefined && seen !== epoch;
  return change({
    ...(wish === undefined || isOfOther ? lease : withWish(lease, wish.state)),
    epoch,
    stale: true,
    leaving: undefined,
    stray: undefined,
    claim: renewal(lease, now),
    open: open?.verb === "release" ? undefined : open,
  });
}

export function claimAgain(lease: Lease, now: number, random: () => number): LeaseChange {
  if (lease.leaving !== undefined) return holdOver(lease, now);
  return change({ ...reclaimed(lease, now, random), voided: true });
}

export function superseded(lease: Lease, now: number): LeaseChange {
  if (lease.leaving !== undefined) return holdOver(lease, now);
  return {
    lease: {
      ...withoutHold(lease),
      claim: askedClaim(lease),
      readDue: true,
      holderBy: now + HOLDER_BY_MS,
    },
    tell: [],
    mail: "lose",
  };
}

export function notAllowed(lease: Lease): LeaseChange {
  return deny(lease, true);
}

export function holderBy(lease: Lease, now: number): LeaseChange {
  if (lease.holderBy === undefined || now < lease.holderBy) return change(lease);
  return toldLost(lease);
}

export function heartbeat(lease: Lease, now: number): Lease {
  if (lease.stale || lease.open?.verb === "read") return lease;
  if (lease.epoch === undefined) {
    return lease.claimedAt === NEVER ? lease : { ...lease, readDue: true };
  }
  if (lease.leaving !== undefined) return lease;
  return lease.rightsAt === NEVER
    ? { ...lease, readDue: true }
    : { ...lease, claim: renewal(lease, now) };
}

export function connected(lease: Lease, now: number): Lease {
  const held = lease.epoch !== undefined && lease.leaving === undefined && !lease.stale;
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
  if (!isWanted || isBlind) return lease;
  const again = out === undefined ? lease : withWish(lease, "due", out.force);
  return { ...again, claim: renewal(lease, now) };
}

function change(
  lease: Lease,
  notice?: HoldNotice,
  mail?: "hold" | "lose",
  isEnd = false
): LeaseChange {
  const isLost = notice?.kind === "lost";
  const isSame = lease.said?.kind === notice?.kind && !isEnd;
  const isOver = isLost && dueWish(lease) === undefined && outWish(lease) === undefined;
  const host = isOver ? NO_WISH : lease.host;
  return {
    lease: notice === undefined ? lease : { ...lease, said: notice, holderBy: undefined, host },
    tell: notice === undefined || isSame ? [] : [notice],
    ...(mail === undefined ? {} : { mail }),
  };
}

function withoutHold(lease: Lease): Lease {
  return { ...lease, epoch: undefined, stale: false, voided: false, leaving: undefined };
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
  const lease = isEnd ? withWish(before, "ended") : before;
  const mail = mailOfHold(lease);
  const free = { ...withoutHold(lease), claim: askedClaim(lease), pendings: 0 };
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
  const pendings = claim === undefined ? lease.pendings + 1 : lease.pendings;
  const pending: DueClaim = claim ?? {
    at: now + claimPause(pendings, random),
    follows: "pending",
  };
  return change({ ...free, pendings, claim: pending }, { kind: "pending" }, mail);
}

function deny(lease: Lease, readDue: boolean): LeaseChange {
  return change(
    {
      ...withoutHold(withWish(lease, "ended")),
      isRefused: true,
      claim: undefined,
      readDue,
      stray: lease.epoch ?? lease.stray,
    },
    { kind: "not-allowed" },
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

function reclaimed(lease: Lease, now: number, random: () => number): Lease {
  return claimSoon({ ...lease, stale: true }, now, random);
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
