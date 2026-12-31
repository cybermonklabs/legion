import { expect, test } from "bun:test";
import {
  beat,
  copy,
  idle,
  known,
  page,
  Rig,
  STORED,
  session,
} from "../../test/native/session-bench";

const TWO_MINUTES = 120_000;
const KINDS = ["mail-silent", "mail-answers", "receipts-silent", "receipts-answered"];

const told = (rig: Rig) =>
  rig.acts.flatMap((act) =>
    act.kind === "tell" && KINDS.includes(act.notice.kind) ? [act.notice] : []
  );

const confirmed = (seq: bigint) => ({
  mailbox_id: "m1",
  log_id: "l1",
  places: new Map([[session, { seq, log_seq: seq * 10n, log_id: "l1" }]]),
});

const handledOne = () =>
  new Rig()
    .start()
    .answer("mail", page([copy(1)]))
    .word("m1", "handled");

test("a receipt without an answer has its own pair, and the mail is said to stand in neither", () => {
  const rig = handledOne().advance(TWO_MINUTES);
  expect(told(rig)).toEqual([{ kind: "receipts-silent", since: 0 }]);
  rig.advance(TWO_MINUTES + 60_000).answer("receipt", confirmed(1n));
  expect(told(rig)).toEqual([{ kind: "receipts-silent", since: 0 }, { kind: "receipts-answered" }]);
  rig.advance(rig.now + 600_000);
  expect(told(rig)).toHaveLength(2);
});

test("a refusal without an answer belongs to the receipts", () => {
  const rig = new Rig()
    .start()
    .answer("mail", page([copy(1)]))
    .word("m1", "never")
    .advance(TWO_MINUTES);
  expect(told(rig)).toEqual([{ kind: "receipts-silent", since: 0 }]);
});

test("both pairs hold at once, and each ends for itself", () => {
  const rig = handledOne();
  beat(rig, known(2n)).advance(TWO_MINUTES);
  expect(told(rig)).toEqual([
    { kind: "mail-silent", since: 0 },
    { kind: "receipts-silent", since: 0 },
  ]);
  rig.answer("mail", page([copy(2)], 2n));
  expect(told(rig).slice(2)).toEqual([{ kind: "mail-answers" }]);
  rig.word("m2", "handled").answer("receipt", confirmed(2n));
  expect(told(rig).slice(3)).toEqual([{ kind: "receipts-answered" }]);
});

test("a new connection alone does not answer: the first standstill goes on until a page has come", () => {
  const rig = idle();
  rig.event({ kind: "down" }).advance(TWO_MINUTES);
  rig.event({ kind: "up" }).run();
  expect(told(rig)).toEqual([{ kind: "mail-silent", since: 0 }]);
  rig.event({ kind: "down" }).advance(rig.now + 300_000);
  rig.event({ kind: "up" }).run();
  expect(told(rig)).toHaveLength(1);
  rig.answer("mail", page());
  expect(told(rig)).toEqual([{ kind: "mail-silent", since: 0 }, { kind: "mail-answers" }]);
});

test("after two minutes of unknown mail a heartbeat that shows nothing new is an answer", () => {
  const rig = idle();
  beat(rig, { state: "unknown", retry_after_ms: 1_000 }).advance(TWO_MINUTES);
  expect(told(rig)).toEqual([{ kind: "mail-silent", since: 0 }]);
  beat(rig, known());
  expect(told(rig)).toEqual([{ kind: "mail-silent", since: 0 }, { kind: "mail-answers" }]);
});

test("a heartbeat that shows something new is none, and the page that it asks for is", () => {
  const rig = idle();
  beat(rig, { state: "unknown", retry_after_ms: 1_000 }).advance(TWO_MINUTES);
  beat(rig, known(1n));
  expect(told(rig)).toHaveLength(1);
  rig.answer("mail", page([copy(1)]));
  expect(told(rig)).toEqual([{ kind: "mail-silent", since: 0 }, { kind: "mail-answers" }]);
});

test("where only the host's answer was missing, that answer is enough", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.advance(TWO_MINUTES);
  expect(told(rig)).toEqual([{ kind: "mail-silent", since: 0 }]);
  rig.word("m1", "handled");
  expect(told(rig)).toEqual([{ kind: "mail-silent", since: 0 }, { kind: "mail-answers" }]);
});

test("a host's answer after an outage is not enough", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.event({ kind: "down" }).advance(TWO_MINUTES);
  rig.event({ kind: "up" }).run().word("m1", "handled");
  expect(told(rig)).toEqual([{ kind: "mail-silent", since: 0 }]);
  rig.answer("mail", page([copy(1)]));
  expect(told(rig)).toEqual([{ kind: "mail-silent", since: 0 }, { kind: "mail-answers" }]);
});

test("a list that holds the mail back is answered by the page after it, not by the list", () => {
  const rig = new Rig().event({ kind: "up" }).run().advance(TWO_MINUTES);
  expect(told(rig)).toEqual([{ kind: "mail-silent", since: 0 }]);
  rig.answer("list", STORED);
  expect(told(rig)).toHaveLength(1);
  rig.answer("mail", page());
  expect(told(rig)).toEqual([{ kind: "mail-silent", since: 0 }, { kind: "mail-answers" }]);
});
