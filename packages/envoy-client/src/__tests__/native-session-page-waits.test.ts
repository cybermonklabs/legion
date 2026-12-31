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
  session,
} from "../../test/native/session-bench";
import { heartbeatFence, openCalls } from "../native/session";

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
    const fence = {
      ...heartbeatFence(rig.state, rig.now),
      pages: heartbeatFence(rig.state, rig.now).pages - 1,
    };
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

const TAKEN = { result: { status: "refused" } };
const CONFIRMED = {
  result: {
    ...PLACES.result,
    places: new Map([[session, { seq: 1n, log_seq: 10n, log_id: "l1" }]]),
  },
};
const LATE = [
  { ...WORDS[0], answer: { refusal: { ...ELSEWHERE.refusal, mailbox_id: "m2" } }, done: CONFIRMED },
  { ...WORDS[1], answer: { result: { ...PLACES.result, mailbox_id: "m2" } }, done: CONFIRMED },
  { ...WORDS[2], answer: { refusal: { ...ELSEWHERE.refusal, mailbox_id: "m2" } }, done: TAKEN },
] as const;

test.each(LATE)(
  "rule 2: $what names another mailbox although a newer try is answered, and that mailbox is read at once",
  ({ call, word, answer, done }) => {
    const rig = comes(idle(), copy(1));
    rig.word("m1", word);
    const older = rig.last(call);
    rig.advance(5_000);
    expect(rig.last(call).call).toBeGreaterThan(older.call);
    answerTo(rig, rig.last(call), done);
    const count = reads(rig);
    answerTo(rig, older, answer);
    expect(reads(rig)).toBe(count + 1);
    expect(rig.last("mail").request).toEqual({ verb: "mail", request: { after: new Map() } });
  }
);

/** A refusal went out twice in m1, and the answer to its newer try has settled it. */
function settledTwice(): { readonly rig: Rig; readonly older: { readonly call: number } } {
  const rig = comes(idle(), copy(1));
  rig.word("m1", "never");
  const older = rig.last("refuse");
  rig.advance(5_000);
  return { rig: answerTo(rig, rig.last("refuse"), TAKEN), older };
}

test("rule 2: a needless try is heard for two minutes, on its own connection", () => {
  const heard = (change: (rig: Rig) => unknown): number => {
    const { rig, older } = settledTwice();
    change(rig);
    const store = rig.state.mailbox.store;
    answerTo(rig, older, LATE[2].answer);
    return rig.state.mailbox.store === store ? 0 : 1;
  };
  expect(heard(() => undefined)).toBe(1);
  expect(heard((rig) => rig.advance(rig.now + 119_999))).toBe(1);
  expect(heard((rig) => rig.advance(rig.now + 120_000))).toBe(0);
  expect(heard((rig) => reconnect(rig))).toBe(0);
  expect(openCalls(settledTwice().rig.state).has(settledTwice().older.call)).toBe(true);
});

test("rule 2: a refusal from before the present mailbox names one that is newer still, and that one is read", () => {
  const rig = comes(idle(), copy(1));
  rig.word("m1", "never");
  const refusal = rig.last("refuse");
  beatOf(rig, "m2");
  answerTo(rig, refusal, { refusal: { code: "other_mailbox", mailbox_id: "m3" } });
  expect(rig.state.mailbox.store).toBe("m3");
});

test("LV12: a live copy of a mailbox that was never seen ends the wait of the one before, and a read goes at once", () => {
  const rig = idle();
  comes(rig, copy(3)).answer("mail", page([], 1n, { retry_after_ms: LONG }));
  const sent = reads(rig);
  comes(rig, copy(2), "m2");
  expect(reads(rig)).toBe(sent + 1);
  expect(rig.last("mail").request).toEqual({ verb: "mail", request: { after: new Map() } });
});
