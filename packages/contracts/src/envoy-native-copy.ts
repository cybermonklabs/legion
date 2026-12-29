import { utf8Bytes } from "./dispatch-text-rules";
import {
  isOriginProject,
  isOriginSubject,
  isStreamId,
  JSON_SEQUENCE_MAX,
  parseSequence,
  PROJECT_KEY_MAX_BYTES,
  STREAM_ID_MAX_BYTES,
  type NativeHeaders,
} from "./envoy-native-frames";
import { RecordReader } from "./envoy-native-record-reader";
import { isNativeSessionId } from "./envoy-native-subjects";
import { isDigestHex, isWellFormedText } from "./envoy-native-text";
import { SUBJECT_MAX_BYTES } from "./subject";

/** @internal Copy headers keep the catch-up source-event-id byte budget. */
export const COPY_MESSAGE_ID_MAX_BYTES = 256;
export const COPY_TEXT_MAX_BYTES = 1_000_000;
export const COPY_MENTION_KEYS_MAX_BYTES = 16_384;
export const COPY_PUBLISHERS = ["agent", "dispatch", "github", "envoy", "legion-daemon"] as const;
export type CopyPublisher = (typeof COPY_PUBLISHERS)[number];
export const COPY_BODY_MAX_BYTES =
  COPY_TEXT_MAX_BYTES +
  COPY_MENTION_KEYS_MAX_BYTES +
  JSON_SEQUENCE_MAX.toString().length +
  66 +
  2 +
  Math.max(...COPY_PUBLISHERS.map((word) => word.length)) +
  2 +
  2 * SUBJECT_MAX_BYTES +
  2 +
  PROJECT_KEY_MAX_BYTES +
  2 +
  6 +
  [
    "first_at",
    "publication_digest",
    "publisher",
    "mention_dedupe_keys",
    "origin_subject",
    "origin_project",
    "body",
  ].reduce((sum, name) => sum + name.length + 3, 0);
export const COPY_KINDS = ["message", "too_large", "project_removed", "gap"] as const;
export type CopyKind = (typeof COPY_KINDS)[number];
export const FANOUT_GAP_REASONS = [
  "stood_still",
  "log_lost",
  "bucket_lost",
  "list_missing",
  "before_first_copy",
  "list_chain_broken",
  "chain_not_readable",
  "subagent_mail_before_list",
  "message_id_too_long",
  "list_lost",
] as const;
export type FanoutGapReason = (typeof FANOUT_GAP_REASONS)[number];

/** @internal The generator reads these names and types for the Go copy header. */
export const COPY_HEADER_FIELDS = [
  { field: "mailbox_id", go: "MailboxID", header: "Envoy-Mailbox-Id", kind: "stream" },
  { field: "before", go: "Before", header: "Envoy-Mailbox-Before", kind: "uint" },
  { field: "log_seq", go: "LogSeq", header: "Envoy-Log-Seq", kind: "uint" },
  { field: "log_id", go: "LogID", header: "Envoy-Log-Id", kind: "stream" },
  { field: "list_seq", go: "ListSeq", header: "Envoy-List-Seq", kind: "uint" },
  { field: "message_id", go: "MessageID", header: "Envoy-Message-Id", kind: "message" },
  { field: "kind", go: "Kind", header: "Envoy-Kind", kind: "kind" },
  { field: "log_time", go: "LogTime", header: "Envoy-Log-Time", kind: "time" },
  { field: "change", go: "Change", header: "Envoy-Change", kind: "uint" },
] as const;

export const COPY_HEADER_MAILBOX_ID = COPY_HEADER_FIELDS[0].header;
export const COPY_HEADER_MAILBOX_BEFORE = COPY_HEADER_FIELDS[1].header;
export const COPY_HEADER_LOG_SEQ = COPY_HEADER_FIELDS[2].header;
export const COPY_HEADER_LOG_ID = COPY_HEADER_FIELDS[3].header;
export const COPY_HEADER_LIST_SEQ = COPY_HEADER_FIELDS[4].header;
export const COPY_HEADER_MESSAGE_ID = COPY_HEADER_FIELDS[5].header;
export const COPY_HEADER_KIND = COPY_HEADER_FIELDS[6].header;
export const COPY_HEADER_LOG_TIME = COPY_HEADER_FIELDS[7].header;
export const COPY_HEADER_CHANGE = COPY_HEADER_FIELDS[8].header;

