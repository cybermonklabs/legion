import { GAP_CHALLENGE_RECORD_KEY_TAG, textDigest } from "./envoy-native-digest";
import { isStreamId, JSON_SEQUENCE_MAX, parseCanonicalTime } from "./envoy-native-frames";
import { bodyText, RecordReader } from "./envoy-native-record-reader";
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
  wholeNumberText,
} from "./envoy-native-text";

/**
 * The keys of a session context's records in the `envoy_context_records` bucket, and of the
 * session's slot and read fence there, the topic digest that names a topic's text, the history
 * digest a challenge's binding names, and the codecs of the session's context operation: the
 * commit answer with its watermark, the challenge answer with its binding and the binding's
 * retirement pair, and the part request, the manifest, the part answer and the refusal answer of a
 * change in parts, with the record key of a challenge's report (`gapChallengeRecordKey`).
 * The values these keys hold, and their maxima, are the catch-up service's contracts, and none is
 * read here: the part request carries a topic's text and a staged authority part as opaque bytes,
 * and the manifest names topics by digest and authority parts by count. The head subject, the sync
 * subject and the retirement-request subject are in envoy-native-subjects.ts (`contextSubject`,
 * ENVOY_CONTEXT_SYNC_SUBJECT, `retirementRequestSubject`). The Go twins are in
 * packages/envoy/listenerwire/native (context_records.go), and
 * fixtures/envoy-native/context-records.json holds both languages to the same keys and bytes.
 * Every constant here is written into Go by `scripts/gen-go-envoy-native-frames.ts`.
 *
 * The commit answer, the challenge answer and its binding, the manifest, the part answer and the
 * refusal answer are JSON in the rules of the context records: one object with no white space and
 * its fields in the order each encoder writes them, `v` first; digests as 64 lowercase hexadecimal
 * characters and the change id, 128 random bits, as 32; every number a whole number in decimal; and
 * a time as its canonical RFC 3339 text in UTC with up to nine fractional digits
 * (`parseCanonicalTime`), but a binding's `at` and a challenge answer's `generation_seen`, which
 * have exactly nine. Each decoder takes a form's bytes or its text and reads it with `RecordReader`
 * (`envoy-native-record-reader.ts`), refusing a body that is not UTF-8, text that `readNativeJson`
 * refuses, a `v` other than ENVOY_CONTEXT_CHANGE_VERSION, a missing or unknown field, a value of
 * another form and an encoding past its maximum, and each encoder refuses what its decoder refuses,
 * so no writer sends a form a reader cannot read. A decoder takes an object's fields in any order,
 * and an encoder writes them in its own, so a form's decoded value encodes to one text.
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

/** The first token of a context's head key, `h.<sid>.<ctx>`, and of the sync key, `h.sync`. A
 *  session's slot and read-fence keys start with a token of their own, and every other key with a
 *  ckey, 64 hexadecimal characters, so none is either, and the head source's filters (`h.*.*` and
 *  `h.sync`) take no other key. */
export const ENVOY_CONTEXT_HEAD_KEY_TOKEN = "h" as const;
/** The sync key, which a reader writes to learn that the source has stored every head written
 *  before it. */
export const ENVOY_CONTEXT_SYNC_KEY =
  `${ENVOY_CONTEXT_HEAD_KEY_TOKEN}.${ENVOY_CONTEXT_SYNC_TOKEN}` as const;
/** The subject of the sync key in the `envoy_context_records` bucket. */
export const ENVOY_CONTEXT_SYNC_KEY_SUBJECT =
  `$KV.${ENVOY_CONTEXT_RECORDS_BUCKET}.${ENVOY_CONTEXT_SYNC_KEY}` as const;
/** The first token of a session's slot key, `s.<sid>`, which holds its slot record, and of its
 *  read-fence key, `r.<sid>`, which a catch-up reader writes to prove a head of the session
 *  current before it answers: the stored read after it reads its page, and a reader that would
 *  answer unknown from a head. Each names the session id in full and is shorter than the
 *  session's head key, so neither changes the native session-id bound. */
