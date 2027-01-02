import { expect, test } from "bun:test";
import {
  Bench,
  copy,
  ID,
  list,
  liveFrame,
  NOW,
  page,
  read,
  receipt,
  start,
} from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";
import type { SessionRequest } from "../../test/native/session-judge/types";

const refusal = (seq: number, store = "mailbox-1"): SessionRequest => ({
  verb: "refuse",
  request: {
    mailbox_id: store,
    session: SESSION,
    seq: BigInt(seq),
    reason: { kind: "unreadable" },
  },
});
const has = (b: Bench, rule: string) => b.judge.faults.some((fault) => fault.includes(rule));

test("R2-5: an old refusal cannot credit the same id in the new mailbox", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  const old = b.send(refusal(1));
  b.store = "mailbox-2";
  b.read([copy(1)]);
  b.answer(old, { status: "refused" });
  b.send(receipt(1, null, b.store));
  expect(has(b, "unfinished")).toBe(true);
});

test("R2-6: a receipt uses what the page showed, not a newly restored copy", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(2)]);
  b.host = { ...b.host, handled: new Set([ID(2)]) };
  b.copies = [copy(1), copy(2)];
  b.send(receipt(2));
  expect(has(b, "unfinished")).toBe(false);
});

test("R2-7: the wait of an overtaken page counts, and that of an overtaken refusal does not", () => {
  const b = new Bench();
  b.signed();
  const old = b.send(read);
  b.now += 5_000;
  b.read([copy(1)]);
  b.now += 2_000;
  b.answer(old, page([], b.store, 30_000));
  b.send(read);
  expect(has(b, "before_wait")).toBe(true);
  const refused = new Bench();
  refused.signed();
  const earlier = refused.send(read);
  refused.now += 5_000;
  refused.read();
  refused.refuse(earlier, "unavailable", 30_000);
  refused.send(read);
  expect(has(refused, "before_wait")).toBe(false);
});

test("R2-8: two refusals have independent service waits", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1), copy(2)]);
  const a = b.send(refusal(1));
  b.refuse(a, "unavailable", 30_000);
  const c = b.send(refusal(2));
  b.refuse(c, "unavailable", 1_000);
  expect(has(b, "before_wait")).toBe(false);
  b.now += 1_000;
  b.send(refusal(1));
  expect(has(b, "before_wait")).toBe(true);
});

test("R2-10: a lost answer to intervening rights does not discharge registration", () => {
  const b = new Bench();
  b.signed();
  b.judge.newRights();
  b.judge.connects();
  b.send(start);
  b.judge.newRights();
  b.judge.connects();
  b.send(read);
  expect(has(b, "before the list is stored")).toBe(true);
});

test("R2-11: put-off and missing Envoy-Kind live copies do not advance reading", () => {
  const b = new Bench();
  b.signed();
  b.read();
  b.judge.said(ID(2), "not-now", false, NOW);
  b.judge.liveCopy({ mailbox_id: b.store, copy: copy(1) }, true, b.seen);
  b.send({ verb: "mail", request: { mailbox_id: b.store, after: new Map([[SESSION, 1n]]) } });
  expect(has(b, "beyond_reading")).toBe(true);
  const missing = new Bench();
  missing.signed();
  missing.read();
  const frame = liveFrame(1);
  missing.judge.liveFrame(
    { ...frame, headers: frame.headers.filter(([name]) => name !== "Envoy-Kind") },
    missing.seen
  );
  missing.send({
    verb: "mail",
    request: { mailbox_id: missing.store, after: new Map([[SESSION, 1n]]) },
  });
  expect(has(missing, "beyond_reading")).toBe(true);
});

test("R2-12: a required sign-in retains the established highest-handled evidence", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1), copy(2), copy(3)]);
  b.host = { ...b.host, handled: new Set([ID(1), ID(3)]) };
  b.answer(b.send(start), { status: "stored", list, added: [], refused: [] });
  b.send(receipt(1, { message_id: ID(1), log_id: "log-1", log_seq: 2n }));
  expect(has(b, "handled_lower")).toBe(true);
});
