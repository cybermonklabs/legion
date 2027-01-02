import type { SessionRefuseReason } from "@legion/contracts/envoy-native";
import { isOfAnother, shownAt, type Unfinished } from "./mailbox";
import { allOf, type Mailboxes, storeOf } from "./other-mailboxes";
import type { SessionCopyReading } from "./read-session-copy";
import { opened, type Pace, reconnect as reconnectPace } from "./session-waits";

export interface Refusal extends Pace {
  readonly store: string;
  readonly reason: SessionRefuseReason;
}

export interface Refusals {
  readonly pending: ReadonlyMap<string, Refusal>;
  readonly reasons: ReadonlyMap<string, SessionRefuseReason>;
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
    reason,
  });
  reasons.set(id, reason);
  return { pending, reasons, closed };
}

export function seen(state: Refusals, id: string, store: string, now: number): Refusals {
  const reason = state.reasons.get(id);
  if (reason === undefined || state.pending.has(id)) return state;
  return remember(state, id, store, reason, now);
}

/** @internal Each refusal with the number that it can go for now: a mailbox that is no longer read, or of which no page of this connection has come, gives none. */
export function numbered(
  { pending }: Refusals,
  state: Mailboxes
): ReadonlyMap<string, Refusal & Unfinished & { readonly session: string }> {
  return new Map(
    [...pending].flatMap(([id, refusal]) => {
      const shown = allOf(state).flatMap((one) => {
        const spot = one.reading === "none" ? undefined : shownAt(one, id);
        return spot === undefined || one.store === undefined || isOfAnother(one, id, spot.seq)
          ? []
          : [{ ...refusal, spot, store: one.store, session: one.session }];
      });
      const first = shown.find(({ store }) => store === refusal.store) ?? shown[0];
      return first === undefined ? [] : [[id, first]];
    })
  );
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
    if (storeOf(refusal.store) === store) continue;
    pending.delete(id);
    if (refusal.closedUntil !== undefined) closed.set(id, refusal.closedUntil);
  }
  return { ...state, pending, closed };
}

export function close(state: Refusals, id: string, until: number): Refusals {
  const last = state.closed.get(id) ?? until;
  return { ...state, closed: new Map(state.closed).set(id, Math.max(last, until)) };
}

export function paced(
  state: Refusals,
  change: (pace: Refusal, id: string) => Pace & { readonly store?: string }
): Refusals {
  const pending = new Map<string, Refusal>();
  for (const [id, refusal] of state.pending) {
    const { store, reason } = refusal;
    pending.set(id, { store, reason, ...change(refusal, id) });
  }
  return { ...state, pending };
}

export function reconnect(state: Refusals, now: number): Refusals {
  return paced(state, (pace) => reconnectPace(pace, now));
}
