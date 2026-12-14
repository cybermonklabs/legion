import { utf8Bytes } from "./dispatch-text-rules";
import { textDigest } from "./envoy-native-digest";
import { JSON_SEQUENCE_MAX, parseCanonicalTime } from "./envoy-native-frames";
import {
  ENVOY_CONTEXT_RECORDS_BUCKET,
  ENVOY_CONTEXT_SYNC_TOKEN,
  isContextId,
  isNativeSessionId,
} from "./envoy-native-subjects";
import {
  isDigestHex,
  isRandomId,
  isWholeNumber,
  RANDOM_ID_HEX_LENGTH,
  readNativeJson,
  wholeNumberText,
} from "./envoy-native-text";

/**
 * The keys of a session context's records in the `envoy_context_records` bucket, the topic digest
 * that names a topic's text, and the codecs of the session's context operation: the commit answer,
 * and the part request, the manifest, the part answer and the refusal answer of a change in parts.
 * The values these keys hold, and their maxima, are the catch-up service's contracts, and none is
 * read here: the part request carries a topic's text and a staged authority part as opaque bytes,
 * and the manifest names topics by digest and authority parts by count. The head subject, the sync
 * subject and the retirement-request subject are in envoy-native-subjects.ts (`contextSubject`,
 * ENVOY_CONTEXT_SYNC_SUBJECT, `retirementRequestSubject`). The Go twins are in
 * packages/envoy/listenerwire/native (context_records.go), and
 * fixtures/envoy-native/context-records.json holds both languages to the same keys and bytes.
 * Every constant here is written into Go by `scripts/gen-go-envoy-native-frames.ts`.
 *
 * The commit answer, the manifest, the part answer and the refusal answer are JSON in the rules of
 * the context records: one object with no white space and its fields in the order each encoder
 * writes them, `v` first; digests as 64 lowercase hexadecimal characters and the change id, 128
 * random bits, as 32; every number a whole number in decimal; and a time as its canonical RFC 3339
 * text in UTC with up to nine fractional digits (`parseCanonicalTime`). Each decoder refuses text
 * that `readNativeJson` refuses, a `v` other than ENVOY_CONTEXT_CHANGE_VERSION, a missing or
 * unknown field, a value of another form and an encoding past its maximum, and each encoder
 * refuses what its decoder refuses, so no writer sends a form a reader cannot read.
 *
 * The part request is binary, since an authority part is a byte range of UTF-8 text that may end
 * inside a character: the version byte ENVOY_CONTEXT_CHANGE_VERSION, the change id as its 32
 * ASCII characters, then one or more items, each its kind's byte (ENVOY_CONTEXT_PART_KINDS), its
 * part index and its length, each an unsigned 64-bit big-endian integer, and that many bytes. A
 * topic text's part index is 0, and a part index is at most JSON_SEQUENCE_MAX, as a key's is.
 */

/** The version every form of the context operation carries: `v` of each JSON form, and the first
 *  byte of a part request. */
export const ENVOY_CONTEXT_CHANGE_VERSION = 1;

/** The first token of a context's head key, `h.<sid>.<ctx>`, and of the sync key, `h.sync`. Every
 *  other key starts with a ckey, 64 hexadecimal characters, so none is either. */
export const ENVOY_CONTEXT_HEAD_KEY_TOKEN = "h" as const;
/** The sync key, which a reader writes to learn that the source has stored every head written
 *  before it. */
export const ENVOY_CONTEXT_SYNC_KEY =
  `${ENVOY_CONTEXT_HEAD_KEY_TOKEN}.${ENVOY_CONTEXT_SYNC_TOKEN}` as const;
/** The subject of the sync key in the `envoy_context_records` bucket. */
export const ENVOY_CONTEXT_SYNC_KEY_SUBJECT =
  `$KV.${ENVOY_CONTEXT_RECORDS_BUCKET}.${ENVOY_CONTEXT_SYNC_KEY}` as const;
