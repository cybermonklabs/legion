import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { encodeRecord, RecordReader } from "./envoy-native-record-reader";
import {
  ENVOY_PRESENCE_LIMITS,
  ENVOY_PRESENCE_PROTOCOL,
  type EnvoyPresence,
  encodeEnvoyPresence,
  readEnvoyPresence,
} from "./envoy-native-records";
import { isRandomId } from "./envoy-native-text";

/** The verb of a session's heartbeat to the read service, as `sessionServiceSubject` takes it. */
export const ENVOY_HEARTBEAT_VERB = "heartbeat";

/** What a heartbeat did: the presence `stands` as it was sent, or the process's presence is `ended`. */
export const HEARTBEAT_PRESENCES = ["stands", "ended"] as const;
export type HeartbeatPresence = (typeof HEARTBEAT_PRESENCES)[number];

/**
 * Why a heartbeat is refused. `unavailable`: the write is not confirmed, and it may be stored all the
 * same, so the session asks again after `retry_after_ms`. `bad_request`: the request itself is wrong,
 * so the session does not repeat it, and its next regular heartbeat goes all the same.
 */
export const HEARTBEAT_REFUSAL_CODES = ["unavailable", "bad_request"] as const;

/**
 * The form of a refusal's code. A decoder keeps a code that `HEARTBEAT_REFUSAL_CODES` does not hold,
 * since a service deployed later can answer one, and a session treats it as `bad_request`. A decoder
 * that refused it would leave the session without an answer, and it would repeat the request.
 */
export const HEARTBEAT_REFUSAL_CODE_PATTERN = /^[a-z0-9_-]{1,64}$/;

/**
 * A heartbeat of one process of a session: its presence, or `end`, the `client_instance_id` of a
 * process that ends. A process without that id sends no `end`: its presence has the key of every other
 * process without one, so an `end` could remove the presence of the next. `request_id` is new for each
 * try.
 */
export type HeartbeatRequest =
  | { readonly request_id: string; readonly presence: EnvoyPresence }
  | { readonly request_id: string; readonly end: string };

/** A refusal, with `retry_after_ms` where its code is `unavailable` and only there. */
export interface HeartbeatRefusal {
  readonly code: string;
  readonly retry_after_ms?: number;
}

/** The answer to the heartbeat that `request_id` names. No answer counts as `unavailable`. */
export type HeartbeatAnswer =
  | { readonly request_id: string; readonly result: { readonly presence: HeartbeatPresence } }
  | { readonly request_id: string; readonly refusal: HeartbeatRefusal };

/**
 * The key of `ENVOY_PRESENCE_BUCKET` at which the read service writes a record of itself. It has one part
 * and a presence has two, so a read of all presences by `*.*` does not meet it.
 */
export const ENVOY_READ_SERVICE_KEY = "_read_service";

/**
 * What the read service writes of itself: `since`, from when it writes the presences without a break, and
 * `previous`, the time at which the server stored the record that this one rests on. A record has both, or
 * neither where it rests on none. `since` counts only if the server stored this record at most 90 seconds
 * after `previous`: otherwise there was a break between the two, and the record counts from its own stored
 * time, also where a replica wrote it late on a record from before the break.
 */
export interface ReadServiceRecord {
  readonly since?: string;
  readonly previous?: string;
}

const HEARTBEAT_REQUEST = "heartbeat request";
const HEARTBEAT_ANSWER = "heartbeat answer";

function requestId(reader: RecordReader): string {
  return reader.matching("request_id", isRandomId, "32 lowercase hexadecimal characters");
}

/** Reads a heartbeat on the subject of the session `sid`, ignoring a field of the request that it does
 *  not know, and refuses the presence of another session. */
export function decodeHeartbeatRequest(body: string | Uint8Array, sid: string): HeartbeatRequest {
  const reader = RecordReader.parse(HEARTBEAT_REQUEST, body);
  const request_id = requestId(reader);
  if (reader.has("presence") === reader.has("end")) {
    reader.fail("a request carries exactly one of presence and end");
  }
  if (reader.has("end")) {
    return { request_id, end: reader.text("end", ENVOY_PRESENCE_LIMITS.client_instance_id, true) };
  }
  const nested = reader.object("presence");
  const presence = readEnvoyPresence(nested);
  if (presence.session_id !== sid) {
    nested.fail("session_id is not the session of the request's subject");
  }
  return { request_id, presence };
}

/** Writes a heartbeat, refusing what `decodeHeartbeatRequest` refuses on the subject of its session. */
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
    "one lowercase word of at most 64 bytes"
  );
  if (code !== "unavailable") return { code };
  return { code, retry_after_ms: reader.integer("retry_after_ms", JSON_SEQUENCE_MAX, 1) };
}

/** Reads the answer to a heartbeat, ignoring a field that it does not know. */
export function decodeHeartbeatAnswer(body: string | Uint8Array): HeartbeatAnswer {
  const reader = RecordReader.parse(HEARTBEAT_ANSWER, body);
  const request_id = requestId(reader);
  if (reader.has("result") === reader.has("refusal")) {
    reader.fail("an answer carries exactly one of result and refusal");
  }
  if (reader.has("refusal")) return { request_id, refusal: readRefusal(reader.object("refusal")) };
  const result = reader.object("result");
  result.string("presence");
  return { request_id, result: { presence: result.oneOf("presence", HEARTBEAT_PRESENCES) } };
}

/** Writes the answer to a heartbeat, refusing what `decodeHeartbeatAnswer` refuses, a code that
 *  `HEARTBEAT_REFUSAL_CODES` does not hold, and a `retry_after_ms` beside another code than
 *  `unavailable`. */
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

/** Reads the record that the read service keeps of itself beside the presences. */
export function decodeReadServiceRecord(body: string | Uint8Array): ReadServiceRecord {
  const reader = RecordReader.parse("read service record", body);
  reader.keys(["protocol"], ["since", "previous"]).protocol(ENVOY_PRESENCE_PROTOCOL);
  if (reader.has("since") !== reader.has("previous")) {
    reader.fail("a record carries both since and previous, or neither");
  }
  if (!reader.has("since")) return {};
  return { since: reader.time("since"), previous: reader.time("previous") };
}

/** Writes the read service's record, refusing what `decodeReadServiceRecord` refuses. */
export function encodeReadServiceRecord(record: ReadServiceRecord): string {
  const { since, previous } = record;
  const text = encodeRecord({ protocol: ENVOY_PRESENCE_PROTOCOL, since, previous });
  decodeReadServiceRecord(text);
  return text;
}
