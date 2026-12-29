import {
  decodeForm,
  encodeForm,
  type FormField,
  type Forms,
  type FormValue,
  formMaxBytes,
  plainTextMaxBytes,
  readFormObject,
} from "./envoy-native-forms";
import { NATS_MSG_ID_HEADER, NATS_TTL_HEADER, type NativeHeaders } from "./envoy-native-frames";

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

interface HeaderField extends FormField {
  /** The header that carries the field. Its Go constant is CopyHeader and the field's Go name. */
  readonly header: string;
}

/** @internal The generator reads these fields for the Go copy header: its constants, its type,
 *  its reader and its encoder. A gap entry's header carries no field that is absent with gap. */
export const COPY_HEADER_FIELDS = [
  {
    name: "mailbox_id",
    go: "MailboxID",
    header: "Envoy-Mailbox-Id",
    kind: "store",
    doc: "The identity of the mailbox store under which the entry's number and the one before it count.",
  },
  {
    name: "before",
    go: "MailboxBefore",
    header: "Envoy-Mailbox-Before",
    kind: "seq",
    doc: "The mailbox number of the session's entry before this one.",
  },
  {
    name: "log_seq",
    go: "LogSeq",
    header: "Envoy-Log-Seq",
    kind: "seq",
    absentWith: ["kind", "gap"],
    doc: "The log number of the copy's message.",
  },
  {
    name: "log_id",
    go: "LogID",
    header: "Envoy-Log-Id",
    kind: "store",
    doc: "The complete log identity under which the copy's log number counts; for a gap entry, the one under which its last lost log number counts, or the log identity at writing.",
  },
  {
    name: "list_seq",
    go: "ListSeq",
    header: "Envoy-List-Seq",
    kind: "seq",
    absentWith: ["kind", "gap"],
    doc: "The first-writing number of the list that judged the copy at its log position.",
  },
  {
    name: "message_id",
    go: "MessageID",
    header: "Envoy-Message-Id",
    kind: "digest",
    doc: "The message's id, the same for each copy of it.",
  },
  {
    name: "kind",
    go: "Kind",
    header: "Envoy-Kind",
    kind: "word",
    words: COPY_KINDS,
    wordPrefix: "CopyKind",
    doc: "What the entry holds, which gives the form of its body.",
  },
  {
    name: "log_time",
    go: "LogTime",
    header: "Envoy-Log-Time",
    kind: "time",
    absentWith: ["kind", "gap"],
    doc: "When the log stored the copy's message, in nanoseconds since 1970.",
  },
  {
    name: "change",
    go: "Change",
    header: "Envoy-Change",
    kind: "uint",
    doc: "The change by which the session came to this path when fan-out wrote the entry.",
  },
] as const satisfies readonly HeaderField[];

const HEADER_FORMS = { CopyHeader: COPY_HEADER_FIELDS } as const satisfies Forms;
type HeaderFields = FormValue<typeof HEADER_FORMS, "CopyHeader">;
type SourceField = Extract<
  (typeof COPY_HEADER_FIELDS)[number],
  { readonly absentWith: readonly unknown[] }
>["name"];

/** A stored copy's headers. A gap entry's header names no source message: no log_seq, list_seq
 *  or log_time. */
export type CopyHeader =
  | (Required<HeaderFields> & { readonly kind: Exclude<CopyKind, "gap"> })
  | (Omit<HeaderFields, SourceField | "kind"> & { readonly kind: "gap" });

const FIELD_OF_HEADER: ReadonlyMap<string, string> = new Map(
  COPY_HEADER_FIELDS.map((field) => [field.header.toLowerCase(), field.name])
);
const TRANSPORT_HEADERS = [NATS_MSG_ID_HEADER.toLowerCase(), NATS_TTL_HEADER.toLowerCase()];

export function parseCopyHeader(lines: NativeHeaders): CopyHeader {
  const values = new Map<string, string>();
  for (const [name, value] of lines) {
    const lower = name.toLowerCase();
    if (TRANSPORT_HEADERS.includes(lower)) throw new TypeError(`copy header forbids ${name}`);
    const field = FIELD_OF_HEADER.get(lower);
    if (field === undefined) continue;
    if (values.has(field)) throw new TypeError(`copy header names ${name} twice`);
    values.set(field, value);
  }
  return readFormObject(HEADER_FORMS, "CopyHeader", "copy header", Object.fromEntries(values));
}

/** Writes the headers that `header` holds, without transport headers, and refuses what
 *  parseCopyHeader refuses. */
export function copyHeaderLines(header: CopyHeader): NativeHeaders {
  const held: Readonly<Record<string, unknown>> = header;
  const lines = COPY_HEADER_FIELDS.flatMap((field) =>
    held[field.name] === undefined ? [] : [[field.header, String(held[field.name])] as const]
  );
  parseCopyHeader(lines);
  return lines;
}

