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

/** A claim can reach the service this long after it was sent, since each of the service's connections
 *  ends after 10 minutes at the latest. */
const CLAIM_CAN_ARRIVE_MS = 11 * 60_000;
const QUIET_MS = 60_000;
const HOLDER_BY_MS = 5_000;

/** An answer that decides something. The other one only names a pause. */
export type Definite<T> = Exclude<T, RoleCallUnavailable>;

/** One of the calls about who holds the role, of which one at a time is open. */
export type LeaseCall =
  | {
      readonly verb: "claim";
      readonly mode: RoleClaimMode;
      /** A hard claim's alone: the epoch of the holder that the host saw. */
      readonly seen?: bigint;
      /** The session that this one goes on from. */
      readonly previous?: string;
    }
  | { readonly verb: "read" }
  | { readonly verb: "release"; readonly epoch: bigint; readonly mode: RoleReleaseMode };

/** A soft claim that is due. One that was `asked` goes for the host's word, whatever an older call still
 *  says. One that is `renewed` goes for a new connection, new rights or a heartbeat. One that `follows` a
 *  lost lease or stands beside another live process keeps a growing distance to the one before it. */
interface DueClaim {
  readonly at: number;
  readonly why: "asked" | "renewed" | "follows";
}

/**
 * Whether the session holds one role, and with which epoch. Nothing else changes that. What is still
 * to be asked stays here until a definite answer ends it, so no lost answer, new connection or change
 * of rights can drop it.
 */
export interface Lease {
  readonly me: { readonly session: string; readonly process: string };
  /** The host's word alone. The session claims no role that it does not want. */
  readonly wanted: boolean;
  /** The epoch of the hold, if there is one. */
  readonly epoch: bigint | undefined;
  /** The service has no lease for that epoch any more, so no call may name it before a new claim. */
  readonly stale: boolean;
  /** The host has let the role go. Its release goes once the receipts have. */
  readonly leaving: RoleReleaseMode | undefined;
  /** An epoch that the session has at the service and must not have. */
  readonly drop: bigint | undefined;
  readonly force: { readonly seen: bigint | undefined } | undefined;
  readonly previous: string | undefined;
  readonly claim: DueClaim | undefined;
  /** How many of those went in a row, and when the last one did. */
  readonly row: { readonly length: number; readonly at: number };
  readonly check: boolean;
  /** By then the host is told that the role is gone, with its holder or without. */
  readonly holderBy: number | undefined;
  readonly open: LeaseCall | undefined;
  /** The present rights do not allow the role. */
  readonly denied: boolean;
  readonly claimedAt: number;
  readonly rightsAt: number;
  readonly said: HoldNotice | undefined;
}

/** `mail` says that the role's mail is held anew or no longer. */
export interface LeaseChange {
  readonly lease: Lease;
  readonly tell: readonly HoldNotice[];
  readonly mail?: "hold" | "lose";
}

export function newLease(me: Lease["me"]): Lease {
  return {
    me,
    wanted: false,
    epoch: undefined,
    stale: false,
    leaving: undefined,
    drop: undefined,
    force: undefined,
    previous: undefined,
    claim: undefined,
    row: { length: 0, at: Number.NEGATIVE_INFINITY },
    check: false,
    holderBy: undefined,
    open: undefined,
    denied: false,
    claimedAt: Number.NEGATIVE_INFINITY,
    rightsAt: Number.NEGATIVE_INFINITY,
    said: undefined,
  };
}

/** The host wants the role, and takes it only if nobody live has it. */
export function want(lease: Lease, now: number, previous?: string): Lease {
  return {
    ...lease,
    wanted: true,
    leaving: lease.epoch === undefined ? undefined : lease.leaving,
    previous: previous ?? lease.previous,
    claim: { at: now, why: "asked" },
    denied: false,
    said: lease.epoch === undefined ? undefined : lease.said,
  };
}

/** The host takes the role from whoever has it with the epoch `seen`. */
export function take(lease: Lease, seen: bigint | undefined): Lease {
  return {
    ...lease,
    wanted: true,
    leaving: lease.epoch === undefined ? undefined : lease.leaving,
    force: { seen },
    claim: undefined,
    denied: false,
    said: undefined,
  };
}

/** The host lets the role go. */
export function giveUp(lease: Lease, mode: RoleReleaseMode): Lease {
  const canBeHeld = lease.epoch !== undefined || lease.open?.verb === "claim";
  return {
    ...lease,
    wanted: false,
    leaving: canBeHeld ? mode : undefined,
    force: undefined,
    claim: undefined,
    holderBy: undefined,
    said: undefined,
  };
}

/** Whether nothing of a role that the host let go is left at the service, as far as the session knows. */
export function isGone(lease: Lease): boolean {
  return lease.epoch === undefined && lease.drop === undefined && lease.open?.verb !== "claim";
}

