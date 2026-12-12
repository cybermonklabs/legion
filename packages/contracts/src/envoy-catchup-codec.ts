import { hasControlCharacter } from "./dispatch-href";
import { utf8Bytes } from "./dispatch-text-rules";
import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import {
  CATCHUP_CONTEXT_RECORD_KINDS,
  CATCHUP_LIMITS,
  CATCHUP_PASS_OUTCOMES,
  CATCHUP_RECORD_PROTOCOL,
  CATCHUP_REFUSAL_CODES,
  CATCHUP_RETRY_REFUSALS,
  CATCHUP_SETTLE_OUTCOMES,
  CATCHUP_STORED_READ_KINDS,
  CATCHUP_TOPIC_REFUSALS,
  CATCHUP_VERBS,
  type CatchupContextRecordKind,
  type CatchupPassOutcome,
  type CatchupRefusalCode,
  type CatchupSettleOutcome,
} from "./envoy-catchup";
import {
  CATCHUP_SHAPES,
  type CatchupClosedListName,
  type CatchupField,
  type CatchupFieldType,
  type CatchupShape,
  type CatchupWireTypeName,
} from "./envoy-catchup-shapes";
import {
  type CatchupGap,
  decodeCatchupGap,
  encodeStoredReadPage,
  formatNatsTimeStamp,
  isStreamId,
  JSON_SEQUENCE_MAX,
  parseCanonicalTime,
  parseNatsTimeStamp,
  STORED_READ_MAX_WAIT_MS,
  STORED_READ_PAGE_MAX_ITEMS,
  type StoredReadItem,
  type StoredReadPage,
} from "./envoy-native-frames";
import {
  decodeEnvoyTransferRegistration,
  type EnvoyTransferRegistration,
} from "./envoy-native-records";
import {
  ENVOY_SESSION_MAILBOX_PREFIX,
  isContextId,
  isEnvoySessionId,
  isSubjectToken,
  roleMailboxSubject,
} from "./envoy-native-subjects";
import {
  BASE64_ALPHABET,
  base64,
  isDigestHex,
  isRandomId,
  isWellFormedText,
  isWholeNumber,
  readNativeJson,
} from "./envoy-native-text";
import { goBlankPattern } from "./go-blank";
import { SUBJECT_MAX_BYTES } from "./subject";

/**
 * The decoder and encoder of every catch-up body and record, by its field table in
 * `src/envoy-catchup-shapes.ts`. The Go twin is packages/envoy/listenerwire/catchup.go, which reads
 * the same tables from catchup_generated.go, and both run the vectors under
 * packages/envoy/listenerwire/testdata/catchup/. A decoder reads JSON as `readNativeJson` does
 * (digits alone for a number, no lone surrogate), refuses a missing or malformed field and a value
 * past its bound, and keeps the compatibility rule of its shape's kind. The encoder writes each
 * field in table order as `JSON.stringify` writes it, and refuses what the decoder refuses, so no
 * writer sends or stores a value a reader cannot read.
 */

/** A refusal: its code and the field its code carries. */
export interface CatchupRefusal {
  readonly code: CatchupRefusalCode;
  readonly retry_after_ms?: number;
  readonly retirement_seq?: number;
  readonly subject?: string;
}

/** An answer: the request id of the attempt it answers, and its result or one refusal. */
export type CatchupAnswer<Result> =
  | { readonly request_id: string; readonly result: Result }
  | { readonly request_id: string; readonly refusal: CatchupRefusal };

export interface CatchupTailRequest {
  readonly request_id: string;
}

export interface CatchupTailResult {
  readonly mailbox_stream_id: string;
  readonly tail_seq: number;
  readonly tail_at: string;
}

export type CatchupTailAnswer = CatchupAnswer<CatchupTailResult>;

/** An own-mailbox read from mailbox_seq, or a merged-view read from read_seq. */
export type CatchupCatchupRequest =
  | { readonly request_id: string; readonly mailbox_seq: number }
  | { readonly request_id: string; readonly mailbox_stream_id: string; readonly read_seq: number };

