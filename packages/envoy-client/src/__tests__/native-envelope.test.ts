import { expect } from "bun:test";
import { CATCHUP_LIMITS, decodeCatchup, encodeCatchup } from "@legion/contracts/envoy-native";
import vectors from "../../../contracts/fixtures/envelope-blank-fields.json";
import { otherTest as test } from "../../test/native/row-kinds";
import { envelopeRefusal, readEnvelope } from "../native/envelope";

// Go's native client decodes a copy through listenerwire.Envelope.Validate, whose verdicts on the
// same vectors TestEnvelopeValidateTakesTheSharedBlankFieldVectors holds: a reader that took a
// blank field the other refused would hand a host a copy with no text.
test("the library's envelope reader takes exactly the shared blank-field vectors Go's Envelope.Validate takes", () => {
  expect(vectors.cases.length).toBeGreaterThanOrEqual(18);
  const encoder = new TextEncoder();
  const verdicts = vectors.cases.map((vector) => ({
    name: vector.name,
    valid:
      "envelope" in
      readEnvelope(encoder.encode(JSON.stringify({ ...vectors.base, ...vector.set }))),
  }));
  expect(verdicts).toEqual(vectors.cases.map(({ name, valid }) => ({ name, valid })));
});

// Replacing a reader's error with a generic reason hides the field or parse failure; leaving a
// control, lone surrogate or a partial UTF-8 character makes the dead-letter intake refuse it.
test("a refused envelope keeps the reader's error as a bounded, well-formed dead-letter detail", () => {
  const read = readEnvelope(new TextEncoder().encode('{"payload_summary":"   "}'));
  expect("error" in read).toBe(true);
  if (!("error" in read)) throw new Error("the malformed envelope had no reader error");
  const refusal = envelopeRefusal(read.error);
  expect(refusal.reason).toBe("envelope_refused");
  expect(refusal.detail).toContain("event_id");

  const cleaned = envelopeRefusal(new Error("a\n\r\t\u0000\u0085b\ud800é😀"));
  expect(cleaned).toEqual({ reason: "envelope_refused", detail: "ab\uFFFDé😀" });
  const bounded = envelopeRefusal(
    new Error(`${"é".repeat(CATCHUP_LIMITS.detail_bytes / 2 - 1)}😀x`)
  );
  expect(bounded.detail).toBe("é".repeat(CATCHUP_LIMITS.detail_bytes / 2 - 1));
  const body = {
    request_id: "0".repeat(32),
    mailbox_seq: 1,
    mailbox_stream_id: "a".repeat(32),
    stored_at: "2026-12-25T16:20:00.123456789Z",
    ...bounded,
  };
  expect(
    decodeCatchup("CatchupDeadLetterRequest", encodeCatchup("CatchupDeadLetterRequest", body))
  ).toEqual(body);
});
