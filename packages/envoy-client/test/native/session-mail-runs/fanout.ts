import type { RunVerb } from "./client";
import type { Step } from "./data";
import { hashOf, type LiveText, liveText, OTHER_SESSION } from "./messages";
import { type Copy, listInForce, type Message, nextInLog, type Stores } from "./stores";

/** What stands between a store and its readers for a time. Each number is when it ends. */
export interface Hindrances {
  isLiveUp: boolean;
  readonly unreadable: Set<string>;
  heldBefore: { readonly messageId: string; readonly until: number } | undefined;
  lag: { readonly copies: number; readonly until: number } | undefined;
  laterUntil: number;
  awayUntil: number;
  slow: { readonly answerAfter: number; readonly until: number } | undefined;
  readonly waitsUntil: Partial<Record<RunVerb, number>>;
  unknownUntil: number;
  noListUntil: number;
  longWait: boolean;
}

export function noHindrances(): Hindrances {
  return {
    isLiveUp: true,
    unreadable: new Set(),
    heldBefore: undefined,
    lag: undefined,
    laterUntil: 0,
    awayUntil: 0,
    slow: undefined,
    waitsUntil: {},
    unknownUntil: 0,
    noListUntil: 0,
    longWait: false,
  };
}

/** One live text, and the context under whose name it goes out. */
export interface Sent {
  readonly context: string;
  readonly text: LiveText;
}

export interface NewMessage {
  readonly name: string;
  readonly kind: string;
  readonly project: string;
  readonly topic: string | undefined;
  readonly hostTakes: number;
}

export type CanSee = (context: string, project: string) => boolean;

/** Direct mail is copied whatever the rights are, and mail of a topic if the list in force has it. */
export function storeMessage(
  stores: Stores,
  given: NewMessage,
  step: Pick<Step, "bad" | "old_list">,
  canSee: CanSee,
  now: number
): { readonly message: Message; readonly copy?: Copy; readonly live?: Sent } {
  const { log, mailboxes } = stores;
  const message: Message = {
    ...given,
    messageId: hashOf(given.name),
    storedAt: now,
    logId: log.id,
    logSeq: nextInLog(stores),
  };
  const list = listInForce(stores);
  if (given.kind === "other_mailbox") {
    const last = mailboxes.last;
    const copy = copyOf(stores, message, last + 1, now);
    const text = liveText(mailboxes.id, copy, list?.context ?? "0".repeat(64), OTHER_SESSION);
    return { message, live: { context: list?.context ?? "", text } };
  }
  log.messages.push(message);
  if (given.topic !== undefined) {
    if (!list?.topics.includes(given.topic) || !canSee(list.context, given.project)) {
      return { message };
    }
  }
  return { message, ...copyMessage(stores, message, step, canSee, now) };
}

function copyOf(stores: Stores, message: Message | undefined, seq: number, now: number): Copy {
  const { log, mailboxes } = stores;
  return {
    seq,
    before: mailboxes.last,
    logId: message?.logId ?? log.id,
    logSeq: message?.logSeq ?? log.last,
    listSeq: Math.max(stores.lists.entry?.seq ?? stores.lists.written.at(-1)?.seq ?? 1, 1),
    message: message?.kind === "gap" ? undefined : message,
    storedAt: now,
  };
}

/** Puts a copy into the mailbox under its next number, and says what goes out live. */
export function copyMessage(
  stores: Stores,
  message: Message,
  step: Pick<Step, "bad" | "old_list">,
  canSee: CanSee,
  now: number
): { readonly copy: Copy; readonly live?: Sent } {
  const { mailboxes, lists } = stores;
  const older = step.old_list ? lists.written.at(-2) : undefined;
  const made = copyOf(stores, message, mailboxes.last + 1, now);
  const copy = older === undefined ? made : { ...made, listSeq: older.seq };
  mailboxes.copies.push(copy);
  mailboxes.last = copy.seq;
  const list = listInForce(stores);
  if (list === undefined || !canSee(list.context, message.project)) return { copy };
  const text = liveText(mailboxes.id, copy, list.context, undefined, step.bad);
  return { copy, live: { context: list.context, text } };
}
