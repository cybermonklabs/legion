import type { SessionRefuseReason } from "@legion/contracts/envoy-native";
import type { Spot } from "./mailbox";
import type { SessionCopyReading } from "./read-session-copy";
import { type Pace, reconnect as reconnectPace } from "./session-waits";

export interface Refusal extends Pace {
  readonly store: string;
  readonly spot: Spot;
  readonly reason: SessionRefuseReason;
}

export interface Refusals {
  readonly pending: ReadonlyMap<string, Refusal>;
  readonly reasons: ReadonlyMap<string, SessionRefuseReason>;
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
  reason: SessionRefuseReason
): Refusals {
  const pending = new Map(state.pending);
  const reasons = new Map(state.reasons);
  pending.set(id, {
    store,
    spot: { seq: spot.seq, log_seq: spot.log_seq, log_id: spot.log_id },
    reason,
  });
  reasons.set(id, reason);
  return { pending, reasons };
}

export function seen(state: Refusals, id: string, store: string, spot: Spot): Refusals {
  const reason = state.reasons.get(id);
  if (reason === undefined || state.pending.has(id)) return state;
  return remember(state, id, store, spot, reason);
}

export function answer(state: Refusals, id: string, store: string): Refusals {
  if (state.pending.get(id)?.store !== store) return state;
  const pending = new Map(state.pending);
  pending.delete(id);
  return { ...state, pending };
}

export function restore(state: Refusals, store: string): Refusals {
  return {
    ...state,
    pending: new Map([...state.pending].filter(([, refusal]) => refusal.store === store)),
  };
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