export const ENVOY_CONTEXT_SLOT_KEY_TOKEN = "s" as const;
export const ENVOY_CONTEXT_READ_FENCE_KEY_TOKEN = "r" as const;
/** The token after a context's ckey that names what its key holds: one topic's text
 *  (`<ckey>.topic.<topic>`), one part of the context's authority (`<ckey>.authority.<n>`) or one
 *  staged part of a change's authority (`<ckey>.staged.<change>.<n>`). */
export const ENVOY_CONTEXT_TOPIC_KEY_TOKEN = "topic" as const;
export const ENVOY_CONTEXT_AUTHORITY_KEY_TOKEN = "authority" as const;
export const ENVOY_CONTEXT_STAGED_KEY_TOKEN = "staged" as const;
/** The domain tags of `envoyContextCkey`, `envoyTopicDigest` and `envoyContextHistory`, each a
 *  `textDigest`. */
export const ENVOY_CONTEXT_KEY_TAG = "envoy-context-key-v1" as const;
export const ENVOY_TOPIC_DIGEST_TAG = "envoy-topic-v1" as const;
export const ENVOY_CONTEXT_HISTORY_TAG = "envoy-context-history-v1" as const;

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

/** Why a challenge answer withholds a change, the `reason` of its binding: the context's head in
 *  force is a retirement, or its state can never be resolved. */
export const ENVOY_CONTEXT_CHALLENGE_REASONS = ["retired", "unknown"] as const;
export type EnvoyContextChallengeReason = (typeof ENVOY_CONTEXT_CHALLENGE_REASONS)[number];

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
 * - a binding, 517 bytes, of which this form takes at most 509:
 *   `{"context":…,"generation":…,"revision":…,"state":…,"history":…,"reason":"retired","retirement":{"seq":…,"stream":…},"at":…}`
 *   with three digests, two stream identities of 64 characters and a 30-character time;
 * - a challenge answer, 632 bytes, of which this form takes at most 624:
 *   `{"v":1,"change":…,"challenge":…,"generation_seen":…}` with the largest binding and a
 *   30-character time;
 * - a part request, 524,288 bytes, the body limit of every request of a change;
 * - a manifest, 43,144 bytes with ENVOY_CONTEXT_MANIFEST_MAX_TOPICS topics, 2 above the 43,142 of
 *   `{"v":1,"change":…,"kind":"registration","topics":[…],"parts":…,"acknowledges":…}`, each topic
 *   `{"t":…,"f":false}` of 82 bytes and a comma between two, and the largest binding;
 * - a part answer, 81 bytes: `{"v":1,"change":…,"stored":…}`;
 * - a refusal answer, 120 bytes: `{"v":1,"change":…,"refused":"authority_mismatch","retry_after_ms":…}`.
 */
export const ENVOY_CONTEXT_COMMIT_ANSWER_MAX_BYTES = 293;
export const ENVOY_CONTEXT_BINDING_MAX_BYTES = 517;
export const ENVOY_CONTEXT_CHALLENGE_MAX_BYTES = 632;
export const ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES = 524_288;
export const ENVOY_CONTEXT_MANIFEST_MAX_BYTES = 43_144;
export const ENVOY_CONTEXT_PART_ANSWER_MAX_BYTES = 81;
export const ENVOY_CONTEXT_REFUSAL_MAX_BYTES = 120;
/** The most topics a context follows: its topic limit, written into Go as a committed transfer's
 *  (ENVOY_TRANSFER_MAX_TOPICS). */
export const ENVOY_CONTEXT_MAX_TOPICS = 256;
/** The most topics a manifest names: twice a context's topic limit, the most a registration
 *  touches (the topics it accepts and the topics followed before that it leaves out). */
export const ENVOY_CONTEXT_MANIFEST_MAX_TOPICS = 2 * ENVOY_CONTEXT_MAX_TOPICS;

/** A part request's version byte and change id, before its first item. */
const PART_REQUEST_HEAD_BYTES = 1 + RANDOM_ID_HEX_LENGTH;
/** An item's kind byte, part index and length, before its bytes. */
const PART_ITEM_HEAD_BYTES = 1 + 8 + 8;

/** The watermark a commit answer names: the tail of the context's mailbox that the catch-up service
 *  captured, and the time it read just before. */
export interface EnvoyContextWatermark {
  readonly seq: number;
  readonly at: string;
}