/** The token after a context's ckey that names what its key holds: one topic's text
 *  (`<ckey>.topic.<topic>`), one part of the context's authority (`<ckey>.authority.<n>`) or one
 *  staged part of a change's authority (`<ckey>.staged.<change>.<n>`). */
export const ENVOY_CONTEXT_TOPIC_KEY_TOKEN = "topic" as const;
export const ENVOY_CONTEXT_AUTHORITY_KEY_TOKEN = "authority" as const;
export const ENVOY_CONTEXT_STAGED_KEY_TOKEN = "staged" as const;
/** The domain tags of `envoyContextCkey` and `envoyTopicDigest`, each a `textDigest`. */
export const ENVOY_CONTEXT_KEY_TAG = "envoy-context-key-v1" as const;
export const ENVOY_TOPIC_DIGEST_TAG = "envoy-topic-v1" as const;

/** The kinds of a change: the four changes a context's commit stores. */
export const ENVOY_CONTEXT_CHANGE_KINDS = [
  "registration",
  "follow",
  "unfollow",
  "retirement",
] as const;
export type EnvoyContextChangeKind = (typeof ENVOY_CONTEXT_CHANGE_KINDS)[number];

/** Why the context operation refused a change, the word a refusal answer names. `retired` and
 *  `unknown` refuse a change to a context whose head in force holds no registration; which change
 *  takes which word is the catch-up service's, not this codec's. */
export const ENVOY_CONTEXT_REFUSALS = [
  "too_many_topics",
  "too_many_contexts",
  "transfer_pending",
  "unavailable",
  "text_missing",
  "authority_missing",
  "authority_mismatch",
  "retired",
  "unknown",
] as const;
export type EnvoyContextRefusalWord = (typeof ENVOY_CONTEXT_REFUSALS)[number];

/** The kinds of a part request's item, in the order of their byte on the wire: the kind at index i
 *  is written as the byte i + 1, so no item's kind is the byte 0. */
export const ENVOY_CONTEXT_PART_KINDS = ["topic_text", "staged_authority_part"] as const;
export type EnvoyContextPartKind = (typeof ENVOY_CONTEXT_PART_KINDS)[number];

/**
 * The encoded maxima of the context operation's forms. Each JSON form's is its size with every
 * field at its longest and every number at 20 digits, the most the context records' rules allow, so
 * the encoders here, whose numbers stop at JSON_SEQUENCE_MAX's 16 digits, stay below each:
 * - a commit answer, 293 bytes, of which this form takes at most 286:
 *   `{"v":1,"change":…,"seq":…,"registration_seq":…,"registration_stream":…,"watermark":{"seq":…,"at":…}}`
 *   with a 30-character time;
 * - a part request, 524,288 bytes, the body limit of every request of a change;
 * - a manifest, 42,609 bytes with ENVOY_CONTEXT_MANIFEST_MAX_TOPICS topics:
 *   `{"v":1,"change":…,"kind":"registration","topics":[…],"parts":…}`, each topic
 *   `{"t":…,"f":false}` of 82 bytes and a comma between two;
 * - a part answer, 81 bytes: `{"v":1,"change":…,"stored":…}`;
 * - a refusal answer, 120 bytes: `{"v":1,"change":…,"refused":"authority_mismatch","retry_after_ms":…}`.
 */
export const ENVOY_CONTEXT_COMMIT_ANSWER_MAX_BYTES = 293;
export const ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES = 524_288;
export const ENVOY_CONTEXT_MANIFEST_MAX_BYTES = 42_609;
export const ENVOY_CONTEXT_PART_ANSWER_MAX_BYTES = 81;
export const ENVOY_CONTEXT_REFUSAL_MAX_BYTES = 120;
/** The most topics a manifest names: twice a context's topic limit, the most a registration
 *  touches (the topics it accepts and the topics followed before that it leaves out). */
export const ENVOY_CONTEXT_MANIFEST_MAX_TOPICS = 512;

