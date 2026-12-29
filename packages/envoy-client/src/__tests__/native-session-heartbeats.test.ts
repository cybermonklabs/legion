import { expect, test } from "bun:test";
import { heartbeatFence, status } from "../native/session";
import { copy, list, page, Rig } from "./native-session.test";
import { ack, currentReceipt, idle, messages, reconnect } from "./native-session-cases.test";
import { known } from "./native-session-step.test";

for (const long of [false, true]) {
  test(`HB2: ${long ? "an hour" : "two answers"} of unknown mail observes named beat times without blocking presence`, () => {
    const rig = idle();
    const end = long ? 3_600_000 : 6000;
    for (let now = 0; now < end; now += 3000) {
      rig
        .advance(now)
        .event({
          kind: "heartbeat",
          fence: heartbeatFence(rig.state),
          mail: { state: "unknown", retry_after_ms: 3000 },
        })
        .run();
      expect(
        rig.acts.at(-1)?.kind === "beat-by" ||
          rig.acts.some((act) => act.kind === "beat-by" && act.at === now + 3000)
      ).toBe(true);
    }
    if (long)
      expect(
        rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent")
      ).toHaveLength(1);
    rig
      .advance(end)
      .event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known() })
      .run();
    if (long)
      expect(
        rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-answers")
      ).toHaveLength(1);
    expect(rig.calls("mail")).toHaveLength(1);
  });
}

test("HB3: service outage delays receipts and topic changes but admits live mail", () => {
  const rig = idle();
  rig.event({ kind: "changes", changes: [{ id: "x", topic: "T", kind: "follow" }] }).run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(messages(rig)).toEqual(["m1"]);
  rig.word("m1", "handled");
  const counts = [];
  for (const now of [
    5000, 15_000, 35_000, 65_000, 95_000, 125_000, 155_000, 185_000, 215_000, 245_000, 275_000,
    305_000, 335_000, 365_000, 395_000, 425_000, 455_000, 485_000, 515_000, 545_000, 575_000,
    605_000,
  ]) {
    rig.advance(now);
    counts.push(rig.calls("receipt").length);
  }
  expect(counts.at(-1)).toBe(24);
  expect(
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent")
  ).toHaveLength(1);
  rig.answer("receipt", { mailbox_id: "m1", log_id: "l1", places: currentReceipt(rig).places });
  rig.answer("list", {
    status: "stored",
    list: { ...list, topics: ["T"] },
    added: [],
    refused: [],
  });
  expect(rig.state.attempts.filter((act) => act.kind === "receipt")).toHaveLength(0);
});

for (const lane of ["mail", "receipt"] as const) {
  test(`HB4: ${lane} waits restart at five seconds after a success and one reconnect retry`, () => {
    const rig = lane === "mail" ? new Rig().start() : idle();
    if (lane === "receipt")
      rig
        .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } })
        .run()
        .word("m1", "handled");
    const base = rig.calls(lane).length;
    for (const now of [5000, 15_000, 35_000, 65_000]) rig.advance(now);
    expect(rig.calls(lane)).toHaveLength(base + 4);
    reconnect(rig);
    if (lane === "receipt") {
      expect(rig.calls(lane)).toHaveLength(base + 4);
      rig.answer("mail", page([copy(1)]));
    }
    expect(rig.calls(lane)).toHaveLength(base + 5);
    if (lane === "mail") rig.answer("mail", page());
    else ack(rig);
    const after = rig.calls(lane).length;
    if (lane === "mail")
      rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known(1n) }).run();
    else
      rig
        .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(2) } })
        .run()
        .word("m2", "handled");
    expect(rig.calls(lane)).toHaveLength(after + 1);
    rig.advance(69_999);
    expect(rig.calls(lane)).toHaveLength(after + 1);
    rig.advance(70_000);
    expect(rig.calls(lane)).toHaveLength(after + 2);
  });
}

test("HB5: mail thirty-day and receipt ten-millisecond named waits clamp on the wire", () => {
  const rig = idle()
    .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } })
    .run()
    .word("m1", "handled");
  const receipt = rig.last("receipt");
  rig
    .event({
      kind: "answer",
      call: receipt.call,
      answer: { request_id: "short", refusal: { code: "unavailable", retry_after_ms: 10 } },
    })
    .run();
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known(2n) }).run();
  const read = rig.last("mail");
  rig
    .event({
      kind: "answer",
      call: read.call,
      answer: {
        request_id: "long",
        refusal: { code: "unavailable", retry_after_ms: 30 * 86_400_000 },
      },
    })
    .run();
  const reads = rig.calls("mail").length;
  const receipts = rig.calls("receipt").length;
  rig.advance(999);
  expect(rig.calls("receipt")).toHaveLength(receipts);
  rig.advance(1000);
  expect(rig.calls("receipt")).toHaveLength(receipts + 1);
  rig.advance(86_400_000 - 1);
  expect(rig.calls("mail")).toHaveLength(reads);
  rig.advance(86_400_000);
  expect(rig.calls("mail")).toHaveLength(reads + 1);
});

test("HB7: unacknowledged reads keep the first standstill time through connection changes", () => {
  const rig = new Rig().start();
  for (const now of [50_000, 100_000, 150_000, 200_000]) {
    rig.now = now;
    reconnect(rig);
  }
  expect(
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent")
  ).toEqual([{ kind: "tell", notice: { kind: "mail-silent", since: 0 } }]);
});

test("HB8: five missed live deliveries and three restored live copies have separate counters", () => {
  const rig = idle();
  for (let n = 1; n <= 5; n++) {
    rig
      .advance(n * 90_000)
      .event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail: known(BigInt(n)) })
      .run()
      .answer("mail", page([copy(n)]));
    rig.word(`m${n}`, "handled");
    ack(rig);
  }
  expect(status(rig.state)).toMatchObject({
    page: 5,
    live: 0,
    reads: { "from-place": 1, reach: 5 },
  });
  for (let n = 6; n <= 8; n++)
    rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(n) } }).run();
  expect(status(rig.state)).toMatchObject({ page: 5, live: 3 });
});
