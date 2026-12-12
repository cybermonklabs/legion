import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { isWholeNumber, readNativeJson, wholeNumberText } from "./envoy-native-text";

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

/** The fields of an answer as its JSON holds them, before any is read. */
interface AnswerFields {
  readonly protocol?: unknown;
  readonly outcome?: unknown;
  readonly receipt_seq?: unknown;
  readonly position?: unknown;
  readonly retry_after_ms?: unknown;
  readonly reason?: unknown;
}

function isOutcome(value: unknown): value is RoleReceiptOutcome {
  return typeof value === "string" && (ROLE_RECEIPT_OUTCOMES as readonly string[]).includes(value);
}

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

function wholeNumber(value: unknown): bigint | undefined {
  return isWholeNumber(value, JSON_SEQUENCE_MAX) ? BigInt(value) : undefined;
}

/**
 * The answer `text` holds, or undefined for one the library must not act on: not a JSON object,
 * another protocol, an unknown outcome, a missing or malformed field, a field of another outcome,
 * a success whose position is below its receipt, a retry interval of 0, or a refusal of another
 * reason. A number is a whole number from 0 to JSON_SEQUENCE_MAX, read as `readNativeJson` reads
 * one.
 */
export function decodeRoleReceiptAnswer(text: string): RoleReceiptAnswer | undefined {
  let value: unknown;
  try {
    value = readNativeJson(text);
  } catch {
    return undefined;
  }
  if (typeof value !== "object" || value === null || Array.isArray(value)) return undefined;
  const fields = value as AnswerFields;
  if (fields.protocol !== ROLE_RECEIPT_PROTOCOL) return undefined;
  const outcome = fields.outcome;
  if (!isOutcome(outcome)) return undefined;
  for (const [other, field] of Object.entries(OUTCOME_FIELDS)) {
    if (other !== outcome && field in fields) return undefined;
  }
  const receiptSeq = wholeNumber(fields.receipt_seq);
  if (receiptSeq === undefined) return undefined;
  switch (outcome) {
    case "success": {
      const position = wholeNumber(fields.position);
      if (position === undefined || position < receiptSeq) return undefined;
      return { outcome, receipt_seq: receiptSeq, position };
    }
    case "retry": {
      const interval = wholeNumber(fields.retry_after_ms);
      if (interval === undefined || interval < 1n) return undefined;
      return { outcome, receipt_seq: receiptSeq, retry_after_ms: Number(interval) };
    }
    case "refused": {
      const reason = fields.reason;
      if (
        typeof reason !== "string" ||
        !(ROLE_RECEIPT_REFUSALS as readonly string[]).includes(reason)
      ) {
        return undefined;
      }
      return { outcome, receipt_seq: receiptSeq, reason: reason as RoleReceiptRefusal };
    }
  }
}
