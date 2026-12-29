import { expect, test } from "bun:test";
import { Bench, copy, ID, page, read, receipt, start } from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";
import type { SessionRequest } from "../../test/native/session-judge/types";
import { liveFrame } from "../../test/native/session-judge/cases";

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

test("one_at_a_time: different requests cannot overlap before five seconds", () => {
  const b = new Bench();
  b.signed();
  b.send(read);
  b.send(read);
  expect(has(b, "one_at_a_time")).toBe(true);
});

test("before_wait: the service's thirty seconds are not shortened", () => {
  const b = new Bench();
  b.signed();
  const call = b.send(read);
  b.refuse(call, "unavailable", 30_000);
  b.now += 29_999;
  b.send(read);
  expect(has(b, "before_wait")).toBe(true);
});

test("R1-4: a late refusal stays bound to its old mailbox and message", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  const old = b.send(refusal(1));
  b.store = "mailbox-2";
  b.read([copy(2)]);
  b.answer(old, { status: "refused" });
  b.send(receipt(2, null, b.store));
  expect(has(b, "unfinished")).toBe(true);
});

test("R1-5: another request id and a second answer leave the newer call open", () => {
  const b = new Bench();
  b.signed();
  const call = b.send(read);
  b.judge.answered(
    call,
    { request_id: "f".repeat(32), refusal: { code: "unavailable", retry_after_ms: 60_000 } },
    read,
    [],
    b.seen
  );
  b.now += 5_000;
  const newer = b.send(read);
  b.answer(call, page());
  const repeated = new Bench();
  repeated.signed();
  const first = repeated.send(read);
  repeated.answer(first, page());
  repeated.send(read);
  repeated.answer(first, page());
  repeated.send(read);
  expect(has(repeated, "one_at_a_time")).toBe(true);
  b.send(read);
  expect(has(b, "one_at_a_time")).toBe(true);
  expect(has(b, "before_wait")).toBe(false);
  b.answer(newer, page());
});

test("R1-6: missing authority is found even when the request is lost", () => {
  const b = new Bench();
  b.signed();
  b.judge.wire(
    "mail",
    {
      subject: "envoy.catchup.v1.mail.session.wrong.context",
      headers: [],
      body: new TextEncoder().encode("{}"),
    },
    b.seen
  );
  expect(has(b, "authority")).toBe(true);
});

test("R1-7: an open host call still holds the place when its project is hidden", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  b.host = {
    ...b.host,
    open: [
      {
        call: 1,
        name: ID(1),
        item: { kind: "unreadable", messageId: ID(1), reason: { kind: "unreadable" } },
      },
    ],
  };
  b.judge.newRights();
  b.judge.connects();
  b.read([]);
  b.send(receipt(1));
  expect(has(b, "unfinished")).toBe(true);
});

test("R1-12: the regular heartbeat after bad_request permits recovery", () => {
  const b = new Bench();
  b.signed();
  const call = b.send(read);
  b.refuse(call, "bad_request");
  b.now += 90_000;
  b.judge.beaten(undefined);
  b.send(read);
  expect(has(b, "after_bad_request")).toBe(false);
});

test("R1-16: a refusal without an answer holds over a break and an omitted copy", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  b.send(refusal(1));
  b.judge.connects();
  b.read([]);
  b.send(receipt(1));
  expect(has(b, "unfinished")).toBe(true);
});

test("R1-17: the first read omits after and current rights need their list", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  b.judge.newRights();
  b.judge.connects();
  b.send({ verb: "mail", request: { mailbox_id: b.store, after: new Map([[SESSION, 1n]]) } });
  expect(has(b, "beyond_reading")).toBe(true);
  expect(has(b, "before the list is stored")).toBe(true);
});

test("R1-18: a foreign live subject and a late old mailbox cannot extend reading", () => {
  const b = new Bench();
  b.signed();
  b.read();
  b.judge.liveCopy({ mailbox_id: b.store, copy: copy(1) }, false, b.seen);
  b.send({ verb: "mail", request: { mailbox_id: b.store, after: new Map([[SESSION, 1n]]) } });
  expect(has(b, "beyond_reading")).toBe(true);
  const restored = new Bench();
  restored.signed();
  restored.read();
  restored.store = "mailbox-2";
  restored.read();
  restored.judge.liveCopy({ mailbox_id: "mailbox-1", copy: copy(1) }, true, restored.seen);
  restored.send({
    verb: "mail",
    request: { mailbox_id: restored.store, after: new Map([[SESSION, 1n]]) },
  });
  expect(has(restored, "beyond_reading")).toBe(true);
});

test("R1-19: handled names the highest host completion independently of place", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1), copy(2), copy(3)]);
  b.host = { ...b.host, handled: new Set([ID(1), ID(3)]) };
  b.send(receipt(1, { message_id: ID(1), log_id: "log-1", log_seq: 2n }));
  expect(has(b, "handled_lower")).toBe(true);
});

test("F6: an old answer naming the mailbox from before changes no first page", () => {
  const b = new Bench();
  b.signed();
  const left = new Bench();
  left.signed();
  left.read();
  left.store = "mailbox-2";
  left.read();
  const delayed = left.send(read);
  left.answer(delayed, page([], "mailbox-1", 30_000));
  left.send(read);
  expect(has(left, "before_wait")).toBe(false);
  const old = b.send(read);
  b.now += 5_000;
  b.store = "mailbox-2";
  b.read();
  b.answer(old, page([copy(1)]));
  b.send(receipt(0, null, b.store));
  expect(has(b, "before_page")).toBe(false);
});

test("F7: a live frame without Nats-Stream or with a full row extends nothing", () => {
  const b = new Bench();
  b.signed();
  b.read();
  b.host = {
    ...b.host,
    open: [1, 2].map(
      (n) =>
        ({
          call: n,
          name: ID(n),
          item: { kind: "unreadable", messageId: ID(n), reason: { kind: "unreadable" } },
        }) as const
    ),
  };
  b.judge.liveCopy({ mailbox_id: b.store, copy: copy(1) }, true, b.seen);
  b.send({ verb: "mail", request: { mailbox_id: b.store, after: new Map([[SESSION, 1n]]) } });
  expect(has(b, "beyond_reading")).toBe(true);
  const missing = new Bench();
  missing.signed();
  missing.read();
  const frame = liveFrame(1);
  missing.judge.liveFrame(
    { ...frame, headers: frame.headers.filter(([name]) => name !== "Nats-Stream") },
    missing.seen
  );
  missing.send({
    verb: "mail",
    request: { mailbox_id: missing.store, after: new Map([[SESSION, 1n]]) },
  });
  expect(has(missing, "beyond_reading")).toBe(true);
});

test("F11: a handled host copy need not remain in the mailbox", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  b.host = { ...b.host, handled: new Set([ID(1)]) };
  b.store = "mailbox-2";
  b.read();
  b.send(receipt(0, { message_id: ID(1), log_id: "log-1", log_seq: 2n }, b.store));
  expect(has(b, "handled_number")).toBe(false);
});
