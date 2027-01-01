import type {
  SessionLiveCopy,
  SessionMailCopy,
  SessionMailPage,
  SessionMailPageGap,
  SessionRefuseReason,
} from "@legion/contracts/envoy-native";
import { underLiveLog } from "./follows";
import type { HostWord } from "./host";
import { withOwnStart } from "./list-row";
import {
  complete,
  completeByHost,
  endWait,
  hasPassed,
  hasSavedGap,
  isComplete,
  isNext,
  leavePassedNumbers,
  otherMailbox,
  reread,
  saveGap,
  shownAt,
} from "./mailbox";
import {
  beginAnew,
  boxOfCopy,
  inEach,
  isAnyRead,
  isBehindOthers,
  mailboxOf,
  takenSlots,
} from "./other-mailboxes";
import { readSessionCopy, type SessionCopyReading } from "./read-session-copy";
import { ownMailHeldUntil } from "./replaced-names";
import {
  forget,
  forgetFrom,
  giveNext,
  holdBack,
  leave,
  PUT_OFF_MS,
  put,
  putBefore,
  putNext,
  type Row,
  reached,
  takeWord,
} from "./row";
import { isGapBeingSaved } from "./session-news";
import { refusalOf, remember, restore as restoreRefusals, seen } from "./session-refusals";
import {
  later,
  outdate,
  type Queued,
  type Session,
  type SessionItem,
  type Turn,
  update,
} from "./session-state";

export function free(state: Session): boolean {
  const { entries } = state.row;
  const open = entries.filter(({ place }) => place.kind === "open");
  const waiting = entries.flatMap(({ item, place }) =>
    "mail" in item && place.kind !== "open" ? [{ store: item.store, seq: item.mail.seq }] : []
  );
  return open.length + takenSlots(state, waiting) < state.limits.hostCalls;
}

export function hasWaiting(state: Session): boolean {
  return reached(state.row.entries).some(({ place }) => place.kind !== "open");
}

function gapsFirst(row: Row<Queued>): Row<Queued> {
  const first = row.entries.findIndex(({ item, place }) => "mail" in item && place.kind !== "open");
  return first === -1 ? row : putBefore(row, first, (item) => "gap" in item);
}

const isOwnMail = ({ name }: Session, item: Queued): boolean =>
  "mail" in item && item.mail.session === name;

/** @internal The mail of replaced sessions comes before the own one, but for what the host already has. */
function othersFirst(turn: Turn): void {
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
  const row = forgetFrom(turn.state.row, 0, (item) => isOwnMail(turn.state, item));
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
  const { atHost, refusals, row } = turn.state;
  const isLeft = (session: string): boolean => sessions.includes(session);
  const isGone = (box: string): boolean => mailboxOf(turn.state, box) === undefined;
  update(turn, {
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
    atHost: new Map(),
    handledAnswered: null,
    gapDemand: undefined,
    hostPause: undefined,
  });
  outdate(turn, ({ kind }) => kind === "refuse");
}

export function countAtHost(
  turn: Turn,
  copies: readonly {
    readonly message_id?: string;
    readonly session?: string;
    readonly seq: bigint;
  }[]
): void {
  const { mailbox, name, others, putAside, row } = turn.state;
  const isAtHost = (id: string): boolean =>
    mailbox.identities.get(id)?.completed === "host" ||
    putAside.has(id) ||
    row.entries.some(({ key, since }) => key === id && since !== undefined);
  const atHost = new Map(turn.state.atHost);
  for (const { message_id: id, seq, session = name } of copies)
    if (
      (session === name || others.read.has(session)) &&
      seq > (atHost.get(session) ?? 0n) &&
      id !== undefined &&
      isAtHost(id)
    )
      atHost.set(session, seq);
  update(turn, { atHost });
}

export function restore(turn: Turn, store: string, pages: number): void {
  const before = turn.state.mailbox.store;
  update(turn, { mailbox: otherMailbox(endWait(turn.state.mailbox, store, pages), store) });
  changedStore(turn, before);
}

function changedStore(turn: Turn, before: string | undefined): void {
  if (before === turn.state.mailbox.store) return;
  update(turn, beginAnew(turn.state));
  movedStore(turn);
}

