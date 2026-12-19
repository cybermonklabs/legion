import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { RecordReader } from "./envoy-native-record-reader";
import { wholeNumberText } from "./envoy-native-text";

/**
 * The canonical answer the role service gives a role receipt, and its decoder. The Go twin is in
 * packages/envoy/listenerwire/native (receipt.go), and fixtures/envoy-native/receipts.json is the
 * vector set both run.
 *
 * The answer is one JSON object, fields in this order: `protocol`, `outcome`, `receipt_seq` (the
 * sequence of the receipt it answers, so a late answer is matched to its receipt), then one field
 * of the outcome:
 * - `success` with `position`, the project's current position after the receipt. A new commit and
 *   a receipt at the lease's current holder and epoch pair for a message at or below the position
 *   answer the same shape, so the position is at or above `receipt_seq` and is never an echo of
 *   it;
 * - `retry` with `retry_after_ms`, the `Retry-After` interval after which the same receipt is sent
 *   again;
 * - `refused` with `reason`: `other_holder` or `other_pair`, for a receipt at another holder or
 *   epoch pair, whatever its sequence.
 */

/** The protocol version of a role receipt answer. */
export const ROLE_RECEIPT_PROTOCOL = 1;
export const ROLE_RECEIPT_OUTCOMES = ["success", "retry", "refused"] as const;
export type RoleReceiptOutcome = (typeof ROLE_RECEIPT_OUTCOMES)[number];
export const ROLE_RECEIPT_REFUSALS = ["other_holder", "other_pair"] as const;
export type RoleReceiptRefusal = (typeof ROLE_RECEIPT_REFUSALS)[number];

export type RoleReceiptAnswer =
  | { readonly outcome: "success"; readonly receipt_seq: bigint; readonly position: bigint }
  | { readonly outcome: "retry"; readonly receipt_seq: bigint; readonly retry_after_ms: number }
  | {
      readonly outcome: "refused";
      readonly receipt_seq: bigint;
      readonly reason: RoleReceiptRefusal;
    };

/** The field each outcome adds, which no other outcome may carry. */
const OUTCOME_FIELDS = {
  success: "position",
  retry: "retry_after_ms",
  refused: "reason",
} as const satisfies Record<RoleReceiptOutcome, string>;

function jsonNumber(value: bigint | number): string {
  return wholeNumberText(value, JSON_SEQUENCE_MAX);
}

/** The JSON text of `answer`, which `decodeRoleReceiptAnswer` takes back. */
export function encodeRoleReceiptAnswer(answer: RoleReceiptAnswer): string {
  const head = `{"protocol":${ROLE_RECEIPT_PROTOCOL},"outcome":"${answer.outcome}","receipt_seq":${jsonNumber(answer.receipt_seq)}`;
  switch (answer.outcome) {
    case "success":
      if (answer.position < answer.receipt_seq) {
        throw new RangeError("a success leaves the position at or above the receipt");
      }
      return `${head},"position":${jsonNumber(answer.position)}}`;
    case "retry":
      if (answer.retry_after_ms < 1) throw new RangeError("a retry interval is above 0");
      return `${head},"retry_after_ms":${jsonNumber(answer.retry_after_ms)}}`;
    case "refused":
      if (!ROLE_RECEIPT_REFUSALS.includes(answer.reason)) {
        throw new TypeError(`unknown refusal ${answer.reason}`);
      }
      return `${head},"reason":"${answer.reason}"}`;
  }
}

/** The answer `reader` holds, refusing one the library must not act on. */
function readAnswer(reader: RecordReader): RoleReceiptAnswer {
  reader.protocol(ROLE_RECEIPT_PROTOCOL);
  const outcome = reader.oneOf("outcome", ROLE_RECEIPT_OUTCOMES);
  for (const [other, field] of Object.entries(OUTCOME_FIELDS)) {
    if (other !== outcome && reader.has(field)) reader.fail(`a ${outcome} carries ${field}`);
  }
  const receiptSeq = BigInt(reader.integer("receipt_seq"));
  switch (outcome) {
    case "success": {
      const position = BigInt(reader.integer("position"));
      if (position < receiptSeq) reader.fail("position is below receipt_seq");
      return { outcome, receipt_seq: receiptSeq, position };
    }
    case "retry":
      return {
        outcome,
        receipt_seq: receiptSeq,
        retry_after_ms: reader.integer("retry_after_ms", JSON_SEQUENCE_MAX, 1),
      };
    case "refused":
      return {
        outcome,
        receipt_seq: receiptSeq,
        reason: reader.oneOf("reason", ROLE_RECEIPT_REFUSALS),
      };
  }
}

/**
 * The answer `body` holds, from its bytes or its text, or undefined for one the library must not
 * act on: not UTF-8, not a JSON object, another protocol, an unknown outcome, a missing or malformed
 * field, a field of another outcome, a success whose position is below its receipt, a retry
 * interval of 0, or a refusal of another reason. A field no outcome names is not read. A number is
 * a whole number from 0 to JSON_SEQUENCE_MAX, read as `readNativeJson` reads one.
 */
export function decodeRoleReceiptAnswer(body: string | Uint8Array): RoleReceiptAnswer | undefined {
  try {
    return readAnswer(RecordReader.parse("role receipt answer", body));
  } catch {
    return undefined;
  }
}
