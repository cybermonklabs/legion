import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { encodeRecord, RecordReader } from "./envoy-native-record-reader";
import { isRandomId } from "./envoy-native-text";

/** The version `v` a sender's budget record carries first; a decoder refuses any other. */
export const CATCHUP_BUDGET_RECORD_VERSION = 1;

/** The most bytes of a stored budget record. Its two numbers have at most 16 digits each, so the
 *  longest encoding has 49. */
export const CATCHUP_BUDGET_RECORD_MAX_BYTES = 50;

/** A charge's message source: one lowercase word of at most 32 bytes. */
export const CATCHUP_SOURCE_PATTERN = /^[a-z][a-z0-9_-]{0,31}$/;

/**
 * Why a charge is refused: `unavailable`, when it cannot be decided now or the sender's budget is
 * empty, `transfer_pending`, for a sender whose profile is `legacy`, and `bad_request`.
 */
export const CATCHUP_REFUSAL_CODES = ["unavailable", "transfer_pending", "bad_request"] as const;
export type CatchupRefusalCode = (typeof CATCHUP_REFUSAL_CODES)[number];

/** Why an `unavailable` refusal is answered, where a word names its cause: `sender_rate_limited` for
 *  a sender whose budget is empty. An encoder writes no other. */
export const CATCHUP_REFUSAL_REASONS = ["sender_rate_limited"] as const;

/**
 * The form of a reason. A decoder keeps any word of it, declared or not: a service deployed later can
 * answer a reason that a released reader does not know, and a reader that refused it would lose
 * `retry_after_ms` with it and ask again too early.
 */
export const CATCHUP_REASON_PATTERN = /^[a-z0-9_-]{1,64}$/;

/** One sender's stored budget: `b` messages at the time `t`, in microseconds since 1970 UTC. */
export interface CatchupBudgetRecord {
  readonly b: number;
  readonly t: number;
}

/** A charge of one message to the budget of the session that the request's subject names. */
export interface CatchupChargeRequest {
  readonly request_id: string;
  readonly source: string;
}

/** Whether a charge took a message from the budget. A message that is not from an agent, and any
 *  message where no rate is set, takes none. */
export interface CatchupChargeResult {
  readonly counted: boolean;
}

/**
 * A refusal with the fields its code carries: `retry_after_ms`, which `unavailable` and
 * `transfer_pending` require, and `reason` on `unavailable`. No other code carries either. A `reason`
 * that is none of `CATCHUP_REFUSAL_REASONS` says no more than a missing one.
 */
export interface CatchupRefusal {
  readonly code: CatchupRefusalCode;
  readonly retry_after_ms?: number;
  readonly reason?: string;
}

/** The answer to the charge request that `request_id` names: its result or one refusal. */
export type CatchupChargeAnswer =
  | { readonly request_id: string; readonly result: CatchupChargeResult }
  | { readonly request_id: string; readonly refusal: CatchupRefusal };

const BUDGET_RECORD = "sender budget record";
const CHARGE_REQUEST = "sender budget charge request";
const CHARGE_ANSWER = "sender budget charge answer";
const REQUEST_ID = "32 lowercase hexadecimal characters";

/** Reads a stored budget record, refusing any other version, a field it does not know and more than
 *  CATCHUP_BUDGET_RECORD_MAX_BYTES bytes. */
export function decodeCatchupBudgetRecord(body: string | Uint8Array): CatchupBudgetRecord {
  const reader = RecordReader.parse(BUDGET_RECORD, body, CATCHUP_BUDGET_RECORD_MAX_BYTES);
  // A v that is no whole number is refused in the words of Go's decoder, which version does not use.
  reader.keys(["v", "b", "t"]).integer("v");
  reader.version(CATCHUP_BUDGET_RECORD_VERSION);
  return { b: reader.integer("b"), t: reader.integer("t") };
}

