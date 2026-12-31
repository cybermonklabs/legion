import { expect, test } from "bun:test";
import { gapIdOf, hexId } from "../../test/native/hex-id";
import { Bench, copy, ID, NOW, page, read, receipt } from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";
import { gapName } from "../../test/native/session-judge/host";
import type { SessionItem, SessionRequest } from "../../test/native/session-judge/types";

const uncalled = "7: the host gets a copy that never came";
const item = (n: number): SessionItem => ({
  kind: "unreadable",
  messageId: ID(n),
  reason: { kind: "unreadable" },
});
const from = (n: number): SessionRequest => ({
  verb: "mail",
  request: { mailbox_id: "mailbox-1", after: new Map([[SESSION, BigInt(n)]]) },
});
const place = (n: number) => ({ seq: BigInt(n), log_id: "log-1", log_seq: BigInt(n + 1) });

function takesFirst(b: Bench): void {
  b.signed();
  b.read([copy(1)]);
  b.judge.given(item(1), b.seen);
  b.judge.said(ID(1), "done", false, b.now);
  b.host = { ...b.host, handled: new Set([ID(1)]) };
  b.copies = [copy(1), copy(2)];
}

function given(b: Bench, n: number): readonly string[] {
  b.judge.given(item(n), b.seen);
  return b.judge.faults;
}

test("a page with more counts where it comes further than its read, and not where it does not", () => {
  const further = new Bench();
  takesFirst(further);
  further.answer(further.send(from(1)), { ...page([copy(2)]), more: true });
  expect(given(further, 2)).toEqual([]);
  const still = new Bench();
  takesFirst(still);
  still.answer(still.send(from(1)), {
    ...page([copy(2)]),
    through: new Map([[SESSION, place(1)]]),
    more: true,
  });
  expect(given(still, 2)).toEqual([uncalled]);
});

test("a page with more counts where it names a mailbox for which its read named no number", () => {
  const own = new Bench();
  own.signed();
  own.copies = [copy(1)];
  own.answer(own.send(read), {
    ...page([copy(1)]),
    through: new Map([[SESSION, place(0)]]),
    more: true,
  });
  expect(given(own, 1)).toEqual([]);
  const other = new Bench();
  takesFirst(other);
  other.answer(other.send(from(1)), {
    ...page([copy(2)]),
    through: new Map([
      [SESSION, place(1)],
      ["another", place(0)],
    ]),
    more: true,
  });
  expect(given(other, 2)).toEqual([]);
});

test("a first page with more and an empty through is no answer, and its read waits a pause", () => {
  const b = new Bench();
  b.signed();
  b.copies = [copy(1)];
  b.answer(b.send(read), { ...page([copy(1)]), through: new Map(), more: true });
  expect(given(b, 1)).toContain(uncalled);
  b.judge.sent(b.call + 1, read, `request-${b.call}`, b.seen);
  expect(b.judge.faults).toContain(
    "6: the same mail goes again without a pause, a step forward or a cause"
  );
});

test("the read after an unreadable page waits for the pause of a call without an answer", () => {
  const unread = () => {
    const b = new Bench();
    b.signed();
    b.copies = [copy(1)];
    const call = b.send(read);
    b.answer(call, { ...page(), through: new Map(), more: true });
    b.answer(call, page([copy(1)]));
    return b;
  };
  const early = unread();
  early.now += 4_999;
  early.send(read);
  expect(early.judge.faults).toEqual(["calls: one_at_a_time (mail)"]);
  const b = unread();
  b.now += 5_000;
  b.answer(b.send(read), page([copy(1)]));
  expect(given(b, 1)).toEqual([]);
  expect(given(unread(), 1)).toEqual([uncalled]);
});

test("a receipt names the entry of a gap only where a page has ended with it", () => {
  const entry = "calls: a receipt names an entry that is no copy and that no page ended with";
  const inside = new Bench();
  inside.signed();
  inside.copies = [copy(1), copy(3)];
  inside.answer(inside.send(read), page([copy(1), copy(3)]));
  inside.send(receipt(2));
  expect(inside.judge.faults).toContain(entry);
  const last = new Bench();
  last.signed();
  last.copies = [copy(1)];
  last.answer(last.send(read), {
    ...page([copy(1)]),
    through: new Map([[SESSION, place(2)]]),
  });
  last.judge.given(item(1), last.seen);
  last.judge.said(ID(1), "done", false, last.now);
  last.host = { ...last.host, handled: new Set([ID(1)]) };
  last.send(receipt(2));
  expect(last.judge.faults).toEqual([]);
});