function refuse(
  turn: Turn,
  mail: SessionMailCopy,
  store: string,
  reason: SessionRefuseReason
): void {
  const { mailbox } = turn.state;
  let refusals = remember(turn.state.refusals, mail.message_id, store, reason, turn.now);
  if (mailboxOf(turn.state, store) === undefined) {
    refusals = restoreRefusals(refusals, mailbox.store ?? "", turn.now);
    if (shownAt(mailbox, mail.message_id) !== undefined && mailbox.store !== undefined)
      refusals = seen(refusals, mail.message_id, mailbox.store, turn.now);
  }
  const isRefused = (id: string): boolean => id === mail.message_id;
  update(turn, {
    refusals,
    ...inEach(turn.state, (one) => leavePassedNumbers(one, isRefused)),
  });
}

function reapply(turn: Turn, mail: SessionMailCopy, store: string): void {
  if (!isComplete(turn.state.mailbox, mail.message_id))
    update(turn, { refusals: seen(turn.state.refusals, mail.message_id, store, turn.now) });
}

function queue(turn: Turn, items: readonly Extract<Queued, { readonly mail: unknown }>[]): void {
  const named = items
    .map((item) => ({ key: item.mail.message_id, item }))
    .filter(
      (item) =>
        !turn.state.row.entries.some(({ key, place }) => place.kind !== "gone" && key === item.key)
    );
  let row = put(
    turn.state.row,
    named,
    (one, other) =>
      !("gap" in one) &&
      !("gap" in other) &&
      one.store === other.store &&
      one.mail.seq < other.mail.seq,
    (one, other) => !("gap" in one) && !("gap" in other) && one.store !== other.store
  );
  for (const { key } of named) {
    const since = turn.state.putAside.get(key);
    if (since !== undefined && turn.now < since + PUT_OFF_MS) row = holdBack(row, key, since);
  }
  update(turn, { row });
  othersFirst(turn);
}

export function queueGaps(
  turn: Turn,
  items: readonly Extract<Queued, { readonly gap: SessionMailPageGap }>[]
): void {
  for (const item of items) {
    update(turn, {
      row: putNext(turn.state.row, { key: item.gap.gap_id, item }, (other) => "gap" in other),
    });
  }
  update(turn, { row: gapsFirst(turn.state.row) });
}

export function dropToldGaps(turn: Turn): void {
  const { follows, mailbox, row } = turn.state;
  const isTold = (gap: SessionMailPageGap): boolean =>
    isGapBeingSaved(follows, gap) || hasSavedGap(mailbox, gap);
  const entries = row.entries.filter(
    ({ item, place }) => !("gap" in item) || place.kind === "open" || !isTold(item.gap)
  );
  update(turn, { row: { ...row, entries } });
}

function turnAway(
  turn: Turn,
  mail: SessionMailCopy,
  store: string,
  reason: SessionRefuseReason
): void {
  refuse(turn, mail, store, reason);
  const { row } = turn.state;
  update(turn, {
    row: { ...row, entries: row.entries.filter(({ key }) => key !== mail.message_id) },
  });
  turn.acts.push({
    kind: "line",
    what: reason.kind === "agent_input_refused" ? `${reason.kind}:${reason.case}` : reason.kind,
    messageId: mail.message_id,
    since: turn.now,
  });
}

function turnsAway(turn: Turn, item: Queued): boolean {
  if (!("mail" in item) || !item.isOnlyLive || item.mail.kind === "project_removed") return false;
  const reading = readSessionCopy(turn.state.name, item.mail, turn.state.capabilities);
  if (reading.kind !== "refused") return false;
  turnAway(turn, item.mail, item.store, reading.reason);
  return true;
}

export function takeCapabilities(turn: Turn, capabilities: readonly string[]): void {
  update(turn, { capabilities });
  for (const { item, place } of turn.state.row.entries)
    if (place.kind === "waiting" || place.kind === "put-off") turnsAway(turn, item);
}

function shownByPage(turn: Turn, copies: readonly SessionMailCopy[]): void {
  const shown = new Set(copies.map(({ message_id }) => message_id));
  const { row } = turn.state;
  const entries = row.entries.map((entry) => {
    if (!("mail" in entry.item) || !entry.item.isOnlyLive || !shown.has(entry.key)) return entry;
    const { isOnlyLive, ...item } = entry.item;
    return { ...entry, item };
  });
  update(turn, { row: { ...row, entries } });
}

export function ingestPage(
  turn: Turn,
  page: SessionMailPage,
  copies: readonly SessionMailCopy[]
): void {
  shownByPage(turn, page.copies);
  ingest(turn, copies, page.mailbox_id, "any");
}