/** Writes a budget record, refusing what `decodeCatchupBudgetRecord` refuses. */
export function encodeCatchupBudgetRecord(record: CatchupBudgetRecord): string {
  const text = encodeRecord({ v: CATCHUP_BUDGET_RECORD_VERSION, b: record.b, t: record.t });
  decodeCatchupBudgetRecord(text);
  return text;
}

/** Reads a charge request, ignoring a field it does not know. */
export function decodeCatchupChargeRequest(body: string | Uint8Array): CatchupChargeRequest {
  const reader = RecordReader.parse(CHARGE_REQUEST, body);
  return {
    request_id: reader.matching("request_id", isRandomId, REQUEST_ID),
    source: reader.matching(
      "source",
      (value) => CATCHUP_SOURCE_PATTERN.test(value),
      "one lowercase word of at most 32 bytes"
    ),
  };
}

/** Writes a charge request, refusing what `decodeCatchupChargeRequest` refuses. */
export function encodeCatchupChargeRequest(request: CatchupChargeRequest): string {
  const text = encodeRecord({ request_id: request.request_id, source: request.source });
  decodeCatchupChargeRequest(text);
  return text;
}

function readRefusal(reader: RecordReader): CatchupRefusal {
  // A code that is no string is refused in the words of Go's decoder, which oneOf does not use.
  reader.string("code");
  const code = reader.oneOf("code", CATCHUP_REFUSAL_CODES);
  const carries = (key: string, allowed: boolean, required: boolean): boolean => {
    const held = reader.has(key);
    if (held && !allowed) reader.fail(`${key} beside the code ${code}`);
    if (!held && required) reader.fail(`missing field ${key}`);
    return held;
  };
  const retry = code === "unavailable" || code === "transfer_pending";
  return {
    code,
    ...(carries("retry_after_ms", retry, retry)
      ? { retry_after_ms: reader.integer("retry_after_ms", JSON_SEQUENCE_MAX, 1) }
      : {}),
    ...(carries("reason", code === "unavailable", false)
      ? {
          reason: reader.matching(
            "reason",
            (value) => CATCHUP_REASON_PATTERN.test(value),
            "one lowercase word of at most 64 bytes"
          ),
        }
      : {}),
  };
}

/** Reads the answer to a charge, ignoring a field it does not know. */
export function decodeCatchupChargeAnswer(body: string | Uint8Array): CatchupChargeAnswer {
  const reader = RecordReader.parse(CHARGE_ANSWER, body);
  const request_id = reader.matching("request_id", isRandomId, REQUEST_ID);
  if (reader.has("result") === reader.has("refusal")) {
    reader.fail("an answer carries exactly one of result and refusal");
  }
  return reader.has("result")
    ? { request_id, result: { counted: reader.object("result").boolean("counted") } }
    : { request_id, refusal: readRefusal(reader.object("refusal")) };
}

/** Writes the answer to a charge, refusing what `decodeCatchupChargeAnswer` refuses and a reason that
 *  is none of CATCHUP_REFUSAL_REASONS. */
export function encodeCatchupChargeAnswer(answer: CatchupChargeAnswer): string {
  const reason = "refusal" in answer ? answer.refusal.reason : undefined;
  if (reason !== undefined && !CATCHUP_REFUSAL_REASONS.some((declared) => declared === reason)) {
    throw new Error(
      `${CHARGE_ANSWER}: reason ${JSON.stringify(reason)} is none of ${CATCHUP_REFUSAL_REASONS.join(", ")}`
    );
  }
  const text = encodeRecord({
    request_id: answer.request_id,
    ...("result" in answer ? { result: { counted: answer.result.counted } } : {}),
    ...("refusal" in answer
      ? {
          refusal: {
            code: answer.refusal.code,
            retry_after_ms: answer.refusal.retry_after_ms,
            reason: answer.refusal.reason,
          },
        }
      : {}),
  });
  decodeCatchupChargeAnswer(text);
  return text;
}