/** A part request's version byte and change id, before its first item. */
const PART_REQUEST_HEAD_BYTES = 1 + RANDOM_ID_HEX_LENGTH;
/** An item's kind byte, part index and length, before its bytes. */
const PART_ITEM_HEAD_BYTES = 1 + 8 + 8;
/** Go's zero time, which a Go form writes for no time at all. */
const GO_ZERO_TIME = "0001-01-01T00:00:00Z";
/** The field each JSON form names its version in. */
const VERSION_FIELD = "v";

/** The watermark a commit answer names: the tail of the context's mailbox that the catch-up service
 *  captured, and the time it read just before. */
export interface EnvoyContextWatermark {
  readonly seq: number;
  readonly at: string;
}

/**
 * The answer to a change once its commit has landed: the change, the sequence its record landed at
 * in ENVOY_NOTIFICATIONS, which is its cut, the registration in force's `registration_seq` and
 * `registration_stream` as its confirmation names them, and the registration's watermark. Each
 * sequence of a landed record is at least 1.
 */
export interface EnvoyContextCommitAnswer {
  readonly change: string;
  readonly seq: number;
  readonly registration_seq: number;
  readonly registration_stream: string;
  readonly watermark: EnvoyContextWatermark;
}

/** One item of a part request: a topic's text (part index 0) or one staged part of the change's
 *  authority, as opaque bytes. A decoded item's bytes are a view of the body it was read from. */
export interface EnvoyContextPartItem {
  readonly kind: EnvoyContextPartKind;
  readonly index: number;
  readonly bytes: Uint8Array;
}

/** One of the first requests of a change in parts: some of its topic texts or staged authority
 *  parts. */
export interface EnvoyContextPartRequest {
  readonly change: string;
  readonly items: readonly EnvoyContextPartItem[];
}

/** One topic a change touches, by its digest (`envoyTopicDigest`), with whether the change
 *  follows it. */
export interface EnvoyContextManifestTopic {
  readonly t: string;
  readonly f: boolean;
}

/** The last request of a change in parts: its kind, each topic it touches and the number of its
 *  authority parts. */
export interface EnvoyContextManifest {
  readonly change: string;
  readonly kind: EnvoyContextChangeKind;
  readonly topics: readonly EnvoyContextManifestTopic[];
  readonly parts: number;
}

/** The answer to a part request: how many of its items the catch-up service stored. */
export interface EnvoyContextPartAnswer {
  readonly change: string;
  readonly stored: number;
}

/** A refused change: the change, why, and the interval after which the library may ask again. */
export interface EnvoyContextRefusal {
  readonly change: string;
  readonly refused: EnvoyContextRefusalWord;
  readonly retry_after_ms: number;
}

function sessionId(sid: string): string {
  if (!isNativeSessionId(sid)) {
    throw new Error(`not a session id of the native path: ${JSON.stringify(sid)}`);
  }
  return sid;
}

function contextId(ctx: string): string {
  if (!isContextId(ctx)) throw new Error(`not a context id: ${JSON.stringify(ctx)}`);
  return ctx;
}

function changeId(change: string): string {
  if (!isRandomId(change)) throw new Error(`not a change id: ${JSON.stringify(change)}`);
  return change;
}

/** A part index as a key writes it: decimal with no leading zero, from 0 to JSON_SEQUENCE_MAX. */
function partToken(part: number): string {
  if (!isWholeNumber(part, JSON_SEQUENCE_MAX)) {
    throw new RangeError(`${part} is not a part index from 0 to ${JSON_SEQUENCE_MAX}`);
  }
  return part.toString();
}

/**
 * The topic digest: `textDigest` of ENVOY_TOPIC_DIGEST_TAG over the topic's UTF-8 bytes, so a topic
 * text stored under its key proves itself, and the key is as long whatever the topic's length.
 * Throws for a topic that holds a lone surrogate, which has no UTF-8 bytes.
 */
export function envoyTopicDigest(topic: string): string {
  return textDigest(ENVOY_TOPIC_DIGEST_TAG, [topic]);
}