/**
 * The answer to a committed change: the change; `seq`, which is its cut, the sequence of the
 * change's own record in ENVOY_NOTIFICATIONS, or for a registration its resolved pair's sequence;
 * that resolved pair, the pair `ResolveRegistration` returns for the registration in force, as
 * `registration_seq` and `registration_stream`; and the registration's watermark. `seq` and
 * `registration_seq` are each at least 1.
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
 *  authority parts, and for a registration sent again after a challenge's report, the binding as
 *  the challenge carried it (`acknowledges`). */
export interface EnvoyContextManifest {
  readonly change: string;
  readonly kind: EnvoyContextChangeKind;
  readonly topics: readonly EnvoyContextManifestTopic[];
  readonly parts: number;
  readonly acknowledges?: EnvoyContextBinding;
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

/** A retirement record's position in ENVOY_NOTIFICATIONS, which a `retired` binding names. */
export interface EnvoyContextRetirementPair {
  readonly seq: number;
  readonly stream: string;
}

/**
 * What a challenge binds: the context by its `<ckey>` (`envoyContextCkey`), the identity of the
 * bucket's stream at the read (`generation`), the head key's revision, the delete marker's or 0,
 * the SHA-256 of the head value's bytes as read, or of the empty string for no value (`state`),
 * the history of ENVOY_NOTIFICATIONS the read resolved against (`envoyContextHistory`), the reason,
 * for `retired` the retirement record's pair, and the service's clock at the read (`at`). Each time
 * is RFC 3339 in UTC with exactly nine fraction digits, 30 characters.
 */
export interface EnvoyContextBinding {
  readonly context: string;
  readonly generation: string;
  readonly revision: number;
  readonly state: string;
  readonly history: string;
  readonly reason: EnvoyContextChallengeReason;
  readonly retirement?: EnvoyContextRetirementPair;
  readonly at: string;
}

/** A withheld change: the change, the binding of the state the library's host reports before it
 *  registers again, and the stored time of the bucket generation's key, absent while the key does
 *  not exist yet (`generation_seen`), in the binding's time form. */
export interface EnvoyContextChallenge {
  readonly change: string;
  readonly challenge: EnvoyContextBinding;
  readonly generation_seen?: string;
}

/** A restore that ENVOY_NOTIFICATIONS's recovery chain records: the identity the restore created
 *  and the last sequence it recovered. */
export interface EnvoyContextHistoryRestore {
  readonly stream_id: string;
  readonly restored_through: number;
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

/** A session's slot key, `s.<sid>`. */
export function envoyContextSlotKey(sid: string): string {
  return `${ENVOY_CONTEXT_SLOT_KEY_TOKEN}.${sessionId(sid)}`;
}

/** A session's read-fence key, `r.<sid>`. */
export function envoyContextReadFenceKey(sid: string): string {
  return `${ENVOY_CONTEXT_READ_FENCE_KEY_TOKEN}.${sessionId(sid)}`;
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

/** The subject of a session's slot key, `$KV.envoy_context_records.s.<sid>`. The Go twin is
 *  `native.ContextSlotKeySubject`. */
export function contextSlotKeySubject(sid: string): string {
  return keySubject(envoyContextSlotKey(sid));
}

/** The subject of a session's read-fence key, `$KV.envoy_context_records.r.<sid>`. The Go twin is
 *  `native.ContextReadFenceKeySubject`. */
export function contextReadFenceKeySubject(sid: string): string {
  return keySubject(envoyContextReadFenceKey(sid));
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

/** A change id: 128 random bits. */
const CHANGE_ID = "32 lowercase hexadecimal characters";
/** A digest: a SHA-256. */
const DIGEST = "64 lowercase hexadecimal characters";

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
const WATERMARK = "context watermark";
const WATERMARK_FIELDS = ["seq", "at"] as const;

/** Decodes a watermark on its own: `seq`, a mailbox tail, a whole number from 0 to
 *  JSON_SEQUENCE_MAX, and `at`, a time's canonical text other than Go's zero time. The form that
 *  holds it bounds its encoding. */
export function decodeEnvoyContextWatermark(body: string | Uint8Array): EnvoyContextWatermark {
  const reader = RecordReader.parse(WATERMARK, body).keys(WATERMARK_FIELDS);
  return { seq: reader.integer("seq"), at: reader.time("at") };
}

/** Writes a watermark on its own, the text a commit answer holds and
 *  `native.EncodeContextWatermark` writes, refusing what decodeEnvoyContextWatermark refuses. */
export function encodeEnvoyContextWatermark(watermark: EnvoyContextWatermark): string {
  const text = `{"seq":${jsonNumber(watermark.seq)},"at":${jsonText(watermark.at)}}`;
  decodeEnvoyContextWatermark(text);
  return text;
}

/** The piece the member `name` of the record `text` holds, which `decode` reads from the member's
 *  own text, so the piece keeps every refusal it has on its own: the last member of that name, as
 *  the reader keeps it. */
function nestedPiece<Piece>(
  reader: RecordReader,
  text: string,
  name: string,
  decode: (body: string) => Piece
): Piece {
  const value =
    jsonMembers(text)
      .filter((member) => member.name === name)
      .at(-1)?.value ?? "";
  try {
    return decode(value);
  } catch (error) {
    reader.fail(`${name}: ${(error as Error).message}`);
  }
}

/** Decodes a commit answer. Its `seq` and `registration_seq`, each a sequence of a record in
 *  ENVOY_NOTIFICATIONS, are at least 1; the watermark's `seq`, a mailbox tail, may be 0. */
export function decodeEnvoyContextCommitAnswer(
  body: string | Uint8Array
): EnvoyContextCommitAnswer {
  const reader = RecordReader.parse(
    COMMIT_ANSWER,
    body,
    ENVOY_CONTEXT_COMMIT_ANSWER_MAX_BYTES
  ).keys(COMMIT_ANSWER_FIELDS);
  reader.version(ENVOY_CONTEXT_CHANGE_VERSION);
  const answer = {
    change: reader.matching("change", isRandomId, CHANGE_ID),
    seq: reader.integer("seq", JSON_SEQUENCE_MAX, 1),
    registration_seq: reader.integer("registration_seq", JSON_SEQUENCE_MAX, 1),
    registration_stream: reader.matching("registration_stream", isDigestHex, DIGEST),
  };
  const text = bodyText(COMMIT_ANSWER, body);
  return {
    ...answer,
    watermark: nestedPiece(reader, text, "watermark", decodeEnvoyContextWatermark),
  };
}

/** Writes a commit answer, the bytes `native.EncodeContextCommitAnswer` writes, refusing what
 *  decodeEnvoyContextCommitAnswer refuses. */
export function encodeEnvoyContextCommitAnswer(answer: EnvoyContextCommitAnswer): string {
  const text =
    `{"v":${ENVOY_CONTEXT_CHANGE_VERSION},"change":${jsonText(answer.change)},` +
    `"seq":${jsonNumber(answer.seq)},"registration_seq":${jsonNumber(answer.registration_seq)},` +
    `"registration_stream":${jsonText(answer.registration_stream)},` +
    `"watermark":${encodeEnvoyContextWatermark(answer.watermark)}}`;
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
 *  ENVOY_CONTEXT_MANIFEST_MAX_TOPICS topics, a topic that is not a digest and a boolean, a topic
 *  named twice, `acknowledges` named twice, on a manifest of any kind but a registration, or
 *  holding a binding decodeEnvoyContextBinding refuses, which reads it from its own text. */
export function decodeEnvoyContextManifest(body: string | Uint8Array): EnvoyContextManifest {
  const reader = RecordReader.parse(MANIFEST, body, ENVOY_CONTEXT_MANIFEST_MAX_BYTES).keys(
    MANIFEST_FIELDS,
    ["acknowledges"]
  );
  reader.version(ENVOY_CONTEXT_CHANGE_VERSION);
  const values = reader.array("topics");
  if (values.length > ENVOY_CONTEXT_MANIFEST_MAX_TOPICS) {
    reader.fail(`more than ${ENVOY_CONTEXT_MANIFEST_MAX_TOPICS} topics`);
  }
  const seen = new Set<string>();
  const topics = values.map((value, at): EnvoyContextManifestTopic => {
    const topic = RecordReader.of(`${MANIFEST} topic ${at}`, value).keys(MANIFEST_TOPIC_FIELDS);
    const t = topic.matching("t", isDigestHex, DIGEST);
    const f = topic.boolean("f");
    if (seen.has(t)) topic.fail(`topic ${t} is named twice`);
    seen.add(t);
    return { t, f };
  });
  const change = reader.matching("change", isRandomId, CHANGE_ID);
  const kind = reader.oneOf("kind", ENVOY_CONTEXT_CHANGE_KINDS);
  const parts = reader.integer("parts");
  if (!reader.has("acknowledges")) return { change, kind, topics, parts };
  const text = bodyText(MANIFEST, body);
  if (jsonMembers(text).filter(({ name }) => name === "acknowledges").length > 1) {
    reader.fail("repeated member acknowledges");
  }
  if (kind !== "registration") {
    reader.fail(`acknowledges is on a manifest of kind ${kind}, not registration`);
  }
  return { change, kind, topics, parts, acknowledges: nestedBinding(reader, text, "acknowledges") };
}

/** Writes a manifest, the bytes `native.EncodeContextManifest` writes, `acknowledges` last where
 *  it names one, refusing what decodeEnvoyContextManifest refuses. */
export function encodeEnvoyContextManifest(manifest: EnvoyContextManifest): string {
  if (manifest.topics.length > ENVOY_CONTEXT_MANIFEST_MAX_TOPICS) {
    refuse(MANIFEST, `more than ${ENVOY_CONTEXT_MANIFEST_MAX_TOPICS} topics`);
  }
  const topics = manifest.topics
    .map((topic) => `{"t":${jsonText(topic.t)},"f":${JSON.stringify(topic.f)}}`)
    .join(",");
  const acknowledges =
    manifest.acknowledges === undefined
      ? ""
      : `,"acknowledges":${bindingText(manifest.acknowledges)}`;
  const text =
    `{"v":${ENVOY_CONTEXT_CHANGE_VERSION},"change":${jsonText(manifest.change)},` +
    `"kind":${jsonText(manifest.kind)},"topics":[${topics}],"parts":${jsonNumber(manifest.parts)}` +
    `${acknowledges}}`;
  decodeEnvoyContextManifest(text);
  return text;
}

const PART_ANSWER = "context part answer";
const PART_ANSWER_FIELDS = ["v", "change", "stored"] as const;

export function decodeEnvoyContextPartAnswer(body: string | Uint8Array): EnvoyContextPartAnswer {
  const reader = RecordReader.parse(PART_ANSWER, body, ENVOY_CONTEXT_PART_ANSWER_MAX_BYTES).keys(
    PART_ANSWER_FIELDS
  );
  reader.version(ENVOY_CONTEXT_CHANGE_VERSION);
  return {
    change: reader.matching("change", isRandomId, CHANGE_ID),
    stored: reader.integer("stored"),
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
export function decodeEnvoyContextRefusal(body: string | Uint8Array): EnvoyContextRefusal {
  const reader = RecordReader.parse(REFUSAL, body, ENVOY_CONTEXT_REFUSAL_MAX_BYTES).keys(
    REFUSAL_FIELDS
  );
  reader.version(ENVOY_CONTEXT_CHANGE_VERSION);
  return {
    change: reader.matching("change", isRandomId, CHANGE_ID),
    refused: reader.oneOf("refused", ENVOY_CONTEXT_REFUSALS),
    retry_after_ms: reader.integer("retry_after_ms"),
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

/** A stream identity a history names, refused when it is none (`isStreamId`). */
function historyStream(streamId: string): string {
  if (!isStreamId(streamId)) throw new Error(`not a stream identity: ${JSON.stringify(streamId)}`);
  return streamId;
}

/**
 * The history a binding names: `textDigest` of ENVOY_CONTEXT_HISTORY_TAG over ENVOY_NOTIFICATIONS's
 * current stream identity, then each recorded restore's identity and `restored_through` as decimal
 * text with no leading zero, in chain order, framed as the ckey is. So a binding read against one
 * recovery chain names another history than one read against a longer or another chain. It refuses
 * an identity that is no stream identity and a `restored_through` that is no whole number from 0
 * to JSON_SEQUENCE_MAX. The Go twin is `native.ContextHistory`.
 */
export function envoyContextHistory(
  currentStreamId: string,
  restores: readonly EnvoyContextHistoryRestore[]
): string {
  const texts = [historyStream(currentStreamId)];
  for (const restore of restores) {
    texts.push(
      historyStream(restore.stream_id),
      wholeNumberText(restore.restored_through, JSON_SEQUENCE_MAX)
    );
  }
  return textDigest(ENVOY_CONTEXT_HISTORY_TAG, texts);
}

/** A binding's time: RFC 3339 in UTC with exactly nine fraction digits, 30 characters. */
const BINDING_TIME = /^([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})\.([0-9]{9})Z$/;
const BINDING_TIME_FORM = "an RFC 3339 time in UTC with nine fraction digits";

/** Whether `value` is a binding's time (BINDING_TIME) of a real date of the years 0000 to 9999,
 *  other than Go's zero time, as `parseCanonicalTime` reads the same time with its fraction's
 *  trailing zeros dropped. */
function isBindingTime(value: string): boolean {
  const match = BINDING_TIME.exec(value);
  if (match === null) return false;
  const fraction = (match[2] as string).replace(/0+$/, "");
  const canonical = `${match[1]}${fraction === "" ? "" : `.${fraction}`}Z`;
  return canonical !== "0001-01-01T00:00:00Z" && parseCanonicalTime(canonical) !== undefined;
}

const BINDING = "context binding";
const BINDING_FIELDS = [
  "context",
  "generation",
  "revision",
  "state",
  "history",
  "reason",
  "at",
] as const;
const RETIREMENT = "context retirement pair";
const RETIREMENT_FIELDS = ["seq", "stream"] as const;

/** Decodes a retirement pair on its own: `seq`, a whole number from 0 to JSON_SEQUENCE_MAX, and
 *  `stream`, a stream identity (`isStreamId`). The form that holds it bounds its encoding. */
export function decodeEnvoyContextRetirementPair(
  body: string | Uint8Array
): EnvoyContextRetirementPair {
  const reader = RecordReader.parse(RETIREMENT, body).keys(RETIREMENT_FIELDS);
  return { seq: reader.integer("seq"), stream: reader.streamIdentity("stream") };
}

/** Writes a retirement pair on its own, the text a `retired` binding holds and
 *  `native.EncodeContextRetirementPair` writes, refusing what decodeEnvoyContextRetirementPair
 *  refuses. */
export function encodeEnvoyContextRetirementPair(pair: EnvoyContextRetirementPair): string {
  const text = `{"seq":${jsonNumber(pair.seq)},"stream":${jsonText(pair.stream)}}`;
  decodeEnvoyContextRetirementPair(text);
  return text;
}

/** The binding `reader` holds, read from `text`, its fields read in the encoder's order. A
 *  `retired` binding names its retirement's pair and an `unknown` one names none. */
function readBinding(reader: RecordReader, text: string): EnvoyContextBinding {
  reader.keys(BINDING_FIELDS, ["retirement"]);
  const context = reader.matching("context", isDigestHex, DIGEST);
  const generation = reader.streamIdentity("generation");
  const revision = reader.integer("revision");
  const state = reader.matching("state", isDigestHex, DIGEST);
  const history = reader.matching("history", isDigestHex, DIGEST);
  const reason = reader.oneOf("reason", ENVOY_CONTEXT_CHALLENGE_REASONS);
  let retirement: EnvoyContextRetirementPair | undefined;
  if (reason === "retired") {
    if (!reader.has("retirement")) reader.fail("a retired binding names no retirement");
    retirement = nestedPiece(reader, text, "retirement", decodeEnvoyContextRetirementPair);
  } else if (reader.has("retirement")) {
    reader.fail("an unknown binding names a retirement");
  }
  const at = reader.matching("at", isBindingTime, BINDING_TIME_FORM);
  return {
    context,
    generation,
    revision,
    state,
    history,
    reason,
    ...(retirement === undefined ? {} : { retirement }),
    at,
  };
}

/** The text of `binding` in its field order, which its decoder checks. */
function bindingText(binding: EnvoyContextBinding): string {
  const retirement =
    binding.retirement === undefined
      ? ""
      : `,"retirement":${encodeEnvoyContextRetirementPair(binding.retirement)}`;
  return (
    `{"context":${jsonText(binding.context)},"generation":${jsonText(binding.generation)},` +
    `"revision":${jsonNumber(binding.revision)},"state":${jsonText(binding.state)},` +
    `"history":${jsonText(binding.history)},"reason":${jsonText(binding.reason)}${retirement},` +
    `"at":${jsonText(binding.at)}}`
  );
}

/** The index of the first character at or after `at` that is no JSON white space. */
function skipJsonSpace(text: string, at: number): number {
  let i = at;
  while (i < text.length && " \t\n\r".includes(text[i] as string)) i++;
  return i;
}

/** The index just past the JSON string that opens at `at`. */
function jsonStringEnd(text: string, at: number): number {
  let i = at + 1;
  while (text[i] !== '"') i += text[i] === "\\" ? 2 : 1;
  return i + 1;
}

/**
 * Scans the JSON value that starts at `at` in `text`, which `readNativeJson` took: the index just
 * past it, and the first member name, in the order of the text, that an object in it names a
 * second time, its escapes decoded as the reader decodes them. The Go twin is `scanJSONValue` in
 * context_records.go.
 */
function scanJsonValue(text: string, at: number): { end: number; repeated?: string } {
  const open = text[at];
  if (open === '"') return { end: jsonStringEnd(text, at) };
  if (open !== "{" && open !== "[") {
    let i = at;
    while (i < text.length && !",]} \t\n\r".includes(text[i] as string)) i++;
    return { end: i };
  }
  const close = open === "{" ? "}" : "]";
  const names = new Set<string>();
  let repeated: string | undefined;
  let i = skipJsonSpace(text, at + 1);
  if (text[i] === close) return { end: i + 1 };
  for (;;) {
    if (open === "{") {
      const nameEnd = jsonStringEnd(text, i);
      const name = JSON.parse(text.slice(i, nameEnd)) as string;
      if (names.has(name)) repeated ??= name;
      names.add(name);
      i = skipJsonSpace(text, skipJsonSpace(text, nameEnd) + 1);
    }
    const value = scanJsonValue(text, i);
    repeated ??= value.repeated;
    i = skipJsonSpace(text, value.end);
    if (text[i] === close) return { end: i + 1, ...(repeated === undefined ? {} : { repeated }) };
    i = skipJsonSpace(text, i + 1);
  }
}

/** Each member of the JSON object `text` holds, which `readNativeJson` took: its name and its
 *  value's text, in the order of the text. */
export function jsonMembers(text: string): { name: string; value: string }[] {
  const members: { name: string; value: string }[] = [];
  let i = skipJsonSpace(text, skipJsonSpace(text, 0) + 1);
  if (text[i] === "}") return members;
  for (;;) {
    const nameEnd = jsonStringEnd(text, i);
    const name = JSON.parse(text.slice(i, nameEnd)) as string;
    const start = skipJsonSpace(text, skipJsonSpace(text, nameEnd) + 1);
    const { end } = scanJsonValue(text, start);
    members.push({ name, value: text.slice(start, end) });
    i = skipJsonSpace(text, end);
    if (text[i] === "}") return members;
    i = skipJsonSpace(text, i + 1);
  }
}

/** Refuses the record `text` holds where an object in it, at any depth, names a member twice: the
 *  reader keeps the last of a repeated name, and a binding is read strictly. */
function refuseRepeatedMember(reader: RecordReader, text: string): void {
  const { repeated } = scanJsonValue(text, skipJsonSpace(text, 0));
  if (repeated !== undefined) reader.fail(`repeated member ${repeated}`);
}

/** The binding the member `name` of the record `text` holds, which decodeEnvoyContextBinding
 *  reads from the member's own text, so a nested binding keeps the binding's bound and every
 *  refusal of a binding on its own. */
function nestedBinding(reader: RecordReader, text: string, name: string): EnvoyContextBinding {
  const value = jsonMembers(text).find((member) => member.name === name)?.value ?? "";
  if (!value.startsWith("{")) reader.fail(`${name}: not a JSON object`);
  try {
    return decodeEnvoyContextBinding(value);
  } catch (error) {
    reader.fail(`${name}: ${(error as Error).message}`);
  }
}

/**
 * Decodes a binding on its own: what a challenge answer carries in `challenge` and a registration
 * names in `acknowledges`, each read from its own text. It refuses an encoding past
 * ENVOY_CONTEXT_BINDING_MAX_BYTES, a member named twice in any of its objects, a context that is no
 * ckey, a generation that is no stream identity, a revision past JSON_SEQUENCE_MAX, a state or
 * history that is no digest, a reason outside ENVOY_CONTEXT_CHALLENGE_REASONS, a `retired` binding
 * with no retirement or an `unknown` one with one, a retirement that is not `{"seq","stream"}` of a
 * whole number and a stream identity, and an `at` that is not 30 characters with nine fraction
 * digits. Its fields may come in any order. The Go twin is `native.DecodeContextBinding`.
 */
export function decodeEnvoyContextBinding(body: string | Uint8Array): EnvoyContextBinding {
  const reader = RecordReader.parse(BINDING, body, ENVOY_CONTEXT_BINDING_MAX_BYTES);
  const text = bodyText(BINDING, body);
  refuseRepeatedMember(reader, text);
  return readBinding(reader, text);
}

/** Writes a binding in its canonical text, the bytes `native.EncodeContextBinding` writes: its
 *  fields in BINDING_FIELDS' order with `retirement` before `at`, refusing what
 *  decodeEnvoyContextBinding refuses. */
export function encodeEnvoyContextBinding(binding: EnvoyContextBinding): string {
  const text = bindingText(binding);
  decodeEnvoyContextBinding(text);
  return text;
}

/**
 * The record key of a challenge's report: `textDigest` of GAP_CHALLENGE_RECORD_KEY_TAG over the
 * binding's canonical text (`encodeEnvoyContextBinding`), `at` included. A library decodes the
 * challenge strictly and keys its report by the decoded binding, never by the bytes as they
 * arrived, so one challenge gives one key in either language whatever order its fields came in.
 * The loss form is `gapLossRecordKey` (envoy-native-digest.ts). The Go twin is
 * `native.GapChallengeRecordKey`.
 */
export function gapChallengeRecordKey(binding: EnvoyContextBinding): string {
  return textDigest(GAP_CHALLENGE_RECORD_KEY_TAG, [encodeEnvoyContextBinding(binding)]);
}

const CHALLENGE = "context challenge answer";
const CHALLENGE_FIELDS = ["v", "change", "challenge"] as const;

/** Decodes a challenge answer. It refuses a member named twice in any of its objects, a binding
 *  decodeEnvoyContextBinding refuses, which reads it from its own text, and a `generation_seen`
 *  that is not a binding's time; a `generation_seen` may be absent. */
export function decodeEnvoyContextChallenge(body: string | Uint8Array): EnvoyContextChallenge {
  const reader = RecordReader.parse(CHALLENGE, body, ENVOY_CONTEXT_CHALLENGE_MAX_BYTES);
  const text = bodyText(CHALLENGE, body);
  refuseRepeatedMember(reader, text);
  reader.keys(CHALLENGE_FIELDS, ["generation_seen"]);
  reader.version(ENVOY_CONTEXT_CHANGE_VERSION);
  const change = reader.matching("change", isRandomId, CHANGE_ID);
  const challenge = nestedBinding(reader, text, "challenge");
  if (!reader.has("generation_seen")) return { change, challenge };
  const seen = reader.matching("generation_seen", isBindingTime, BINDING_TIME_FORM);
  return { change, challenge, generation_seen: seen };
}

/** Writes a challenge answer, the bytes `native.EncodeContextChallenge` writes, refusing what
 *  decodeEnvoyContextChallenge refuses. */
export function encodeEnvoyContextChallenge(answer: EnvoyContextChallenge): string {
  const seen =
    answer.generation_seen === undefined
      ? ""
      : `,"generation_seen":${jsonText(answer.generation_seen)}`;
  const text =
    `{"v":${ENVOY_CONTEXT_CHANGE_VERSION},"change":${jsonText(answer.change)},` +
    `"challenge":${bindingText(answer.challenge)}${seen}}`;
  decodeEnvoyContextChallenge(text);
  return text;
}