export interface CopyHeader {
  readonly mailbox_id: string;
  readonly before: bigint;
  readonly log_seq: bigint;
  readonly log_id: string;
  readonly list_seq: bigint;
  readonly message_id: string;
  readonly kind: CopyKind;
  readonly log_time: bigint;
  readonly change: bigint;
}

export interface CopyBody {
  readonly first_at: number;
  readonly publication_digest?: string;
  readonly publisher?: CopyPublisher;
  readonly mention_dedupe_keys?: Readonly<Record<string, string>>;
  readonly origin_subject?: string;
  readonly origin_project: string;
  readonly body?: string;
}

export interface FanoutGap {
  readonly reason: FanoutGapReason;
  readonly last_lost_log_seq?: string;
  readonly since: number;
}

const GAP_HEADER_FIELDS: readonly string[] = ["mailbox_id", "before", "kind"];
const HEADER_TOKEN = /^[!-~]+$/;
const I64_MAX = 9223372036854775807n;

export function isCopyMessageId(value: string): boolean {
  return utf8Bytes(value) <= COPY_MESSAGE_ID_MAX_BYTES && HEADER_TOKEN.test(value);
}

export function parseCopyHeader(lines: NativeHeaders): CopyHeader {
  const values = new Map<string, string[]>();
  for (const [name, value] of lines) {
    const lower = name.toLowerCase();
    if (lower === "nats-msg-id" || lower === "nats-ttl")
      throw new TypeError(`copy header forbids ${name}`);
    const prior = values.get(lower);
    if (prior === undefined) values.set(lower, [value]);
    else prior.push(value);
  }
  const kindValues = values.get(COPY_HEADER_KIND.toLowerCase());
  const gap = kindValues?.length === 1 && kindValues[0] === "gap";
  const out: Record<string, unknown> = {
    log_seq: 0n,
    log_id: "",
    list_seq: 0n,
    message_id: "",
    log_time: 0n,
    change: 0n,
  };
  for (const field of COPY_HEADER_FIELDS) {
    const found = values.get(field.header.toLowerCase());
    if (gap && !GAP_HEADER_FIELDS.includes(field.field)) {
      if (found !== undefined) throw new TypeError(`gap header forbids ${field.header}`);
      continue;
    }
    if (found === undefined || found.length !== 1)
      throw new TypeError(`copy header needs one ${field.header}`);
    const value = found[0]!;
    switch (field.kind) {
      case "uint":
      case "time": {
        const parsed = parseSequence(value);
        if (parsed === undefined || (field.kind === "time" && parsed > I64_MAX))
          throw new TypeError(`copy header has invalid ${field.header}`);
        out[field.field] = parsed;
        break;
      }
      case "stream":
        if (!isStreamId(value)) throw new TypeError(`copy header has invalid ${field.header}`);
        out[field.field] = value;
        break;
      case "message":
        if (!isCopyMessageId(value)) throw new TypeError(`copy header has invalid ${field.header}`);
        out[field.field] = value;
        break;
      case "kind":
        if (!(COPY_KINDS as readonly string[]).includes(value))
          throw new TypeError("copy header has invalid Envoy-Kind");
        out[field.field] = value;
    }
  }
  return out as unknown as CopyHeader;
}

export function copyHeaderLines(header: CopyHeader): NativeHeaders {
  const lines = COPY_HEADER_FIELDS.filter(
    (field) => header.kind !== "gap" || GAP_HEADER_FIELDS.includes(field.field)
  ).map((field) => [field.header, String(header[field.field])] as const);
  parseCopyHeader(lines);
  return lines;
}

export const COPY_HEADER_MAX_BYTES =
  "NATS/1.0\r\n\r\n".length +
  COPY_HEADER_FIELDS.reduce(
    (bytes, field) =>
      bytes +
      field.header.length +
      ": \r\n".length +
      (field.kind === "stream"
        ? STREAM_ID_MAX_BYTES
        : field.kind === "message"
          ? COPY_MESSAGE_ID_MAX_BYTES
          : field.kind === "kind"
            ? Math.max(...COPY_KINDS.map((kind) => kind.length))
            : field.kind === "time"
              ? 19
              : 20),
    0
  );