/** `settled` says that no receipt of the role waits for its answer. `at` is when a claim is due. */
export function nextCall(
  lease: Lease,
  now: number,
  settled: boolean
): { readonly call?: LeaseCall; readonly at?: number } {
  if (lease.open !== undefined) return {};
  if (lease.drop !== undefined) {
    return { call: { verb: "release", epoch: lease.drop, mode: "release" } };
  }
  if (lease.leaving !== undefined && lease.epoch !== undefined) {
    return settled ? { call: { verb: "release", epoch: lease.epoch, mode: lease.leaving } } : {};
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

export function sent(lease: Lease, call: LeaseCall, now: number): Lease {
  if (call.verb === "read") return { ...lease, open: call, check: false };
  if (call.verb === "release") return { ...lease, open: call };
  return {
    ...lease,
    open: call,
    claimedAt: now,
    claim: undefined,
    row: lease.claim?.why === "follows" ? { length: lease.row.length + 1, at: now } : lease.row,
  };
}

/** What goes out in place of the open call when its answer does not come. */
export function again(lease: Lease): { readonly lease: Lease; readonly call: LeaseCall } {
  const { open } = lease;
  if (open === undefined) throw new Error("no call about the role is open");
  if (open.verb !== "claim") return { lease, call: open };
  const blind = open.mode === "hard" && open.seen === undefined;
  if (lease.wanted && !lease.denied && !blind) return { lease, call: open };
  return { lease: { ...lease, force: undefined }, call: { verb: "read" } };
}

export function claimAnswered(
  before: Lease,
  answer: Definite<RoleClaimAnswer>,
  now: number,
  random: () => number
): LeaseChange {
  const lease: Lease = { ...before, open: undefined, force: undefined };
  if (answer.result === "held") {
    const { holder_epoch: epoch } = answer;
    const held: Lease = {
      ...lease,
      previous: undefined,
      claim: undefined,
      check: false,
      holderBy: undefined,
      stale: false,
    };
    const mail = epoch !== lease.epoch || lease.stale ? "hold" : undefined;
    if (lease.leaving !== undefined) return change({ ...held, epoch }, undefined, mail);
    if (!lease.wanted) return change({ ...held, drop: epoch });
    return change({ ...held, epoch, denied: false }, { kind: "held", epoch }, mail);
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
  const lease: Lease = { ...before, open: undefined, holderBy: undefined };
  const isAfterLoss = before.holderBy !== undefined && asked(lease) === undefined;
  if (answer.result === "not_allowed") return lease.wanted ? deny(lease, false) : change(lease);
  if (answer.result === "no_lease") {
    if (isAfterLoss) return gone(lease);
    if (lease.epoch !== undefined) return change(leaseLost(lease, now, random));
    const free = lease.wanted && !lease.denied && lease.said?.kind !== "lost";
    return change(free ? claimSoon(lease, now, random) : { ...lease, leaving: undefined });
  }
  const { holder, holder_epoch: epoch } = answer;
  if (holder?.session !== lease.me.session || holder.client_instance_id !== lease.me.process) {
    const saysNothing = !lease.wanted || lease.denied || lease.force !== undefined;
    if (lease.epoch === undefined && saysNothing) return change({ ...lease, leaving: undefined });
    if (asked(lease) !== undefined) return change(unheld(lease), undefined, lost(lease));
    return heldByOther(lease, holder ?? undefined, now, random);
  }
  if (holder.handed_back)
    return change(lease.wanted ? { ...lease, claim: { at: now, why: "renewed" } } : lease);
  if (epoch === lease.epoch) return change(lease);
  if (lease.leaving !== undefined) return change({ ...lease, epoch }, undefined, "hold");
  return change(
    lease.wanted && !lease.denied
      ? { ...lease, claim: { at: now, why: "renewed" } }
      : { ...lease, drop: epoch }
  );
}

/** A release has its answer: done, or nothing was left to release. */
export function released(lease: Lease, now: number): LeaseChange {
  const { open } = lease;
  const dropped: Lease = { ...lease, open: undefined, drop: undefined };
  if (open?.verb !== "release" || open.epoch !== lease.epoch) return change(dropped);
  return left(dropped, now);
}

/** A call that named `epoch` was answered that the role has no lease. */
export function claimAgain(
  lease: Lease,
  epoch: bigint,
  now: number,
  random: () => number
): LeaseChange {
  if (lease.epoch !== epoch) return change(lease);
  return lease.leaving === undefined ? change(leaseLost(lease, now, random)) : left(lease, now);
}

/** A call that named `epoch` was answered that another one holds the role, or nobody. */
export function superseded(lease: Lease, epoch: bigint, now: number): LeaseChange {
  if (lease.epoch !== epoch) return change(lease);
  if (lease.leaving !== undefined) return left(lease, now);
  return {
    lease: { ...unheld(lease), claim: asked(lease), check: true, holderBy: now + HOLDER_BY_MS },
    tell: [],
    mail: "lose",
  };
}

/** A call that named `epoch` was answered that the rights do not allow the role. */
export function notAllowed(lease: Lease, epoch: bigint): LeaseChange {
  return lease.epoch === epoch ? deny(lease, true) : change(lease);
}

/** The time that `holderBy` names has come. */
export function holderBy(lease: Lease, now: number): LeaseChange {
  if (lease.holderBy === undefined || now < lease.holderBy) return change(lease);
  return gone({ ...lease, holderBy: undefined });
}

/** The session's heartbeat, at which a role is looked for that a late claim can have brought. */
export function heartbeat(lease: Lease, now: number): Lease {
  if (lease.leaving !== undefined || lease.stale || lease.open?.verb === "read") return lease;
  if (lease.epoch === undefined) {
    return now - lease.claimedAt < CLAIM_CAN_ARRIVE_MS ? { ...lease, check: true } : lease;
  }
  const claims = now - lease.rightsAt < CLAIM_CAN_ARRIVE_MS;
  return claims ? { ...lease, claim: { at: now, why: "renewed" } } : { ...lease, check: true };
}

/** A new connection under the same rights. */
export function connected(lease: Lease, now: number): Lease {
  const held = lease.epoch !== undefined && lease.leaving === undefined && !lease.stale;
  return held && lease.open?.verb !== "claim"
    ? { ...lease, claim: { at: now, why: "renewed" } }
    : lease;
}

/** The session goes on under other rights, so the open call's answer counts no more. */
export function rightsChanged(before: Lease, now: number): Lease {
  const { open } = before;
  const blind = open?.verb === "claim" && open.mode === "hard" && open.seen === undefined;
  const lease: Lease = {
    ...before,
    open: undefined,
    denied: false,
    rightsAt: now,
    force: blind ? undefined : before.force,
    check:
      before.check ||
      open?.verb === "read" ||
      (open?.verb === "claim" && (blind || !before.wanted)),
  };
  const claims = lease.wanted && lease.said?.kind !== "lost";
  return claims && !blind ? { ...lease, claim: { at: now, why: "renewed" } } : lease;
}

function change(lease: Lease, notice?: HoldNotice, mail?: "hold" | "lose"): LeaseChange {
  const told = notice === undefined || sameWord(lease.said, notice);
  return {
    lease: notice === undefined ? lease : { ...lease, said: notice },
    tell: told ? [] : [notice],
    ...(mail === undefined ? {} : { mail }),
  };
}

function sameWord(said: HoldNotice | undefined, notice: HoldNotice): boolean {
  if (said?.kind !== notice.kind) return false;
  return said.kind !== "lost" || notice.kind !== "lost" || said.holder === notice.holder;
}

function unheld(lease: Lease): Lease {
  return { ...lease, epoch: undefined, stale: false, leaving: undefined };
}

function lost(lease: Lease): "lose" | undefined {
  return lease.epoch === undefined ? undefined : "lose";
}

function gone(lease: Lease): LeaseChange {
  return change({ ...unheld(lease), claim: asked(lease) }, { kind: "lost" }, lost(lease));
}

function heldByOther(
  lease: Lease,
  holder: RoleLeaseHolder | undefined,
  now: number,
  random: () => number
): LeaseChange {
  const mail = lost(lease);
  const free = { ...unheld(lease), claim: asked(lease) };
  if (!lease.wanted) return change(free, undefined, mail);
  if (holder?.session !== lease.me.session) {
    return change(
      free,
      { kind: "lost", ...(holder === undefined ? {} : { holder: holder.session }) },
      mail
    );
  }
  const nth = lease.row.length + 1;
  return change(
    { ...free, claim: free.claim ?? { at: now + claimPause(nth, random), why: "follows" } },
    { kind: "pending" },
    mail
  );
}

function deny(lease: Lease, check: boolean): LeaseChange {
  return change(
    { ...unheld(lease), claim: undefined, denied: true, check, drop: lease.epoch ?? lease.drop },
    { kind: "not-allowed" },
    lost(lease)
  );
}

/** The host has let the role go, and the service has it no more. */
function left(lease: Lease, now: number): LeaseChange {
  const free = unheld(lease);
  return change(
    lease.wanted ? { ...free, claim: { at: now, why: "asked" } } : free,
    undefined,
    "lose"
  );
}

function leaseLost(lease: Lease, now: number, random: () => number): Lease {
  return claimSoon({ ...lease, stale: true }, now, random);
}

/** A claim that follows a lost lease goes at once if the last such claim is a minute old. */
function claimSoon(lease: Lease, now: number, random: () => number): Lease {
  if (lease.claim !== undefined) return lease;
  if (now - lease.row.at >= QUIET_MS) {
    return { ...lease, claim: { at: now, why: "follows" }, row: { ...lease.row, length: 0 } };
  }
  return { ...lease, claim: { at: now + claimPause(lease.row.length, random), why: "follows" } };
}

function asked(lease: Lease): DueClaim | undefined {
  return lease.claim?.why === "asked" ? lease.claim : undefined;
}
