import { expect, test } from "bun:test";
import type { HeartbeatMail } from "@legion/contracts/envoy-native";
import { hexId } from "../../test/native/hex-id";
import { Bench, list, NOW } from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";
import { gapName } from "../../test/native/session-judge/host";

const known = (list_read: boolean): HeartbeatMail => ({
  state: "known",
  mailbox_id: "mailbox-1",
  log_id: "log-1",
  list_seq: 2n,
  list_write: list.write,
  list_read,
  newest: new Map([[SESSION, 0n]]),
  taken_off: new Map(),
  gaps: false,
  given_again: false,
  replaces_wanted: false,
});
const first = { list, write_id: "1", count: 1n };
const second = { list: { ...list, list_seq: 2n }, write_id: "2", count: 2n };
const view = (stored = second) => ({ log: stored, records: stored, row: second });
const missing = (b: Bench) => b.judge.mailMissing(b.seen, 0);

test("a confirmed list lost in both stores must reach the host as a gap", () => {
  const b = new Bench();
  b.signed();
  b.judge.listsIn(view(), b.seen);
  b.judge.beaten(known(true));
  b.judge.listsIn(view(first), b.seen);
  expect(missing(b)).toContain(
    "follows: a heartbeat-confirmed list was lost, and the host saved no gap"
  );
});

test("a heartbeat that says unread cannot confirm a lost list", () => {
  const b = new Bench();
  b.signed();
  b.judge.listsIn(view(), b.seen);
  b.judge.beaten(known(false));
  b.judge.listsIn(view(first), b.seen);
  expect(missing(b).some((fault) => fault.includes("confirmed list"))).toBe(false);
});

test("a surviving record and a later genuine list preserve a confirmation", () => {
  const b = new Bench();
  b.signed();
  b.judge.listsIn(view(), b.seen);
  b.judge.beaten(known(true));
  b.judge.listsIn({ log: first, records: second, row: second }, b.seen);
  b.judge.listsIn(view({ list: { ...list, list_seq: 3n }, write_id: "3", count: 3n }), b.seen);
  expect(missing(b).some((fault) => fault.includes("confirmed list"))).toBe(false);
});

test("a gap saved before a later confirmed-list loss does not excuse that loss", () => {
  const b = new Bench();
  b.signed();
  const name = gapName({ session: SESSION, gap_id: hexId("gap", 1) });
  b.host = { ...b.host, gaps: new Set([name]) };
  b.judge.listsIn(view(), b.seen);
  b.judge.beaten(known(true));
  b.judge.listsIn(view(first), b.seen);
  expect(missing(b)).toContain(
    "follows: a heartbeat-confirmed list was lost, and the host saved no gap"
  );
});

test("a new saved gap discharges only an observed earlier loss", () => {
  const b = new Bench();
  b.signed();
  b.judge.listsIn(view(), b.seen);
  b.judge.beaten(known(true));
  b.judge.listsIn(view(first), b.seen);
  b.host = { ...b.host, gaps: new Set([`gap/lost/${SESSION}/${b.store}//${NOW}/`]) };
  expect(missing(b).some((fault) => fault.includes("confirmed list"))).toBe(false);
});