export interface CatchupFramesResult extends CatchupTailResult {
  readonly last_frame_seq: number;
  readonly gap: CatchupGap | null;
  readonly bound_ended: boolean;
}

export type CatchupCatchupAnswer = CatchupAnswer<CatchupFramesResult>;

interface CatchupScope {
  readonly scope: string;
  readonly read_only: boolean;
  readonly projects: readonly string[];
}

export interface CatchupRegisterRequest extends CatchupScope {
  readonly request_id: string;
  readonly topics: readonly string[];
  readonly start?: number;
}

export interface CatchupRegisterResult extends CatchupTailResult {
  readonly accounted_seq: number;
  readonly accounted_at?: string;
  readonly registration_seq: number;
  readonly transfer?: EnvoyTransferRegistration;
}

export type CatchupRegisterAnswer = CatchupAnswer<CatchupRegisterResult>;

export interface CatchupRecordResult {
  readonly record_seq: number;
}

export interface CatchupFollowRequest {
  readonly request_id: string;
  readonly topics: readonly string[];
}

export type CatchupFollowAnswer = CatchupAnswer<CatchupRecordResult>;
export type CatchupUnfollowRequest = CatchupFollowRequest;
export type CatchupUnfollowAnswer = CatchupAnswer<CatchupRecordResult>;
export type CatchupRetireRequest = CatchupTailRequest;
export type CatchupRetireAnswer = CatchupAnswer<CatchupRecordResult>;

export interface CatchupDeadLetterRequest {
  readonly request_id: string;
  readonly mailbox_seq: number;
  readonly reason: string;
  readonly detail?: string;
}

export type CatchupDeadLetterAnswer = CatchupAnswer<CatchupRecordResult>;

export interface CatchupReserveRequest {
  readonly request_id: string;
  readonly publication_id: string;
  readonly source: string;
}

export interface CatchupReserveResult {
  readonly counted: boolean;
}

export type CatchupReserveAnswer = CatchupAnswer<CatchupReserveResult>;

export interface CatchupSettleRequest {
  readonly request_id: string;
  readonly publication_id: string;
  readonly outcome: CatchupSettleOutcome;
}

export interface CatchupSettleResult {
  readonly refunded: boolean;
}

export type CatchupSettleAnswer = CatchupAnswer<CatchupSettleResult>;

/** A read's start: a time, or a sequence of a stream. */
export type CatchupReadStart =
  | { readonly since: string }
  | { readonly stream_id: string; readonly after_seq: number };

export type CatchupStoredReadRequest = {
  readonly request_id: string;
  readonly subject: string;
  readonly wait_ms: number;
  readonly max: number;
} & CatchupReadStart;

export type CatchupStoredReadAnswer = CatchupAnswer<StoredReadPage>;

export type CatchupDaemonReadRequest = {
  readonly request_id: string;
  readonly wait_ms: number;
  readonly max: number;
} & (
  | { readonly session_id: string; readonly context_id: string }
  | { readonly project: string; readonly role: string }
) &
  CatchupReadStart;

export interface CatchupDaemonReadResult {
  readonly page: StoredReadPage;
  readonly held_back: number;
}

export type CatchupDaemonReadAnswer = CatchupAnswer<CatchupDaemonReadResult>;

export interface CatchupReplayRequest {
  readonly request_id: string;
  readonly session_id: string;
  readonly context_id: string;
  readonly after_seq: number;
}

export type CatchupReplayAnswer = CatchupAnswer<CatchupFramesResult>;

export interface CatchupQueuedRequest {
  readonly session_id: string;
  readonly context_id: string;
  readonly request: CatchupCatchupRequest;
  readonly reply_subject: string;
  readonly received_at: string;
}

