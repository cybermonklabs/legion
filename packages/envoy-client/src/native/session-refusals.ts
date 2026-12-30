import type { SessionRefuseReason } from "@legion/contracts/envoy-native";
import type { Spot } from "./mailbox";
import type { SessionCopyReading } from "./read-session-copy";
import { opened, type Pace, reconnect as reconnectPace } from "./session-waits";

export interface Refusal extends Pace {
  readonly store: string;
  readonly spot: Spot;
  readonly reason: SessionRefuseReason;
}

export interface Refusals {
  readonly pending: ReadonlyMap<string, Refusal>;
  readonly reasons: ReadonlyMap<string, SessionRefuseReason>;
  /** Until when the service has closed a refusal that left `pending` without its answer, while that time still runs. */
  readonly closed: ReadonlyMap<string, number>;
}

export function refusalOf(
  reason: Extract<SessionCopyReading, { readonly kind: "unreadable" }>["reason"]
): SessionRefuseReason {
  return "format" in reason && !Number.isSafeInteger(reason.format)
    ? { kind: reason.kind }
    : reason;
}

export function remember(
  state: Refusals,
  id: string,
  store: string,
  spot: Spot,
  reason: SessionRefuseReason,
  now: number
): Refusals {
  const pending = new Map(state.pending);
  const reasons = new Map(state.reasons);
  const closed = new Map(state.closed);
  const closedUntil = pending.get(id)?.closedUntil ?? closed.get(id);
  closed.delete(id);
  pending.set(id, {
    ...(closedUntil === undefined ? {} : opened({ closedUntil }, now)),
    store,
    spot: { seq: spot.seq, log_seq: spot.log_seq, log_id: spot.log_id },
    reason,
  });
  reasons.set(id, reason);
  return { pending, reasons, closed };
}

export function seen(
  state: Refusals,
  id: string,
  store: string,
  spot: Spot,
  now: number
): Refusals {
  const reason = state.reasons.get(id);
  if (reason === undefined || state.pending.has(id)) return state;
  return remember(state, id, store, spot, reason, now);
}

export function answer(state: Refusals, id: string, store: string): Refusals {
  if (state.pending.get(id)?.store !== store) return state;
  const pending = new Map(state.pending);
  pending.delete(id);
  return { ...state, pending };
}

export function restore(state: Refusals, store: string, now: number): Refusals {
  const pending = new Map(state.pending);
  const closed = new Map([...state.closed].filter(([, until]) => now < until));
  for (const [id, refusal] of pending) {
    if (refusal.store === store) continue;
    pending.delete(id);
    if (refusal.closedUntil !== undefined) closed.set(id, refusal.closedUntil);
  }
  return { ...state, pending, closed };
}

/** The service closes a refusal that is `pending` no more: the message's next one waits, whichever mailbox shows it. */
export function close(state: Refusals, id: string, until: number): Refusals {
  const last = state.closed.get(id) ?? until;
  return { ...state, closed: new Map(state.closed).set(id, Math.max(last, until)) };
}

export function paced(state: Refusals, change: (pace: Refusal, id: string) => Pace): Refusals {
  const pending = new Map<string, Refusal>();
  for (const [id, refusal] of state.pending) {
    const { store, spot, reason } = refusal;
    pending.set(id, { store, spot, reason, ...change(refusal, id) });
  }
  return { ...state, pending };
}

export function reconnect(state: Refusals, now: number): Refusals {
  return paced(state, (pace) => reconnectPace(pace, now));
}
