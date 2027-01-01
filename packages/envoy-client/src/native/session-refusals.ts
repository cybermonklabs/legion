import type { SessionRefuseReason } from "@legion/contracts/envoy-native";
import { isOfAnother, shownAt, type Unfinished } from "./mailbox";
import { type Mailboxes, mailboxOf, storeOf } from "./other-mailboxes";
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

/** @internal Without a mailbox that is read and has the message, only the reason stays, until a page shows it again. */
export function remember(
  state: Refusals,
  id: string,
  store: string | undefined,
  reason: SessionRefuseReason,
  now: number
): Refusals {
  const reasons = new Map(state.reasons).set(id, reason);
  if (store === undefined) return { ...state, reasons };
  const pending = new Map(state.pending);
  const closed = new Map(state.closed);
  const closedUntil = pending.get(id)?.closedUntil ?? closed.get(id);
  closed.delete(id);
  pending.set(id, {
    ...(closedUntil === undefined ? {} : opened({ closedUntil }, now)),
    store,
    reason,
  });
  return { pending, reasons, closed };
}

export function seen(state: Refusals, id: string, store: string, now: number): Refusals {
  const reason = state.reasons.get(id);
  if (reason === undefined || state.pending.has(id)) return state;
  return remember(state, id, store, reason, now);
}

export function numbered(
  { pending }: Refusals,
  state: Mailboxes
): ReadonlyMap<string, Refusal & Unfinished & { readonly session: string }> {
  return new Map(
    [...pending].flatMap(([id, refusal]) => {
      const mailbox = mailboxOf(state, refusal.store);
      if (mailbox === undefined) return [];
      const spot = shownAt(mailbox, id);
      return spot === undefined || isOfAnother(mailbox, id, spot.seq)
        ? []
        : [[id, { ...refusal, spot, session: mailbox.session }]];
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

export function paced(state: Refusals, change: (pace: Refusal, id: string) => Pace): Refusals {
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