export interface CatchupContextRecord extends CatchupScope {
  readonly session_id: string;
  readonly context_id: string;
  readonly kind: CatchupContextRecordKind;
  readonly request_id?: string;
  readonly topics: readonly string[];
  readonly registration_seq?: number;
  readonly mailbox_stream_id: string;
  readonly tail_seq: number;
  readonly tail_at: string;
  readonly transfer?: EnvoyTransferRegistration;
  readonly term?: number;
  readonly named_seq?: number;
}

export interface CatchupRepositoryAuthorityRecord {
  readonly owner: string;
  readonly repo: string;
  readonly projects: readonly string[];
}

export interface CatchupPassProject {
  readonly project: string;
  readonly outcome: CatchupPassOutcome;
  readonly last_succeeded_seq?: number;
}

export interface CatchupPassRecord {
  readonly projects: readonly CatchupPassProject[];
}

export interface CatchupDeadLetterRecord {
  readonly recipient_session_id: string;
  readonly recipient_context_id: string;
  readonly mailbox_stream_id: string;
  readonly mailbox_subject: string;
  readonly mailbox_seq: number;
  readonly publication_digest: string;
  readonly origin_subject: string;
  readonly origin_project?: string;
  readonly reason: string;
  readonly detail?: string;
  readonly notice_subject?: string;
  readonly notice_nonce?: string;
}

export interface CatchupDeadLetterNotice {
  readonly recipient_session_id: string;
  readonly recipient_context_id: string;
  readonly mailbox_subject: string;
  readonly mailbox_seq: number;
  readonly publication_digest: string;
  readonly origin_subject: string;
  readonly reason: string;
  readonly detail?: string;
}

export interface CatchupBudgetReservation {
  readonly publication_id: string;
  readonly charge: number;
  readonly reserved_at: string;
}

export interface CatchupBudgetRecord {
  readonly session_id: string;
  readonly balance: number;
  readonly refilled_at: string;
  readonly reservations: readonly CatchupBudgetReservation[];
}

/** Each catch-up wire type by its name, which `decodeCatchup` and `encodeCatchup` take. */
export interface CatchupWireTypes {
  CatchupTailRequest: CatchupTailRequest;
  CatchupTailAnswer: CatchupTailAnswer;
  CatchupCatchupRequest: CatchupCatchupRequest;
  CatchupCatchupAnswer: CatchupCatchupAnswer;
  CatchupRegisterRequest: CatchupRegisterRequest;
  CatchupRegisterAnswer: CatchupRegisterAnswer;
  CatchupFollowRequest: CatchupFollowRequest;
  CatchupFollowAnswer: CatchupFollowAnswer;
  CatchupUnfollowRequest: CatchupUnfollowRequest;
  CatchupUnfollowAnswer: CatchupUnfollowAnswer;
  CatchupRetireRequest: CatchupRetireRequest;
  CatchupRetireAnswer: CatchupRetireAnswer;
  CatchupDeadLetterRequest: CatchupDeadLetterRequest;
  CatchupDeadLetterAnswer: CatchupDeadLetterAnswer;
  CatchupReserveRequest: CatchupReserveRequest;
  CatchupReserveAnswer: CatchupReserveAnswer;
  CatchupSettleRequest: CatchupSettleRequest;
  CatchupSettleAnswer: CatchupSettleAnswer;
  CatchupStoredReadRequest: CatchupStoredReadRequest;
  CatchupStoredReadAnswer: CatchupStoredReadAnswer;
  CatchupDaemonReadRequest: CatchupDaemonReadRequest;
  CatchupDaemonReadAnswer: CatchupDaemonReadAnswer;
  CatchupReplayRequest: CatchupReplayRequest;
  CatchupReplayAnswer: CatchupReplayAnswer;
  CatchupQueuedRequest: CatchupQueuedRequest;
  CatchupContextRecord: CatchupContextRecord;
  CatchupRepositoryAuthorityRecord: CatchupRepositoryAuthorityRecord;
  CatchupPassRecord: CatchupPassRecord;
  CatchupDeadLetterRecord: CatchupDeadLetterRecord;
  CatchupDeadLetterNotice: CatchupDeadLetterNotice;
  CatchupBudgetRecord: CatchupBudgetRecord;
}

