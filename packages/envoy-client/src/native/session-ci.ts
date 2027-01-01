import type {
  CiReference,
  SessionMailCopy,
  SessionReadOneResult,
} from "@legion/contracts/envoy-native";
import { type CiText, otherGiven, settleGiven, withText } from "./given-again";
import { settleCopy, TRY_MS } from "./mailbox";
import { allOf, boxOfCopy, inEach } from "./other-mailboxes";
import { messageItem, readText } from "./read-session-copy";
import type { Entry } from "./row";
import { restore } from "./session-moves";
import { fit, tellUnfit } from "./session-settle";
import {
  type CiWithoutText,
  later,
  type Queued,
  type Session,
  type SessionAnswer,
  type Turn,
  update,
} from "./session-state";
import { blocked, canGo, named, opened, type Pace, sent } from "./session-waits";

const FIRST_WAIT_MS = 30_000;
const LATER_WAIT_MS = 5_000;
const LATER_WAIT_EVERY_MS = 60_000;

interface Waiting {
  readonly key: string;
  readonly reference: CiReference;
  /** @internal The copy that the lookup names. */
  readonly copy: Pick<SessionMailCopy, "seq" | "session">;
}

interface Lookup {
  /** @internal Absent once the message has gone without its text. Then the answer only says that the store answers again. */
  readonly waiting?: Waiting;
  readonly pages: number;
  readonly until: number;
}

export interface CiLookups {
  readonly open: ReadonlyMap<number, Lookup>;
  readonly pace: Pace;
  /** @internal Since the last result: when the newest wait for one began, and until when a reference waits for it. */
  readonly silent?: { readonly at: number; readonly until: number };
}

export const NO_LOOKUPS: CiLookups = { open: new Map(), pace: {} };

/** @internal Whether the next message for the host still waits for the text of its CI event. Where it waits no longer, it has the
 * reason why there is none. */
export function awaitsText(
  turn: Turn,
  key: string,
  { log_id, log_seq, seq, session }: SessionMailCopy,
  reference: CiReference
): boolean {
  const { now, random } = turn;
  const { calls, ci, mailbox } = turn.state;
  const isOpen = canGo(ci.pace, now);
  let { silent = { at: now, until: now + FIRST_WAIT_MS } } = ci;
  if (isOpen && now >= silent.at + LATER_WAIT_EVERY_MS)
    silent = { at: now, until: now + LATER_WAIT_MS };
  if (now >= silent.until) {
    const open = [...ci.open].map(([call, { pages, until }]) => [call, { pages, until }] as const);
    update(turn, { ci: { ...ci, open: new Map(open), silent } });
    goWithoutText(turn, key, reference, "unavailable");
    return false;
  }
  update(turn, { ci: { ...ci, silent } });
  later(turn, silent.until);
  if (!isOpen) {
    later(turn, ci.pace.wait?.until);
    return true;
  }
  const call = calls + 1;
  const pace = sent(ci.pace, call, now, random);
  later(turn, pace.wait?.until);
  const open = new Map([...ci.open].filter(([, { until }]) => now < until));
  const waiting = { key, reference, copy: { seq, session } };
  open.set(call, { waiting, pages: mailbox.pages, until: now + TRY_MS });
  update(turn, { calls: call, ci: { open, pace, silent } });
  const copy = { mailbox_id: mailbox.store ?? "", session, seq };
  const request = { verb: "read", request: { log_id, log_seq, copy } } as const;
  turn.acts.push({ kind: "call", call, request });
  return true;
}

/** @internal Whether this was the answer to a lookup. */
export function hearLookup(turn: Turn, call: number, answer: SessionAnswer): boolean {
  const { ci, end } = turn.state;
  const lookup = ci.open.get(call);
  if (lookup === undefined) return false;
  if (end !== undefined) return true;
  if ("refusal" in answer) {
    const { mailbox_id, retry_after_ms } = answer.refusal;
    const open = new Map([...ci.open].filter(([other]) => other !== call));
    let { pace } = ci;
    if (retry_after_ms !== undefined) pace = named(pace, retry_after_ms, turn.now, turn.random);
    else if (mailbox_id === undefined) {
      tellUnfit(turn, "read");
      pace = blocked(pace);
    }
    update(turn, { ci: { ...ci, open, pace } });
    if (mailbox_id !== undefined) restore(turn, mailbox_id, lookup.pages);
    return true;
  }
  const stillOut = [...ci.open].filter(
    ([, { waiting }]) => waiting !== undefined && waiting.key !== lookup.waiting?.key
  );
  update(turn, { ci: { open: new Map(stillOut), pace: opened(ci.pace, turn.now) } });
  fit(turn, "read");
  if (lookup.waiting === undefined) return true;
  const { key, reference } = lookup.waiting;
  const { status, message } = answer.result as SessionReadOneResult;
  if (message !== undefined) goWith(turn, key, { body: message.body });
  else if (status === "too_large") goWithoutText(turn, key, reference, status);
  else if (!isOfCopyAlone(turn, lookup.waiting, status === "not_for_you"))
    goWithoutText(turn, key, reference, "ended");
  return true;
}

