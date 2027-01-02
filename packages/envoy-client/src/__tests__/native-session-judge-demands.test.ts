import { expect, test } from "bun:test";
import { Bench, copy, list, page, read, start } from "../../test/native/session-judge/cases";
import { atOf } from "../../test/native/session-judge/types";

const signin = "follows: an owed sign-in waits for an unrelated save";
const mailbox = "calls: disagreeing first-page and live mailboxes have no fresh unnumbered read";
const reach = "calls: a new reading omits the highest dropped copy from reach";

test("a changed sign-in with a saved list and no restored topic owes another list without a host save", () => {
  const b = new Bench();
  b.host = { ...b.host, at: atOf({ ...list, list_seq: 0n }) };
  b.judge.connects();
  b.answer(b.send(start), { status: "changed", list });
  b.judge.rests(b.seen);
  expect(b.judge.faults).toContain(signin);
});

test("an unanswered sign-in remains an active obligation rather than a missing send", () => {
  const b = new Bench();
  b.judge.connects();
  b.answer(b.send(start), { status: "changed", list });
  b.send({
    verb: "list",
    request: {
      start: true,
      whole: false,
      new_session: false,
      base: { log_id: "log-1", list_seq: 1n, write: list.write },
      add: [],
      remove: [],
      saved: [],
    },
  });
  b.judge.rests(b.seen);
  expect(b.judge.faults).not.toContain(signin);
});

test("a first page of a different mailbox requires a new read before any heartbeat", () => {
  const b = new Bench();
  b.signed();
  const first = b.send(read);
  b.judge.live("mailbox-2", 3n, "x");
  b.answer(first, page());
  b.judge.rests(b.seen);
  expect(b.judge.faults).toContain(mailbox);
});

test("a fresh unnumbered read resolves first-page and live mailbox disagreement", () => {
  const b = new Bench();
  b.signed();
  const first = b.send(read);
  b.judge.live("mailbox-2", 3n, "x");
  b.answer(first, page());
  b.send(read);
  b.judge.rests(b.seen);
  expect(b.judge.faults).not.toContain(mailbox);
});

test("the first reset read names the highest copy received on the previous connection", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1), copy(2)]);
  b.judge.connects();
  b.send({ verb: "mail", request: { mailbox_id: b.store, after: new Map() } });
  expect(b.judge.faults).toContain(reach);
  const good = new Bench();
  good.signed();
  good.read([copy(1), copy(2)]);
  good.judge.connects();
  good.send({ verb: "mail", request: { mailbox_id: good.store, after: new Map(), reach: 2n } });
  expect(good.judge.faults).not.toContain(reach);
});

test("a marked wish written after an answer adds no save gate to that answer", () => {
  const b = new Bench();
  b.host = { ...b.host, at: atOf({ ...list, list_seq: 0n }) };
  b.judge.connects();
  b.answer(b.send(start), { status: "changed", list });
  b.host = {
    ...b.host,
    isAsked: true,
    changes: [{ id: "later", topic: "T", kind: "follow", wasFollowed: true }],
  };
  b.judge.rests(b.seen);
  expect(b.judge.faults).toContain(signin);
});

for (const status of ["stored", "no_list"] as const) {
  test(`${status} clears the changed-answer demand observation`, () => {
    const b = new Bench();
    b.judge.connects();
    b.answer(b.send(start), { status: "changed", list });
    const call = b.send(start);
    b.answer(call, status === "no_list" ? { status } : { status, list, added: [], refused: [] });
    b.judge.rests(b.seen);
    expect(b.judge.faults).not.toContain(signin);
  });
}

test("a later retry answer after a sibling stored answer creates no new sign-in", () => {
  const b = new Bench();
  b.judge.connects();
  const first = b.send(start);
  b.now += 5_000;
  const retry = b.send(start);
  b.answer(first, { status: "stored", list, added: [], refused: [] });
  b.answer(retry, { status: "changed", list: { ...list, list_seq: 2n } });
  b.judge.rests(b.seen);
  expect(b.judge.faults).not.toContain(signin);
});