/** The words of each closed list a field names. */
export const CATCHUP_CLOSED_LISTS: Record<CatchupClosedListName, readonly string[]> = {
  verb: CATCHUP_VERBS,
  refusal_code: CATCHUP_REFUSAL_CODES,
  context_record_kind: CATCHUP_CONTEXT_RECORD_KINDS,
  stored_read_kind: CATCHUP_STORED_READ_KINDS,
  settle_outcome: CATCHUP_SETTLE_OUTCOMES,
  pass_outcome: CATCHUP_PASS_OUTCOMES,
};

/** Go's zero time, which a Go value writes for no time at all. */
const GO_ZERO_TIME = "0001-01-01T00:00:00Z";
const WORD = /^[a-z][a-z0-9_-]*$/;

type Fields = Record<string, unknown>;

class CatchupRefused extends Error {}

function fail(what: string, reason: string): never {
  throw new CatchupRefused(`${what}: ${reason}`);
}

/**
 * Whether `subject` is a followed subject: under `notifications.`, of at most
 * CATCHUP_LIMITS.topic_bytes, its tokens non-empty with `*` and `>` only as whole tokens and `>`
 * only last, with no white space as Go's `unicode.IsSpace` reads it or control character. The rule
 * a transfer's followed subjects keep (`decodeEnvoyTransfer`), restated here because its module
 * does not export it.
 */
function isTopic(subject: string): boolean {
  if (!subject.startsWith("notifications.") || utf8Bytes(subject) > CATCHUP_LIMITS.topic_bytes) {
    return false;
  }
  if (!isWellFormedText(subject) || hasControlCharacter(subject)) return false;
  if (Array.from(subject).some((character) => goBlankPattern.test(character))) return false;
  const tokens = subject.split(".");
  return tokens.every(
    (token, i) =>
      token !== "" &&
      (!token.includes("*") || token === "*") &&
      (!token.includes(">") || (token === ">" && i === tokens.length - 1))
  );
}

/** Whether `subject` is a subject with no wildcard: subject tokens joined by `.`. */
function isConcreteSubject(subject: string): boolean {
  return utf8Bytes(subject) <= SUBJECT_MAX_BYTES && subject.split(".").every(isSubjectToken);
}

/** Orders two strings by their UTF-8 bytes, which is the order of their code points. */
function compareUTF8(left: string, right: string): number {
  const a = Array.from(left, (character) => character.codePointAt(0) ?? 0);
  const b = Array.from(right, (character) => character.codePointAt(0) ?? 0);
  for (let i = 0; i < a.length && i < b.length; i++) {
    if (a[i] !== b[i]) return (a[i] ?? 0) - (b[i] ?? 0);
  }
  return a.length - b.length;
}

function asObject(what: string, value: unknown): Fields {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    fail(what, "not a JSON object");
  }
  return value as Fields;
}

/** The bytes of standard base64 with padding, refused unless `text` is their one encoding. */
function decodeBase64(what: string, text: string): Uint8Array {
  let bytes: Uint8Array;
  try {
    bytes = Uint8Array.from(atob(text), (character) => character.charCodeAt(0));
  } catch {
    fail(what, "not standard base64");
  }
  if (base64(bytes, BASE64_ALPHABET, true) !== text) fail(what, "not canonical base64");
  return bytes;
}

/** A JSON object read as the fields named K, each of any JSON type and possibly absent. */
type Named<K extends string> = { readonly [P in K]?: unknown };

