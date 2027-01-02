import { expect, test } from "bun:test";
import type { HeartbeatMail } from "@legion/contracts/envoy-native";
import {
  Bench,
  copy,
  ID,
  list,
  page,
  read,
  receipt,
  start,
} from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";
import type { SessionRequest } from "../../test/native/session-judge/types";

const asks = "calls: no read asks at once which mailbox is the present one";
const from = (seq: bigint): SessionRequest => ({
  verb: "mail",
  request: { mailbox_id: "mailbox-1", after: new Map([[SESSION, seq]]) },
});
const beat = (mailbox_id: string, log_id: string): HeartbeatMail => ({
  state: "known",
  mailbox_id,
  log_id,
  list_seq: 1n,
  list_write: list.write,
  list_read: true,
  newest: new Map(),
  taken_off: new Map(),
  gaps: false,
  given_again: false,
  replaces_wanted: false,
});

function rests(b: Bench): readonly string[] {
  const own = b.judge.copy();
  own.rests(b.seen);
  return own.faults;
}

test("a second word on a left mailbox, while the read for the first is out, brings one more read", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  b.store = "mailbox-2";
  b.judge.live("mailbox-2", 1n, ID(1));
  b.read([copy(1)]);
  b.judge.live("mailbox-1", 2n, ID(2));
  expect(rests(b)).toContain(asks);
  const first = b.send(read);
  b.judge.live("mailbox-1", 3n, ID(3));
  b.answer(first, page([copy(1)], "mailbox-2"));
  expect(rests(b)).toContain(asks);
  b.answer(b.send(read), page([copy(1)], "mailbox-2"));
  expect(rests(b)).not.toContain(asks);
  expect(b.judge.faults).toEqual([]);
});

test("a receipt may rest on a finished copy that a later page no longer shows, and need not", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1), copy(2)]);
  b.host = { ...b.host, handled: new Set([ID(1)]) };
  b.judge.connects(b.now);
  b.answer(
    b.send({ verb: "mail", request: { mailbox_id: "mailbox-1", after: new Map(), reach: 2n } }),
    page([copy(2)])
  );
  expect(rests(b).filter((fault) => fault.startsWith("receipts:"))).toEqual([]);
  b.send(receipt(1));
  expect(b.judge.faults).toEqual([]);
});

test.each([
  ["taken", 2n],
  ["dropped", 1n],
])("a page of a read from before a heartbeat named another log may be %s", (_way, next) => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  const older = b.send(from(1n));
  if (start.verb !== "list") throw new Error("no list");
  b.send({ verb: "list", request: { ...start.request, start: false, base: null } });
  b.judge.beaten(beat("mailbox-1", "log-2"));
  b.copies = [copy(1), copy(2)];
  b.answer(older, page([copy(2)]));
  b.send(from(next));
  expect(b.judge.faults).toEqual([]);
});

test.each([
  ["nothing", false],
  ["a second sign-in, which is a fault", true],
])("rule 10: a second late copy of a log that was left brings %s", (_what, signsIn) => {
  const b = new Bench();
  b.signed();
  if (start.verb !== "list") throw new Error("no list");
  const anew: SessionRequest = { verb: "list", request: { ...start.request, base: null } };
  const late = (n: number) =>
    b.judge.liveCopy(
      { mailbox_id: "mailbox-1", copy: { ...copy(n), log_id: "log-0" } },
      true,
      b.seen
    );
  late(1);
  b.answer(b.send(anew), { status: "stored", list, added: [], refused: [] });
  late(2);
  expect(rests(b)).not.toContain("follows: a sign-in that is owed does not go at once");
  if (signsIn) b.send(anew);
  expect(b.judge.faults).toEqual(signsIn ? ["calls: unowed_start (list)"] : []);
});