test("the wait of a page counts where the page is dropped or answers another try", () => {
  const wait = "calls: before_wait (mail)";
  const moved = new Bench();
  moved.signed();
  moved.judge.live("mailbox-1", 1n, ID(1));
  const first = moved.send(read);
  moved.judge.live("mailbox-2", 1n, ID(2));
  moved.answer(first, page([], "mailbox-2", 20_000));
  moved.now += 19_000;
  moved.send(read);
  expect(moved.judge.faults).toEqual([wait]);
  const twice = new Bench();
  twice.signed();
  const older = twice.send(read);
  twice.now += 5_000;
  twice.answer(twice.send(read), page());
  twice.answer(older, page([], "mailbox-1", 20_000));
  twice.now += 19_000;
  twice.send(from(0));
  expect(twice.judge.faults).toEqual([wait]);
  const newer = new Bench();
  newer.signed();
  const answered = newer.send(read);
  newer.now += 5_000;
  const out = newer.send(read);
  newer.answer(answered, page());
  newer.answer(out, page([], "mailbox-1", 20_000));
  newer.now += 19_000;
  newer.send(from(0));
  expect(newer.judge.faults).toEqual([wait]);
});

test("a saved gap is never told again, and a receipt names it again when a page does", () => {
  const owed = "receipts: a gap that the host has saved does not go at once";
  const again = "3: a gap that the host has saved is told again";
  const gap_id = hexId("gap", 1);
  const gap = { gap_id, kind: "lost", session: SESSION, mailbox_id: "mailbox-1", since: NOW };
  const none = receipt();
  const confirms: SessionRequest =
    none.verb === "receipt"
      ? { verb: "receipt", request: { ...none.request, gaps: [gapIdOf(gap)] } }
      : none;
  const b = new Bench();
  b.signed();
  b.answer(b.send(read), { ...page(), gaps: [gap] });
  b.judge.given({ kind: "gap", gap }, b.seen);
  b.judge.said(gapName(gap), "done", true, b.now);
  b.host = { ...b.host, gaps: new Set([gapName(gap)]) };
  b.answer(b.send(confirms), {
    mailbox_id: "mailbox-1",
    log_id: "log-1",
    places: new Map([[SESSION, place(0)]]),
  });
  b.judge.rests(b.seen);
  expect(b.judge.faults).toEqual([]);
  const told = b.judge.copy();
  told.given({ kind: "gap", gap }, b.seen);
  expect(told.faults).toEqual([again]);
  b.now += 5_000;
  b.answer(b.send(from(0)), { ...page(), gaps: [gap] });
  b.judge.rests(b.seen);
  expect(b.judge.faults).toEqual([owed]);
});

test("the saved gap of a full record goes before the first page, but not once another mailbox is named", () => {
  const gap_id = hexId("gap", 1);
  const gap = { gap_id, kind: "lost", session: SESSION, mailbox_id: "mailbox-1", since: NOW };
  const saves = (b: Bench, request: SessionRequest) => {
    b.answer(b.send(request), { ...page(), gaps: [gap], gaps_full: true, through: new Map() });
    b.judge.given({ kind: "gap", gap }, b.seen);
    b.judge.said(gapName(gap), "done", true, b.now);
    b.host = { ...b.host, gaps: new Set([gapName(gap)]) };
  };
  const owed = "receipts: a saved gap of a full record waits for the first page";
  const first = new Bench();
  first.signed();
  saves(first, read);
  first.judge.rests(first.seen);
  expect(first.judge.faults).toEqual([owed]);
  const moved = new Bench();
  moved.signed();
  moved.read();
  saves(moved, from(0));
  const refusal = { code: "other_mailbox", mailbox_id: "mailbox-2" };
  const call = moved.send(from(0));
  const request_id = call.toString(16).padStart(32, "0");
  moved.judge.answered(call, { request_id, refusal }, from(0), [], moved.seen);
  moved.judge.rests(moved.seen);
  expect(moved.judge.faults).not.toContain(owed);
});

test("the page of a read that went out two minutes ago is not heard at all", () => {
  for (const [after, faults] of [
    [119_999, []],
    [120_000, [uncalled]],
  ] as const) {
    const b = new Bench();
    b.signed();
    b.copies = [copy(1)];
    const call = b.send(read);
    b.now = NOW + after;
    b.answer(call, page([copy(1)]));
    expect(given(b, 1)).toEqual([...faults]);
  }
});

test("a dropped page of the present mailbox says how far that goes", () => {
  const b = new Bench();
  b.signed();
  const first = b.send(read);
  b.judge.live("mailbox-1", 1n, ID(1));
  b.judge.live("mailbox-2", 1n, ID(1));
  b.store = "mailbox-2";
  b.answer(first, page([copy(1), copy(2)], "mailbox-2"));
  b.send({ verb: "mail", request: { mailbox_id: "mailbox-2", after: new Map(), reach: 2n } });
  expect(b.judge.faults).toEqual([]);
  b.send({ verb: "mail", request: { mailbox_id: "mailbox-2", after: new Map(), reach: 3n } });
  expect(b.judge.faults).toContain("calls: reach (mail)");
});

test("the page of another try says how far the mailbox goes, and leaves the number where it is", () => {
  const b = new Bench();
  takesFirst(b);
  const older = b.send(from(1));
  b.now += 5_000;
  const newer = b.send(from(1));
  b.copies = [copy(1), copy(2), copy(3)];
  b.answer(newer, page([copy(2)]));
  b.answer(older, page([copy(2), copy(3)]));
  b.send({
    verb: "mail",
    request: { mailbox_id: "mailbox-1", after: new Map([[SESSION, 2n]]), reach: 3n },
  });
  expect(b.judge.faults).toEqual([]);
});
