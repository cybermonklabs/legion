import {
  decodeForm,
  encodeForm,
  type FormField,
  type Forms,
  type FormValue,
  formMaxBytes,
  LOGIN_PROJECTS_PREFIX,
  listedWord,
  plainTextMaxBytes,
  readFormObject,
} from "./envoy-native-forms";
import { NATS_MSG_ID_HEADER, NATS_TTL_HEADER, type NativeHeaders } from "./envoy-native-frames";
import { SESSION_WORD_MAX_BYTES } from "./envoy-native-session-call";
import {
  SESSION_LIVE_GAP,
  SESSION_LIVE_HEADERS,
  SESSION_MAIL_COPY_KINDS,
} from "./envoy-native-session-mail";

export const COPY_TEXT_MAX_BYTES = 1_000_000;
export const COPY_MENTION_KEYS_MAX_BYTES = 16_384;
export const COPY_PROTECTED_PROJECTS_MAX = 1_024;
export const COPY_SOURCE_PROJECTS_MAX = 128;
export const COPY_PUBLISHERS = [
  "agent",
  "dispatch",
  "github",
  "envoy",
  "legion-daemon",
  "program",
  "slack",
  "whatsapp",
  "ghostwispr",
] as const;
export type CopyPublisher = (typeof COPY_PUBLISHERS)[number];
export const COPY_KINDS = [...SESSION_MAIL_COPY_KINDS, SESSION_LIVE_GAP] as const;
export type CopyKind = (typeof COPY_KINDS)[number];
export const FANOUT_GAP_REASONS = [
  "stood_still",
  "list_missing",
  "before_first_copy",
  "list_chain_broken",
  "chain_not_readable",
  "subagent_mail_before_list",
  "row_lost",
  "copy_missing",
] as const;
export type FanoutGapReason = (typeof FANOUT_GAP_REASONS)[number];

export const FIRST_SUBJECT_UNKNOWN = "unknown";

interface HeaderField extends FormField {
  readonly header: string;
}

/** @internal The generator reads these fields for the Go copy header: its constants, its type,
 *  its reader and its encoder. A gap entry's header carries no field that is absent with gap. */
export const COPY_HEADER_FIELDS = [
  {
    name: "mailbox_id",
    go: "MailboxID",
    header: SESSION_LIVE_HEADERS.mailbox_id,
    kind: "store",
    doc: "The identity of the mailbox store under which the entry's number and the one before it count.",
  },
  {
    name: "before",
    go: "MailboxBefore",
    header: SESSION_LIVE_HEADERS.before,
    kind: "uint",
    zero: "calls v58 line 387",
    doc: "The mailbox number of the session's entry before this one.",
  },
  {
    name: "log_seq",
    go: "LogSeq",
    header: SESSION_LIVE_HEADERS.log_seq,
    kind: "uint",
    absentWith: ["kind", SESSION_LIVE_GAP],
    doc: "The log number of the copy's message.",
  },
  {
    name: "log_id",
    go: "LogID",
    header: SESSION_LIVE_HEADERS.log_id,
    kind: "store",
    doc: "The complete log identity under which the copy's log number counts; for a gap entry, the one under which its last lost log number counts, or the log identity at writing.",
  },
  {
    name: "list_seq",
    go: "ListSeq",
    header: SESSION_LIVE_HEADERS.list_seq,
    kind: "uint",
    absentWith: ["kind", SESSION_LIVE_GAP],
    doc: "The first-writing number of the list that judged the copy at its log position.",
  },
  {
    name: "message_id",
    go: "MessageID",
    header: SESSION_LIVE_HEADERS.message_id,
    kind: "digest",
    doc: "The message's id, the same for each copy of it.",
  },
  {
    name: "kind",
    go: "Kind",
    header: SESSION_LIVE_HEADERS.kind,
    kind: "word",
    words: COPY_KINDS,
    openWords: "calls v93 line 430",
    wordPrefix: "CopyKind",
    doc: `What the entry holds, which gives the form of its body: one of COPY_KINDS when fan-out writes it, and any word of 1 to ${SESSION_WORD_MAX_BYTES} of [a-z0-9_-] when it is read, so the read service gives out a stored copy of a newer kind (calls v93 line 430).`,
  },
  {
    name: "log_time",
    go: "LogTime",
    header: "Envoy-Log-Time",
    kind: "time",
    absentWith: ["kind", SESSION_LIVE_GAP],
    doc: "When the log stored the copy's message, in nanoseconds since 1970.",
  },
  {
    name: "change",
    go: "Change",
    header: "Envoy-Change",
    kind: "uint",
    zero: "calls v58 lines 99, 401",
    doc: "The change by which the session came to this path when fan-out wrote the entry.",
  },
  {
    name: "first_subject",
    go: "FirstSubject",
    header: "Envoy-First-Subject",
    kind: "subject",
    optional: true,
    absentWith: ["kind", SESSION_LIVE_GAP],
    doc: "The subject under which the copy's message was first stored, where its subject in the log is another one. It is the word unknown where fan-out finds that the message was handed over but not from which subject.",
  },
] as const satisfies readonly HeaderField[];

const HEADER_FORMS = { CopyHeader: COPY_HEADER_FIELDS } as const satisfies Forms;
type HeaderFields = FormValue<typeof HEADER_FORMS, "CopyHeader">;
type SourceField = Extract<
  (typeof COPY_HEADER_FIELDS)[number],
  { readonly absentWith: readonly unknown[] }
>["name"];
type OptionalField = Extract<
  (typeof COPY_HEADER_FIELDS)[number],
  { readonly optional: true }
>["name"];
type MessageHeader = Required<Omit<HeaderFields, OptionalField>> &
  Pick<HeaderFields, OptionalField>;

