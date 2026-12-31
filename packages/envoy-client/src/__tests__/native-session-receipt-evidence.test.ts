import { expect, test } from "bun:test";
import { gapIdOf } from "../../test/native/hex-id";
import {
  ack,
  copy,
  currentReceipt,
  gap,
  giveGap,
  idle,
  known,
  messages,
  page,
  Rig,
  session,
} from "../../test/native/session-bench";
import { isComplete } from "../native/mailbox";
import { heartbeatFence } from "../native/session";

test("LV11.2: later loss behind a live gap uses returned through with its own log identity", () => {
  const rig = new Rig().start().answer("mail", page([], 40n));
  ack(rig);
  rig
    .event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: { kind: "gap", seq: 41n } } })
    .run();
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(43) } }).run();
  rig.answer(
    "mail",
    page([], 42n, {
      through: new Map([[session, { seq: 42n, log_seq: 7n, log_id: "l0" }]]),
      gaps: [{ ...gap(123), last_lost: 42n }],
      retry_after_ms: 1000,
    })
  );
  expect(rig.given().map(({ item }) => item.kind)).toEqual(["gap"]);
  expect(rig.given()[0]?.item).toEqual({ kind: "gap", gap: { ...gap(123), last_lost: 42n } });
  expect(rig.calls("refuse")).toHaveLength(0);
  giveGap(rig, "handled");
  expect(currentReceipt(rig).places.get(session)).toEqual({ seq: 42n, log_seq: 7n, log_id: "l0" });
  ack(rig);
  rig.advance(1000).answer("mail", page([copy(43)]));
  expect(messages(rig)).toEqual(["m43"]);
});

test("RC3.1: hidden internal numbers do not hold back a handled visible prefix", () => {
  const rig = new Rig().start().answer("mail", page([copy(5), copy(9)], 9n));
  rig.word("m5", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(5n);
  ack(rig).word("m9", "handled");
  expect(currentReceipt(rig).places.get(session)).toEqual({ seq: 9n, log_seq: 90n, log_id: "l1" });
  ack(rig);
  expect(rig.state.mailbox.answered?.seq).toBe(9n);
});

test("RC4.2: unavailable retains places saved gaps and handled evidence until success", () => {
  const rig = idle();
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(1n), gaps: true },
    })
    .run();
  rig.answer("mail", page([copy(1)], 1n, { gaps: [gap()] }));
  const notice = rig.given().find(({ item }) => item.kind === "gap");
  const message = rig.given().find(({ item }) => item.kind === "message");
  if (notice === undefined || message === undefined) throw new Error("missing host calls");
  rig.event({ kind: "word", call: notice.call, word: "handled" });
  rig.event({ kind: "word", call: message.call, word: "handled" }).run();
  const request = rig.last("receipt");
  if (request.request.verb !== "receipt") throw new Error("missing receipt");
  expect(currentReceipt(rig)).toEqual(
    expect.objectContaining({
      places: new Map([[session, { seq: 1n, log_seq: 10n, log_id: "l1" }]]),
      gaps: [gapIdOf(gap())],
      handled: expect.objectContaining({ message_id: "m1" }),
    })
  );
  rig
    .event({
      kind: "answer",
      call: request.call,
      answer: {
        request_id: "unavailable",
        refusal: { code: "unavailable", retry_after_ms: 3000 },
      },
    })
    .run();
  expect(rig.state.mailbox.answered?.seq).toBe(0n);
  expect(rig.state.mailbox.savedGaps).toEqual([gapIdOf(gap())]);
  expect(isComplete(rig.state.mailbox, "m1")).toBe(true);
  rig.advance(2999);
  expect(rig.last("receipt").call).toBe(request.call);
  rig.advance(3000);
  expect(currentReceipt(rig)).toEqual(request.request.request);
  ack(rig);
  expect(rig.state.mailbox.answered?.seq).toBe(1n);
  expect(rig.state.mailbox.savedGaps).toEqual([]);
  expect(isComplete(rig.state.mailbox, "m1")).toBe(false);
});

test("HB12.3: a saved gap receipt omits the first open copy's unknown place", () => {
  const rig = new Rig().start().answer("mail", page([copy(1)], 1n, { gaps: [gap()] }));
  giveGap(rig, "handled");
  expect(currentReceipt(rig)).toEqual(
    expect.objectContaining({ places: new Map(), handled: null, gaps: [gapIdOf(gap())] })
  );
  expect(messages(rig)).toEqual(["m1"]);
  ack(rig).word("m1", "handled");
  expect(currentReceipt(rig).places.get(session)?.seq).toBe(1n);
});
