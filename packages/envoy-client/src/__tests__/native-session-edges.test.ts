import { expect, test } from "bun:test";
import { heartbeatFence } from "../native/session";
import { copy, list, page, Rig, session } from "./native-session.test";
import {
  ack,
  currentReceipt,
  gap,
  giveGap,
  idle,
  messages,
  reconnect,
} from "./native-session-cases.test";
import { known } from "./native-session-step.test";

test("HB4: reconnect retries an unreadable call immediately rather than keeping its local pause", () => {
  const rig = new Rig().start();
  rig.event({ kind: "malformed", call: rig.last("mail").call }).run();
  reconnect(rig);
  expect(rig.calls("mail")).toHaveLength(2);
});

test("RD4: completing all put-off copies leaves live delivery free", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.word("m1", "not-now");
  const held = rig.given()[0];
  if (held?.kind !== "give") throw new Error("no give");
  rig.event({ kind: "word", call: held.call, word: "handled" }).run();
  rig.advance(5000).word("m1", "handled");
  ack(rig);
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(2) } }).run();
  expect(messages(rig)).toEqual(["m1", "m1", "m2"]);
  expect(rig.calls("mail")).toHaveLength(1);
});

test("RD5: gone copies beyond one page do not block the next page of their reread", () => {
  const rig = new Rig().start().answer("mail", page([copy(1), copy(2), copy(3)]));
  reconnect(rig).answer("mail", page([copy(1), copy(2), copy(3)]));
  rig.word("m3", "not-now").word("m2", "not-now").word("m1", "not-now");
  rig.advance(5000).answer("mail", page([], 1n, { more: true }));
  expect(rig.calls("mail")).toHaveLength(4);
  rig.answer("mail", page([copy(2), copy(3)]));
  expect(messages(rig).slice(3)).toEqual(["m2", "m3"]);
});

test("GP1: a heartbeat before the first page does not make its read stale", () => {
  const rig = new Rig().start();
  const first = rig.last("mail");
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known(1n) }).run();
  rig
    .event({
      kind: "answer",
      call: first.call,
      answer: { request_id: "first", result: page([copy(1)]) },
    })
    .run();
  expect(messages(rig)).toEqual(["m1"]);
  expect(rig.calls("mail")).toHaveLength(1);
});

test("GP1: a gap heartbeat after a read was sent requires a later read", () => {
  const rig = idle();
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known(1n) }).run();
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(1n), gaps: true },
    })
    .run();
  rig.answer("mail", page([copy(1)]));
  rig.word("m1", "handled");
  expect(rig.calls("mail")).toHaveLength(3);
  rig.answer("mail", page([], 1n, { gaps: [gap()] }));
  expect(rig.given().filter((act) => act.kind === "give" && act.item.kind === "gap")).toHaveLength(
    1
  );
});

test("GP2: a gap added beside older open calls returns without waiting for those calls", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  reconnect(rig).answer("mail", page([], 1n, { gaps: [gap()] }));
  giveGap(rig, "not-now");
  rig.advance(5000);
  expect(rig.given().filter((act) => act.kind === "give" && act.item.kind === "gap")).toHaveLength(
    2
  );
  expect(messages(rig)).toEqual(["m1"]);
});

test("FO10: stored lists and no_list reads repeat with growing pauses, never a loop", () => {
  const rig = new Rig().start();
  for (const [at, next] of [
    [0, 5000],
    [5000, 15000],
    [15000, 35000],
    [35000, 65000],
  ] as const) {
    rig.advance(at);
    const call = rig.last("mail");
    rig
      .event({
        kind: "answer",
        call: call.call,
        answer: { request_id: "x", refusal: { code: "no_list" } },
      })
      .run();
    rig.answer("list", { status: "stored", list, added: [], refused: [] });
    const calls = rig.calls("mail").length;
    rig.advance(next - 1);
    expect(rig.calls("mail")).toHaveLength(calls);
    rig.advance(next);
    expect(rig.calls("mail")).toHaveLength(calls + 1);
  }
});

test("HB7: the first put-off time survives repeated connection changes", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)]));
  rig.word("m1", "not-now");
  for (const now of [50_000, 100_000]) {
    rig.now = now;
    reconnect(rig).answer("mail", page([copy(1)]));
    rig.word("m1", "not-now");
  }
  rig.advance(120_000);
  expect(
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent")
  ).toEqual([{ kind: "tell", notice: { kind: "mail-silent", since: 0 } }]);
});

test("FO18: late heartbeat, rights and changes cannot revive an ended session", () => {
  const rig = idle();
  const fence = heartbeatFence(rig.state);
  rig.event({ kind: "end", withinMs: 5000 }).run();
  const call = rig.last("list");
  rig
    .event({
      kind: "answer",
      call: call.call,
      answer: { request_id: "end", result: { status: "ended" } },
    })
    .run();
  const count = rig.calls("list").length;
  rig.event({ kind: "heartbeat", fence, mail: { ...known(), list_seq: null } });
  rig
    .event({ kind: "rights" })
    .event({ kind: "up" })
    .event({ kind: "changes", changes: [{ id: "x", topic: "T", kind: "follow" }] })
    .run();
  expect(rig.calls("list")).toHaveLength(count);
});

test("LO8: a receipt keeps an old-log place beside a newer-log handled id", () => {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(6), copy(7, { log_id: "l2" })]));
  rig.word("m7", "handled");
  ack(rig);
  rig.word("m5", "handled");
  expect(currentReceipt(rig).places.get(session)).toEqual({ seq: 5n, log_seq: 50n, log_id: "l1" });
  expect(rig.state.handledAnswered).toMatchObject({ message_id: "m7", log_id: "l2" });
});
