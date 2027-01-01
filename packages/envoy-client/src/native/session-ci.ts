import type {
  CiReference,
  SessionMailCopy,
  SessionReadOneResult,
} from "@legion/contracts/envoy-native";
import { finishGiven, withText } from "./given-again";
import { complete, TRY_MS } from "./mailbox";
import { inEach } from "./other-mailboxes";
import { messageItem, readText } from "./read-session-copy";
import type { Entry } from "./row";
import { restore } from "./session-moves";
import { fit, tellUnfit } from "./session-settle";
import {
  type CiWithoutText,
  later,
  type Queued,
  type SessionAnswer,
  type Turn,
  update,
} from "./session-state";
import { blocked, canGo, named, opened, type Pace, sent } from "./session-waits";

const FIRST_WAIT_MS = 30_000;
const LATER_WAIT_MS = 5_000;
const LATER_WAIT_EVERY_MS = 60_000;

interface Lookup {
  /** @internal The message that waits for the answer, by its key in the row or among those given again. Once it has gone without its text, the
   * answer only says whether the store answers again. */
  readonly waiting?: { readonly key: string; readonly reference: CiReference };
  /** @internal How many pages had come when it went out. */
  readonly pages: number;
  readonly until: number;
}

export interface CiLookups {
  /** @internal Every try without an answer, by its call. */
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
  const waiting = { key, reference };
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
  update(turn, { ci: { open: new Map(), pace: opened(ci.pace, turn.now) } });
  fit(turn, "read");
  if (lookup.waiting === undefined) return true;
  const { key, reference } = lookup.waiting;
  const { status, message } = answer.result as SessionReadOneResult;
  if (message !== undefined) goWith(turn, key, { body: message.body });
  else if (status === "not_for_you") finish(turn, key);
  else goWithoutText(turn, key, reference, status === "too_large" ? status : "ended");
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

function goWith(
  turn: Turn,
  key: string,
  text: { readonly body: string } | { readonly ciWithoutText: CiWithoutText }
): void {
  const { again, name, row } = turn.state;
  const entries = row.entries.map((entry): Entry<Queued> => {
    if (entry.key !== key || "gap" in entry.item) return entry;
    const { reference, ...queued } = entry.item;
    if ("ciWithoutText" in text)
      return { ...entry, item: { ...queued, item: { ...queued.item, ...text } } };
    const read = readText(queued.mail, text.body);
    const item = read.kind === "message" ? messageItem(name, read) : read;
    return { ...entry, item: { ...queued, item } };
  });
  update(turn, { row: { ...row, entries }, again: withText(again, key, text) });
}

/** @internal The message is not for this session, so the host hears nothing of it. */
function finish(turn: Turn, key: string): void {
  const { again, row } = turn.state;
  const entries = row.entries.filter((entry) => entry.key !== key);
  if (entries.length < row.entries.length)
    update(turn, {
      ...inEach(turn.state, (one) => complete(one, key, false)),
      row: { ...row, entries },
    });
  else if (again.unfinished.has(key)) update(turn, { again: finishGiven(again, key) });
}