/** A context's ckey: `textDigest` of ENVOY_CONTEXT_KEY_TAG over the session id and the context id,
 *  which every key of the context's topic texts and authority parts starts with. */
export function envoyContextCkey(sid: string, ctx: string): string {
  return textDigest(ENVOY_CONTEXT_KEY_TAG, [sessionId(sid), contextId(ctx)]);
}

/** A context's head key, `h.<sid>.<ctx>`, which names the session and the context in full, since
 *  the source's subject transform copies its tokens to the head subject. */
export function envoyContextHeadKey(sid: string, ctx: string): string {
  return `${ENVOY_CONTEXT_HEAD_KEY_TOKEN}.${sessionId(sid)}.${contextId(ctx)}`;
}

/** The key of one topic's text, `<ckey>.topic.<topic>`, where `topic` is the topic's digest
 *  (`envoyTopicDigest`): 135 bytes, and 161 as a subject, whatever the session id's length. */
export function envoyContextTopicKey(sid: string, ctx: string, topic: string): string {
  if (!isDigestHex(topic)) throw new Error(`not a topic digest: ${JSON.stringify(topic)}`);
  return `${envoyContextCkey(sid, ctx)}.${ENVOY_CONTEXT_TOPIC_KEY_TOKEN}.${topic}`;
}

/** The key of the authority part at index `part`, `<ckey>.authority.<n>`. */
export function envoyContextAuthorityKey(sid: string, ctx: string, part: number): string {
  const n = partToken(part);
  return `${envoyContextCkey(sid, ctx)}.${ENVOY_CONTEXT_AUTHORITY_KEY_TOKEN}.${n}`;
}

/** The key of the staged authority part at index `part` of the change `change`,
 *  `<ckey>.staged.<change>.<n>`. */
export function envoyContextStagedKey(
  sid: string,
  ctx: string,
  change: string,
  part: number
): string {
  const n = partToken(part);
  return `${envoyContextCkey(sid, ctx)}.${ENVOY_CONTEXT_STAGED_KEY_TOKEN}.${changeId(change)}.${n}`;
}

function keySubject(key: string): string {
  return `$KV.${ENVOY_CONTEXT_RECORDS_BUCKET}.${key}`;
}

/** The subject of a context's head key, `$KV.envoy_context_records.h.<sid>.<ctx>`: exactly as long
 *  as the head subject (`contextSubject`), since both prefixes are 28 bytes. The Go twin is
 *  `native.ContextHeadKeySubject`. */
export function contextHeadKeySubject(sid: string, ctx: string): string {
  return keySubject(envoyContextHeadKey(sid, ctx));
}

/** The subject of a topic text's key (`envoyContextTopicKey`), 161 bytes. */
export function contextTopicKeySubject(sid: string, ctx: string, topic: string): string {
  return keySubject(envoyContextTopicKey(sid, ctx, topic));
}

/** The subject of an authority part's key (`envoyContextAuthorityKey`). */
export function contextAuthorityKeySubject(sid: string, ctx: string, part: number): string {
  return keySubject(envoyContextAuthorityKey(sid, ctx, part));
}

/** The subject of a staged authority part's key (`envoyContextStagedKey`). */
export function contextStagedKeySubject(
  sid: string,
  ctx: string,
  change: string,
  part: number
): string {
  return keySubject(envoyContextStagedKey(sid, ctx, change, part));
}

function refuse(what: string, reason: string): never {
  throw new Error(`${what}: ${reason}`);
}

/** `value` as an object holding exactly the fields `names`. */
function objectOf<K extends string>(
  what: string,
  value: unknown,
  names: readonly K[]
): Record<K, unknown> {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    refuse(what, "not a JSON object");
  }
  const fields = value as Record<string, unknown>;
  for (const key of Object.keys(fields)) {
    if (!(names as readonly string[]).includes(key)) refuse(what, `unknown field ${key}`);
  }
  for (const key of names) {
    if (!(key in fields)) refuse(what, `missing field ${key}`);
  }
  return fields as Record<K, unknown>;
}

