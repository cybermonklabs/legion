import { expect, test } from "bun:test";
import { Bench, copy, ID, NOW } from "../../test/native/session-judge/cases";
import type { SessionItem } from "../../test/native/session-judge/types";

const untold =
  "silence: the host hears of a standstill, and nothing has stood still for two minutes";

function putOff(b: Bench): void {
  b.host = { ...b.host, open: [] };
  b.judge.said(ID(1), "not-now", false, b.now);
}

const item: SessionItem = {
  kind: "unreadable",
  messageId: ID(1),
  reason: { kind: "unreadable" },
};

function givesFirst(b: Bench): void {
  b.judge.given(item, b.seen);
  b.host = { ...b.host, open: [{ call: 1, name: ID(1), item }] };
}

test("a message that the host has put off twice stands still since its first call", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  givesFirst(b);
  putOff(b);
  b.now = NOW + 60_000;
  givesFirst(b);
  putOff(b);
  b.now = NOW + 120_000;
  b.judge.silent(true, b.seen);
  expect(b.judge.faults).toEqual([]);
});

test("a message that the host has taken is no standstill", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  givesFirst(b);
  b.host = { ...b.host, open: [] };
  b.judge.said(ID(1), "done", false, b.now);
  b.now = NOW + 120_000;
  b.judge.silent(true, b.seen);
  expect(b.judge.faults).toEqual([untold]);
});
