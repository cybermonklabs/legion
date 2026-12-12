import { expect, test } from "bun:test";
import { buildServiceFrame, decodeCatchup, decodeFrame, encodeCatchup } from "@legion/contracts";
import { IDENTITY_I, OWN_MAILBOX, sessionCopyHeaders } from "../../test/native/frame-builders";
import { randomId128 } from "../native/ids";

test("an id is the 16 bytes its source gave, as 32 lowercase hexadecimal characters", () => {
  const asked: number[] = [];
  const id = randomId128((into) => {
    asked.push(into.length);
    into.set([
      0x00, 0x01, 0x0a, 0x7f, 0x80, 0xab, 0xcd, 0xef, 0xf0, 0x10, 0x20, 0x30, 0x40, 0x50, 0x60,
      0xff,
    ]);
  });
  expect(asked).toEqual([16]);
  expect<string>(id).toBe("00010a7f80abcdeff0102030405060ff");
});

test("the default source draws a new id each time", () => {
  const ids = new Set(Array.from({ length: 64 }, () => randomId128()));
  expect(ids.size).toBe(64);
  for (const id of ids) expect(id).toMatch(/^[0-9a-f]{32}$/);
});

test("the contracts take an id as a catch-up request id, a publication id and a frame's request", () => {
  const id = randomId128();
  const tail = encodeCatchup("CatchupTailRequest", { request_id: id });
  expect(decodeCatchup("CatchupTailRequest", tail).request_id).toBe(id);
  const reserve = encodeCatchup("CatchupReserveRequest", {
    request_id: randomId128(),
    publication_id: id,
    source: "agent",
  });
  expect(decodeCatchup("CatchupReserveRequest", reserve).publication_id).toBe(id);
  const frame = buildServiceFrame({
    kind: "catchup",
    stored: { subject: OWN_MAILBOX, sequence: 2n, storedAtNs: 1n, headers: sessionCopyHeaders(2n) },
    readStreamId: IDENTITY_I,
    requestId: id,
    lastSequence: 1n,
  });
  expect(frame.ok).toBe(true);
  const decoded = frame.ok ? decodeFrame(frame.value) : undefined;
  expect(decoded?.ok && decoded.value.catchup_request_id).toBe(id);
});