/** The fields `names` of the one JSON object `text` holds, of at most `maxBytes` bytes, read as
 *  `readNativeJson` reads it, with `v` at ENVOY_CONTEXT_CHANGE_VERSION. */
function readForm<K extends string>(
  what: string,
  text: string,
  maxBytes: number,
  names: readonly K[]
): Record<K, unknown> {
  if (utf8Bytes(text) > maxBytes) refuse(what, `an encoding longer than ${maxBytes} bytes`);
  let value: unknown;
  try {
    value = readNativeJson(text);
  } catch (error) {
    refuse(what, `not JSON: ${(error as Error).message}`);
  }
  const fields = objectOf(what, value, names);
  const version = (fields as Record<string, unknown>)[VERSION_FIELD];
  if (version !== ENVOY_CONTEXT_CHANGE_VERSION) {
    refuse(what, `unknown version ${JSON.stringify(version)}`);
  }
  return fields;
}

/** A whole number from `least` to JSON_SEQUENCE_MAX. */
function wholeField(what: string, key: string, value: unknown, least = 0): number {
  if (!isWholeNumber(value, JSON_SEQUENCE_MAX) || value < least) {
    refuse(what, `${key} is not a whole number from ${least} to ${JSON_SEQUENCE_MAX}`);
  }
  return value;
}

function changeField(what: string, value: unknown): string {
  if (typeof value !== "string" || !isRandomId(value)) {
    refuse(what, "change is not 32 lowercase hexadecimal characters");
  }
  return value;
}

function digestField(what: string, key: string, value: unknown): string {
  if (typeof value !== "string" || !isDigestHex(value)) {
    refuse(what, `${key} is not 64 lowercase hexadecimal characters`);
  }
  return value;
}

function wordField<T extends string>(
  what: string,
  key: string,
  value: unknown,
  words: readonly T[]
): T {
  if (!(words as readonly unknown[]).includes(value)) {
    refuse(what, `${key} ${JSON.stringify(value)} is none of ${words.join(", ")}`);
  }
  return value as T;
}

function timeField(what: string, key: string, value: unknown): string {
  if (
    typeof value !== "string" ||
    value === GO_ZERO_TIME ||
    parseCanonicalTime(value) === undefined
  ) {
    refuse(what, `${key} is not a canonical RFC 3339 time in UTC`);
  }
  return value;
}

/** A whole number as a JSON form writes it, refused past JSON_SEQUENCE_MAX. */
function jsonNumber(value: number): string {
  return wholeNumberText(value, JSON_SEQUENCE_MAX);
}

/** A string of a JSON form. The decoder each encoder runs refuses one that is not of its field's
 *  form, so no string here needs an escape. */
function jsonText(value: string): string {
  return JSON.stringify(value);
}

const COMMIT_ANSWER = "context commit answer";
const COMMIT_ANSWER_FIELDS = [
  "v",
  "change",
  "seq",
  "registration_seq",
  "registration_stream",
  "watermark",
] as const;
const WATERMARK_FIELDS = ["seq", "at"] as const;

/** Decodes a commit answer. A sequence of a landed record, `seq` and `registration_seq`, is at least
 *  1; the watermark's `seq`, a mailbox tail, may be 0. */
export function decodeEnvoyContextCommitAnswer(text: string): EnvoyContextCommitAnswer {
  const fields = readForm(
    COMMIT_ANSWER,
    text,
    ENVOY_CONTEXT_COMMIT_ANSWER_MAX_BYTES,
    COMMIT_ANSWER_FIELDS
  );
  const watermarkWhat = `${COMMIT_ANSWER} watermark`;
  const watermark = objectOf(watermarkWhat, fields.watermark, WATERMARK_FIELDS);
  return {
    change: changeField(COMMIT_ANSWER, fields.change),
    seq: wholeField(COMMIT_ANSWER, "seq", fields.seq, 1),
    registration_seq: wholeField(COMMIT_ANSWER, "registration_seq", fields.registration_seq, 1),
    registration_stream: digestField(
      COMMIT_ANSWER,
      "registration_stream",
      fields.registration_stream
    ),
    watermark: {
      seq: wholeField(watermarkWhat, "seq", watermark.seq),
      at: timeField(watermarkWhat, "at", watermark.at),
    },
  };
}