export const FANOUT_GAP_HEADER_MAX_BYTES =
  "NATS/1.0\r\n\r\n".length +
  COPY_HEADER_FIELDS.filter((field) => GAP_HEADER_FIELDS.includes(field.field)).reduce(
    (bytes, field) =>
      bytes +
      field.header.length +
      ": \r\n".length +
      (field.kind === "stream" ? STREAM_ID_MAX_BYTES : field.kind === "kind" ? "gap".length : 20),
    0
  );

const BODY_FIELDS = [
  "first_at",
  "publication_digest",
  "publisher",
  "mention_dedupe_keys",
  "origin_subject",
  "origin_project",
  "body",
] as const;

export function decodeCopyBody(body: string | Uint8Array): CopyBody {
  const reader = RecordReader.parse("copy body", body, COPY_BODY_MAX_BYTES);
  const full = BODY_FIELDS.some(
    (field) => field !== "first_at" && field !== "origin_project" && reader.has(field)
  );
  reader.keys(full ? BODY_FIELDS : ["first_at", "origin_project"]);
  const first_at = reader.integer("first_at");
  const origin_project = reader.matching(
    "origin_project",
    isOriginProject,
    "a project key or empty"
  );
  if (!full) return { first_at, origin_project };
  const publication_digest = reader.matching("publication_digest", isDigestHex, "a digest");
  const publisher = reader.oneOf("publisher", COPY_PUBLISHERS);
  const mentions = reader.value("mention_dedupe_keys");
  if (typeof mentions !== "object" || mentions === null || Array.isArray(mentions))
    reader.fail("mention_dedupe_keys is not an object");
  const mention_dedupe_keys: Record<string, string> = Object.create(null);
  for (const [session, key] of Object.entries(mentions as Record<string, unknown>).sort(
    ([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)
  )) {
    if (!isNativeSessionId(session) || typeof key !== "string" || !isWellFormedText(key))
      reader.fail("mention_dedupe_keys has an invalid session or key");
    mention_dedupe_keys[session] = key as string;
  }
  if (utf8Bytes(JSON.stringify(mention_dedupe_keys)) > COPY_MENTION_KEYS_MAX_BYTES)
    reader.fail("mention_dedupe_keys exceeds its encoded byte limit");
  const origin_subject = reader.matching("origin_subject", isOriginSubject, "a subject");
  const text = reader.string("body");
  if (!isWellFormedText(text)) reader.fail("body has no UTF-8 encoding");
  if (utf8Bytes(JSON.stringify(text)) > COPY_TEXT_MAX_BYTES)
    reader.fail("body exceeds its encoded byte limit");
  return {
    first_at,
    publication_digest,
    publisher,
    mention_dedupe_keys,
    origin_subject,
    origin_project,
    body: text,
  };
}

export function encodeCopyBody(body: CopyBody): string {
  const wire = decodeCopyBody(JSON.stringify(body));
  return JSON.stringify(wire);
}

const gapMaxReason = Math.max(...FANOUT_GAP_REASONS.map((reason) => reason.length));
export const FANOUT_GAP_MAX_BYTES =
  `{"reason":"${"r".repeat(gapMaxReason)}","last_lost_log_seq":"18446744073709551615","since":${JSON_SEQUENCE_MAX}}`
    .length;

export function decodeFanoutGap(body: string | Uint8Array): FanoutGap {
  const reader = RecordReader.parse("fanout gap", body, FANOUT_GAP_MAX_BYTES).keys(
    ["reason", "since"],
    ["last_lost_log_seq"]
  );
  const reason = reader.oneOf("reason", FANOUT_GAP_REASONS);
  const since = reader.integer("since");
  if (!reader.has("last_lost_log_seq")) return { reason, since };
  const last_lost_log_seq = reader.matching(
    "last_lost_log_seq",
    (text) => {
      const n = parseSequence(text);
      return n !== undefined && n > 0n;
    },
    "positive uint64 decimal text"
  );
  return { reason, last_lost_log_seq, since };
}

export function encodeFanoutGap(gap: FanoutGap): string {
  return JSON.stringify(decodeFanoutGap(JSON.stringify(gap)));
}
