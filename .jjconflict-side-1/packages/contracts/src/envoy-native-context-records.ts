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

export const ENVOY_CONTEXT_CHANGE_VERSION = 1;

export const ENVOY_CONTEXT_HEAD_KEY_TOKEN = "h" as const;
export const ENVOY_CONTEXT_SYNC_KEY =
  `${ENVOY_CONTEXT_HEAD_KEY_TOKEN}.${ENVOY_CONTEXT_SYNC_TOKEN}` as const;
export const ENVOY_CONTEXT_SYNC_KEY_SUBJECT =
  `$KV.${ENVOY_CONTEXT_RECORDS_BUCKET}.${ENVOY_CONTEXT_SYNC_KEY}` as const;
export const ENVOY_CONTEXT_SLOT_KEY_TOKEN = "s" as const;
export const ENVOY_CONTEXT_READ_FENCE_KEY_TOKEN = "r" as const;
export const ENVOY_CONTEXT_TOPIC_KEY_TOKEN = "topic" as const;
export const ENVOY_CONTEXT_AUTHORITY_KEY_TOKEN = "authority" as const;
export const ENVOY_CONTEXT_STAGED_KEY_TOKEN = "staged" as const;
export const ENVOY_CONTEXT_KEY_TAG = "envoy-context-key-v1" as const;
export const ENVOY_TOPIC_DIGEST_TAG = "envoy-topic-v1" as const;
export const ENVOY_CONTEXT_HISTORY_TAG = "envoy-context-history-v1" as const;

export const ENVOY_CONTEXT_CHANGE_KINDS = [
  "registration",
  "follow",
  "unfollow",
  "retirement",
] as const;
export type EnvoyContextChangeKind = (typeof ENVOY_CONTEXT_CHANGE_KINDS)[number];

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
  "registration_moved",
] as const;
export type EnvoyContextRefusalWord = (typeof ENVOY_CONTEXT_REFUSALS)[number];

export const ENVOY_CONTEXT_CHALLENGE_REASONS = ["retired", "unknown"] as const;
export type EnvoyContextChallengeReason = (typeof ENVOY_CONTEXT_CHALLENGE_REASONS)[number];

export const ENVOY_CONTEXT_PART_KINDS = ["topic_text", "staged_authority_part"] as const;
export type EnvoyContextPartKind = (typeof ENVOY_CONTEXT_PART_KINDS)[number];

export const ENVOY_CONTEXT_COMMIT_ANSWER_MAX_BYTES = 293;
export const ENVOY_CONTEXT_BINDING_MAX_BYTES = 517;
export const ENVOY_CONTEXT_CHALLENGE_MAX_BYTES = 632;
export const ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES = 524_288;
export const ENVOY_CONTEXT_MANIFEST_MAX_BYTES = 43_196;
export const ENVOY_CONTEXT_PART_ANSWER_MAX_BYTES = 81;
export const ENVOY_CONTEXT_REFUSAL_MAX_BYTES = 120;
export const ENVOY_CONTEXT_MAX_TOPICS = 256;
export const ENVOY_CONTEXT_MANIFEST_MAX_TOPICS = 2 * ENVOY_CONTEXT_MAX_TOPICS;

const PART_REQUEST_HEAD_BYTES = 1 + RANDOM_ID_HEX_LENGTH;
const PART_ITEM_HEAD_BYTES = 1 + 8 + 8;

export interface EnvoyContextWatermark {
  readonly seq: number;
  readonly at: string;
}

export interface EnvoyContextCommitAnswer {
  readonly change: string;
  readonly seq: number;
  readonly registration_seq: number;
  readonly registration_stream: string;
  readonly watermark: EnvoyContextWatermark;
}

export interface EnvoyContextPartItem {
  readonly kind: EnvoyContextPartKind;
  readonly index: number;
  readonly bytes: Uint8Array;
}

export interface EnvoyContextPartRequest {
  readonly change: string;
  readonly items: readonly EnvoyContextPartItem[];
}

export interface EnvoyContextManifestTopic {
  readonly t: string;
  readonly f: boolean;
}

export interface EnvoyContextManifest {
  readonly change: string;
  readonly kind: EnvoyContextChangeKind;
  readonly topics: readonly EnvoyContextManifestTopic[];
  readonly parts: number;
  readonly expects_change?: string;
  readonly acknowledges?: EnvoyContextBinding;
}

export interface EnvoyContextPartAnswer {
  readonly change: string;
  readonly stored: number;
}

export interface EnvoyContextRefusal {
  readonly change: string;
  readonly refused: EnvoyContextRefusalWord;
  readonly retry_after_ms: number;
}

export interface EnvoyContextRetirementPair {
  readonly seq: number;
  readonly stream: string;
}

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

export interface EnvoyContextChallenge {
  readonly change: string;
  readonly challenge: EnvoyContextBinding;
  readonly generation_seen?: string;
}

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

function partToken(part: number): string {
  if (!isWholeNumber(part, JSON_SEQUENCE_MAX)) {
    throw new RangeError(`${part} is not a part index from 0 to ${JSON_SEQUENCE_MAX}`);
  }
  return part.toString();
}