/** Writes a commit answer, the bytes `native.EncodeContextCommitAnswer` writes, refusing what
 *  decodeEnvoyContextCommitAnswer refuses. */
export function encodeEnvoyContextCommitAnswer(answer: EnvoyContextCommitAnswer): string {
  const text =
    `{"v":${ENVOY_CONTEXT_CHANGE_VERSION},"change":${jsonText(answer.change)},` +
    `"seq":${jsonNumber(answer.seq)},"registration_seq":${jsonNumber(answer.registration_seq)},` +
    `"registration_stream":${jsonText(answer.registration_stream)},` +
    `"watermark":{"seq":${jsonNumber(answer.watermark.seq)},"at":${jsonText(answer.watermark.at)}}}`;
  decodeEnvoyContextCommitAnswer(text);
  return text;
}

const PART_REQUEST = "context part request";

/** The byte that names `kind` on the wire. */
function partKindByte(kind: string): number {
  const at = (ENVOY_CONTEXT_PART_KINDS as readonly string[]).indexOf(kind);
  if (at < 0)
    refuse(
      PART_REQUEST,
      `item kind ${JSON.stringify(kind)} is none of ${ENVOY_CONTEXT_PART_KINDS.join(", ")}`
    );
  return at + 1;
}

/**
 * Writes a part request: the bytes `native.EncodeContextPartRequest` writes. It refuses a change id
 * that is not 32 lowercase hexadecimal characters, no item, an item of another kind, a part index
 * past JSON_SEQUENCE_MAX, a topic text whose part index is not 0, and a body past
 * ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES.
 */
export function encodeEnvoyContextPartRequest(request: EnvoyContextPartRequest): Uint8Array {
  if (!isRandomId(request.change))
    refuse(PART_REQUEST, "change is not 32 lowercase hexadecimal characters");
  if (request.items.length === 0) refuse(PART_REQUEST, "no item");
  let size = PART_REQUEST_HEAD_BYTES;
  for (const item of request.items) {
    partKindByte(item.kind);
    if (!isWholeNumber(item.index, JSON_SEQUENCE_MAX)) {
      refuse(
        PART_REQUEST,
        `part index ${item.index} is not a whole number from 0 to ${JSON_SEQUENCE_MAX}`
      );
    }
    if (item.kind === "topic_text" && item.index !== 0) {
      refuse(PART_REQUEST, "a topic text's part index is not 0");
    }
    size += PART_ITEM_HEAD_BYTES + item.bytes.length;
    if (size > ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES) {
      refuse(PART_REQUEST, `a body longer than ${ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES} bytes`);
    }
  }
  const body = new Uint8Array(size);
  const view = new DataView(body.buffer);
  body[0] = ENVOY_CONTEXT_CHANGE_VERSION;
  for (let i = 0; i < RANDOM_ID_HEX_LENGTH; i++) body[1 + i] = request.change.charCodeAt(i);
  let at = PART_REQUEST_HEAD_BYTES;
  for (const item of request.items) {
    body[at] = partKindByte(item.kind);
    view.setBigUint64(at + 1, BigInt(item.index));
    view.setBigUint64(at + 9, BigInt(item.bytes.length));
    body.set(item.bytes, at + PART_ITEM_HEAD_BYTES);
    at += PART_ITEM_HEAD_BYTES + item.bytes.length;
  }
  return body;
}

