import { expect } from "bun:test";
import { CATCHUP_LIMITS, decodeCatchup, encodeCatchup } from "@legion/contracts/envoy-native";
import { BLANK_FIELD_BASE, BLANK_FIELD_ROWS } from "../../test/native/blank-field-rows";
import { otherTest as test } from "../../test/native/row-kinds";
import { envelopeRefusal, readEnvelope } from "../native/envelope";

// Go's native client decodes a copy through listenerwire.Envelope.Validate, which refuses a text
// field that strings.TrimSpace empties: a reader that took one would hand a host a copy with no text
// that the other library refuses.
test("the library's envelope reader refuses a text field that holds only what Go reads as white space, and takes every other", () => {
  const encoder = new TextEncoder();
  const verdicts = BLANK_FIELD_ROWS.map(({ name, set }) => ({
    name,
    valid:
      "envelope" in readEnvelope(encoder.encode(JSON.stringify({ ...BLANK_FIELD_BASE, ...set }))),
  }));
  expect(verdicts).toEqual(BLANK_FIELD_ROWS.map(({ name, valid }) => ({ name, valid })));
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