export function envoyTopicDigest(topic: string): string {
  return textDigest(ENVOY_TOPIC_DIGEST_TAG, [topic]);
}

export function envoyContextCkey(sid: string, ctx: string): string {
  return textDigest(ENVOY_CONTEXT_KEY_TAG, [sessionId(sid), contextId(ctx)]);
}

export function envoyContextHeadKey(sid: string, ctx: string): string {
  return `${ENVOY_CONTEXT_HEAD_KEY_TOKEN}.${sessionId(sid)}.${contextId(ctx)}`;
}

export function envoyContextSlotKey(sid: string): string {
  return `${ENVOY_CONTEXT_SLOT_KEY_TOKEN}.${sessionId(sid)}`;
}

export function envoyContextReadFenceKey(sid: string): string {
  return `${ENVOY_CONTEXT_READ_FENCE_KEY_TOKEN}.${sessionId(sid)}`;
}

export function envoyContextTopicKey(sid: string, ctx: string, topic: string): string {
  if (!isDigestHex(topic)) throw new Error(`not a topic digest: ${JSON.stringify(topic)}`);
  return `${envoyContextCkey(sid, ctx)}.${ENVOY_CONTEXT_TOPIC_KEY_TOKEN}.${topic}`;
}

export function envoyContextHoldKey(sid: string, ctx: string): string {
  return `${envoyContextCkey(sid, ctx)}.hold`;
}

export function envoyContextBudgetKey(sid: string, ctx: string): string {
  return `${envoyContextCkey(sid, ctx)}.budget`;
}
export function envoyContextAuthorityKey(sid: string, ctx: string, part: number): string {
  const n = partToken(part);
  return `${envoyContextCkey(sid, ctx)}.${ENVOY_CONTEXT_AUTHORITY_KEY_TOKEN}.${n}`;
}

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

export function contextHeadKeySubject(sid: string, ctx: string): string {
  return keySubject(envoyContextHeadKey(sid, ctx));
}

export function contextSlotKeySubject(sid: string): string {
  return keySubject(envoyContextSlotKey(sid));
}

export function contextReadFenceKeySubject(sid: string): string {
  return keySubject(envoyContextReadFenceKey(sid));
}

export function contextTopicKeySubject(sid: string, ctx: string, topic: string): string {
  return keySubject(envoyContextTopicKey(sid, ctx, topic));
}

export function contextHoldKeySubject(sid: string, ctx: string): string {
  return keySubject(envoyContextHoldKey(sid, ctx));
}

export function contextBudgetKeySubject(sid: string, ctx: string): string {
  return keySubject(envoyContextBudgetKey(sid, ctx));
}
export function contextAuthorityKeySubject(sid: string, ctx: string, part: number): string {
  return keySubject(envoyContextAuthorityKey(sid, ctx, part));
}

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

const CHANGE_ID = "32 lowercase hexadecimal characters";
const DIGEST = "64 lowercase hexadecimal characters";

function jsonNumber(value: number): string {
  return wholeNumberText(value, JSON_SEQUENCE_MAX);
}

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

export function decodeEnvoyContextWatermark(body: string | Uint8Array): EnvoyContextWatermark {
  const reader = RecordReader.parse(WATERMARK, body).keys(WATERMARK_FIELDS);
  return { seq: reader.integer("seq"), at: reader.time("at") };
}

export function encodeEnvoyContextWatermark(watermark: EnvoyContextWatermark): string {
  const text = `{"seq":${jsonNumber(watermark.seq)},"at":${jsonText(watermark.at)}}`;
  decodeEnvoyContextWatermark(text);
  return text;
}

// Decode the member's original text so nesting does not bypass its decoder's checks.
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

function partKindByte(kind: string): number {
  const at = (ENVOY_CONTEXT_PART_KINDS as readonly string[]).indexOf(kind);
  if (at < 0)
    refuse(
      PART_REQUEST,
      `item kind ${JSON.stringify(kind)} is none of ${ENVOY_CONTEXT_PART_KINDS.join(", ")}`
    );
  return at + 1;
}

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