/**
 * Decodes a part request body. It refuses a body past ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES, a
 * version other than ENVOY_CONTEXT_CHANGE_VERSION, a change id that is not 32 lowercase
 * hexadecimal characters, no item, an item cut short before or within its bytes, an unknown kind's
 * byte, a part index past JSON_SEQUENCE_MAX and a topic text whose part index is not 0. It reads
 * no item's bytes, which may be any bytes: each decoded item's bytes are a view of `body`.
 */
export function decodeEnvoyContextPartRequest(body: Uint8Array): EnvoyContextPartRequest {
  if (body.length > ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES) {
    refuse(PART_REQUEST, `a body longer than ${ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES} bytes`);
  }
  if (body.length < PART_REQUEST_HEAD_BYTES) {
    refuse(PART_REQUEST, "a body shorter than its version and change id");
  }
  if (body[0] !== ENVOY_CONTEXT_CHANGE_VERSION) refuse(PART_REQUEST, `unknown version ${body[0]}`);
  const change = String.fromCharCode(...body.subarray(1, PART_REQUEST_HEAD_BYTES));
  if (!isRandomId(change))
    refuse(PART_REQUEST, "change is not 32 lowercase hexadecimal characters");
  const view = new DataView(body.buffer, body.byteOffset, body.byteLength);
  const items: EnvoyContextPartItem[] = [];
  let at = PART_REQUEST_HEAD_BYTES;
  while (at < body.length) {
    if (body.length - at < PART_ITEM_HEAD_BYTES) {
      refuse(PART_REQUEST, "an item cut short before its bytes");
    }
    const kindByte = body[at] as number;
    const kind = ENVOY_CONTEXT_PART_KINDS[kindByte - 1];
    if (kind === undefined) refuse(PART_REQUEST, `unknown item kind ${kindByte}`);
    const index = view.getBigUint64(at + 1);
    if (index > BigInt(JSON_SEQUENCE_MAX)) {
      refuse(PART_REQUEST, `part index ${index} is past ${JSON_SEQUENCE_MAX}`);
    }
    if (kind === "topic_text" && index !== 0n) {
      refuse(PART_REQUEST, "a topic text's part index is not 0");
    }
    const start = at + PART_ITEM_HEAD_BYTES;
    const length = view.getBigUint64(at + 9);
    if (length > BigInt(body.length - start))
      refuse(PART_REQUEST, "an item cut short in its bytes");
    const end = start + Number(length);
    items.push({ kind, index: Number(index), bytes: body.subarray(start, end) });
    at = end;
  }
  if (items.length === 0) refuse(PART_REQUEST, "no item");
  return { change, items };
}

const MANIFEST = "context manifest";
const MANIFEST_FIELDS = ["v", "change", "kind", "topics", "parts"] as const;
const MANIFEST_TOPIC_FIELDS = ["t", "f"] as const;

/** Decodes a manifest. It refuses a kind outside ENVOY_CONTEXT_CHANGE_KINDS, more than
 *  ENVOY_CONTEXT_MANIFEST_MAX_TOPICS topics, a topic that is not a digest and a boolean, and a
 *  topic named twice. */
export function decodeEnvoyContextManifest(text: string): EnvoyContextManifest {
  const fields = readForm(MANIFEST, text, ENVOY_CONTEXT_MANIFEST_MAX_BYTES, MANIFEST_FIELDS);
  if (!Array.isArray(fields.topics)) refuse(MANIFEST, "topics is not a list");
  if (fields.topics.length > ENVOY_CONTEXT_MANIFEST_MAX_TOPICS) {
    refuse(MANIFEST, `more than ${ENVOY_CONTEXT_MANIFEST_MAX_TOPICS} topics`);
  }
  const seen = new Set<string>();
  const topics = fields.topics.map((value: unknown, at: number): EnvoyContextManifestTopic => {
    const topicWhat = `${MANIFEST} topic ${at}`;
    const topic = objectOf(topicWhat, value, MANIFEST_TOPIC_FIELDS);
    const t = digestField(topicWhat, "t", topic.t);
    if (typeof topic.f !== "boolean") refuse(topicWhat, "f is not true or false");
    if (seen.has(t)) refuse(topicWhat, `topic ${t} is named twice`);
    seen.add(t);
    return { t, f: topic.f };
  });
  return {
    change: changeField(MANIFEST, fields.change),
    kind: wordField(MANIFEST, "kind", fields.kind, ENVOY_CONTEXT_CHANGE_KINDS),
    topics,
    parts: wholeField(MANIFEST, "parts", fields.parts),
  };
}