/** @internal What the host hears beside a message that lay in the mailbox of a replaced session. */
function markedItem(
  turn: Turn,
  mail: SessionMailCopy,
  item: Exclude<SessionCopyReading, { readonly kind: "refused" }>
): Exclude<SessionItem, { kind: "gap" }> {
  if (item.kind !== "message") return item;
  const { handled_elsewhere: word = "no" } = "handled_elsewhere" in mail ? mail : {};
  return {
    ...item,
    ...(mail.session === turn.state.name ? {} : { from: mail.session }),
    ...(word === "no" ? {} : { handledElsewhere: word }),
  };
}

function ingest(
  turn: Turn,
  copies: readonly SessionMailCopy[],
  storeId: string,
  modes: readonly string[] | "any"
): void {
  const items: Extract<Queued, { readonly mail: unknown }>[] = [];
  for (const mail of copies) {
    const store = boxOfCopy(turn.state, storeId, mail);
    if (turn.state.refusals.reasons.has(mail.message_id)) {
      reapply(turn, mail, store);
      continue;
    }
    if (mail.kind === "project_removed") {
      update(
        turn,
        inEach(turn.state, (one) => complete(one, mail.message_id, false))
      );
      if (mail.session === turn.state.name)
        turn.acts.push({
          kind: "project-removed",
          messageId: mail.message_id,
          project: mail.origin_project,
        });
      continue;
    }
    const item = readSessionCopy(turn.state.name, mail, modes);
    if (item.kind === "refused") {
      turnAway(turn, mail, store, item.reason);
    } else
      items.push({
        store,
        mail,
        item: markedItem(turn, mail, item),
        ...(modes === "any" ? {} : { isOnlyLive: true }),
      });
  }
  if (turn.state.end === undefined) queue(turn, items);
}

function isLiveHeard({ state }: Turn, connection = state.version): boolean {
  return state.up && state.end === undefined && connection === state.version;
}

function hearLive(turn: Turn, copy: Parameters<typeof isNext>[1], isKnown: boolean) {
  const { follows, mailbox } = turn.state;
  const next = isNext(mailbox, copy, {
    firstList: follows.firstList,
    now: turn.now,
    isFree: free(turn.state),
    isKnown,
    hasWaiting: hasWaiting(turn.state) || turn.now < ownMailAt(turn),
  });
  update(turn, { mailbox: next.state });
  if ("log_id" in copy.copy) {
    const named = underLiveLog(follows, copy.copy.log_id);
    const listRow = withOwnStart(turn.state.listRow, follows.debts, named.debts);
    update(turn, { follows: named, listRow });
  }
  changedStore(turn, mailbox.store);
  return next;
}

/** @internal The own mail waits for a replaced session whose mail would come before it, and of which the service cannot say so yet. */
const ownMailAt = ({ state: { follows } }: Turn): number =>
  ownMailHeldUntil(follows.names) ?? -Infinity;

export function liveUnreadable(
  turn: Turn,
  {
    mailbox,
    own,
    connection,
  }: {
    readonly mailbox?: { readonly id: string; readonly seq: bigint };
    readonly own: boolean;
    readonly connection?: number;
  }
): void {
  if (!isLiveHeard(turn, connection)) return;
  countDropped(turn);
  if (own && mailbox !== undefined)
    hearLive(turn, { mailbox_id: mailbox.id, copy: { seq: mailbox.seq } }, false);
}

export function countDropped(turn: Turn): void {
  const { counters } = turn.state;
  update(turn, { counters: { ...counters, dropped: counters.dropped + 1 } });
}

export function live(turn: Turn, copy: SessionLiveCopy, own: boolean, connection?: number): void {
  if (!isLiveHeard(turn, connection)) return;
  if (!own) {
    countDropped(turn);
    return;
  }
  const id = "message_id" in copy.copy ? copy.copy.message_id : undefined;
  const known =
    id !== undefined &&
    (turn.state.refusals.reasons.has(id) ||
      turn.state.row.entries.some(({ key, place }) => key === id && place.kind !== "gone"));
  const next = hearLive(turn, copy, known);
  if (next.kind === "give" && copy.copy.kind !== "gap") {
    forgetPassed(turn, copy.mailbox_id, copy.copy);
    ingest(turn, [copy.copy], copy.mailbox_id, turn.state.capabilities);
    update(turn, { counters: { ...turn.state.counters, live: turn.state.counters.live + 1 } });
  } else if (next.kind === "known" && copy.copy.kind !== "gap") {
    countAtHost(turn, [copy.copy]);
    reapply(turn, copy.copy, copy.mailbox_id);
  } else countDropped(turn);
}

