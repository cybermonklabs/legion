import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { encodeRecord, oneForm, RecordReader } from "./envoy-native-record-reader";
import {
  ENVOY_PRESENCE_LIMITS,
  type EnvoyPresence,
  encodeEnvoyPresence,
  readEnvoyPresence,
} from "./envoy-native-records";
import { isRandomId } from "./envoy-native-text";

export const HEARTBEAT_ANSWER_WAIT_MS = 10_000;
export const HEARTBEAT_PAUSE_MAX_MS = 30_000;

export const HEARTBEAT_PRESENCES = ["stands", "ended"] as const;
export type HeartbeatPresence = (typeof HEARTBEAT_PRESENCES)[number];

export const HEARTBEAT_REFUSAL_CODES = ["unavailable", "bad_request"] as const;

export const HEARTBEAT_REFUSAL_CODE_MAX_BYTES = 64;
export const HEARTBEAT_REFUSAL_CODE_PATTERN = new RegExp(
  `^[a-z0-9_-]{1,${HEARTBEAT_REFUSAL_CODE_MAX_BYTES}}$`
);

export type HeartbeatRequest =
  | { readonly request_id: string; readonly presence: EnvoyPresence }
  | { readonly request_id: string; readonly end: string };

export interface HeartbeatRefusal {
  readonly code: string;
  readonly retry_after_ms?: number;
}

export type HeartbeatAnswer =
  | { readonly request_id: string; readonly result: { readonly presence: HeartbeatPresence } }
  | { readonly request_id: string; readonly refusal: HeartbeatRefusal };

export const ENVOY_READ_SERVICE_KEY = "_read_service";
export const ENVOY_READ_SERVICE_PROTOCOL = 1;

export interface ReadServiceRecord {
  readonly since?: string;
  readonly previous?: string;
}

const HEARTBEAT_REQUEST = "heartbeat request";
const HEARTBEAT_ANSWER = "heartbeat answer";

/** The id of a request, which its answer names. The calls of a session have the same. */
export function requestId(reader: RecordReader): string {
  return reader.matching("request_id", isRandomId, "32 lowercase hexadecimal characters");
}

export function decodeHeartbeatRequest(body: string | Uint8Array, sid: string): HeartbeatRequest {
  const reader = RecordReader.parse(HEARTBEAT_REQUEST, body);
  const request_id = requestId(reader);
  if (oneForm(reader, ["presence", "end"], "a request") === "end") {
    return { request_id, end: reader.text("end", ENVOY_PRESENCE_LIMITS.client_instance_id, true) };
  }
  const nested = reader.object("presence");
  const presence = readEnvoyPresence(nested);
  if (presence.session_id !== sid) {
    nested.fail("session_id is not the session of the request's subject");
  }
  return { request_id, presence };
}

export function encodeHeartbeatRequest(request: HeartbeatRequest): string {
  const text = encodeRecord({
    request_id: request.request_id,
    ...("presence" in request
      ? { presence: JSON.parse(encodeEnvoyPresence(request.presence)) }
      : {}),
    ...("end" in request ? { end: request.end } : {}),
  });
  decodeHeartbeatRequest(text, "presence" in request ? request.presence.session_id : "");
  return text;
}

function readRefusal(reader: RecordReader): HeartbeatRefusal {
  const code = reader.matching(
    "code",
    (value) => HEARTBEAT_REFUSAL_CODE_PATTERN.test(value),
    `one lowercase word of at most ${HEARTBEAT_REFUSAL_CODE_MAX_BYTES} bytes`
  );
  if (code !== "unavailable") return { code };
  return { code, retry_after_ms: reader.integer("retry_after_ms", JSON_SEQUENCE_MAX, 1) };
}

export function decodeHeartbeatAnswer(body: string | Uint8Array): HeartbeatAnswer {
  const reader = RecordReader.parse(HEARTBEAT_ANSWER, body);
  const request_id = requestId(reader);
  if (oneForm(reader, ["result", "refusal"], "an answer") === "refusal") {
    return { request_id, refusal: readRefusal(reader.object("refusal")) };
  }
  const result = reader.object("result");
  result.string("presence");
  return { request_id, result: { presence: result.oneOf("presence", HEARTBEAT_PRESENCES) } };
}

export function encodeHeartbeatAnswer(answer: HeartbeatAnswer): string {
  if ("refusal" in answer) {
    const { code, retry_after_ms } = answer.refusal;
    if (!(HEARTBEAT_REFUSAL_CODES as readonly string[]).includes(code)) {
      throw new Error(
        `${HEARTBEAT_ANSWER}: code ${JSON.stringify(code)} is none of ${HEARTBEAT_REFUSAL_CODES.join(", ")}`
      );
    }
    if (code !== "unavailable" && retry_after_ms !== undefined) {
      throw new Error(`${HEARTBEAT_ANSWER}: retry_after_ms beside the code ${code}`);
    }
  }
  const text = encodeRecord({
    request_id: answer.request_id,
    ...("result" in answer ? { result: { presence: answer.result.presence } } : {}),
    ...("refusal" in answer
      ? { refusal: { code: answer.refusal.code, retry_after_ms: answer.refusal.retry_after_ms } }
      : {}),
  });
  decodeHeartbeatAnswer(text);
  return text;
}

export function decodeReadServiceRecord(body: string | Uint8Array): ReadServiceRecord {
  const reader = RecordReader.parse("read service record", body);
  reader.keys(["protocol"], ["since", "previous"]).protocol(ENVOY_READ_SERVICE_PROTOCOL);
  if (reader.has("since") !== reader.has("previous")) {
    reader.fail("a record carries both since and previous, or neither");
  }
  if (!reader.has("since")) return {};
  return { since: reader.time("since"), previous: reader.time("previous") };
}

export function encodeReadServiceRecord(record: ReadServiceRecord): string {
  const { since, previous } = record;
  const text = encodeRecord({ protocol: ENVOY_READ_SERVICE_PROTOCOL, since, previous });
  decodeReadServiceRecord(text);
  return text;
}