/** Writes a manifest, the bytes `native.EncodeContextManifest` writes, refusing what
 *  decodeEnvoyContextManifest refuses. */
export function encodeEnvoyContextManifest(manifest: EnvoyContextManifest): string {
  if (manifest.topics.length > ENVOY_CONTEXT_MANIFEST_MAX_TOPICS) {
    refuse(MANIFEST, `more than ${ENVOY_CONTEXT_MANIFEST_MAX_TOPICS} topics`);
  }
  const topics = manifest.topics
    .map((topic) => `{"t":${jsonText(topic.t)},"f":${JSON.stringify(topic.f)}}`)
    .join(",");
  const text =
    `{"v":${ENVOY_CONTEXT_CHANGE_VERSION},"change":${jsonText(manifest.change)},` +
    `"kind":${jsonText(manifest.kind)},"topics":[${topics}],"parts":${jsonNumber(manifest.parts)}}`;
  decodeEnvoyContextManifest(text);
  return text;
}

const PART_ANSWER = "context part answer";
const PART_ANSWER_FIELDS = ["v", "change", "stored"] as const;

export function decodeEnvoyContextPartAnswer(text: string): EnvoyContextPartAnswer {
  const fields = readForm(
    PART_ANSWER,
    text,
    ENVOY_CONTEXT_PART_ANSWER_MAX_BYTES,
    PART_ANSWER_FIELDS
  );
  return {
    change: changeField(PART_ANSWER, fields.change),
    stored: wholeField(PART_ANSWER, "stored", fields.stored),
  };
}

/** Writes a part answer, the bytes `native.EncodeContextPartAnswer` writes, refusing what
 *  decodeEnvoyContextPartAnswer refuses. */
export function encodeEnvoyContextPartAnswer(answer: EnvoyContextPartAnswer): string {
  const text = `{"v":${ENVOY_CONTEXT_CHANGE_VERSION},"change":${jsonText(answer.change)},"stored":${jsonNumber(answer.stored)}}`;
  decodeEnvoyContextPartAnswer(text);
  return text;
}

const REFUSAL = "context refusal answer";
const REFUSAL_FIELDS = ["v", "change", "refused", "retry_after_ms"] as const;

/** Decodes a refusal answer. It refuses a word outside ENVOY_CONTEXT_REFUSALS. */
export function decodeEnvoyContextRefusal(text: string): EnvoyContextRefusal {
  const fields = readForm(REFUSAL, text, ENVOY_CONTEXT_REFUSAL_MAX_BYTES, REFUSAL_FIELDS);
  return {
    change: changeField(REFUSAL, fields.change),
    refused: wordField(REFUSAL, "refused", fields.refused, ENVOY_CONTEXT_REFUSALS),
    retry_after_ms: wholeField(REFUSAL, "retry_after_ms", fields.retry_after_ms),
  };
}

/** Writes a refusal answer, the bytes `native.EncodeContextRefusal` writes, refusing what
 *  decodeEnvoyContextRefusal refuses. */
export function encodeEnvoyContextRefusal(refusal: EnvoyContextRefusal): string {
  const text =
    `{"v":${ENVOY_CONTEXT_CHANGE_VERSION},"change":${jsonText(refusal.change)},` +
    `"refused":${jsonText(refusal.refused)},"retry_after_ms":${jsonNumber(refusal.retry_after_ms)}}`;
  decodeEnvoyContextRefusal(text);
  return text;
}