/** A stored-read page, as `encodeStoredReadPage` writes it. */
function decodePage(what: string, value: unknown): StoredReadPage {
  const page = asObject(what, value) as Named<
    "stream_id" | "messages" | "next_seq" | "gap" | "bound_ended" | "max_wait_ms"
  >;
  const streamId = page.stream_id;
  if (typeof streamId !== "string" || !isStreamId(streamId))
    fail(what, "stream_id is no stream id");
  const messages = page.messages;
  if (!Array.isArray(messages) || messages.length > STORED_READ_PAGE_MAX_ITEMS) {
    fail(what, `messages is not a list of at most ${STORED_READ_PAGE_MAX_ITEMS}`);
  }
  const items = messages.map((entry, i): StoredReadItem => {
    const itemWhat = `${what} messages[${i}]`;
    const item = asObject(itemWhat, entry) as Named<"seq" | "subject" | "stored_at" | "envelope">;
    if (!isWholeNumber(item.seq, JSON_SEQUENCE_MAX)) fail(itemWhat, "seq is not a sequence");
    const subject = item.subject;
    if (typeof subject !== "string" || subject === "" || utf8Bytes(subject) > SUBJECT_MAX_BYTES) {
      fail(itemWhat, "subject is not a subject");
    }
    const stamp = item.stored_at;
    const storedAt = typeof stamp === "string" ? parseNatsTimeStamp(stamp) : undefined;
    if (storedAt === undefined || formatNatsTimeStamp(storedAt) !== stamp) {
      fail(itemWhat, "stored_at is not a Nats-Time-Stamp");
    }
    const envelope = item.envelope;
    if (typeof envelope !== "string") fail(itemWhat, "envelope is not base64");
    return {
      seq: BigInt(item.seq),
      subject,
      stored_at_ns: storedAt,
      envelope: decodeBase64(`${itemWhat} envelope`, envelope),
    };
  });
  if (!isWholeNumber(page.next_seq, JSON_SEQUENCE_MAX)) fail(what, "next_seq is not a sequence");
  if (!("gap" in page)) fail(what, "missing field gap");
  const gap = decodeCatchupGap(JSON.stringify(page.gap));
  if (gap === undefined) fail(what, "gap is not a catch-up gap or null");
  if (typeof page.bound_ended !== "boolean") fail(what, "bound_ended is not true or false");
  if (page.max_wait_ms !== STORED_READ_MAX_WAIT_MS) {
    fail(what, `max_wait_ms is not ${STORED_READ_MAX_WAIT_MS}`);
  }
  return {
    stream_id: streamId,
    messages: items,
    next_seq: BigInt(page.next_seq),
    gap,
    bound_ended: page.bound_ended,
  };
}

