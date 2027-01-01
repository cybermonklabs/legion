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
import { readSessionCopy } from "./read-session-copy";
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
import { later, outdate, type Queued, type Session, type Turn, update } from "./session-state";

export function free(state: Session): boolean {
  const open = state.row.entries.filter(({ place }) => place.kind === "open");
  return open.length < state.limits.hostCalls;
}

export function hasWaiting(state: Session): boolean {
  return reached(state.row.entries).some(({ place }) => place.kind !== "open");
}

function gapsFirst(row: Row<Queued>): Row<Queued> {
  const first = row.entries.findIndex(({ item, place }) => "mail" in item && place.kind !== "open");
  return first === -1 ? row : putBefore(row, first, (item) => "gap" in item);
}

export const forgetMail = (row: Row<Queued>): Row<Queued> => forget(row, (item) => "mail" in item);

export function movedStore(turn: Turn): void {
  update(turn, {
    refusals: restoreRefusals(turn.state.refusals, turn.state.mailbox.store ?? "", turn.now),
    row: forgetMail(turn.state.row),
    atHost: 0n,
    handledAnswered: null,
    gapDemand: undefined,
    hostPause: undefined,
  });
  outdate(turn, ({ kind }) => kind === "refuse");
}

export function countAtHost(
  turn: Turn,
  copies: readonly { readonly message_id?: string | undefined; readonly seq: bigint }[]
): void {
  const { mailbox, putAside, row } = turn.state;
  const isAtHost = (id: string): boolean =>
    mailbox.identities.get(id)?.completed === "host" ||
    putAside.has(id) ||
    row.entries.some(({ key, since }) => key === id && since !== undefined);
  for (const { message_id: id, seq } of copies)
    if (seq > turn.state.atHost && id !== undefined && isAtHost(id)) update(turn, { atHost: seq });
}

export function restore(turn: Turn, store: string, pages: number): void {
  const before = turn.state.mailbox.store;
  update(turn, { mailbox: otherMailbox(endWait(turn.state.mailbox, store, pages), store) });
  if (before !== turn.state.mailbox.store) movedStore(turn);
}

function refuse(
  turn: Turn,
  mail: SessionMailCopy,
  store: string,
  reason: SessionRefuseReason
): void {
  const { mailbox } = turn.state;
  let refusals = remember(turn.state.refusals, mail.message_id, store, reason, turn.now);
  if (store !== mailbox.store) {
    refusals = restoreRefusals(refusals, mailbox.store ?? "", turn.now);
    if (shownAt(mailbox, mail.message_id) !== undefined && mailbox.store !== undefined)
      refusals = seen(refusals, mail.message_id, mailbox.store, turn.now);
  }
  update(turn, {
    refusals,
    mailbox: leavePassedNumbers(mailbox, (id) => id === mail.message_id),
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

function ingest(
  turn: Turn,
  copies: readonly SessionMailCopy[],
  store: string,
  modes: readonly string[] | "any"
): void {
  const items: Extract<Queued, { readonly mail: unknown }>[] = [];
  for (const mail of copies) {
    if (turn.state.refusals.reasons.has(mail.message_id)) {
      reapply(turn, mail, store);
      continue;
    }
    if (mail.kind === "project_removed") {
      update(turn, { mailbox: complete(turn.state.mailbox, mail.message_id, false) });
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
    } else items.push({ store, mail, item, ...(modes === "any" ? {} : { isOnlyLive: true }) });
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
    hasWaiting: hasWaiting(turn.state),
  });
  update(turn, { mailbox: next.state });
  if ("log_id" in copy.copy) {
    const named = underLiveLog(follows, copy.copy.log_id);
    const listRow = withOwnStart(turn.state.listRow, follows.debts, named.debts);
    update(turn, { follows: named, listRow });
  }
  if (mailbox.store !== next.state.store) movedStore(turn);
  return next;
}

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
      update(turn, { mailbox: completeByHost(turn.state.mailbox, item.mail) });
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
    const { mailbox, putAside, hostPause } = turn.state;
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
    const isOfPresent = item.store === mailbox.store;
    if (!isOfPresent && !hasPassed(mailbox, id)) {
      update(turn, { row: leave(row, call) });
      return;
    }
    update(turn, {
      mailbox: reread(mailbox),
      hostPause: isOfPresent ? turn.now + PUT_OFF_MS : hostPause,
      row: forgetFrom(turn.state.row, 0, (entry) => "mail" in entry),
    });
    later(turn, turn.now + PUT_OFF_MS);
  }
}

export function give(turn: Turn): void {
  if (turn.state.mailbox.reading === "none" || turn.state.end !== undefined || !free(turn.state))
    return;
  const result = giveNext(turn.state.row, turn.now);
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
    countAtHost(
      turn,
      turn.state.mailbox.passed.filter(({ message_id }) => message_id === id)
    );
  }
}
