import {
  decodeForm,
  encodeForm,
  type Forms,
  type FormValue,
  formMaxBytes,
  TIME_TEXT_MAX_BYTES,
  UINT_TEXT_MAX_BYTES,
} from "./envoy-native-forms";
import {
  INT64_MAX,
  isStoreIdentity,
  NATS_MSG_ID_HEADER,
  NATS_TTL_HEADER,
  type NativeHeaders,
  parseSequence,
  STORE_IDENTITY_MAX_BYTES,
} from "./envoy-native-frames";
import { DIGEST_HEX_LENGTH, isDigestHex } from "./envoy-native-text";

export const COPY_TEXT_MAX_BYTES = 1_000_000;
export const COPY_MENTION_KEYS_MAX_BYTES = 16_384;
export const COPY_PUBLISHERS = ["agent", "dispatch", "github", "envoy", "legion-daemon"] as const;
export type CopyPublisher = (typeof COPY_PUBLISHERS)[number];
export const COPY_KINDS = ["message", "too_large", "project_removed", "gap"] as const;
export type CopyKind = (typeof COPY_KINDS)[number];
/** Fan-out's own words for why mail may be missing, which a gap entry names. */
export const FANOUT_GAP_REASONS = [
  "stood_still",
  "log_lost",
  "bucket_lost",
  "list_missing",
  "before_first_copy",
  "list_chain_broken",
  "chain_not_readable",
  "subagent_mail_before_list",
] as const;
export type FanoutGapReason = (typeof FANOUT_GAP_REASONS)[number];

interface HeaderField {
  readonly field: string;
  readonly go: string;
  readonly header: string;
  readonly kind: "store" | "uint" | "digest" | "kind" | "time";
  /** A gap entry carries it too. */
  readonly gap?: true;
}

/** @internal The generator reads these names and types for the Go copy header. */
export const COPY_HEADER_FIELDS = [
  { field: "mailbox_id", go: "MailboxID", header: "Envoy-Mailbox-Id", kind: "store", gap: true },
  { field: "before", go: "Before", header: "Envoy-Mailbox-Before", kind: "uint", gap: true },
  { field: "log_seq", go: "LogSeq", header: "Envoy-Log-Seq", kind: "uint" },
  { field: "log_id", go: "LogID", header: "Envoy-Log-Id", kind: "store", gap: true },
  { field: "list_seq", go: "ListSeq", header: "Envoy-List-Seq", kind: "uint" },
  { field: "message_id", go: "MessageID", header: "Envoy-Message-Id", kind: "digest", gap: true },
  { field: "kind", go: "Kind", header: "Envoy-Kind", kind: "kind", gap: true },
  { field: "log_time", go: "LogTime", header: "Envoy-Log-Time", kind: "time" },
  { field: "change", go: "Change", header: "Envoy-Change", kind: "uint", gap: true },
] as const satisfies readonly HeaderField[];

export const COPY_HEADER_MAILBOX_ID = COPY_HEADER_FIELDS[0].header;
export const COPY_HEADER_MAILBOX_BEFORE = COPY_HEADER_FIELDS[1].header;
export const COPY_HEADER_LOG_SEQ = COPY_HEADER_FIELDS[2].header;
export const COPY_HEADER_LOG_ID = COPY_HEADER_FIELDS[3].header;
export const COPY_HEADER_LIST_SEQ = COPY_HEADER_FIELDS[4].header;
export const COPY_HEADER_MESSAGE_ID = COPY_HEADER_FIELDS[5].header;
export const COPY_HEADER_KIND = COPY_HEADER_FIELDS[6].header;
export const COPY_HEADER_LOG_TIME = COPY_HEADER_FIELDS[7].header;
export const COPY_HEADER_CHANGE = COPY_HEADER_FIELDS[8].header;

type HeaderValue<K> = K extends "uint" | "time" ? bigint : K extends "kind" ? CopyKind : string;