/** The value of one field, read by its type. */
function decodeValue(what: string, type: CatchupFieldType, value: unknown): unknown {
  const text = (valid: (text: string) => boolean, rule: string): string => {
    if (typeof value !== "string" || !valid(value)) fail(what, `not ${rule}`);
    return value;
  };
  switch (type.of) {
    case "random_id":
      return text(isRandomId, "128 random bits as 32 lowercase hexadecimal characters");
    case "digest":
      return text(isDigestHex, "a digest of 64 lowercase hexadecimal characters");
    case "session":
      return text(isEnvoySessionId, "a session id");
    case "context":
      return text(isContextId, "a context id");
    case "stream_id":
      return text(isStreamId, "a stream identity");
    case "count":
      if (!isWholeNumber(value, type.max) || value < type.min) {
        fail(what, `not a whole number from ${type.min} to ${type.max}`);
      }
      return value;
    case "bool":
      if (typeof value !== "boolean") fail(what, "not true or false");
      return value;
    case "time":
      return text(
        (t) => t !== GO_ZERO_TIME && parseCanonicalTime(t) !== undefined,
        "a canonical RFC 3339 time in UTC"
      );
    case "text": {
      const max = type.maxBytes ?? Number.POSITIVE_INFINITY;
      return text(
        (t) => t !== "" && isWellFormedText(t) && !hasControlCharacter(t) && utf8Bytes(t) <= max,
        `non-empty text of at most ${max} bytes with no control character`
      );
    }
    case "word":
      return text(
        (t) => WORD.test(t) && t.length <= type.maxBytes,
        `one lowercase word of at most ${type.maxBytes} bytes`
      );
    case "segment":
      return text(isSubjectToken, "one subject token");
    case "project":
      return text((t) => PROJECT_KEY_PATTERN.test(t), "a project key");
    case "subject":
      return text(isConcreteSubject, "a subject with no wildcard");
    case "topic":
      return text(isTopic, "a followed subject under notifications.");
    case "enum": {
      const list = CATCHUP_CLOSED_LISTS[type.list];
      return text((t) => list.includes(t), `one of ${list.join(", ")}`);
    }
    case "object":
      return decodeShape(what, type.shape, value);
    case "list": {
      if (!Array.isArray(value)) fail(what, "not a list");
      const max = type.maxItems ?? Number.POSITIVE_INFINITY;
      if (value.length < type.minItems || value.length > max) {
        fail(what, `not a list of ${type.minItems} to ${max} items`);
      }
      const items = value.map((item, i) => decodeValue(`${what}[${i}]`, type.item, item));
      const keys = items.map((item) =>
        type.by === undefined ? (item as string) : ((item as Fields)[type.by] as string)
      );
      for (let i = 1; i < keys.length; i++) {
        const order = compareUTF8(keys[i - 1] as string, keys[i] as string);
        if (type.sorted && order >= 0) fail(what, "not each once in ascending order");
      }
      if (type.unique && new Set(keys).size !== keys.length) fail(what, "names an item twice");
      return items;
    }
    case "gap": {
      const gap = decodeCatchupGap(JSON.stringify(value));
      if (gap === undefined) fail(what, "not a catch-up gap or null");
      return gap;
    }
    case "transfer": {
      const text = JSON.stringify(asObject(what, value));
      try {
        return decodeEnvoyTransferRegistration(text);
      } catch (error) {
        return fail(what, (error as Error).message);
      }
    }
    case "page":
      return decodePage(what, value);
  }
}

/** The fields of `value` that `shapeName` declares, each read by its type, then its shape's rule. */
function decodeShape(what: string, shapeName: string, value: unknown): Fields {
  const shape: CatchupShape | undefined = (CATCHUP_SHAPES as Record<string, CatchupShape>)[
    shapeName
  ];
  if (shape === undefined) throw new Error(`no catch-up shape ${shapeName}`);
  const fields = asObject(what, value);
  const known = new Set(shape.fields.map((field) => field.name));
  if (shape.kind === "record") {
    known.add("protocol");
    const { protocol } = fields as Named<"protocol">;
    if (protocol !== CATCHUP_RECORD_PROTOCOL) {
      fail(what, `unknown protocol version ${JSON.stringify(protocol)}`);
    }
  }
  if (shape.kind !== "body") {
    for (const key of Object.keys(fields)) {
      if (!known.has(key)) fail(what, `unknown field ${key}`);
    }
  }
  const out: Fields = {};
  for (const field of shape.fields) {
    if (!(field.name in fields)) {
      if (field.optional) continue;
      fail(what, `missing field ${field.name}`);
    }
    out[field.name] = decodeValue(`${what} ${field.name}`, field.type, fields[field.name]);
  }
  if (shape.answer && "result" in out === "refusal" in out) {
    fail(what, "an answer carries exactly one of result and refusal");
  }
  RULES[shapeName]?.(what, out);
  return out;
}

/** Whether `out` holds each of `keys` (1), none of them (0), or some (a partial form). */
function form(out: Fields, ...keys: string[]): 0 | 1 | "partial" {
  const held = keys.filter((key) => key in out).length;
  return held === 0 ? 0 : held === keys.length ? 1 : "partial";
}

/** Refuses a value that holds not exactly one of `forms`, each a group of fields that come together. */
function exactlyOne(what: string, out: Fields, forms: readonly (readonly string[])[]): void {
  const held = forms.map((keys) => form(out, ...keys));
  if (held.includes("partial") || held.filter((h) => h === 1).length !== 1) {
    fail(what, `not exactly one of ${forms.map((keys) => keys.join(" and ")).join(", ")}`);
  }
}