function headerBlockMaxBytes(gap: boolean): number {
  return COPY_HEADER_FIELDS.filter((field) => !gap || !("absentWith" in field)).reduce(
    (bytes, field) =>
      bytes +
      field.header.length +
      ": \r\n".length +
      (gap && field.name === "kind" ? "gap".length : plainTextMaxBytes(field)),
    "NATS/1.0\r\n\r\n".length
  );
}

/** The largest header block of a copy, and of a gap entry, counted as headerBlockBytes counts. */
export const COPY_HEADER_BLOCK_MAX_BYTES = headerBlockMaxBytes(false);
export const FANOUT_GAP_HEADER_MAX_BYTES = headerBlockMaxBytes(true);

const FIRST_AT = {
  name: "first_at",
  go: "FirstAt",
  kind: "ms",
  doc: "When the message was first published, in milliseconds since 1970.",
} as const;

/** @internal The generator reads these fields so that both languages keep one wire layout. */
export const COPY_WIRE_FORMS = {
  CopyBody: [
    FIRST_AT,
    {
      name: "publication_digest",
      go: "PublicationDigest",
      kind: "digest",
      doc: "The message's publication digest.",
    },
    {
      name: "publisher",
      go: "Publisher",
      kind: "word",
      words: COPY_PUBLISHERS,
      wordPrefix: "CopyPublisher",
      doc: "Who wrote the message, as fan-out took it from the subject.",
    },
    {
      name: "mention_dedupe_keys",
      go: "MentionDedupeKeys",
      kind: "mentions",
      max: COPY_MENTION_KEYS_MAX_BYTES,
      doc: "The envelope's keys of its mentions, by session.",
    },
    {
      name: "origin_subject",
      go: "OriginSubject",
      kind: "subject",
      doc: "The subject on which the log stored the message.",
    },
    {
      name: "origin_project",
      go: "OriginProject",
      kind: "project",
      doc: "The message's project, empty for one of none.",
    },
    {
      name: "body",
      go: "Body",
      kind: "envelope",
      max: COPY_TEXT_MAX_BYTES,
      doc: "The exact stored text of the message's envelope, or fan-out's word for too_large.",
    },
  ],
  RemovalBody: [
    FIRST_AT,
    {
      name: "origin_project",
      go: "OriginProject",
      kind: "project_key",
      doc: "The project that the session lost.",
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

/** The body of a copy of a message or of fan-out's too_large word. */
export type CopyBody = FormValue<typeof COPY_WIRE_FORMS, "CopyBody">;
/** The body of a project_removed word: the project that the session lost. */
export type RemovalBody = FormValue<typeof COPY_WIRE_FORMS, "RemovalBody">;
/** A gap entry's body: mail may be missing, and no source copy is named. */
export type FanoutGap = FormValue<typeof COPY_WIRE_FORMS, "FanoutGap">;

export const COPY_BODY_MAX_BYTES = formMaxBytes(COPY_WIRE_FORMS, "CopyBody");
export const REMOVAL_BODY_MAX_BYTES = formMaxBytes(COPY_WIRE_FORMS, "RemovalBody");
export const FANOUT_GAP_MAX_BYTES = formMaxBytes(COPY_WIRE_FORMS, "FanoutGap");

function refuseOtherKinds(kind: CopyKind): void {
  switch (kind) {
    case "message":
    case "too_large":
      return;
    case "project_removed":
      throw new TypeError("a project_removed word's body is a RemovalBody");
    case "gap":
      throw new TypeError("a gap entry's body is a FanoutGap");
    default:
      throw new TypeError(`a copy of kind ${JSON.stringify(kind)} has no body`);
  }
}

/** Reads the body of a copy of kind message or too_large, and refuses every other kind. */
export function decodeCopyBody(kind: CopyKind, body: string | Uint8Array): CopyBody {
  refuseOtherKinds(kind);
  return decodeForm(COPY_WIRE_FORMS, "CopyBody", body, COPY_BODY_MAX_BYTES);
}

export function encodeCopyBody(kind: CopyKind, body: CopyBody): string {
  refuseOtherKinds(kind);
  return encodeForm(COPY_WIRE_FORMS, "CopyBody", body, COPY_BODY_MAX_BYTES);
}

export const decodeRemovalBody = (body: string | Uint8Array): RemovalBody =>
  decodeForm(COPY_WIRE_FORMS, "RemovalBody", body, REMOVAL_BODY_MAX_BYTES);
export const encodeRemovalBody = (removal: RemovalBody): string =>
  encodeForm(COPY_WIRE_FORMS, "RemovalBody", removal, REMOVAL_BODY_MAX_BYTES);

export const decodeFanoutGap = (body: string | Uint8Array): FanoutGap =>
  decodeForm(COPY_WIRE_FORMS, "FanoutGap", body, FANOUT_GAP_MAX_BYTES);
export const encodeFanoutGap = (gap: FanoutGap): string =>
  encodeForm(COPY_WIRE_FORMS, "FanoutGap", gap, FANOUT_GAP_MAX_BYTES);
