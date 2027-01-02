import { endStretches } from "./given-again";
import { endWait, otherMailbox, reread } from "./mailbox";
import { beginAnew, mailboxOf } from "./other-mailboxes";
import { forget, putBefore, type Row, readAgain } from "./row";
import { restore as restoreRefusals } from "./session-refusals";
import {
  outdate,
  type Queued,
  type Session,
  type Turn,
  update,
  withoutFullPage,
} from "./session-state";

export const isOwnMail = ({ name }: Session, item: Queued): boolean =>
  "mail" in item && item.mail.session === name;

/** @internal The mail of replaced sessions comes before the own one, but for what the host already has. */
export function othersFirst(turn: Turn): void {
  const { row } = turn.state;
  const first = row.entries.findIndex(
    ({ item, place }) => isOwnMail(turn.state, item) && place.kind !== "open"
  );
  if (first === -1) return;
  const isOther = (item: Queued): boolean => "mail" in item && !isOwnMail(turn.state, item);
  update(turn, { row: putBefore(row, first, isOther) });
}

export const forgetMail = (row: Row<Queued>): Row<Queued> => forget(row, (item) => "mail" in item);

export function forgetOwnMail(turn: Turn): void {
  const row = readAgain(turn.state.row, (item) => isOwnMail(turn.state, item));
  update(turn, { row });
}

/** @internal A replaced session's mail comes first from now on. The own mail comes again by the page that names the own mailbox. */
export function holdOwnMail(turn: Turn): void {
  if (turn.state.mailbox.reading !== "stands") return;
  update(turn, { mailbox: reread(turn.state.mailbox) });
  forgetOwnMail(turn);
}

/** @internal These replaced sessions get their mail themselves again, or nothing of it is left. What the host has of it stays open. */
export function leaveMailboxes(turn: Turn, sessions: readonly string[]): void {
  if (sessions.length === 0) return;
  const { again, atHost, calls, refusals, row } = turn.state;
  const isLeft = (session: string): boolean => sessions.includes(session);
  const isGone = (box: string): boolean => mailboxOf(turn.state, box) === undefined;
  update(turn, {
    again: endStretches(again, calls, isLeft),
    atHost: new Map([...atHost].filter(([session]) => !isLeft(session))),
    refusals: {
      ...refusals,
      pending: new Map([...refusals.pending].filter(([, { store }]) => !isGone(store))),
    },
    row: {
      ...row,
      entries: row.entries.flatMap((entry) => {
        const { item, place } = entry;
        if (!("mail" in item) || !isLeft(item.mail.session)) return [entry];
        return place.kind === "open" ? [{ ...entry, place: { ...place, old: true } }] : [];
      }),
    },
  });
  outdate(turn, (attempt) => attempt.kind === "refuse" && isGone(attempt.store));
}

export function movedStore(turn: Turn): void {
  update(turn, {
    refusals: restoreRefusals(turn.state.refusals, turn.state.mailbox.store ?? "", turn.now),
    row: forgetMail(turn.state.row),
    again: endStretches(turn.state.again, turn.state.calls, () => true),
    atHost: new Map(),
    handledAnswered: null,
    gapDemand: undefined,
    full: withoutFullPage(turn.state.full, turn.state.mailbox.store),
    hostPause: undefined,
    ci: { ...turn.state.ci, open: new Map() },
  });
  outdate(turn, ({ kind }) => kind === "refuse");
}

export function restore(turn: Turn, store: string, pages: number): void {
  const before = turn.state.mailbox.store;
  update(turn, { mailbox: otherMailbox(endWait(turn.state.mailbox, store, pages), store) });
  changedStore(turn, before);
}

export function changedStore(turn: Turn, before: string | undefined): void {
  if (before === turn.state.mailbox.store) return;
  update(turn, beginAnew(turn.state));
  movedStore(turn);
}
