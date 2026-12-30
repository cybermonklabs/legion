import { expect, test } from "bun:test";
import {
  answerTo,
  beat,
  comes,
  copy,
  idle,
  known,
  page,
  type Rig,
  reconnect,
  STORED,
} from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";

const LONG = 600_000;
const beatOf = (rig: Rig, mailbox_id: string): Rig => beat(rig, { ...known(1n), mailbox_id });
const reads = (rig: Rig): number => rig.calls("mail").length;

/** The library has left m1 for m2, and the host has message 1 of m2 open since the connection before. */
function onSecond(): Rig {
  const rig = beatOf(idle(), "m2").answer("mail", page([copy(1)], 1n, { mailbox_id: "m2" }));
  reconnect(rig);
  if (rig.state.attempts.some(({ kind }) => kind === "list")) rig.answer("list", STORED);
  return rig.answer("mail", page([copy(1)], 1n, { mailbox_id: "m2" }));
}

/** A word names m1, a read asks which mailbox stands, and its page is dropped: m1 stands, and asks for a wait. */
function dropped(): Rig {
  const rig = beatOf(onSecond(), "m1");
  rig.word("m1", "not-now");
  return rig.answer("mail", page([], 0n, { mailbox_id: "m1", retry_after_ms: LONG }));
}

/** The present mailbox m2 asks for a wait. */
function waiting(): Rig {
  const rig = onSecond();
  rig.word("m1", "handled");
  comes(rig, copy(3), "m2");
  return rig.answer("mail", page([], 1n, { mailbox_id: "m2", retry_after_ms: LONG }));
}

const CASES = [
  { what: "a dropped page of the other mailbox", start: dropped, own: "m1", other: "m2" },
  { what: "a page of the present mailbox", start: waiting, own: "m2", other: "m1" },
] as const;

test.each(CASES)("rule 11: the wait of $what holds the next read back", ({ start, own }) => {
  const rig = start();
  const sent = reads(rig);
  rig.advance(rig.now + 1_000);
  beatOf(rig, own);
  expect(reads(rig)).toBe(sent);
  expect(reads(rig.advance(rig.now + LONG - 1_001))).toBe(sent);
  expect(reads(rig.advance(rig.now + LONG))).toBeGreaterThan(sent);
});

test.each(CASES)(
  "rule 11: a heartbeat that went out after it and names the other mailbox ends the wait of $what",
  ({ start, other }) => {
    const rig = start();
    const sent = reads(rig);
    expect(reads(beatOf(rig, other))).toBe(sent + 1);
  }
);

test.each(CASES)(
  "rule 11: no live copy and no heartbeat from before it ends the wait of $what",
  ({ start, other }) => {
    const rig = start();
    const sent = reads(rig);
    const fence = { ...heartbeatFence(rig.state), pages: heartbeatFence(rig.state).pages - 1 };
    comes(rig, copy(2), other);
    rig.event({ kind: "heartbeat", fence, mail: { ...known(1n), mailbox_id: other } }).run();
    expect(reads(rig)).toBe(sent);
  }
);

const ELSEWHERE = { refusal: { code: "other_mailbox", mailbox_id: "m1" } } as const;
const PLACES = { result: { mailbox_id: "m1", log_id: "l1", places: new Map() } };
const WORDS = [
  { what: "a receipt that is refused", call: "receipt", word: "handled", answer: ELSEWHERE },
  { what: "a receipt with places", call: "receipt", word: "handled", answer: PLACES },
  { what: "a refusal", call: "refuse", word: "never", answer: ELSEWHERE },
] as const;

/** The present mailbox m2 asks for a wait, and the host's word on message 1 goes out before or after its page. */
function hearsOther({ call, word, answer }: (typeof WORDS)[number], isAfter: boolean): Rig {
  const rig = comes(onSecond(), copy(3), "m2");
  if (!isAfter) rig.word("m1", word);
  rig.answer("mail", page([], 1n, { mailbox_id: "m2", retry_after_ms: LONG }));
  if (isAfter) rig.word("m1", word);
  expect(rig.calls("mail")).toHaveLength(SENT);
  return answerTo(rig, rig.last(call), answer);
}
const SENT = 4;

test.each(WORDS)(
  "rule 11, RD13: a page's wait ends where $what went out after the page and hears of the other mailbox",
  (one) => {
    expect(hearsOther(one, true).calls("mail")).toHaveLength(SENT + 1);
  }
);

test.each(WORDS)(
  "rule 11, RD13: a page's wait stays where $what went out before the page and hears of a mailbox that was left",
  (one) => {
    const rig = hearsOther(one, false);
    expect(rig.advance(rig.now + LONG - 1).calls("mail")).toHaveLength(SENT);
  }
);