function goWithoutText(
  turn: Turn,
  key: string,
  { repository, head_sha: commit, kind, action, context: check, object_id, attempt }: CiReference,
  reason: CiWithoutText["reason"]
): void {
  goWith(turn, key, {
    ciWithoutText: { reason, kind, action, repository, commit, check, id: object_id, attempt },
  });
}

function goWith(turn: Turn, key: string, text: CiText): void {
  const { again, name, row } = turn.state;
  const entries = row.entries.map((entry): Entry<Queued> => {
    if (entry.key !== key || "gap" in entry.item) return entry;
    const { reference, ...queued } = entry.item;
    if ("ciWithoutText" in text)
      return { ...entry, item: { ...queued, item: { ...queued.item, ...text } } };
    const read = readText(queued.mail, text);
    const item = read.kind === "message" ? messageItem(name, read) : read;
    return { ...entry, item: { ...queued, item } };
  });
  update(turn, { row: { ...row, entries }, again: withText(again, key, text) });
}

type QueuedMail = Extract<Queued, { readonly mail: unknown }>;

/** @internal The same reference as the copy of it that lies in another mailbox of the session, if one does. */
function otherCopy(
  state: Session,
  queued: QueuedMail,
  isNamed: (copy: Waiting["copy"]) => boolean
): QueuedMail | undefined {
  const { item } = queued;
  if (item.kind !== "message") return undefined;
  for (const { passed, store = "" } of allOf(state))
    for (const copy of passed) {
      if (copy.message_id !== queued.mail.message_id || isNamed(copy)) continue;
      const { log_id, log_seq, seq, session } = copy;
      const mail = { ...queued.mail, log_id, log_seq, seq, session };
      const read = {
        kind: "message",
        mail: { ...item.mail, ...mail },
        envelope: item.envelope,
      } as const;
      return { ...queued, store, mail, item: messageItem(state.name, read) };
    }
  return undefined;
}

/** @internal Whether the answer settles only the copy that the lookup named. Another copy of the same message, in the mailbox of
 * another session that is read too, is asked for next, or once a page brings it. Without one, the host hears nothing of a message
 * that `isHidden` from this session, and a later copy of it is new. */
function isOfCopyAlone(turn: Turn, { copy, key }: Waiting, isHidden: boolean): boolean {
  const { again, mailbox, row } = turn.state;
  const entry = row.entries.find((one) => one.key === key);
  if (entry === undefined || "gap" in entry.item) {
    const next = otherGiven(again, key, copy);
    if (next === undefined && !isHidden) return false;
    update(turn, { again: settleGiven(again, key, copy, next) });
    return true;
  }
  const isNamed = ({ seq, session }: Waiting["copy"]): boolean =>
    session === copy.session && seq === copy.seq;
  const { item } = entry;
  const next = isNamed(item.mail) ? otherCopy(turn.state, item, isNamed) : item;
  const box = boxOfCopy(turn.state, mailbox.store ?? "", copy);
  const isOnItsWay = allOf(turn.state).some(({ dropped, store }) =>
    dropped.some(({ id, seq }) => id === key && (store !== box || seq !== copy.seq))
  );
  if (next === undefined && !isHidden && !isOnItsWay) return false;
  const entries = row.entries.flatMap((one): readonly Entry<Queued>[] => {
    if (one !== entry) return [one];
    return next === undefined ? [] : [{ ...one, item: next }];
  });
  update(turn, {
    ...inEach(turn.state, (one) => (one.store === box ? settleCopy(one, key, copy.seq) : one)),
    row: { ...row, entries },
  });
  return true;
}
