import { expect, test } from "bun:test";
import { Bench, list, start } from "../../test/native/session-judge/cases";
import { saves } from "../../test/native/session-judge/host";
import { atOf, type SessionNews } from "../../test/native/session-judge/types";

const marked = { id: "t", topic: "T", kind: "follow", wasFollowed: true } as const;
const changed = { status: "changed", list: { ...list, topics: ["U"] } } as const;
const notice: SessionNews = {
  answered: [],
  refused: [],
  takenOff: [],
  takenOn: [{ topic: "T", reason: "changed_elsewhere" }],
  list: { at: atOf(list), topics: ["U"], leavesOut: [] },
};
const missing = "follows: a restored topic is saved without its notice";
const early = "follows: a restored topic's notice is not saved before the sign-in";
const repeated = "follows: a restored topic is told again without new restoration evidence";
const nextStart = {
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
} as const;

function recovery(): Bench {
  const b = new Bench();
  b.host = { ...b.host, isAsked: true, changes: [marked], wish: new Set(["T"]) };
  b.judge.startsAnew(b.host, b.now);
  b.judge.connects();
  b.answer(b.send(start), changed);
  return b;
}

function save(b: Bench, news: SessionNews): void {
  const before = b.host;
  b.host = saves(before, news);
  b.judge.saved(news, before, b.host);
}

test("a marked null-base restart requires the restored-topic notice in its list save", () => {
  const b = recovery();
  save(b, { ...notice, takenOn: [] });
  expect(b.judge.faults).toContain(missing);
});

test("a restored-topic notice holds its sign-in until its own successful save", () => {
  const b = recovery();
  b.send(nextStart);
  expect(b.judge.faults).toContain(early);
  const saved = recovery();
  save(saved, notice);
  saved.send(nextStart);
  expect(saved.judge.faults).not.toContain(early);
});

test("one restoration notice consumes the mark before a later duplicate save", () => {
  const b = recovery();
  save(b, notice);
  save(b, { ...notice, list: undefined });
  expect(b.judge.faults).toContain(repeated);
});

test("a newly wished topic with no restoration evidence needs no notice or save gate", () => {
  const b = new Bench();
  b.host = { ...b.host, isAsked: true, changes: [{ id: "t", topic: "T", kind: "follow" }] };
  b.judge.startsAnew(b.host, b.now);
  b.judge.connects();
  b.answer(b.send(start), changed);
  b.judge.asked();
  b.judge.named(b.host);
  save(b, { ...notice, takenOn: [] });
  expect(b.judge.faults).toEqual([]);
});

test("a host that knows no list has nothing added back, so its sign-in waits for no notice", () => {
  const b = recovery();
  b.judge.asked();
  b.judge.knowsNone(b.host);
  b.send(nextStart);
  expect(b.judge.faults).not.toContain(early);
  const known = recovery();
  known.judge.asked();
  known.judge.named(known.host);
  known.send(nextStart);
  expect(known.judge.faults).toContain(early);
});