/** Refuses `key` present when `allowed` is false, and missing when `required` is true. */
function onlyWhen(
  what: string,
  out: Fields,
  key: string,
  allowed: boolean,
  required: boolean
): void {
  if (!allowed && key in out) fail(what, `${key} does not come with this value`);
  if (required && !(key in out)) fail(what, `missing field ${key}`);
}

/** Refuses a mailbox subject that is not a session mailbox of `sid`. */
function sessionMailbox(what: string, subject: string, sid: string): void {
  const prefix = `${ENVOY_SESSION_MAILBOX_PREFIX}${sid}.`;
  if (!subject.startsWith(prefix) || !isContextId(subject.slice(prefix.length))) {
    fail(what, "mailbox_subject is not a session mailbox of the recipient's session");
  }
}

const READ_STARTS = [["since"], ["stream_id", "after_seq"]] as const;

/** The rule of each shape beyond its fields' own. */
const RULES: Record<string, (what: string, out: Fields) => void> = {
  CatchupRefusal(what, out) {
    const code = (out as Named<"code">).code as CatchupRefusalCode;
    const retry = (CATCHUP_RETRY_REFUSALS as readonly string[]).includes(code);
    onlyWhen(what, out, "retry_after_ms", retry, retry);
    onlyWhen(what, out, "retirement_seq", code === "retired", code === "retired");
    const topic = (CATCHUP_TOPIC_REFUSALS as readonly string[]).includes(code);
    onlyWhen(what, out, "subject", topic, false);
  },
  CatchupCatchupRequest(what, out) {
    exactlyOne(what, out, [["mailbox_seq"], ["mailbox_stream_id", "read_seq"]]);
  },
  CatchupStoredReadRequest(what, out) {
    exactlyOne(what, out, READ_STARTS);
  },
  CatchupDaemonReadRequest(what, out) {
    exactlyOne(what, out, READ_STARTS);
    exactlyOne(what, out, [
      ["session_id", "context_id"],
      ["project", "role"],
    ]);
    const { project, role } = out as Named<"project" | "role">;
    if (project !== undefined) {
      try {
        roleMailboxSubject(project as string, role as string);
      } catch (error) {
        fail(what, (error as Error).message);
      }
    }
  },
  CatchupRegisterResult(what, out) {
    const { accounted_seq: accountedSeq } = out as Named<"accounted_seq">;
    if ((accountedSeq as number) > 0 && !("accounted_at" in out)) {
      fail(what, "accounted_seq is above 0 with no accounted_at");
    }
  },
  CatchupContextRecord(what, out) {
    const { kind } = out as Named<"kind">;
    const owner = kind === "owner_retirement";
    onlyWhen(what, out, "request_id", !owner, !owner);
    onlyWhen(what, out, "registration_seq", kind !== "registration", kind !== "registration");
    onlyWhen(what, out, "term", owner, owner);
    onlyWhen(what, out, "named_seq", owner, owner);
  },
  CatchupPassProject(what, out) {
    const { outcome } = out as Named<"outcome">;
    onlyWhen(what, out, "last_succeeded_seq", outcome === "failed", false);
  },
  CatchupDeadLetterRecord(what, out) {
    const record = out as Named<"mailbox_subject" | "recipient_session_id">;
    sessionMailbox(what, record.mailbox_subject as string, record.recipient_session_id as string);
    if (form(out, "notice_subject", "notice_nonce") === "partial") {
      fail(what, "notice_subject and notice_nonce come together");
    }
  },
  CatchupDeadLetterNotice(what, out) {
    const notice = out as Named<"mailbox_subject" | "recipient_session_id">;
    sessionMailbox(what, notice.mailbox_subject as string, notice.recipient_session_id as string);
  },
};