export type CopyHeader =
  | MessageHeader
  | (Omit<HeaderFields, SourceField | "kind"> & { readonly kind: typeof SESSION_LIVE_GAP });

export type WrittenCopyHeader =
  | (MessageHeader & { readonly kind: Exclude<CopyKind, typeof SESSION_LIVE_GAP> })
  | (Omit<HeaderFields, SourceField | "kind"> & {
      readonly kind: typeof SESSION_LIVE_GAP;
    } & { readonly [F in SourceField]?: never });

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

export function copyHeaderLines(header: WrittenCopyHeader): NativeHeaders {
  const held: Readonly<Record<string, unknown>> = header;
  const lines = COPY_HEADER_FIELDS.flatMap((field) => {
    const value = held[field.name];
    if (value === undefined) return [];
    return [
      [field.header, field.kind === "word" ? listedWord(field, value) : String(value)] as const,
    ];
  });
  parseCopyHeader(lines);
  return lines;
}

const HEADER_FIELDS: readonly HeaderField[] = COPY_HEADER_FIELDS;

function headerBlockMaxBytes(kind: CopyKind): number {
  return HEADER_FIELDS.reduce((bytes, field) => {
    if (field.absentWith?.includes(kind)) return bytes;
    const value = field.name === "kind" ? kind.length : plainTextMaxBytes(field);
    return bytes + field.header.length + ": \r\n".length + value;
  }, "NATS/1.0\r\n\r\n".length);
}

export const COPY_HEADER_BLOCK_MAX_BYTES = Math.max(...COPY_KINDS.map(headerBlockMaxBytes));
export const FANOUT_GAP_HEADER_MAX_BYTES = headerBlockMaxBytes(SESSION_LIVE_GAP);

const FIRST_AT = {
  name: "first_at",
  go: "FirstAt",
  kind: "int",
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
      name: "protected_projects",
      go: "ProtectedProjects",
      kind: "protected_projects",
      max: COPY_PROTECTED_PROJECTS_MAX,
      doc: `What the message asks of whoever gets its text, beside what its own project asks. Every entry has to hold. A project key is a private project, or one being prepared, that protects the message's item: the receiver must see it. One entry at most is "${LOGIN_PROJECTS_PREFIX}" with project keys behind it, sorted, each once, and with commas between them: the receiver's login must name at least one of them, public or private, and no login fulfils "${LOGIN_PROJECTS_PREFIX}" alone. The entries are sorted by their bytes, each once, with at most ${COPY_PROTECTED_PROJECTS_MAX} keys over all of them, and there are none where nothing is asked. They stand here because the body is without them, and no session is shown them.`,
    },
    {
      name: "source_projects",
      go: "SourceProjects",
      kind: "project_keys",
      max: COPY_SOURCE_PROJECTS_MAX,
      optional: true,
      doc: `The projects of what the text speaks of without naming a project: the results of a check, and changed references whose address shows none. Public projects stand here too, sorted by their bytes, each once. The field stands only where fan-out knew the project of every such result and reference that it left in the text. A receiver who sees every project here gets them all, and any other gets none of them. Without the field nobody knows the projects, so only a receiver from whom nothing is hidden gets them.`,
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
      openWords: "calls v77",
      wordPrefix: "FanoutGap",
      doc: `Why mail may be missing: one of fan-out's words when it writes, and any word of 1 to ${SESSION_WORD_MAX_BYTES} of [a-z0-9_-] when it is read, so a reader of an older release takes a newer word (calls v77).`,
    },
    {
      name: "last_lost_log_seq",
      go: "LastLostLogSeq",
      kind: "uint",
      optional: true,
      absentWith: ["reason", "subagent_mail_before_list", "copy_missing"],
      doc: "The last log number lost, where fan-out knows it; never beside subagent_mail_before_list or copy_missing.",
    },
    {
      name: "log_seq",
      go: "LogSeq",
      kind: "uint",
      onlyWith: ["reason", "copy_missing"],
      doc: "The log number of the one message whose copy is missing, under the entry's Envoy-Log-Id.",
    },
    {
      name: "log_time",
      go: "LogTime",
      kind: "time",
      onlyWith: ["reason", "copy_missing"],
      doc: "When the log stored that message, in nanoseconds since 1970.",
    },
    {
      name: "since",
      go: "Since",
      kind: "int",
      doc: "Since when mail may be missing, in milliseconds since 1970: for row_lost, 72 hours before the gap is written (calls v77), and for copy_missing, when the log stored the message.",
    },
  ],
} as const satisfies Forms;

export type CopyBody = FormValue<typeof COPY_WIRE_FORMS, "CopyBody">;
export type RemovalBody = FormValue<typeof COPY_WIRE_FORMS, "RemovalBody">;
export type FanoutGap = FormValue<typeof COPY_WIRE_FORMS, "FanoutGap">;

export const COPY_BODY_MAX_BYTES = formMaxBytes(COPY_WIRE_FORMS, "CopyBody");
export const REMOVAL_BODY_MAX_BYTES = formMaxBytes(COPY_WIRE_FORMS, "RemovalBody");
export const FANOUT_GAP_MAX_BYTES = formMaxBytes(COPY_WIRE_FORMS, "FanoutGap");

function refuseOtherKinds(kind: string): void {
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

export function decodeCopyBody(kind: string, body: string | Uint8Array): CopyBody {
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
export const encodeFanoutGap = (gap: FanoutGap & { readonly reason: FanoutGapReason }): string =>
  encodeForm(COPY_WIRE_FORMS, "FanoutGap", gap, FANOUT_GAP_MAX_BYTES);