/** A stored copy's headers. A gap entry's header carries only the fields marked `gap`, and holds 0
 *  or the empty text in the others. */
export type CopyHeader = {
  readonly [F in (typeof COPY_HEADER_FIELDS)[number] as F["field"]]: HeaderValue<F["kind"]>;
};

const HEADERS: readonly HeaderField[] = COPY_HEADER_FIELDS;

function headerValue(field: HeaderField, value: string): bigint | string {
  switch (field.kind) {
    case "uint":
    case "time": {
      const n = parseSequence(value);
      if (n === undefined || (field.kind === "time" && n > INT64_MAX))
        throw new TypeError(`copy header has invalid ${field.header}`);
      return n;
    }
    case "store":
      if (!isStoreIdentity(value)) throw new TypeError(`copy header has invalid ${field.header}`);
      return value;
    case "digest":
      if (!isDigestHex(value)) throw new TypeError(`copy header has invalid ${field.header}`);
      return value;
    case "kind":
      if (!(COPY_KINDS as readonly string[]).includes(value))
        throw new TypeError(`copy header has invalid ${field.header}`);
      return value;
  }
}

export function parseCopyHeader(lines: NativeHeaders): CopyHeader {
  const values = new Map<string, string[]>();
  for (const [name, value] of lines) {
    const lower = name.toLowerCase();
    if (lower === NATS_MSG_ID_HEADER.toLowerCase() || lower === NATS_TTL_HEADER.toLowerCase())
      throw new TypeError(`copy header forbids ${name}`);
    const prior = values.get(lower);
    if (prior === undefined) values.set(lower, [value]);
    else prior.push(value);
  }
  const kinds = values.get(COPY_HEADER_KIND.toLowerCase());
  const gap = kinds?.length === 1 && kinds[0] === "gap";
  const out: Record<string, bigint | string> = {};
  for (const field of HEADERS) {
    const found = values.get(field.header.toLowerCase());
    if (gap && !field.gap) {
      if (found !== undefined) throw new TypeError(`gap header forbids ${field.header}`);
      out[field.field] = field.kind === "uint" || field.kind === "time" ? 0n : "";
      continue;
    }
    if (found?.length !== 1) throw new TypeError(`copy header needs one ${field.header}`);
    out[field.field] = headerValue(field, found[0] as string);
  }
  return out as CopyHeader;
}

export function copyHeaderLines(header: CopyHeader): NativeHeaders {
  const lines = HEADERS.filter((field) => header.kind !== "gap" || field.gap).map(
    (field) => [field.header, String(header[field.field as keyof CopyHeader])] as const
  );
  parseCopyHeader(lines);
  return lines;
}

function headerBlockMaxBytes(gap: boolean): number {
  const valueBytes: Record<HeaderField["kind"], number> = {
    store: STORE_IDENTITY_MAX_BYTES,
    uint: UINT_TEXT_MAX_BYTES,
    time: TIME_TEXT_MAX_BYTES,
    digest: DIGEST_HEX_LENGTH,
    kind: gap ? "gap".length : Math.max(...COPY_KINDS.map((kind) => kind.length)),
  };
  return HEADERS.filter((field) => !gap || field.gap).reduce(
    (bytes, field) => bytes + field.header.length + ": \r\n".length + valueBytes[field.kind],
    "NATS/1.0\r\n\r\n".length
  );
}

/** The largest header block of a copy, and of a gap entry, counted as headerBlockBytes counts. */
export const COPY_HEADER_BLOCK_MAX_BYTES = headerBlockMaxBytes(false);
export const FANOUT_GAP_HEADER_MAX_BYTES = headerBlockMaxBytes(true);

