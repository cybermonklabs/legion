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
  readonly follows: boolean;
}

export interface Lease {
  readonly me: { readonly session: string; readonly process: string };
  readonly wanted: boolean;
  /** The host's own request: due, or sent in a claim that has no definite answer yet. */
  readonly asked: "no" | "due" | "sent";
  readonly epoch: bigint | undefined;
  readonly stale: boolean;
  /** The service answered `claim_again` for the epoch, so its release waits for nothing. */
  readonly voided: boolean;
  readonly leaving: RoleReleaseMode | undefined;
  /** How the host last let the role go, for an epoch that a late claim gives after that. */
  readonly goesBy: RoleReleaseMode;
  readonly drop: bigint | undefined;
  /** The last release that went out and has no definite answer, with the host's last word on it. */
  readonly tried: { readonly epoch: bigint; readonly mode: RoleReleaseMode } | undefined;
  readonly force: { readonly seen: bigint | undefined } | undefined;
  readonly previous: string | undefined;
  readonly claim: DueClaim | undefined;
  readonly row: { readonly length: number; readonly at: number };
  readonly check: boolean;
  readonly holderBy: number | undefined;
  readonly open: LeaseCall | undefined;
  readonly denied: boolean;
  /** When the last claim went out that can still arrive, and make the session a holder. */
  readonly claimedAt: number;
  readonly lookedAt: number;
  /** When the rights changed, while a claim of the older ones can still arrive. */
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
    wanted: false,
    asked: "no",
    epoch: undefined,
    stale: false,
    voided: false,
    leaving: undefined,
    goesBy: "release",
    drop: undefined,
    tried: undefined,
    force: undefined,
    previous: undefined,
    claim: undefined,
    row: { length: 0, at: NEVER },
    check: false,
    holderBy: undefined,
    open: undefined,
    denied: false,
    claimedAt: NEVER,
    lookedAt: NEVER,
    rightsAt: NEVER,
    said: undefined,
  };
}

export function want(lease: Lease, now: number, previous?: string): Lease {
  return {
    ...lease,
    wanted: true,
    asked: "due",
    leaving: lease.epoch === undefined ? undefined : lease.leaving,
    goesBy: "release",
    force: undefined,
    previous: previous ?? lease.previous,
    claim: renewal(lease, now),
    denied: false,
    said: lease.epoch === undefined ? undefined : lease.said,
  };
}

export function take(lease: Lease, seen: bigint | undefined): Lease {
  return {
    ...lease,
    wanted: true,
    asked: "due",
    leaving: lease.epoch === undefined ? undefined : lease.leaving,
    goesBy: "release",
    force: { seen },
    denied: false,
    said: undefined,
  };
}

export function giveUp(lease: Lease, mode: RoleReleaseMode): Lease {
  const canBeHeld = lease.epoch !== undefined || lease.open?.verb === "claim";
  return {
    ...lease,
    wanted: false,
    asked: "no",
    leaving: canBeHeld ? mode : undefined,
    goesBy: mode,
    tried: lease.tried && { ...lease.tried, mode },
    force: undefined,
    claim: undefined,
    holderBy: undefined,
    said: undefined,
  };
}

export function isGone(lease: Lease): boolean {
  return lease.epoch === undefined && lease.drop === undefined && lease.open?.verb !== "claim";
}

export function nextCall(
  lease: Lease,
  now: number,
  settled: boolean
): { readonly call?: LeaseCall; readonly at?: number } {
  if (lease.drop !== undefined) {
    return { call: release(lease, lease.drop, lease.goesBy) };
  }
  if (lease.leaving !== undefined && lease.epoch !== undefined) {
    return settled ? { call: release(lease, lease.epoch, lease.leaving) } : {};
  }
  const previous = lease.previous === undefined ? {} : { previous: lease.previous };
  if (lease.force !== undefined) {
    const { seen } = lease.force;
    return {
      call: { verb: "claim", mode: "hard", ...(seen === undefined ? {} : { seen }), ...previous },
    };
  }
  if (lease.check) return { call: { verb: "read" } };
  if (lease.claim === undefined) return {};
  if (now < lease.claim.at) return { at: lease.claim.at };
  return { call: { verb: "claim", mode: "soft", ...previous } };
}

function release({ tried }: Lease, epoch: bigint, mode: RoleReleaseMode): LeaseCall {
  return { verb: "release", epoch, mode: tried?.epoch === epoch ? tried.mode : mode };
}

export function sent(lease: Lease, call: LeaseCall, now: number): Lease {
  if (call.verb === "read") return { ...lease, open: call, check: false, lookedAt: now };
  if (call.verb === "release") {
    return { ...lease, open: call, tried: { epoch: call.epoch, mode: call.mode } };
  }
  return {
    ...lease,
    open: call,
    asked: lease.asked === "no" ? "no" : "sent",
    claimedAt: now,
    force: undefined,
    claim: undefined,
    row: lease.claim?.follows ? { length: lease.row.length + 1, at: now } : lease.row,
  };
}

