import { utf8Bytes } from "./dispatch-text-rules";
import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { RecordReader } from "./envoy-native-record-reader";
import { wholeNumberText } from "./envoy-native-text";

export const ROLE_RECEIPT_PROTOCOL = 1;
export const ROLE_RECEIPT_OUTCOMES = ["success", "retry", "refused"] as const;
export type RoleReceiptOutcome = (typeof ROLE_RECEIPT_OUTCOMES)[number];
export const ROLE_RECEIPT_REFUSALS = [
  "other_holder",
  "other_pair",
  "input_claimed",
  "not_owed",
] as const;
export type RoleReceiptRefusal = (typeof ROLE_RECEIPT_REFUSALS)[number];
/**
 * The refusals that say the role's hold is no longer the client's. Every other reason, known or
 * not, leaves the hold with the client.
 */
export const ROLE_RECEIPT_HOLD_ENDING_REFUSALS = [
  "other_holder",
  "other_pair",
] as const satisfies readonly RoleReceiptRefusal[];
/**
 * The form of a refusal's reason, of at most ROLE_RECEIPT_REASON_MAX_BYTES bytes. A decoder reads
 * a refusal whose reason has this form but is none of ROLE_RECEIPT_REFUSALS as a refusal for that
 * word, so the role service can add a reason before the libraries that read it are released.
 */
export const ROLE_RECEIPT_REASON_PATTERN = /^[a-z][a-z0-9_-]*$/;
export const ROLE_RECEIPT_REASON_MAX_BYTES = 64;

export function roleReceiptRefusalEndsHold(reason: string): boolean {
  return (ROLE_RECEIPT_HOLD_ENDING_REFUSALS as readonly string[]).includes(reason);
}

export type RoleReceiptAnswer =
  | { readonly outcome: "success"; readonly receipt_seq: bigint; readonly position: bigint }
  | { readonly outcome: "retry"; readonly receipt_seq: bigint; readonly retry_after_ms: number }
  | {
      readonly outcome: "refused";
      readonly receipt_seq: bigint;
      readonly reason: string;
    };

const OUTCOME_FIELDS = {
  success: "position",
  retry: "retry_after_ms",
  refused: "reason",
} as const satisfies Record<RoleReceiptOutcome, string>;

function jsonNumber(value: bigint | number): string {
  return wholeNumberText(value, JSON_SEQUENCE_MAX);
}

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
      if (!(ROLE_RECEIPT_REFUSALS as readonly string[]).includes(answer.reason)) {
        throw new TypeError(`unknown refusal ${answer.reason}`);
      }
      return `${head},"reason":"${answer.reason}"}`;
  }
}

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
        reason: reader.matching(
          "reason",
          (value) =>
            utf8Bytes(value) <= ROLE_RECEIPT_REASON_MAX_BYTES &&
            ROLE_RECEIPT_REASON_PATTERN.test(value),
          "a refusal reason"
        ),
      };
  }
}

export function decodeRoleReceiptAnswer(body: string | Uint8Array): RoleReceiptAnswer | undefined {
  try {
    return readAnswer(RecordReader.parse("role receipt answer", body));
  } catch {
    return undefined;
  }
}