/** @internal The generator reads these fields so that both languages keep one wire layout. */
export const COPY_WIRE_FORMS = {
  CopyBody: [
    {
      name: "first_at",
      go: "FirstAt",
      kind: "ms",
      doc: "When the message was first published, in milliseconds since 1970.",
    },
    {
      name: "publication_digest",
      go: "PublicationDigest",
      kind: "digest",
      messageOnly: true,
      doc: "The message's publication digest.",
    },
    {
      name: "publisher",
      go: "Publisher",
      kind: "word",
      words: COPY_PUBLISHERS,
      wordPrefix: "CopyPublisher",
      messageOnly: true,
      doc: "Who wrote the message, as fan-out took it from the subject.",
    },
    {
      name: "mention_dedupe_keys",
      go: "MentionDedupeKeys",
      kind: "mentions",
      max: COPY_MENTION_KEYS_MAX_BYTES,
      messageOnly: true,
      doc: "The envelope's keys of its mentions, by session.",
    },
    {
      name: "origin_subject",
      go: "OriginSubject",
      kind: "subject",
      messageOnly: true,
      doc: "The subject on which the log stored the message.",
    },
    {
      name: "origin_project",
      go: "OriginProject",
      kind: "project",
      doc: "The message's project, empty for one of none; the project lost, for project_removed.",
    },
    {
      name: "body",
      go: "Body",
      kind: "envelope",
      max: COPY_TEXT_MAX_BYTES,
      messageOnly: true,
      doc: "The exact stored text of the message's envelope, or fan-out's word for too_large.",
    },
  ],
  FanoutGap: [
    {
      name: "reason",
      go: "Reason",
      kind: "word",
      words: FANOUT_GAP_REASONS,
      wordPrefix: "FanoutGap",
      doc: "Why mail may be missing.",
    },
    {
      name: "last_lost_log_seq",
      go: "LastLostLogSeq",
      kind: "uint",
      optional: true,
      positive: true,
      absentWith: ["reason", "subagent_mail_before_list"],
      doc: "The last log number lost, where fan-out knows it; never beside subagent_mail_before_list.",
    },
    {
      name: "since",
      go: "Since",
      kind: "ms",
      doc: "Since when mail may be missing, in milliseconds since 1970.",
    },
  ],
} as const satisfies Forms;

/** The body of a copy: every field for a message or too_large word, and only first_at and a
 *  project for project_removed. */
export type CopyBody = FormValue<typeof COPY_WIRE_FORMS, "CopyBody">;
/** A gap entry's body: mail may be missing, and no source copy is named. */
export type FanoutGap = FormValue<typeof COPY_WIRE_FORMS, "FanoutGap">;

export const COPY_BODY_MAX_BYTES = formMaxBytes(COPY_WIRE_FORMS, "CopyBody");
export const FANOUT_GAP_MAX_BYTES = formMaxBytes(COPY_WIRE_FORMS, "FanoutGap");

function removalBody(kind: CopyKind): boolean {
  if (kind === "gap") throw new TypeError("a gap entry has no copy body: decode it as FanoutGap");
  return kind === "project_removed";
}

/** Reads a copy's body in the form that its Envoy-Kind gives. */
export function decodeCopyBody(kind: CopyKind, body: string | Uint8Array): CopyBody {
  return decodeForm(COPY_WIRE_FORMS, "CopyBody", body, COPY_BODY_MAX_BYTES, removalBody(kind));
}

export function encodeCopyBody(kind: CopyKind, body: CopyBody): string {
  return encodeForm(COPY_WIRE_FORMS, "CopyBody", body, COPY_BODY_MAX_BYTES, removalBody(kind));
}

export const decodeFanoutGap = (body: string | Uint8Array): FanoutGap =>
  decodeForm(COPY_WIRE_FORMS, "FanoutGap", body, FANOUT_GAP_MAX_BYTES);
export const encodeFanoutGap = (gap: FanoutGap): string =>
  encodeForm(COPY_WIRE_FORMS, "FanoutGap", gap, FANOUT_GAP_MAX_BYTES);
