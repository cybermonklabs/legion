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
  hasPassed,
  hasSavedGap,
  isComplete,
  isNext,
  leavePassedNumbers,
  reread,
  saveGap,
  shownAt,
} from "./mailbox";
import {
  boxOfCopy,
  inEach,
  isAnyRead,
  isBehindOthers,
  mailboxOf,
} from "./other-mailboxes";
import { messageItem, readSessionCopy } from "./read-session-copy";
import { ownMailHeldUntil } from "./replaced-names";
import {
  giveNext,
  holdBack,
  isInMemory,
  leave,
  leaveOut,
  PUT_OFF_MS,
  put,
  putBefore,
  putNext,
  type Row,
  reached,
  readAgain,
  takeWord,
} from "./row";
import { allEntries, giveAgain, wordAgain } from "./session-again";
import { awaitsText } from "./session-ci";
import { hearRemovals, isOfLost } from "./session-lost";
import { changedStore, forgetOwnMail, isOwnMail, othersFirst } from "./session-moves";
import { isGapBeingSaved } from "./session-news";
import { refusalOf, remember, restore as restoreRefusals, seen } from "./session-refusals";
import { type PlaceInRow, roomAtHost } from "./session-slots";
import { later, type Queued, type Session, type Turn, update } from "./session-state";

const openCalls = (state: Session): number =>
  allEntries(state).entries.filter(({ place }) => place.kind === "open").length;

function room(state: Session) {
  const places = new Map<string, PlaceInRow>();
  for (const { item, place } of state.row.entries)
    if ("mail" in item)
      places.set(item.mail.message_id, place.kind === "put-off" ? "waiting" : place.kind);
  return roomAtHost(state, places, openCalls(state), state.limits.hostCalls);
}

/** @internal Finished messages hold up no read, since only a page can bring the place whose receipt gives their calls back. */
export const isFreeToRead = (state: Session): boolean => openCalls(state) < state.limits.hostCalls;

export function hasWaiting(state: Session): boolean {
  return reached(state.row.entries).some(({ place }) => place.kind !== "open");
}

function gapsFirst(row: Row<Queued>): Row<Queued> {
  const first = row.entries.findIndex(({ item, place }) => "mail" in item && place.kind !== "open");
  return first === -1 ? row : putBefore(row, first, (item) => "gap" in item);
}

export function countAtHost(
  turn: Turn,
  copies: readonly {
    readonly message_id?: string | undefined;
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
  for (const entry of turn.state.row.entries)
    if (entry.place.kind !== "open" && isInMemory(entry)) turnsAway(turn, entry.item);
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
      if (mail.session !== turn.state.name)
        update(
          turn,
          inEach(turn.state, (one) => complete(one, mail.message_id, false))
        );
      continue;
    }
    if (isOfLost(turn.state, mail)) continue;
    const item = readSessionCopy(turn.state.name, mail, modes);
    if (item.kind === "refused") {
      turnAway(turn, mail, store, item.reason);
    } else
      items.push({
        store,
        mail,
        item: item.kind === "message" ? messageItem(turn.state.name, item) : item,
        ...(item.kind === "message" && item.reference !== undefined
          ? { reference: item.reference }
          : {}),
        ...(modes === "any" ? {} : { isOnlyLive: true }),
      });
  }
  if (turn.state.end === undefined) queue(turn, items);
  hearRemovals(turn, copies);
}

function isLiveHeard({ state }: Turn, connection = state.version): boolean {
  return state.up && state.end === undefined && connection === state.version;
}

function hearLive(turn: Turn, copy: Parameters<typeof isNext>[1], isKnown: boolean) {
  const { follows, mailbox } = turn.state;
  const next = isNext(mailbox, copy, {
    firstList: follows.firstList,
    now: turn.now,
    isFree: room(turn.state).isFree,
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
  } else {
    countDropped(turn);
    if (copy.copy.kind === "project_removed") hearRemovals(turn, [copy.copy]);
  }
}

/** @internal A live copy that goes over the number of a message that the library no longer holds does not wait for it. */
function forgetPassed(turn: Turn, store: string, { message_id, seq }: SessionMailCopy): void {
  const row = leaveOut(
    turn.state.row,
    ({ item, key }) =>
      "mail" in item && key !== message_id && item.store === store && item.mail.seq <= seq
  );
  update(turn, { row });
}

export function word(turn: Turn, call: number, answer: HostWord): void {
  if (wordAgain(turn, call, answer)) return;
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
  else if (isOfLost(turn.state, item.mail)) {
    update(turn, {
      row: leave(row, call),
      putAside: new Map(turn.state.putAside).set(item.mail.message_id, turn.now),
    });
  } else if (!turnsAway(turn, item)) {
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
      row: readAgain(turn.state.row, (entry) => "mail" in entry),
    });
    later(turn, turn.now + PUT_OFF_MS);
  }
}

export function give(turn: Turn): void {
  const { end, full } = turn.state;
  if (!isAnyRead(turn.state) && full.page === undefined) return;
  if (end !== undefined) return;
  const { isFree, mayGo } = room(turn.state);
  const { entries } = turn.state.row;
  const isHeld = turn.now < ownMailAt(turn);
  const own = entries.findIndex(
    ({ item, place }) => isHeld && isOwnMail(turn.state, item) && place.kind !== "open"
  );
  if (own !== -1) later(turn, ownMailAt(turn));
  const last = own === -1 ? entries.length : own;
  const result = giveNext(turn.state.row, turn.now, last, ({ item, key }) =>
    "mail" in item ? mayGo(key) : isFree
  );
  later(turn, result.at);
  if (result.give === undefined) {
    if (isFree) giveAgain(turn);
    return;
  }
  const { call, item } = result.give;
  if ("mail" in item && item.reference !== undefined) {
    if (!awaitsText(turn, item.mail.message_id, item.mail, item.reference)) give(turn);
    return;
  }
  update(turn, { row: result.row });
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