/** What goes out in place of `open`, a call that got no answer. */
export function again(open: LeaseCall, lease: Lease, now: number, settled: boolean): LeaseCall {
  if (open.verb === "release") return release(lease, open.epoch, open.mode);
  const { call } = nextCall(lease, now, settled);
  if (call?.verb === "release") return call;
  if (open.verb === "read") return open;
  if (lease.asked === "due") return call ?? { verb: "read" };
  const blind = open.mode === "hard" && open.seen === undefined;
  return lease.wanted && !lease.denied && !blind ? open : { verb: "read" };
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
    const held: Lease = {
      ...lease,
      asked: "no",
      force: undefined,
      previous: undefined,
      claim: undefined,
      check: false,
      holderBy: undefined,
      stale: false,
      voided: false,
      tried: undefined,
    };
    const mail = epoch !== lease.epoch || lease.stale ? "hold" : undefined;
    if (lease.leaving !== undefined) return change({ ...held, epoch }, undefined, mail);
    if (!lease.wanted) return change({ ...lease, drop: epoch });
    return change({ ...held, epoch, denied: false }, { kind: "held", epoch }, mail);
  }
  if (answer.reason === "not_allowed") {
    return lease.wanted ? deny(lease, true) : change({ ...lease, check: true });
  }
  return heldByOther(lease, answer.holder, now, random);
}

export function readAnswered(
  before: Lease,
  answer: Definite<RoleLeaseRead>,
  now: number,
  random: () => number
): LeaseChange {
  const isLast = before.lookedAt - before.claimedAt >= CLAIM_CAN_ARRIVE_MS;
  const lease: Lease = {
    ...before,
    open: undefined,
    claimedAt: isLast ? NEVER : before.claimedAt,
  };
  const isAfterLoss = before.holderBy !== undefined && lease.asked === "no";
  if (answer.result === "not_allowed") return lease.wanted ? deny(lease, false) : change(lease);
  if (answer.result === "no_lease") {
    if (isAfterLoss) return gone(lease);
    if (lease.epoch !== undefined) {
      return change(lease.leaving === undefined ? leaseLost(lease, now, random) : lease);
    }
    const free = lease.wanted && !lease.denied;
    return change(free ? claimSoon(lease, now, random) : { ...lease, leaving: undefined });
  }
  const { holder, holder_epoch: epoch } = answer;
  if (holder?.session !== lease.me.session || holder.client_instance_id !== lease.me.process) {
    if (lease.epoch === undefined && lease.denied) return change({ ...lease, leaving: undefined });
    if (lease.asked === "due") return change(unheld(lease), undefined, lost(lease));
    const isFree = holder === null && lease.epoch === undefined && !isAfterLoss;
    if (isFree && lease.wanted) return change(claimSoon(lease, now, random));
    return heldByOther(lease, holder ?? undefined, now, random);
  }
  const claims = lease.wanted && !lease.denied;
  if (holder.handed_back) return change(claims ? { ...lease, claim: renewal(lease, now) } : lease);
  if (epoch === lease.epoch) {
    const isUnclaimed = claims && lease.stale && lease.claim === undefined;
    return change(isUnclaimed ? { ...lease, claim: renewal(lease, now) } : lease);
  }
  if (lease.leaving !== undefined) return change({ ...lease, epoch }, undefined, "hold");
  return change(claims ? { ...lease, claim: renewal(lease, now) } : { ...lease, drop: epoch });
}

export function released(lease: Lease, now: number): LeaseChange {
  const { open } = lease;
  const dropped: Lease = { ...lease, open: undefined, drop: undefined, tried: undefined };
  if (open?.verb !== "release" || open.epoch !== lease.epoch) return change(dropped);
  return left(dropped, now);
}

/** The lease of a role that the host wants again, and whose release under `epoch` never took effect.
 * A soft claim renews it, also where the host asked by force: the session is the holder. */
export function kept(lease: Lease, epoch: bigint, now: number): LeaseChange {
  const { force, open } = lease;
  const isOfOther = force?.seen !== undefined && force.seen !== epoch;
  return change({
    ...lease,
    epoch,
    stale: true,
    leaving: undefined,
    drop: undefined,
    force: isOfOther ? force : undefined,
    claim: renewal(lease, now),
    open: open?.verb === "release" ? undefined : open,
  });
}

export function claimAgain(lease: Lease, now: number, random: () => number): LeaseChange {
  if (lease.leaving !== undefined) return left(lease, now);
  return change({ ...leaseLost(lease, now, random), voided: true });
}