/** @internal A live copy that goes over the number of a message that the library no longer holds does not wait for it. */
function forgetPassed(turn: Turn, store: string, { message_id, seq }: SessionMailCopy): void {
  const { row } = turn.state;
  const entries = row.entries.filter(
    ({ item, key, place }) =>
      place.kind !== "gone" ||
      !("mail" in item) ||
      key === message_id ||
      item.store !== store ||
      item.mail.seq > seq
  );
  update(turn, { row: { ...row, entries } });
}

export function word(turn: Turn, call: number, answer: HostWord): void {
  const { row } = turn.state;
  const result = takeWord(
    row,
    call,
    answer,
    turn.now,
    (item) => "mail" in item && item.item.kind === "message"
  );
  update(turn, { row: result.row });
  if (result.taken === undefined) return;
  const { item, goes } = result.taken;
  if (goes === "ended") {
    if ("gap" in item) update(turn, { mailbox: saveGap(turn.state.mailbox, item.gap) });
    else if (item.item.kind === "unreadable")
      refuse(turn, item.mail, item.store, refusalOf(item.item.reason));
    else if (answer === "handled" || answer === "handled-before")
      update(
        turn,
        inEach(turn.state, (one) => completeByHost(one, item.mail))
      );
    else
      refuse(
        turn,
        item.mail,
        item.store,
        typeof answer === "string"
          ? { kind: "host_refused" }
          : { kind: "agent_input_refused", case: answer.never }
      );
  } else if ("gap" in item) update(turn, { row: gapsFirst(turn.state.row) });
  else if (!turnsAway(turn, item)) {
    const { mailbox: own, putAside, hostPause } = turn.state;
    const present = mailboxOf(turn.state, item.store);
    const mailbox = present ?? own;
    const id = item.mail.message_id;
    const isUnfinished = (key: string): boolean => {
      const known = mailbox.identities.get(key);
      return known !== undefined && known.completed === undefined;
    };
    const held = [...putAside].filter(
      ([key, since]) => turn.now < since + PUT_OFF_MS || isUnfinished(key)
    );
    update(turn, {
      putAside: new Map(held).set(id, turn.now),
      row: putBefore(result.row, result.taken.index, (other) => "gap" in other),
    });
    if (goes === "from memory" && mailbox.reading === "stands") return;
    const isOfPresent = present !== undefined;
    if (!isOfPresent && !hasPassed(mailbox, id)) {
      update(turn, { row: leave(row, call) });
      return;
    }
    if (present === own && isBehindOthers(turn.state)) {
      forgetOwnMail(turn);
      othersFirst(turn);
      return;
    }
    update(turn, {
      ...inEach(turn.state, reread),
      hostPause: isOfPresent ? turn.now + PUT_OFF_MS : hostPause,
      row: forgetFrom(turn.state.row, 0, (entry) => "mail" in entry),
    });
    later(turn, turn.now + PUT_OFF_MS);
  }
}

export function give(turn: Turn): void {
  if (!isAnyRead(turn.state) || turn.state.end !== undefined || !free(turn.state)) return;
  const { entries } = turn.state.row;
  const isHeld = turn.now < ownMailAt(turn);
  const own = entries.findIndex(
    ({ item, place }) => isHeld && isOwnMail(turn.state, item) && place.kind !== "open"
  );
  if (own !== -1) later(turn, ownMailAt(turn));
  const result = giveNext(turn.state.row, turn.now, own === -1 ? entries.length : own);
  update(turn, { row: result.row });
  later(turn, result.at);
  if (result.give === undefined) return;
  const { call, item } = result.give;
  turn.acts.push({
    kind: "give",
    call,
    item:
      "gap" in item
        ? { kind: "gap", gap: item.gap, ...(item.followsSlept ? { followsSlept: true } : {}) }
        : item.item,
  });
  if ("mail" in item) {
    const { message_id: id } = item.mail;
    const { passed = [] } = mailboxOf(turn.state, item.store) ?? {};
    countAtHost(
      turn,
      passed.filter(({ message_id }) => message_id === id)
    );
  }
}
