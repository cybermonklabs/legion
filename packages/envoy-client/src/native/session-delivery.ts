import type {
  SessionLiveCopy,
  SessionMailCopy,
  SessionMailGap,
  SessionMailPageGap,
  SessionRefuseReason,
} from "@legion/contracts/envoy-native";
import { underLog } from "./follows";
import type { HostWord } from "./host";
import { complete, hasPassed, isComplete, isNext, otherMailbox, reread, saveGap } from "./mailbox";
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
  reached,
  takeWord,
} from "./row";
import { refusalOf, remember, restore as restoreRefusals, seen } from "./session-refusals";
import { later, type Queued, type Session, type Turn, update } from "./session-state";

export function free(state: Session): boolean {
  let open = 0;
  for (const { place } of state.row.entries)
    if (place.kind === "open" && ++open >= state.limits.hostCalls) return false;
  return open < state.limits.hostCalls;
}

export function hasWaiting(state: Session): boolean {
  return reached(state.row.entries).some(({ place }) => place.kind !== "open");
}

function gapKey(gap: SessionMailGap): string {
  return JSON.stringify([
    gap.kind,
    gap.session,
    gap.mailbox_id,
    gap.last_lost?.toString(),
    gap.since,
    gap.to,
  ]);
}

export function movedStore(turn: Turn): void {
  update(turn, {
    refusals: restoreRefusals(turn.state.refusals, turn.state.mailbox.store ?? ""),
    row: forget(turn.state.row, (item) => "mail" in item),
    atHost: 0n,
    handledAnswered: null,
    gapDemand: undefined,
    hostPause: undefined,
    attempts: turn.state.attempts.filter(({ kind }) => kind !== "refuse"),
  });
}

export function countAtHost(
  turn: Turn,
  copies: readonly { readonly message_id: string; readonly seq: bigint }[]
): void {
  const { identities } = turn.state.mailbox;
  const isAtHost = (id: string): boolean =>
    identities.get(id)?.completed === "host" ||
    turn.state.row.entries.some(({ key, place }) => key === id && place.kind === "open");
  for (const { message_id, seq } of copies)
    if (seq > turn.state.atHost && isAtHost(message_id)) update(turn, { atHost: seq });
}

export function restore(turn: Turn, store: string): void {
  const before = turn.state.mailbox.store;
  update(turn, { mailbox: otherMailbox(turn.state.mailbox, store) });
  if (before !== undefined && before !== turn.state.mailbox.store) movedStore(turn);
}

function refuse(
  turn: Turn,
  mail: SessionMailCopy,
  store: string,
  reason: SessionRefuseReason
): void {
  let refusals = remember(turn.state.refusals, mail.message_id, store, mail, reason);
  if (store !== turn.state.mailbox.store) {
    refusals = restoreRefusals(refusals, turn.state.mailbox.store ?? "");
    const current = turn.state.mailbox.passed
      .filter(({ message_id }) => message_id === mail.message_id)
      .at(-1);
    if (current !== undefined && turn.state.mailbox.store !== undefined)
      refusals = seen(refusals, mail.message_id, turn.state.mailbox.store, current);
  }
  update(turn, { refusals });
}

function reapply(turn: Turn, mail: SessionMailCopy, store: string): void {
  if (!isComplete(turn.state.mailbox, mail.message_id))
    update(turn, { refusals: seen(turn.state.refusals, mail.message_id, store, mail) });
}

function queue(turn: Turn, items: readonly Queued[]): void {
  const named = items
    .filter(
      (item) =>
        !turn.state.row.entries.some(
          ({ key, place }) =>
            place.kind !== "gone" &&
            key === ("gap" in item ? gapKey(item.gap) : item.mail.message_id)
        )
    )
    .map((item) => ({ key: "gap" in item ? gapKey(item.gap) : item.mail.message_id, item }));
  let row = put(
    turn.state.row,
    named,
    (one, other) =>
      !("gap" in one) &&
      !("gap" in other) &&
      one.store === other.store &&
      one.mail.seq < other.mail.seq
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
      row: putNext(turn.state.row, { key: gapKey(item.gap), item }, (other) => "gap" in other),
    });
  }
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

export function takeCapabilities(turn: Turn, capabilities: readonly string[]): void {
  update(turn, { capabilities });
  const { name, row } = turn.state;
  for (const { item, place } of row.entries) {
    const isDue = place.kind === "waiting" || place.kind === "put-off";
    const reading =
      isDue && "mail" in item && item.mail.kind !== "project_removed"
        ? readSessionCopy(name, item.mail, capabilities)
        : undefined;
    if (reading?.kind === "refused" && "mail" in item)
      turnAway(turn, item.mail, item.store, reading.reason);
  }
}

export function ingest(turn: Turn, copies: readonly SessionMailCopy[], store: string): void {
  const items: Queued[] = [];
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
    const item = readSessionCopy(turn.state.name, mail, turn.state.capabilities);
    if (item.kind === "refused") {
      turnAway(turn, mail, store, item.reason);
    } else items.push({ store, mail, item });
  }
  queue(turn, items);
}

export function live(turn: Turn, copy: SessionLiveCopy, own: boolean, connection?: number): void {
  if (
    !turn.state.up ||
    turn.state.end !== undefined ||
    (connection !== undefined && connection !== turn.state.version)
  )
    return;
  const id = "message_id" in copy.copy ? copy.copy.message_id : undefined;
  const known =
    id !== undefined &&
    (turn.state.refusals.reasons.has(id) ||
      isComplete(turn.state.mailbox, id) ||
      turn.state.row.entries.some(({ key, place }) => key === id && place.kind !== "gone"));
  const before = turn.state.mailbox.store;
  const next = isNext(turn.state.mailbox, copy, {
    firstList: turn.state.follows.firstList,
    now: turn.now,
    isOwn: own,
    isFree: free(turn.state),
    isKnown: known,
    hasWaiting: hasWaiting(turn.state),
  });
  update(turn, { mailbox: next.state });
  if (own && "log_id" in copy.copy)
    update(turn, { follows: underLog(turn.state.follows, copy.copy.log_id) });
  if (before !== undefined && before !== next.state.store) movedStore(turn);
  if ("message_id" in copy.copy && copy.mailbox_id === next.state.store)
    countAtHost(turn, [copy.copy]);
  if (next.kind === "give" && copy.copy.kind !== "gap") {
    ingest(turn, [copy.copy], copy.mailbox_id);
    update(turn, { counters: { ...turn.state.counters, live: turn.state.counters.live + 1 } });
  } else if (next.kind === "known" && copy.copy.kind !== "gap")
    reapply(turn, copy.copy, copy.mailbox_id);
  else
    update(turn, {
      counters: { ...turn.state.counters, dropped: turn.state.counters.dropped + 1 },
    });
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
      update(turn, { mailbox: complete(turn.state.mailbox, item.mail.message_id, true) });
    else
      refuse(
        turn,
        item.mail,
        item.store,
        typeof answer === "string"
          ? { kind: "host_refused" }
          : { kind: "agent_input_refused", case: answer.never }
      );
  } else if ("mail" in item) {
    const { mailbox, putAside, hostPause } = turn.state;
    const id = item.mail.message_id;
    const held = [...putAside].filter(([, since]) => turn.now < since + PUT_OFF_MS);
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
  if (
    !turn.state.up ||
    turn.state.mailbox.reading === "none" ||
    turn.state.end !== undefined ||
    !free(turn.state)
  )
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
  if (
    "mail" in item &&
    item.store === turn.state.mailbox.store &&
    item.mail.seq > turn.state.atHost
  )
    update(turn, { atHost: item.mail.seq });
}