export function decodeEnvoyContextManifest(body: string | Uint8Array): EnvoyContextManifest {
  const reader = RecordReader.parse(MANIFEST, body, ENVOY_CONTEXT_MANIFEST_MAX_BYTES).keys(
    MANIFEST_FIELDS,
    ["expects_change", "acknowledges"]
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
  const result: EnvoyContextManifest = { change, kind, topics, parts };
  const text = bodyText(MANIFEST, body);
  const fields = jsonMembers(text);
  for (const name of ["expects_change", "acknowledges"] as const) {
    if (!reader.has(name)) continue;
    if (fields.filter((field) => field.name === name).length > 1) {
      reader.fail(`repeated member ${name}`);
    }
    if (kind !== "registration") {
      reader.fail(`${name} is on a manifest of kind ${kind}, not registration`);
    }
  }
  const expects = reader.has("expects_change")
    ? {
        expects_change: reader.matching(
          "expects_change",
          (value) => value === "" || isRandomId(value),
          CHANGE_ID
        ),
      }
    : {};
  const acknowledged = reader.has("acknowledges")
    ? { acknowledges: nestedBinding(reader, text, "acknowledges") }
    : {};
  return { ...result, ...expects, ...acknowledged };
}

export function encodeEnvoyContextManifest(manifest: EnvoyContextManifest): string {
  if (manifest.topics.length > ENVOY_CONTEXT_MANIFEST_MAX_TOPICS) {
    refuse(MANIFEST, `more than ${ENVOY_CONTEXT_MANIFEST_MAX_TOPICS} topics`);
  }
  const topics = manifest.topics
    .map((topic) => `{"t":${jsonText(topic.t)},"f":${JSON.stringify(topic.f)}}`)
    .join(",");
  const expects =
    manifest.expects_change === undefined
      ? ""
      : `,"expects_change":${jsonText(manifest.expects_change)}`;
  const acknowledges =
    manifest.acknowledges === undefined
      ? ""
      : `,"acknowledges":${bindingText(manifest.acknowledges)}`;
  const text =
    `{"v":${ENVOY_CONTEXT_CHANGE_VERSION},"change":${jsonText(manifest.change)},` +
    `"kind":${jsonText(manifest.kind)},"topics":[${topics}],"parts":${jsonNumber(manifest.parts)}` +
    `${expects}${acknowledges}}`;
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

export function encodeEnvoyContextPartAnswer(answer: EnvoyContextPartAnswer): string {
  const text = `{"v":${ENVOY_CONTEXT_CHANGE_VERSION},"change":${jsonText(answer.change)},"stored":${jsonNumber(answer.stored)}}`;
  decodeEnvoyContextPartAnswer(text);
  return text;
}

const REFUSAL = "context refusal answer";
const REFUSAL_FIELDS = ["v", "change", "refused", "retry_after_ms"] as const;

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

export function encodeEnvoyContextRefusal(refusal: EnvoyContextRefusal): string {
  const text =
    `{"v":${ENVOY_CONTEXT_CHANGE_VERSION},"change":${jsonText(refusal.change)},` +
    `"refused":${jsonText(refusal.refused)},"retry_after_ms":${jsonNumber(refusal.retry_after_ms)}}`;
  decodeEnvoyContextRefusal(text);
  return text;
}

function historyStream(streamId: string): string {
  if (!isStreamId(streamId)) throw new Error(`not a stream identity: ${JSON.stringify(streamId)}`);
  return streamId;
}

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

const BINDING_TIME = /^([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})\.([0-9]{9})Z$/;
const BINDING_TIME_FORM = "an RFC 3339 time in UTC with nine fraction digits";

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

export function decodeEnvoyContextRetirementPair(
  body: string | Uint8Array
): EnvoyContextRetirementPair {
  const reader = RecordReader.parse(RETIREMENT, body).keys(RETIREMENT_FIELDS);
  return { seq: reader.integer("seq"), stream: reader.streamIdentity("stream") };
}

export function encodeEnvoyContextRetirementPair(pair: EnvoyContextRetirementPair): string {
  const text = `{"seq":${jsonNumber(pair.seq)},"stream":${jsonText(pair.stream)}}`;
  decodeEnvoyContextRetirementPair(text);
  return text;
}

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

function skipJsonSpace(text: string, at: number): number {
  let i = at;
  while (i < text.length && " \t\n\r".includes(text[i] as string)) i++;
  return i;
}

function jsonStringEnd(text: string, at: number): number {
  let i = at + 1;
  while (text[i] !== '"') i += text[i] === "\\" ? 2 : 1;
  return i + 1;
}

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

function refuseRepeatedMember(reader: RecordReader, text: string): void {
  const { repeated } = scanJsonValue(text, skipJsonSpace(text, 0));
  if (repeated !== undefined) reader.fail(`repeated member ${repeated}`);
}

function nestedBinding(reader: RecordReader, text: string, name: string): EnvoyContextBinding {
  const value = jsonMembers(text).find((member) => member.name === name)?.value ?? "";
  if (!value.startsWith("{")) reader.fail(`${name}: not a JSON object`);
  try {
    return decodeEnvoyContextBinding(value);
  } catch (error) {
    reader.fail(`${name}: ${(error as Error).message}`);
  }
}

export function decodeEnvoyContextBinding(body: string | Uint8Array): EnvoyContextBinding {
  const reader = RecordReader.parse(BINDING, body, ENVOY_CONTEXT_BINDING_MAX_BYTES);
  const text = bodyText(BINDING, body);
  refuseRepeatedMember(reader, text);
  return readBinding(reader, text);
}

export function encodeEnvoyContextBinding(binding: EnvoyContextBinding): string {
  const text = bindingText(binding);
  decodeEnvoyContextBinding(text);
  return text;
}

export function gapChallengeRecordKey(binding: EnvoyContextBinding): string {
  return textDigest(GAP_CHALLENGE_RECORD_KEY_TAG, [encodeEnvoyContextBinding(binding)]);
}

const CHALLENGE = "context challenge answer";
const CHALLENGE_FIELDS = ["v", "change", "challenge"] as const;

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