export function superseded(lease: Lease, now: number): LeaseChange {
  if (lease.leaving !== undefined) return left(lease, now);
  return {
    lease: {
      ...unheld(lease),
      claim: askedClaim(lease),
      check: true,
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
  return gone(lease);
}

export function heartbeat(lease: Lease, now: number): Lease {
  if (lease.stale || lease.open?.verb === "read") return lease;
  if (lease.epoch === undefined) {
    return lease.claimedAt === NEVER ? lease : { ...lease, check: true };
  }
  if (lease.leaving !== undefined) return lease;
  return lease.rightsAt === NEVER
    ? { ...lease, check: true }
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
  const { open } = before;
  const isHard = before.wanted && open?.verb === "claim" && open.mode === "hard";
  const hard = isHard ? open : undefined;
  const blind = hard !== undefined && hard.seen === undefined;
  const lease: Lease = {
    ...before,
    open: undefined,
    denied: false,
    rightsAt: now,
    force: hard?.seen === undefined || before.asked === "due" ? before.force : { seen: hard.seen },
    check:
      before.check ||
      open?.verb === "read" ||
      (open?.verb === "claim" && (blind || !before.wanted)),
  };
  if (!lease.wanted || blind) return lease;
  return { ...lease, asked: lease.asked === "no" ? "no" : "due", claim: renewal(lease, now) };
}

function change(lease: Lease, notice?: HoldNotice, mail?: "hold" | "lose"): LeaseChange {
  const told = notice === undefined || lease.said?.kind === notice.kind;
  const isLost = notice?.kind === "lost";
  const wanted = lease.wanted && (!isLost || lease.asked !== "no");
  return {
    lease: notice === undefined ? lease : { ...lease, said: notice, holderBy: undefined, wanted },
    tell: told ? [] : [notice],
    ...(mail === undefined ? {} : { mail }),
  };
}

function unheld(lease: Lease): Lease {
  return { ...lease, epoch: undefined, stale: false, voided: false, leaving: undefined };
}

function lost(lease: Lease): "lose" | undefined {
  return lease.epoch === undefined ? undefined : "lose";
}

function gone(lease: Lease): LeaseChange {
  return change({ ...unheld(lease), claim: askedClaim(lease) }, { kind: "lost" }, lost(lease));
}

function heldByOther(
  before: Lease,
  holder: RoleLeaseHolder | undefined,
  now: number,
  random: () => number
): LeaseChange {
  const lease: Lease = { ...before, asked: before.asked === "due" ? "due" : "no" };
  const mail = lost(lease);
  const free = { ...unheld(lease), claim: askedClaim(lease) };
  if (!lease.wanted) return change(free, undefined, mail);
  if (holder?.session !== lease.me.session) {
    return change(
      free,
      { kind: "lost", ...(holder === undefined ? {} : { holder: holder.session }) },
      mail
    );
  }
  const waiting = lease.claim?.follows ? lease.claim : free.claim;
  const nth = lease.row.length + 1;
  return change(
    { ...free, claim: waiting ?? { at: now + claimPause(nth, random), follows: true } },
    { kind: "pending" },
    mail
  );
}

function deny(lease: Lease, check: boolean): LeaseChange {
  return change(
    {
      ...unheld(lease),
      asked: "no",
      force: undefined,
      claim: undefined,
      denied: true,
      check,
      drop: lease.epoch ?? lease.drop,
      goesBy: "release",
      tried: undefined,
    },
    { kind: "not-allowed" },
    lost(lease)
  );
}

function left(lease: Lease, now: number): LeaseChange {
  const { open } = lease;
  const isRelease = open?.verb === "release" && open.epoch === lease.epoch;
  const free = { ...unheld(lease), open: isRelease ? undefined : open };
  return change(lease.wanted ? { ...free, claim: renewal(lease, now) } : free, undefined, "lose");
}

function leaseLost(lease: Lease, now: number, random: () => number): Lease {
  return claimSoon({ ...lease, stale: true }, now, random);
}

function claimSoon(lease: Lease, now: number, random: () => number): Lease {
  if (lease.claim?.follows) return lease;
  const isQuiet = now - lease.row.at >= QUIET_MS;
  const row = isQuiet ? { ...lease.row, length: 0 } : lease.row;
  const at = lease.claim?.at ?? (isQuiet ? now : now + claimPause(row.length, random));
  return { ...lease, row, claim: { at, follows: true } };
}

function renewal({ claim }: Lease, now: number): DueClaim {
  return { at: now, follows: claim?.follows ?? false };
}

function askedClaim(lease: Lease): DueClaim | undefined {
  return lease.asked === "no" ? undefined : lease.claim;
}
