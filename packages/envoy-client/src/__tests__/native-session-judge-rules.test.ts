import { expect, test } from "bun:test";
import { encodeSessionMailRequest, sessionServiceSubject } from "@legion/contracts/envoy-native";
import { hexId } from "../../test/native/hex-id";
import { Bench, copy, ID, read, receipt, start } from "../../test/native/session-judge/cases";
import { rightsAt, SESSION } from "../../test/native/session-judge/context";

const has = (b: Bench, rule: string) => b.judge.faults.some((fault) => fault.includes(rule));

test("after_bad_request: another request waits for the regular heartbeat", () => {
  const b = new Bench();
  b.signed();
  const call = b.send(read);
  b.refuse(call, "bad_request");
  b.send(read);
  expect(has(b, "after_bad_request")).toBe(true);
});

test("after_bad_request: the request may go as the regular heartbeat goes out, and no answer to a heartbeat lets it go", () => {
  for (const isSent of [true, false]) {
    const b = new Bench();
    b.signed();
    b.refuse(b.send(read), "bad_request");
    if (isSent) b.judge.regular(b.now);
    else b.judge.beaten(undefined);
    b.send(read);
    expect(has(b, "after_bad_request")).toBe(!isSent);
  }
});

test("reach: a read cannot invent a highest heard number", () => {
  const b = new Bench();
  b.signed();
  b.read();
  b.send({ verb: "mail", request: { after: new Map(), mailbox_id: b.store, reach: 42n } });
  expect(has(b, "reach")).toBe(true);
});

test("place_number: the log number belongs to the selected mailbox copy", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  b.host = { ...b.host, handled: new Set([ID(1)]) };
  const request = receipt(1);
  if (request.verb !== "receipt") throw new Error("wrong fixture");
  b.send({
    verb: "receipt",
    request: {
      ...request.request,
      places: new Map([[SESSION, { seq: 1n, log_id: "log-1", log_seq: 999n }]]),
    },
  });
  expect(has(b, "place_number")).toBe(true);
});

test("handled_number: handled keeps its observed log identity", () => {
  const b = new Bench();
  b.signed();
  b.read([copy(1)]);
  b.host = { ...b.host, handled: new Set([ID(1)]) };
  b.send(receipt(0, { message_id: ID(1), log_id: "other-log", log_seq: 2n }));
  expect(has(b, "handled_number")).toBe(true);
});

test("no_start: a new program signs in before sending changes", () => {
  const b = new Bench();
  if (start.verb !== "list" || "end" in start.request) throw new Error("wrong fixture");
  b.send({ verb: "list", request: { ...start.request, start: false } });
  expect(has(b, "no_start")).toBe(true);
});

test("new_session: the first stored answer ends the claim of a new conversation", () => {
  const b = new Bench();
  b.signed();
  if (start.verb !== "list" || "end" in start.request) throw new Error("wrong fixture");
  b.send({ verb: "list", request: { ...start.request, new_session: true } });
  expect(has(b, "new_session")).toBe(true);
});

test("whole: a whole list needs the service's no_list answer", () => {
  const b = new Bench();
  b.signed();
  if (start.verb !== "list" || "end" in start.request) throw new Error("wrong fixture");
  b.send({ verb: "list", request: { ...start.request, whole: true, last_write: null } });
  expect(has(b, "calls: whole")).toBe(true);
});

test("gap_not_saved: a receipt cannot confirm a gap before its host saves it", () => {
  const b = new Bench();
  b.signed();
  b.read();
  const request = receipt();
  if (request.verb !== "receipt") throw new Error("wrong fixture");
  b.send({
    verb: "receipt",
    request: {
      ...request.request,
      gaps: [{ session: SESSION, gap_id: hexId("gap", 1) }],
    },
  });
  expect(has(b, "gap_not_saved")).toBe(true);
});

test("before_page: a fresh connection cannot send a receipt", () => {
  const b = new Bench();
  b.signed();
  b.send(receipt());
  expect(has(b, "before_page")).toBe(true);
});

test("beyond_reading: the receipt cannot exceed this connection's reading", () => {
  const b = new Bench();
  b.signed();
  b.read();
  b.send(receipt(1));
  expect(has(b, "beyond_reading")).toBe(true);
});

test("subject: a session call has the session and present context in its subject", () => {
  const b = new Bench();
  const frame = {
    subject: "wrong",
    headers: [["Envoy-Authority", rightsAt(1).authority]] as const,
    body: new TextEncoder().encode(
      encodeSessionMailRequest({ request_id: "a".repeat(32), after: new Map() })
    ),
  };
  b.judge.wire("mail", frame, b.seen);
  expect(has(b, "subject")).toBe(true);
});

test("reply_address: calls have no NATS reply address", () => {
  const b = new Bench();
  b.judge.wire(
    "mail",
    {
      subject: sessionServiceSubject("mail", SESSION, rightsAt(1).context),
      headers: [],
      body: new Uint8Array(),
      reply: "inbox",
    },
    b.seen
  );
  expect(has(b, "reply_address")).toBe(true);
});