/**
 * The catch-up value of type `type` that JSON `text` holds. Throws for text its type refuses: not
 * one JSON value, a missing or malformed field, a value past its bound, an answer with neither or
 * both of result and refusal, a form its type does not allow, and for a record a field it does not
 * know, another protocol or an encoding past its shape's bound.
 */
export function decodeCatchup<K extends CatchupWireTypeName>(
  type: K,
  text: string
): CatchupWireTypes[K] {
  const shape: CatchupShape = CATCHUP_SHAPES[type];
  if (shape.maxBytes !== undefined && utf8Bytes(text) > shape.maxBytes) {
    fail(type, `an encoding longer than ${shape.maxBytes} bytes`);
  }
  let value: unknown;
  try {
    value = readNativeJson(text);
  } catch (error) {
    fail(type, `not JSON: ${(error as Error).message}`);
  }
  return decodeShape(type, type, value) as unknown as CatchupWireTypes[K];
}

function jsonText(text: string): string {
  if (!isWellFormedText(text)) throw new TypeError("a JSON string holds a lone surrogate");
  return JSON.stringify(text);
}

function jsonNumber(value: unknown): string {
  if (!isWholeNumber(value, JSON_SEQUENCE_MAX)) {
    throw new RangeError(`${String(value)} is not a whole number from 0 to ${JSON_SEQUENCE_MAX}`);
  }
  return String(value);
}

function encodeValue(type: CatchupFieldType, value: unknown): string {
  switch (type.of) {
    case "count":
      return jsonNumber(value);
    case "bool":
      if (typeof value !== "boolean") throw new TypeError("not true or false");
      return String(value);
    case "object":
      return encodeShape(type.shape, value);
    case "list":
      if (!Array.isArray(value)) throw new TypeError("not a list");
      return `[${value.map((item) => encodeValue(type.item, item)).join(",")}]`;
    case "gap": {
      if (value === null) return "null";
      const gap = value as CatchupGap;
      return `{"kind":${jsonText(gap.kind)},"first_seq":${jsonNumber(Number(gap.first_seq))}}`;
    }
    case "transfer": {
      const transfer = value as EnvoyTransferRegistration;
      const followed = transfer.followed.map(
        (f) => `{"subject":${jsonText(f.subject)},"after":${jsonNumber(f.after)}}`
      );
      return `{"transfer_id":${jsonText(transfer.transfer_id)},"start":${jsonNumber(transfer.start)},"floor_unknown":${String(transfer.floor_unknown)},"followed":[${followed.join(",")}]}`;
    }
    case "page":
      return encodeStoredReadPage(value as StoredReadPage);
    default:
      if (typeof value !== "string") throw new TypeError("not a string");
      return jsonText(value);
  }
}

function encodeShape(shapeName: string, value: unknown): string {
  const shape: CatchupShape = (CATCHUP_SHAPES as Record<string, CatchupShape>)[
    shapeName
  ] as CatchupShape;
  const fields = value as Fields;
  const parts = shape.kind === "record" ? [`"protocol":${CATCHUP_RECORD_PROTOCOL}`] : [];
  for (const field of shape.fields as readonly CatchupField[]) {
    const item = fields[field.name];
    if (item === undefined) {
      if (field.optional) continue;
      throw new TypeError(`${shapeName}: missing field ${field.name}`);
    }
    parts.push(`${jsonText(field.name)}:${encodeValue(field.type, item)}`);
  }
  return `{${parts.join(",")}}`;
}

/**
 * The JSON text of `value`, a catch-up value of type `type`: its fields in table order, each as
 * `JSON.stringify` writes it, a record's protocol first. It refuses what `decodeCatchup` refuses,
 * so `decodeCatchup` takes back what it writes.
 */
export function encodeCatchup<K extends CatchupWireTypeName>(
  type: K,
  value: CatchupWireTypes[K]
): string {
  const text = encodeShape(type, value);
  decodeCatchup(type, text);
  return text;
}
