import { utf8Bytes } from "./dispatch-text-rules";
import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import {
  copyId,
  gapDigest,
  gapRangeDigest,
  isPublicationDigestHeader,
  PUBLICATION_DIGEST_HEADER,
  publicationDigest,
  SEQUENCE_MAX,
} from "./envoy-native-digest";
import { SUBJECT_MAX_BYTES } from "./subject";

/**
 * The headers of Envoy's native mailbox copies and of the frames a client takes them in, with the
 * byte budget of each stage a message passes through. The Go twins are in
 * packages/envoy/listenerwire/native (header.go, frame.go and budget.go), and
 * fixtures/envoy-native/frames.json and fixtures/envoy-native/budgets.json are the vectors both
 * run.
 *
 * A copy's header block is rebuilt, never copied: fan-out writes only the headers its builder
 * names, whatever the source's own header block holds, so every copy header block has the fixed
 * bound COPY_HEADER_MAX_BYTES. A frame is either one NATS republished from ENVOY_MAILBOXES, which
 * carries no `Envoy-Frame`, or a service frame that the catch-up or role service published itself
 * with `Envoy-Frame` and the headers NATS sets on a republish. `decodeFrame` tells them apart and
 * refuses a frame that lacks a header its kind needs or carries one its kind does not allow. A
 * gap reaches the reader as a gap, with no field a reader could take for a handled message.
 */

/** The stream that holds every native mailbox copy and republishes the session mailboxes. */
export const ENVOY_MAILBOXES_STREAM = "ENVOY_MAILBOXES";

// The headers NATS sets on a republished message, which a service frame sets itself.
export const NATS_STREAM_HEADER = "Nats-Stream";
export const NATS_SUBJECT_HEADER = "Nats-Subject";
export const NATS_SEQUENCE_HEADER = "Nats-Sequence";
export const NATS_TIME_STAMP_HEADER = "Nats-Time-Stamp";
export const NATS_LAST_SEQUENCE_HEADER = "Nats-Last-Sequence";
// The headers of a copy's publish that NATS reads: its age, its duplicate id and the
// expected-last-subject-sequence check of the fence or of the role mailbox subject.
export const NATS_TTL_HEADER = "Nats-TTL";
export const NATS_MSG_ID_HEADER = "Nats-Msg-Id";
export const NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER = "Nats-Expected-Last-Subject-Sequence";
export const NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_SUBJECT_HEADER =
  "Nats-Expected-Last-Subject-Sequence-Subject";

// The copy's own headers. `Envoy-Origin-Subject` is the original destination subject, once;
// `Envoy-Origin-Project` the project fan-out resolved for the source, empty for none.
export const ORIGIN_SUBJECT_HEADER = "Envoy-Origin-Subject";
export const ORIGIN_PROJECT_HEADER = "Envoy-Origin-Project";
/** The identity of the mailbox stream: on a copy, the stream it was written under; on a service
 *  frame, the stream the service read the copy from. */
export const MAILBOX_STREAM_ID_HEADER = "Envoy-Mailbox-Stream-Id";
export const SOURCE_STREAM_ID_HEADER = "Envoy-Source-Stream-Id";
export const SOURCE_SEQ_HEADER = "Envoy-Source-Seq";
/** A role copy's stored predecessor: a sequence of the current stream history below the copy, or
 *  0 for none, which the role service writes under the leader's last-subject-sequence check. */
export const ROLE_PREDECESSOR_HEADER = "Envoy-Role-Predecessor";
/** A service frame's kind (`catchup` or `role`); a republished frame carries none. */
export const FRAME_HEADER = "Envoy-Frame";
/** A service frame's request: the catch-up request id, or the role lease's holder and epoch
 *  pair. */
export const FRAME_REQUEST_HEADER = "Envoy-Frame-Request";
/** A stored marker's kind (MARKER_KINDS); a data copy carries none. */
export const MARKER_HEADER = "Envoy-Marker";
export const GAP_KIND_HEADER = "Envoy-Gap-Kind";
/** A scalar role gap's covered sequence; a `lost` gap covers its own marker's sequence instead. */
export const GAP_SEQ_HEADER = "Envoy-Gap-Seq";
/** A range role gap's exclusive start. */
export const GAP_FROM_HEADER = "Envoy-Gap-From";
/** A range role gap's inclusive end. */
export const GAP_THROUGH_HEADER = "Envoy-Gap-Through";

/** The age fan-out gives each session copy and marker. */
export const FANOUT_COPY_TTL = "72h";
/** The age the role service gives each role copy: none, since it deletes a role copy only once
 *  the copy is settled. */
export const ROLE_COPY_TTL = "never";
/** The `Nats-Msg-Id` prefix of every fan-out write to ENVOY_MAILBOXES. */
export const FANOUT_MSG_ID_PREFIX = "envoy-fanout:";
/** The `Nats-Msg-Id` prefix of a role copy, before its publication digest. */
export const ROLE_COPY_MSG_ID_PREFIX = "role-copy:";

export const FRAME_KINDS = ["republished", "catchup", "role"] as const;
export type FrameKind = (typeof FRAME_KINDS)[number];
/** The kinds a service frame names in `Envoy-Frame`. */
export const SERVICE_FRAME_KINDS = ["catchup", "role"] as const;
export type ServiceFrameKind = (typeof SERVICE_FRAME_KINDS)[number];
export const MAILBOX_KINDS = ["session", "role"] as const;
export type MailboxKind = (typeof MAILBOX_KINDS)[number];
export const FRAME_ITEM_TYPES = ["copy", "marker", "gap"] as const;
export const MARKER_KINDS = ["registration", "rebuild_complete", "gap"] as const;
export type MarkerKind = (typeof MARKER_KINDS)[number];
/** The gap kinds a session mailbox's gap marker names. */
export const SESSION_GAP_KINDS = ["retention", "stream_replaced", "repository_withheld"] as const;
/** The gap kinds of a role message, which a role frame, a role catch-up answer or a stored marker
 *  carries. */
export const ROLE_GAP_KINDS = ["expired", "lost", "retention"] as const;
/** The kinds a catch-up answer's `gap` names. */
export const CATCHUP_GAP_KINDS = ["retention", "stream_replaced", "expired", "lost"] as const;
export type GapKind =
  | (typeof SESSION_GAP_KINDS)[number]
  | (typeof ROLE_GAP_KINDS)[number]
  | (typeof CATCHUP_GAP_KINDS)[number];
export const GAP_FORMS = ["scalar", "range"] as const;
/** Why a frame, or the stored copy a frame is built from, was refused, beside the header named. */
export const FRAME_REFUSAL_REASONS = [
  "missing_header",
  "forbidden_header",
  "duplicate_header",
  "invalid_header",
] as const;
export type FrameRefusalReason = (typeof FRAME_REFUSAL_REASONS)[number];

/** The longest mailbox or source stream identity, in bytes. Today's identities are 32 lowercase
 *  hexadecimal characters (the listener's `id.New` and `deployedStreamID`), which leaves an
 *  operator's identity room. */
export const STREAM_ID_MAX_BYTES = 64;
/** The longest project key: PROJECT_KEY_PATTERN, an uppercase letter and at most 9 more. */
export const PROJECT_KEY_MAX_BYTES = 10;
/** JetStream's header limit: it stores a header block's length in 16 bits, and refuses a longer
 *  block. */
export const JETSTREAM_HEADER_MAX_BYTES = 65535;
/** The largest sequence a JSON body carries as a number: 2^53 - 1, the largest integer a
 *  JavaScript number holds exactly, so both languages read the same value. */
export const JSON_SEQUENCE_MAX = 2 ** 53 - 1;

// The native subjects these headers name. The subject builders own them; these private copies
// keep this module's checks standing on their own.
const SESSION_MAILBOX_PREFIX = "notifications.envoy.mailbox.session.";
const ROLE_MAILBOX_PREFIX = "notifications.envoy.mailbox.role.";
const MAILBOX_FENCE_PREFIX = "notifications.envoy.mailbox.fence.";

const LONE_SURROGATE = /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/;
/** A mailbox or source stream identity: 1 to STREAM_ID_MAX_BYTES letters, digits, `.`, `_` or
 *  `-`, none of which a header value or a JSON string escapes. */
export const STREAM_ID_PATTERN = new RegExp(`^[A-Za-z0-9._-]{1,${STREAM_ID_MAX_BYTES}}$`);
const DECIMAL = /^(0|[1-9][0-9]*)$/;
const REQUEST_ID = /^[0-9a-f]{32}$/;
// One subject token: no `.`, `*` or `>`, nothing Go's unicode.IsSpace reports (go-blank.ts) and
// no control character.
const SUBJECT_TOKEN =
  /^[^.*>\t\n\v\f\r \u0085\u00A0\u1680\u2000-\u200A\u2028\u2029\u202F\u205F\u3000\p{Cc}]+$/u;
const HEADER_NAME = /^[!-9;-~]+$/;
const TIME_STAMP = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{0,8}[1-9]))?Z$/;
const DIGITS_U64 = SEQUENCE_MAX.toString().length;
const NS_PER_SECOND = 1_000_000_000n;
const INT64_MAX = 2n ** 63n - 1n;

/** One header block, in order: each entry a name and one value. */
export type NativeHeaders = readonly (readonly [name: string, value: string])[];

export interface FrameRefusal {
  readonly reason: FrameRefusalReason;
  readonly header: string;
}

export type FrameResult<T> =
  | { readonly ok: true; readonly value: T }
  | { readonly ok: false; readonly refusal: FrameRefusal };

/** Whether `value` is a mailbox or source stream identity (STREAM_ID_PATTERN). */
export function isStreamId(value: string): boolean {
  return STREAM_ID_PATTERN.test(value);
}

function isSubjectToken(value: string): boolean {
  return SUBJECT_TOKEN.test(value) && !LONE_SURROGATE.test(value);
}

/** Whether `value` is an `Envoy-Origin-Project`: empty for a source of no project, else a
 *  project key. */
function isOriginProject(value: string): boolean {
  return value === "" || PROJECT_KEY_PATTERN.test(value);
}

function isOriginSubject(value: string): boolean {
  if (value === "" || utf8Bytes(value) > SUBJECT_MAX_BYTES || LONE_SURROGATE.test(value)) {
    return false;
  }
  return value.split(".").every(isSubjectToken);
}

/** The mailbox kind of a mailbox subject, or undefined for any other subject: a session mailbox
 *  `notifications.envoy.mailbox.session.<sid>.<ctx>` or a role mailbox
 *  `notifications.envoy.mailbox.role.<project>.<role>`, at most SUBJECT_MAX_BYTES bytes. */
function mailboxKindOf(subject: string): MailboxKind | undefined {
  if (utf8Bytes(subject) > SUBJECT_MAX_BYTES) return undefined;
  let kind: MailboxKind;
  let rest: string;
  if (subject.startsWith(SESSION_MAILBOX_PREFIX)) {
    kind = "session";
    rest = subject.slice(SESSION_MAILBOX_PREFIX.length);
  } else if (subject.startsWith(ROLE_MAILBOX_PREFIX)) {
    kind = "role";
    rest = subject.slice(ROLE_MAILBOX_PREFIX.length);
  } else {
    return undefined;
  }
  const tokens = rest.split(".");
  return tokens.length === 2 && tokens.every(isSubjectToken) ? kind : undefined;
}

/** A sequence's header value: decimal, no sign and no leading zero, at most SEQUENCE_MAX. */
export function formatSequence(seq: bigint): string {
  if (seq < 0n || seq > SEQUENCE_MAX) throw new RangeError(`${seq} is not a sequence`);
  return seq.toString();
}

/** The sequence a header value names, or undefined for anything but `formatSequence`'s form. */
export function parseSequence(value: string): bigint | undefined {
  if (!DECIMAL.test(value) || value.length > DIGITS_U64) return undefined;
  const seq = BigInt(value);
  return seq <= SEQUENCE_MAX ? seq : undefined;
}

function pad(value: number, width: number): string {
  return value.toString().padStart(width, "0");
}

// Days since 1970-01-01 to a proleptic Gregorian date, and back (the civil-days algorithm).
function civilFromDays(days: number): [number, number, number] {
  const z = days + 719468;
  const era = Math.floor(z / 146097);
  const doe = z - era * 146097;
  const yoe = Math.floor(
    (doe - Math.floor(doe / 1460) + Math.floor(doe / 36524) - Math.floor(doe / 146096)) / 365
  );
  const doy = doe - (365 * yoe + Math.floor(yoe / 4) - Math.floor(yoe / 100));
  const mp = Math.floor((5 * doy + 2) / 153);
  const day = doy - Math.floor((153 * mp + 2) / 5) + 1;
  const month = mp < 10 ? mp + 3 : mp - 9;
  return [yoe + era * 400 + (month <= 2 ? 1 : 0), month, day];
}

function daysFromCivil(year: number, month: number, day: number): number {
  const y = month <= 2 ? year - 1 : year;
  const era = Math.floor(y / 400);
  const yoe = y - era * 400;
  const doy = Math.floor((153 * (month > 2 ? month - 3 : month + 9) + 2) / 5) + day - 1;
  const doe = yoe * 365 + Math.floor(yoe / 4) - Math.floor(yoe / 100) + doy;
  return era * 146097 + doe - 719468;
}

/**
 * A stored time, in nanoseconds since the Unix epoch, as NATS writes `Nats-Time-Stamp` on a
 * republish: Go's `time.RFC3339Nano` in UTC, so the fraction drops its trailing zeros and is left
 * out when it is zero (`2026-12-11T22:37:00.1234Z`, `2026-12-11T22:37:00Z`). The time is from the
 * epoch to the largest a signed 64-bit nanosecond count holds, as a stream stores it.
 */
export function formatNatsTimeStamp(ns: bigint): string {
  if (ns < 0n || ns > INT64_MAX) throw new RangeError(`${ns} ns is no stored time`);
  const seconds = ns / NS_PER_SECOND;
  const fraction = ns % NS_PER_SECOND;
  const [year, month, day] = civilFromDays(Number(seconds / 86400n));
  const second = Number(seconds % 86400n);
  let text = `${pad(year, 4)}-${pad(month, 2)}-${pad(day, 2)}T${pad(Math.floor(second / 3600), 2)}:${pad(Math.floor((second % 3600) / 60), 2)}:${pad(second % 60, 2)}`;
  if (fraction > 0n) text += `.${fraction.toString().padStart(9, "0").replace(/0+$/, "")}`;
  return `${text}Z`;
}

/** The nanoseconds a `Nats-Time-Stamp` names, or undefined for any text `formatNatsTimeStamp`
 *  does not write. */
export function parseNatsTimeStamp(value: string): bigint | undefined {
  const match = TIME_STAMP.exec(value);
  if (match === null) return undefined;
  const [year, month, day, hour, minute, second] = match.slice(1, 7).map(Number) as [
    number,
    number,
    number,
    number,
    number,
    number,
  ];
  if (month < 1 || month > 12 || hour > 23 || minute > 59 || second > 59 || day < 1) {
    return undefined;
  }
  const monthDays =
    daysFromCivil(month === 12 ? year + 1 : year, month === 12 ? 1 : month + 1, 1) -
    daysFromCivil(year, month, 1);
  if (day > monthDays) return undefined;
  const fraction = BigInt((match[7] ?? "").padEnd(9, "0"));
  const seconds =
    BigInt(daysFromCivil(year, month, day)) * 86400n + BigInt(hour * 3600 + minute * 60 + second);
  const ns = seconds * NS_PER_SECOND + fraction;
  if (ns < 0n || ns > INT64_MAX) return undefined;
  return ns;
}

function headerLineBytes(name: string, valueBytes: number): number {
  return utf8Bytes(name) + 2 + valueBytes + 2;
}

// `NATS/1.0\r\n` before the lines and `\r\n` after them.
const HEADER_PREAMBLE_BYTES = 10;
const HEADER_END_BYTES = 2;

/**
 * The header block NATS sends for `headers`: `NATS/1.0\r\n`, one `Name: value\r\n` line for
 * each entry in order, then `\r\n`. A name is printable ASCII without a colon; a value holds no
 * carriage return or line feed.
 */
export function encodeHeaderBlock(headers: NativeHeaders): string {
  let block = "NATS/1.0\r\n";
  for (const [name, value] of headers) {
    if (!HEADER_NAME.test(name)) throw new TypeError(`${JSON.stringify(name)} is no header name`);
    if (/[\r\n]/.test(value)) throw new TypeError(`header ${name} holds a line break`);
    block += `${name}: ${value}\r\n`;
  }
  return `${block}\r\n`;
}

/** The UTF-8 bytes of `encodeHeaderBlock(headers)`. */
export function headerBlockBytes(headers: NativeHeaders): number {
  return utf8Bytes(encodeHeaderBlock(headers));
}

/**
 * The exact encoded maximum of a fan-out session copy's header block, each line at its longest:
 * `Nats-TTL: 72h`; `Nats-Msg-Id` with the copy id and a retry nonce; the mailbox fence's
 * expected last sequence (a sequence of at most 20 digits) and its subject (the fence prefix and a
 * partition of at most 20 digits); `Envoy-Publication-Digest` (64 hex); `Envoy-Origin-Subject` at
 * SUBJECT_MAX_BYTES; `Envoy-Origin-Project` at PROJECT_KEY_MAX_BYTES; the mailbox and source
 * stream identities at STREAM_ID_MAX_BYTES; and the source sequence at 20 digits.
 */
export const FANOUT_COPY_HEADER_MAX_BYTES =
  HEADER_PREAMBLE_BYTES +
  headerLineBytes(NATS_TTL_HEADER, FANOUT_COPY_TTL.length) +
  // envoy-fanout:<copy id>:<nonce>, the longer of the two forms.
  headerLineBytes(NATS_MSG_ID_HEADER, FANOUT_MSG_ID_PREFIX.length + 64 + 1 + 32) +
  headerLineBytes(NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER, DIGITS_U64) +
  headerLineBytes(
    NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_SUBJECT_HEADER,
    MAILBOX_FENCE_PREFIX.length + DIGITS_U64
  ) +
  headerLineBytes(PUBLICATION_DIGEST_HEADER, 64) +
  headerLineBytes(ORIGIN_SUBJECT_HEADER, SUBJECT_MAX_BYTES) +
  headerLineBytes(ORIGIN_PROJECT_HEADER, PROJECT_KEY_MAX_BYTES) +
  headerLineBytes(MAILBOX_STREAM_ID_HEADER, STREAM_ID_MAX_BYTES) +
  headerLineBytes(SOURCE_STREAM_ID_HEADER, STREAM_ID_MAX_BYTES) +
  headerLineBytes(SOURCE_SEQ_HEADER, DIGITS_U64) +
  HEADER_END_BYTES;

/**
 * The exact encoded maximum of a role copy's header block: `Nats-TTL: never`; `Nats-Msg-Id`
 * `role-copy:` and the publication digest; the role mailbox subject's expected last sequence and
 * `Envoy-Role-Predecessor`, the same sequence, each at 20 digits; and the digest, origin subject,
 * origin project and mailbox stream identity at their longest, as on a session copy.
 */
export const ROLE_COPY_HEADER_MAX_BYTES =
  HEADER_PREAMBLE_BYTES +
  headerLineBytes(NATS_TTL_HEADER, ROLE_COPY_TTL.length) +
  headerLineBytes(NATS_MSG_ID_HEADER, ROLE_COPY_MSG_ID_PREFIX.length + 64) +
  headerLineBytes(NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER, DIGITS_U64) +
  headerLineBytes(PUBLICATION_DIGEST_HEADER, 64) +
  headerLineBytes(ORIGIN_SUBJECT_HEADER, SUBJECT_MAX_BYTES) +
  headerLineBytes(ORIGIN_PROJECT_HEADER, PROJECT_KEY_MAX_BYTES) +
  headerLineBytes(MAILBOX_STREAM_ID_HEADER, STREAM_ID_MAX_BYTES) +
  headerLineBytes(ROLE_PREDECESSOR_HEADER, DIGITS_U64) +
  HEADER_END_BYTES;

/** The exact encoded maximum of any copy's header block: the larger of the two writers' forms.
 *  With the source limit (ENVOY_NOTIFICATIONS' `max_msg_size`) it sets ENVOY_MAILBOXES'
 *  `max_msg_size` (`mailboxMaxMsgSize`). */
export const COPY_HEADER_MAX_BYTES = Math.max(
  FANOUT_COPY_HEADER_MAX_BYTES,
  ROLE_COPY_HEADER_MAX_BYTES
);

/** Whether a copy header block of `bytes` encoded bytes keeps the bound. */
export function copyHeaderFits(bytes: number): boolean {
  return bytes <= COPY_HEADER_MAX_BYTES;
}

/** The five headers NATS adds when it republishes a stored copy, at their longest:
 *  `Nats-Stream: ENVOY_MAILBOXES`, `Nats-Subject` at SUBJECT_MAX_BYTES, `Nats-Sequence` and
 *  `Nats-Last-Sequence` at 20 digits, and `Nats-Time-Stamp` at its longest RFC 3339 form, 30
 *  characters with nine fraction digits. */
export const REPUBLISH_HEADER_GROWTH_BYTES =
  headerLineBytes(NATS_STREAM_HEADER, ENVOY_MAILBOXES_STREAM.length) +
  headerLineBytes(NATS_SUBJECT_HEADER, SUBJECT_MAX_BYTES) +
  headerLineBytes(NATS_SEQUENCE_HEADER, DIGITS_U64) +
  headerLineBytes(NATS_TIME_STAMP_HEADER, "2006-01-02T15:04:05.999999999Z".length) +
  headerLineBytes(NATS_LAST_SEQUENCE_HEADER, DIGITS_U64);

/** The longest role holder a role frame's request names: a session id is one token of a subject,
 *  so it is at most SUBJECT_MAX_BYTES bytes. */
const ROLE_HOLDER_MAX_BYTES = SUBJECT_MAX_BYTES;

function serviceFrameHeaderMax(kind: ServiceFrameKind, copyEnvoyBytes: number): number {
  const request = kind === "catchup" ? 32 : ROLE_HOLDER_MAX_BYTES + 1 + DIGITS_U64 + 1 + DIGITS_U64;
  return (
    HEADER_PREAMBLE_BYTES +
    REPUBLISH_HEADER_GROWTH_BYTES +
    headerLineBytes(MAILBOX_STREAM_ID_HEADER, STREAM_ID_MAX_BYTES) +
    headerLineBytes(FRAME_HEADER, kind.length) +
    headerLineBytes(FRAME_REQUEST_HEADER, request) +
    copyEnvoyBytes +
    HEADER_END_BYTES
  );
}

// The `Envoy-` lines of a stored data copy that a service frame carries over, at their longest:
// a data copy's are longer than any marker's, which holds no origin subject.
const SESSION_COPY_ENVOY_BYTES =
  headerLineBytes(PUBLICATION_DIGEST_HEADER, 64) +
  headerLineBytes(ORIGIN_SUBJECT_HEADER, SUBJECT_MAX_BYTES) +
  headerLineBytes(ORIGIN_PROJECT_HEADER, PROJECT_KEY_MAX_BYTES) +
  headerLineBytes(SOURCE_STREAM_ID_HEADER, STREAM_ID_MAX_BYTES) +
  headerLineBytes(SOURCE_SEQ_HEADER, DIGITS_U64);
const ROLE_COPY_ENVOY_BYTES =
  headerLineBytes(PUBLICATION_DIGEST_HEADER, 64) +
  headerLineBytes(ORIGIN_SUBJECT_HEADER, SUBJECT_MAX_BYTES) +
  headerLineBytes(ORIGIN_PROJECT_HEADER, PROJECT_KEY_MAX_BYTES) +
  headerLineBytes(ROLE_PREDECESSOR_HEADER, DIGITS_U64);

/**
 * The exact encoded maximum of a service frame's header block: the five republish headers at
 * their longest, `Envoy-Mailbox-Stream-Id`, `Envoy-Frame` and `Envoy-Frame-Request`, and the
 * stored copy's `Envoy-` lines, the largest of a catch-up frame of a session copy, a catch-up
 * frame of a role copy and a role frame of a role copy whose holder is at its longest.
 */
export const SERVICE_FRAME_HEADER_MAX_BYTES = Math.max(
  serviceFrameHeaderMax("catchup", SESSION_COPY_ENVOY_BYTES),
  serviceFrameHeaderMax("catchup", ROLE_COPY_ENVOY_BYTES),
  serviceFrameHeaderMax("role", ROLE_COPY_ENVOY_BYTES)
);

function checkSourceLimit(sourceLimit: number): void {
  if (!Number.isSafeInteger(sourceLimit) || sourceLimit < 1) {
    throw new RangeError(`source limit ${sourceLimit} is not a positive byte count`);
  }
}

/** ENVOY_MAILBOXES' `max_msg_size` for the source limit (ENVOY_NOTIFICATIONS' `max_msg_size`,
 *  the largest source it admits, header block and body together): a copy is its rebuilt header
 *  block and the source's body, which the source limit bounds. */
export function mailboxMaxMsgSize(sourceLimit: number): number {
  checkSourceLimit(sourceLimit);
  return COPY_HEADER_MAX_BYTES + sourceLimit;
}

/** The largest message NATS republishes from ENVOY_MAILBOXES: a session copy at the mailbox limit
 *  and the five headers NATS adds. */
export function republishedFrameMaxBytes(sourceLimit: number): number {
  return mailboxMaxMsgSize(sourceLimit) + REPUBLISH_HEADER_GROWTH_BYTES;
}

/** The largest service frame: its header block at SERVICE_FRAME_HEADER_MAX_BYTES and the stored
 *  copy's body, which the source limit bounds. */
export function serviceFrameMaxBytes(sourceLimit: number): number {
  checkSourceLimit(sourceLimit);
  return SERVICE_FRAME_HEADER_MAX_BYTES + sourceLimit;
}

/** A fan-out session copy: the source as fan-out read it, and where the copy goes. */
export interface FanoutCopyInput {
  /** The source's subject, its original destination: `Envoy-Origin-Subject` and the digest's
   *  destination subject. */
  readonly sourceSubject: string;
  readonly sourceStreamId: string;
  readonly sourceSeq: bigint;
  /** The source's own header block, which the copy carries none of. */
  readonly sourceHeaders: NativeHeaders;
  /** The source's stated sender and publication id. */
  readonly sender: string;
  readonly publicationId: string;
  /** The project fan-out resolved for the source, empty for none. */
  readonly originProject: string;
  readonly mailboxSubject: string;
  readonly mailboxStreamId: string;
  /** The partition whose mailbox fence the publish checks, and the fence's sequence. */
  readonly fencePartition: bigint;
  readonly fenceSeq: bigint;
  /** The retry nonce fan-out recorded before a publish under its copy id and a nonce: 32
   *  lowercase hex characters. */
  readonly nonce?: string;
}

/** A role copy the role service stores on a role mailbox. */
export interface RoleCopyInput {
  /** The send's original destination subject. */
  readonly originSubject: string;
  readonly sender: string;
  readonly publicationId: string;
  readonly originProject: string;
  readonly mailboxSubject: string;
  readonly mailboxStreamId: string;
  /** The role mailbox subject's last sequence, which the publish expects and the copy stores as
   *  its predecessor; 0 when the subject holds none. */
  readonly predecessor: bigint;
}

function checkCopyCommon(originSubject: string, originProject: string, mailboxStreamId: string) {
  if (!isOriginSubject(originSubject)) throw new TypeError("the origin subject is no subject");
  if (!isOriginProject(originProject)) {
    throw new TypeError("the origin project is neither empty nor a project key");
  }
  if (!isStreamId(mailboxStreamId)) throw new TypeError("the mailbox stream id is no stream id");
}

/**
 * The header block fan-out writes on a session copy, in this order: `Nats-TTL: 72h`,
 * `Nats-Msg-Id: envoy-fanout:<copy id>` (with `:<nonce>` on a retry under a nonce), the mailbox
 * fence's `Nats-Expected-Last-Subject-Sequence` and `Nats-Expected-Last-Subject-Sequence-Subject`,
 * `Envoy-Publication-Digest`, `Envoy-Origin-Subject`, `Envoy-Origin-Project`,
 * `Envoy-Mailbox-Stream-Id`, `Envoy-Source-Stream-Id` and `Envoy-Source-Seq`. It computes the
 * digest from the stated sender, the publication id and the source subject, and takes nothing
 * from the source's headers, a source-supplied `Envoy-Publication-Digest` included, so the block
 * keeps FANOUT_COPY_HEADER_MAX_BYTES whatever the source held.
 */
export function buildFanoutCopyHeader(input: FanoutCopyInput): NativeHeaders {
  checkCopyCommon(input.sourceSubject, input.originProject, input.mailboxStreamId);
  if (mailboxKindOf(input.mailboxSubject) !== "session") {
    throw new TypeError("a fan-out copy goes to a session mailbox");
  }
  if (!isStreamId(input.sourceStreamId))
    throw new TypeError("the source stream id is no stream id");
  if (input.sourceSeq < 1n) throw new RangeError("a source is stored at a sequence above 0");
  if (input.nonce !== undefined && !REQUEST_ID.test(input.nonce)) {
    throw new TypeError("a retry nonce is 32 lowercase hex characters");
  }
  const digest = publicationDigest(input.sender, input.publicationId, input.sourceSubject);
  const id = copyId(digest, input.mailboxSubject);
  return [
    [NATS_TTL_HEADER, FANOUT_COPY_TTL],
    [
      NATS_MSG_ID_HEADER,
      `${FANOUT_MSG_ID_PREFIX}${id}${input.nonce === undefined ? "" : `:${input.nonce}`}`,
    ],
    [NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER, formatSequence(input.fenceSeq)],
    [
      NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_SUBJECT_HEADER,
      `${MAILBOX_FENCE_PREFIX}${formatSequence(input.fencePartition)}`,
    ],
    [PUBLICATION_DIGEST_HEADER, digest],
    [ORIGIN_SUBJECT_HEADER, input.sourceSubject],
    [ORIGIN_PROJECT_HEADER, input.originProject],
    [MAILBOX_STREAM_ID_HEADER, input.mailboxStreamId],
    [SOURCE_STREAM_ID_HEADER, input.sourceStreamId],
    [SOURCE_SEQ_HEADER, formatSequence(input.sourceSeq)],
  ];
}

/**
 * The header block the role service writes on a role copy, in this order: `Nats-TTL: never`,
 * `Nats-Msg-Id: role-copy:<publication digest>`, `Nats-Expected-Last-Subject-Sequence` (the
 * predecessor), `Envoy-Publication-Digest`, `Envoy-Origin-Subject`, `Envoy-Origin-Project`,
 * `Envoy-Mailbox-Stream-Id` and `Envoy-Role-Predecessor`. The expectation makes the store land
 * only directly after its predecessor, so concurrent stores by two replicas keep stored order.
 */
export function buildRoleCopyHeader(input: RoleCopyInput): NativeHeaders {
  checkCopyCommon(input.originSubject, input.originProject, input.mailboxStreamId);
  if (mailboxKindOf(input.mailboxSubject) !== "role") {
    throw new TypeError("a role copy goes to a role mailbox");
  }
  const digest = publicationDigest(input.sender, input.publicationId, input.originSubject);
  const predecessor = formatSequence(input.predecessor);
  return [
    [NATS_TTL_HEADER, ROLE_COPY_TTL],
    [NATS_MSG_ID_HEADER, `${ROLE_COPY_MSG_ID_PREFIX}${digest}`],
    [NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER, predecessor],
    [PUBLICATION_DIGEST_HEADER, digest],
    [ORIGIN_SUBJECT_HEADER, input.originSubject],
    [ORIGIN_PROJECT_HEADER, input.originProject],
    [MAILBOX_STREAM_ID_HEADER, input.mailboxStreamId],
    [ROLE_PREDECESSOR_HEADER, predecessor],
  ];
}

/** A data copy as a frame carries it. */
export interface FrameCopy {
  readonly publication_digest: string;
  readonly origin_subject: string;
  readonly origin_project: string;
  /** A session copy's source; a role copy has none. */
  readonly source_stream_id?: string;
  readonly source_seq?: bigint;
}

/**
 * A gap as a frame carries it, which names no publication digest, so no reader can take it for a
 * handled message. A session mailbox's gap names only its kind. A role gap names its form and its
 * gap digest: a scalar gap its covered sequence (a `lost` gap's is its own marker's sequence), a
 * range gap the descriptor's interval (`from`, `through`].
 */
export interface FrameGap {
  readonly kind: GapKind;
  readonly form?: (typeof GAP_FORMS)[number];
  readonly covered_seq?: bigint;
  readonly from?: bigint;
  readonly through?: bigint;
  readonly digest?: string;
}

export type FrameItem =
  | { readonly type: "copy"; readonly copy: FrameCopy }
  | { readonly type: "marker"; readonly marker: "registration" | "rebuild_complete" }
  | { readonly type: "gap"; readonly gap: FrameGap };

export interface RoleFrameRequest {
  readonly holder: string;
  readonly holder_generation: bigint;
  readonly holder_epoch: bigint;
}

/** A frame `decodeFrame` took. */
export interface NativeFrame {
  readonly kind: FrameKind;
  readonly mailbox: MailboxKind;
  /** `Nats-Subject`: the stored copy's mailbox subject. */
  readonly subject: string;
  readonly sequence: bigint;
  readonly stored_at_ns: bigint;
  /** `Nats-Last-Sequence`: NATS's subject predecessor on a republished frame, the request chain's
   *  previous frame on a catch-up frame, the copy's stored predecessor on a role frame. */
  readonly last_sequence: bigint;
  readonly mailbox_stream_id: string;
  readonly catchup_request_id?: string;
  readonly role_request?: RoleFrameRequest;
  /** A role mailbox item's stored `Envoy-Role-Predecessor`. */
  readonly role_predecessor?: bigint;
  readonly item: FrameItem;
}

class Refused extends Error {
  constructor(readonly refusal: FrameRefusal) {
    super(`${refusal.reason} ${refusal.header}`);
  }
}

function refuse(reason: FrameRefusalReason, header: string): never {
  throw new Refused({ reason, header });
}

const REPUBLISH_KEPT = [
  NATS_TTL_HEADER,
  NATS_MSG_ID_HEADER,
  NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER,
  NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_SUBJECT_HEADER,
];
const FRAME_HEADERS = [
  NATS_STREAM_HEADER,
  NATS_SUBJECT_HEADER,
  NATS_SEQUENCE_HEADER,
  NATS_TIME_STAMP_HEADER,
  NATS_LAST_SEQUENCE_HEADER,
  ...REPUBLISH_KEPT,
];
const GAP_HEADERS = [GAP_KIND_HEADER, GAP_SEQ_HEADER, GAP_FROM_HEADER, GAP_THROUGH_HEADER];
/** The stored copy's `Envoy-` headers a service frame carries over, in the order it writes them. */
const ITEM_HEADERS = [
  PUBLICATION_DIGEST_HEADER,
  ORIGIN_SUBJECT_HEADER,
  ORIGIN_PROJECT_HEADER,
  SOURCE_STREAM_ID_HEADER,
  SOURCE_SEQ_HEADER,
  ROLE_PREDECESSOR_HEADER,
  MARKER_HEADER,
  ...GAP_HEADERS,
];
const COPY_ONLY_HEADERS = [
  ORIGIN_SUBJECT_HEADER,
  ORIGIN_PROJECT_HEADER,
  SOURCE_STREAM_ID_HEADER,
  SOURCE_SEQ_HEADER,
];

/** The headers by name, refusing a name that holds two values: the smallest such name, so both
 *  languages name the same one. */
function headerMap(headers: NativeHeaders): Map<string, string> {
  const map = new Map<string, string>();
  let duplicate: string | undefined;
  for (const [name, value] of headers) {
    if (map.has(name) && (duplicate === undefined || name < duplicate)) duplicate = name;
    map.set(name, value);
  }
  if (duplicate !== undefined) refuse("duplicate_header", duplicate);
  return map;
}

function required(map: Map<string, string>, name: string): string {
  const value = map.get(name);
  if (value === undefined) refuse("missing_header", name);
  return value;
}

function forbid(map: Map<string, string>, names: readonly string[]): void {
  for (const name of names) {
    if (map.has(name)) refuse("forbidden_header", name);
  }
}

function requiredSequence(map: Map<string, string>, name: string): bigint {
  const seq = parseSequence(required(map, name));
  if (seq === undefined) refuse("invalid_header", name);
  return seq;
}

function requiredValue(map: Map<string, string>, name: string, valid: (value: string) => boolean) {
  const value = required(map, name);
  if (!valid(value)) refuse("invalid_header", name);
  return value;
}

function parseRoleRequest(value: string): RoleFrameRequest | undefined {
  const parts = value.split(".");
  if (parts.length !== 3) return undefined;
  const [holder, generation, epoch] = parts as [string, string, string];
  const holderGeneration = parseSequence(generation);
  const holderEpoch = parseSequence(epoch);
  if (
    !isSubjectToken(holder) ||
    utf8Bytes(holder) > ROLE_HOLDER_MAX_BYTES ||
    holderGeneration === undefined ||
    holderEpoch === undefined
  ) {
    return undefined;
  }
  return { holder, holder_generation: holderGeneration, holder_epoch: holderEpoch };
}

/** The item a stored copy's `Envoy-` headers describe, and a role mailbox item's predecessor. */
function readItem(
  map: Map<string, string>,
  mailbox: MailboxKind,
  subject: string,
  sequence: bigint,
  streamId: string
): { item: FrameItem; rolePredecessor?: bigint } {
  let rolePredecessor: bigint | undefined;
  if (mailbox === "role") {
    rolePredecessor = requiredSequence(map, ROLE_PREDECESSOR_HEADER);
    if (rolePredecessor >= sequence) refuse("invalid_header", ROLE_PREDECESSOR_HEADER);
  } else {
    forbid(map, [ROLE_PREDECESSOR_HEADER]);
  }
  const marker = map.get(MARKER_HEADER);
  if (marker === undefined) {
    forbid(map, GAP_HEADERS);
    const copy: FrameCopy = {
      publication_digest: requiredValue(map, PUBLICATION_DIGEST_HEADER, isPublicationDigestHeader),
      origin_subject: requiredValue(map, ORIGIN_SUBJECT_HEADER, isOriginSubject),
      origin_project: requiredValue(map, ORIGIN_PROJECT_HEADER, isOriginProject),
    };
    if (mailbox === "role") {
      forbid(map, [SOURCE_STREAM_ID_HEADER, SOURCE_SEQ_HEADER]);
      return { item: { type: "copy", copy }, rolePredecessor };
    }
    const sourceStreamId = requiredValue(map, SOURCE_STREAM_ID_HEADER, isStreamId);
    const sourceSeq = requiredSequence(map, SOURCE_SEQ_HEADER);
    if (sourceSeq < 1n) refuse("invalid_header", SOURCE_SEQ_HEADER);
    return {
      item: {
        type: "copy",
        copy: { ...copy, source_stream_id: sourceStreamId, source_seq: sourceSeq },
      },
      rolePredecessor,
    };
  }
  // A role mailbox holds role copies and the role service's gap markers; registration and
  // rebuild markers are fan-out's, in session mailboxes.
  if (
    !(MARKER_KINDS as readonly string[]).includes(marker) ||
    (mailbox === "role" && marker !== "gap")
  ) {
    refuse("invalid_header", MARKER_HEADER);
  }
  forbid(map, COPY_ONLY_HEADERS);
  // A role gap marker may keep the digest its id is made from; no other marker names one.
  if (mailbox === "role") {
    const digest = map.get(PUBLICATION_DIGEST_HEADER);
    if (digest !== undefined && !isPublicationDigestHeader(digest)) {
      refuse("invalid_header", PUBLICATION_DIGEST_HEADER);
    }
  } else {
    forbid(map, [PUBLICATION_DIGEST_HEADER]);
  }
  if (marker !== "gap") {
    forbid(map, GAP_HEADERS);
    return {
      item: { type: "marker", marker: marker as "registration" | "rebuild_complete" },
      rolePredecessor,
    };
  }
  const kinds: readonly string[] = mailbox === "session" ? SESSION_GAP_KINDS : ROLE_GAP_KINDS;
  const kind = requiredValue(map, GAP_KIND_HEADER, (value) => kinds.includes(value)) as GapKind;
  if (mailbox === "session") {
    forbid(map, [GAP_SEQ_HEADER, GAP_FROM_HEADER, GAP_THROUGH_HEADER]);
    return { item: { type: "gap", gap: { kind } }, rolePredecessor };
  }
  if (kind === "lost") {
    // A lost marker stands for a message outside the current history: its own sequence is the
    // only current coordinate, never the old one.
    forbid(map, [GAP_SEQ_HEADER, GAP_FROM_HEADER, GAP_THROUGH_HEADER]);
    return {
      item: { type: "gap", gap: scalarGap(kind, subject, streamId, sequence) },
      rolePredecessor,
    };
  }
  if (kind === "retention" && (map.has(GAP_FROM_HEADER) || map.has(GAP_THROUGH_HEADER))) {
    forbid(map, [GAP_SEQ_HEADER]);
    const from = requiredSequence(map, GAP_FROM_HEADER);
    const through = requiredSequence(map, GAP_THROUGH_HEADER);
    if (from >= through) refuse("invalid_header", GAP_THROUGH_HEADER);
    const gap: FrameGap = {
      kind,
      form: "range",
      from,
      through,
      digest: gapRangeDigest(subject, streamId, from, through),
    };
    return { item: { type: "gap", gap }, rolePredecessor };
  }
  forbid(map, [GAP_FROM_HEADER, GAP_THROUGH_HEADER]);
  const covered = requiredSequence(map, GAP_SEQ_HEADER);
  if (covered < 1n || covered > sequence) refuse("invalid_header", GAP_SEQ_HEADER);
  return {
    item: { type: "gap", gap: scalarGap(kind, subject, streamId, covered) },
    rolePredecessor,
  };
}

function scalarGap(kind: GapKind, subject: string, streamId: string, covered: bigint): FrameGap {
  return {
    kind,
    form: "scalar",
    covered_seq: covered,
    digest: gapDigest(subject, streamId, covered),
  };
}

function decode(headers: NativeHeaders): NativeFrame {
  const map = headerMap(headers);
  requiredValue(map, NATS_STREAM_HEADER, (value) => value === ENVOY_MAILBOXES_STREAM);
  const frame = map.get(FRAME_HEADER);
  let kind: FrameKind;
  if (frame === undefined) {
    kind = "republished";
    forbid(map, [FRAME_REQUEST_HEADER]);
  } else if ((SERVICE_FRAME_KINDS as readonly string[]).includes(frame)) {
    kind = frame as ServiceFrameKind;
    // A service frame sets no header a copy's publish carries for NATS: its age, its duplicate
    // id and its expectations belong to the stored copy.
    forbid(map, REPUBLISH_KEPT);
  } else {
    refuse("invalid_header", FRAME_HEADER);
  }
  let unknown: string | undefined;
  for (const name of map.keys()) {
    if (name.startsWith("Envoy-") || FRAME_HEADERS.includes(name)) continue;
    if (unknown === undefined || name < unknown) unknown = name;
  }
  if (unknown !== undefined) refuse("forbidden_header", unknown);

  const subject = required(map, NATS_SUBJECT_HEADER);
  const mailbox = mailboxKindOf(subject);
  // Only session mailboxes are republished, and a role frame is a role mailbox's.
  if (
    mailbox === undefined ||
    (kind === "republished" && mailbox !== "session") ||
    (kind === "role" && mailbox !== "role")
  ) {
    refuse("invalid_header", NATS_SUBJECT_HEADER);
  }
  const sequence = requiredSequence(map, NATS_SEQUENCE_HEADER);
  if (sequence < 1n) refuse("invalid_header", NATS_SEQUENCE_HEADER);
  const storedAt = parseNatsTimeStamp(required(map, NATS_TIME_STAMP_HEADER));
  if (storedAt === undefined) refuse("invalid_header", NATS_TIME_STAMP_HEADER);
  const lastSequence = requiredSequence(map, NATS_LAST_SEQUENCE_HEADER);
  if (lastSequence >= sequence) refuse("invalid_header", NATS_LAST_SEQUENCE_HEADER);
  const streamId = requiredValue(map, MAILBOX_STREAM_ID_HEADER, isStreamId);
  let catchupRequestId: string | undefined;
  let roleRequest: RoleFrameRequest | undefined;
  if (kind === "catchup") {
    catchupRequestId = requiredValue(map, FRAME_REQUEST_HEADER, (value) => REQUEST_ID.test(value));
  } else if (kind === "role") {
    roleRequest = parseRoleRequest(required(map, FRAME_REQUEST_HEADER));
    if (roleRequest === undefined) refuse("invalid_header", FRAME_REQUEST_HEADER);
  }
  const { item, rolePredecessor } = readItem(map, mailbox, subject, sequence, streamId);
  // A live role frame's predecessor is its copy's stored one, which witnesses stored order.
  if (kind === "role" && lastSequence !== rolePredecessor) {
    refuse("invalid_header", NATS_LAST_SEQUENCE_HEADER);
  }
  return {
    kind,
    mailbox,
    subject,
    sequence,
    stored_at_ns: storedAt,
    last_sequence: lastSequence,
    mailbox_stream_id: streamId,
    ...(catchupRequestId === undefined ? {} : { catchup_request_id: catchupRequestId }),
    ...(roleRequest === undefined ? {} : { role_request: roleRequest }),
    ...(rolePredecessor === undefined ? {} : { role_predecessor: rolePredecessor }),
    item,
  };
}

function attempt<T>(run: () => T): FrameResult<T> {
  try {
    return { ok: true, value: run() };
  } catch (error) {
    if (error instanceof Refused) return { ok: false, refusal: error.refusal };
    throw error;
  }
}

/**
 * The frame `headers` describe, or the refusal of a frame a client drops and counts. A frame
 * with no `Envoy-Frame` is republished: it may carry the stored copy's `Nats-TTL`, `Nats-Msg-Id`
 * and expectations, and no `Envoy-Frame-Request`. A service frame carries `Envoy-Frame`
 * (`catchup` or `role`) and its request, and none of those four. Every frame carries
 * `Nats-Stream: ENVOY_MAILBOXES`, a mailbox `Nats-Subject`, `Nats-Sequence`, `Nats-Time-Stamp`,
 * `Nats-Last-Sequence` and `Envoy-Mailbox-Stream-Id`; a role mailbox's item its
 * `Envoy-Role-Predecessor`, which a live role frame's `Nats-Last-Sequence` equals. A header of
 * neither family is refused; an `Envoy-` header the contract does not name is passed over, so a
 * writer can add one without breaking a deployed reader.
 */
export function decodeFrame(headers: NativeHeaders): FrameResult<NativeFrame> {
  return attempt(() => decode(headers));
}

/** A stored copy as a service read it. */
export interface StoredCopy {
  readonly subject: string;
  readonly sequence: bigint;
  readonly storedAtNs: bigint;
  readonly headers: NativeHeaders;
}

export type ServiceFrameInput =
  | {
      readonly kind: "catchup";
      readonly stored: StoredCopy;
      /** The identity of the stream the service read the copy from, from ENVOY_MAILBOXES'
       *  metadata at the read, never the stored copy's header. */
      readonly readStreamId: string;
      /** The catch-up request id: 128 random bits as 32 lowercase hex characters. */
      readonly requestId: string;
      /** The mailbox sequence of the request's previous frame, or its start cursor for its first
       *  frame. */
      readonly lastSequence: bigint;
    }
  | {
      readonly kind: "role";
      readonly stored: StoredCopy;
      readonly readStreamId: string;
      readonly holder: string;
      readonly holderGeneration: bigint;
      readonly holderEpoch: bigint;
    };

/**
 * The headers of a service frame of `stored`, in this order: `Nats-Stream: ENVOY_MAILBOXES`,
 * `Nats-Subject`, `Nats-Sequence`, `Nats-Time-Stamp`, `Nats-Last-Sequence`,
 * `Envoy-Mailbox-Stream-Id` (the read stream's), `Envoy-Frame`, `Envoy-Frame-Request`, then the
 * stored copy's own `Envoy-` headers this contract names, unchanged, in ITEM_HEADERS' order. A
 * catch-up frame's `Nats-Last-Sequence` is the request chain's previous frame; a role frame's is
 * the copy's stored `Envoy-Role-Predecessor`, so a role frame of a copy without one is refused. The
 * stored copy's `Nats-` headers and its own `Envoy-Mailbox-Stream-Id` are not carried, nor an
 * `Envoy-` header the contract does not name, so the block keeps SERVICE_FRAME_HEADER_MAX_BYTES.
 * A stored copy the frame's decoder would refuse is refused here, naming the same header.
 */
export function buildServiceFrame(input: ServiceFrameInput): FrameResult<NativeHeaders> {
  return attempt(() => {
    const stored = headerMap(input.stored.headers);
    let lastSequence: bigint;
    let request: string;
    if (input.kind === "catchup") {
      lastSequence = input.lastSequence;
      request = input.requestId;
    } else {
      lastSequence = requiredSequence(stored, ROLE_PREDECESSOR_HEADER);
      request = `${input.holder}.${formatSequence(input.holderGeneration)}.${formatSequence(input.holderEpoch)}`;
    }
    const headers: [string, string][] = [
      [NATS_STREAM_HEADER, ENVOY_MAILBOXES_STREAM],
      [NATS_SUBJECT_HEADER, input.stored.subject],
      [NATS_SEQUENCE_HEADER, formatSequence(input.stored.sequence)],
      [NATS_TIME_STAMP_HEADER, formatNatsTimeStamp(input.stored.storedAtNs)],
      [NATS_LAST_SEQUENCE_HEADER, formatSequence(lastSequence)],
      [MAILBOX_STREAM_ID_HEADER, input.readStreamId],
      [FRAME_HEADER, input.kind],
      [FRAME_REQUEST_HEADER, request],
    ];
    for (const name of ITEM_HEADERS) {
      const value = stored.get(name);
      if (value !== undefined) headers.push([name, value]);
    }
    decode(headers);
    return headers;
  });
}

/** A catch-up answer's `gap`: the first sequence the gap covers and its kind. */
export interface CatchupGap {
  readonly kind: (typeof CATCHUP_GAP_KINDS)[number];
  readonly first_seq: bigint;
}

function isJsonSequence(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

/** A catch-up answer's `gap`, decoded from its parsed JSON: null for none, else `{kind,
 *  first_seq}` with a kind of CATCHUP_GAP_KINDS and a first sequence from 1 to
 *  JSON_SEQUENCE_MAX. Undefined refuses it. */
export function decodeCatchupGap(value: unknown): CatchupGap | null | undefined {
  if (value === null) return null;
  if (typeof value !== "object" || Array.isArray(value)) return undefined;
  const kind = "kind" in value ? value.kind : undefined;
  const firstSeq = "first_seq" in value ? value.first_seq : undefined;
  if (typeof kind !== "string" || !(CATCHUP_GAP_KINDS as readonly string[]).includes(kind)) {
    return undefined;
  }
  if (!isJsonSequence(firstSeq) || firstSeq < 1) return undefined;
  return { kind: kind as CatchupGap["kind"], first_seq: BigInt(firstSeq) };
}

/** The most messages one stored-read page holds: a request's `max` is at most 100. */
export const STORED_READ_PAGE_MAX_ITEMS = 100;
/** The `max_wait_ms` every stored-read answer names. */
export const STORED_READ_MAX_WAIT_MS = 30000;

/** One message of a stored-read page. */
export interface StoredReadItem {
  readonly seq: bigint;
  readonly subject: string;
  readonly stored_at_ns: bigint;
  /** The stored envelope's bytes, which the page carries as standard base64 with padding. */
  readonly envelope: Uint8Array;
}

export interface StoredReadPage {
  readonly stream_id: string;
  readonly messages: readonly StoredReadItem[];
  readonly next_seq: bigint;
  readonly gap: CatchupGap | null;
  readonly bound_ended: boolean;
}

const BASE64 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";

function base64(bytes: Uint8Array): string {
  let text = "";
  for (let i = 0; i < bytes.length; i += 3) {
    const a = bytes[i] as number;
    const b = bytes[i + 1];
    const c = bytes[i + 2];
    text += BASE64[a >> 2];
    text += BASE64[((a & 3) << 4) | ((b ?? 0) >> 4)];
    text += b === undefined ? "=" : BASE64[((b & 15) << 2) | ((c ?? 0) >> 6)];
    text += c === undefined ? "=" : BASE64[c & 63];
  }
  return text;
}

// A JSON string as ECMAScript's JSON.stringify writes it: `"` and `\` escaped, the short escapes
// for backspace, form feed, line feed, carriage return and tab, every other code point below
// U+0020 as \u00xx, and nothing else escaped. At most six bytes stand for one byte of input.
function jsonString(text: string): string {
  if (LONE_SURROGATE.test(text)) throw new TypeError("a JSON string holds a lone surrogate");
  return JSON.stringify(text);
}

function jsonSequence(seq: bigint): string {
  if (seq < 0n || seq > BigInt(JSON_SEQUENCE_MAX)) {
    throw new RangeError(`${seq} is above the largest sequence a JSON body carries`);
  }
  return seq.toString();
}

function encodeItem(item: StoredReadItem): string {
  return `{"seq":${jsonSequence(item.seq)},"subject":${jsonString(item.subject)},"stored_at":"${formatNatsTimeStamp(item.stored_at_ns)}","envelope":"${base64(item.envelope)}"}`;
}

/**
 * The JSON text of a stored-read page, fields in this order: `stream_id`, `messages` (each with
 * `seq`, `subject`, `stored_at` in `Nats-Time-Stamp`'s form and `envelope`, the stored envelope in
 * standard base64), `next_seq`, `gap` (null or `{kind, first_seq}`), `bound_ended` and
 * `max_wait_ms: 30000`. The answer is published with no header block, so NATS counts this payload
 * alone against its message limit.
 */
export function encodeStoredReadPage(page: StoredReadPage): string {
  if (!isStreamId(page.stream_id)) throw new TypeError("the page's stream id is no stream id");
  if (page.messages.length > STORED_READ_PAGE_MAX_ITEMS) {
    throw new RangeError(`a page holds at most ${STORED_READ_PAGE_MAX_ITEMS} messages`);
  }
  if (page.gap !== null && !CATCHUP_GAP_KINDS.includes(page.gap.kind)) {
    throw new TypeError(`${page.gap.kind} is no catch-up gap kind`);
  }
  const gap =
    page.gap === null
      ? "null"
      : `{"kind":${jsonString(page.gap.kind)},"first_seq":${jsonSequence(page.gap.first_seq)}}`;
  return `{"stream_id":${jsonString(page.stream_id)},"messages":[${page.messages.map(encodeItem).join(",")}],"next_seq":${jsonSequence(page.next_seq)},"gap":${gap},"bound_ended":${page.bound_ended},"max_wait_ms":${STORED_READ_MAX_WAIT_MS}}`;
}

/** The encoded bytes `item` takes in a page, before the comma between it and the next. */
export function storedReadItemBytes(item: StoredReadItem): number {
  return utf8Bytes(encodeItem(item));
}

const JSON_SEQUENCE_DIGITS = JSON_SEQUENCE_MAX.toString().length;
const LONGEST_CATCHUP_GAP_KIND = Math.max(...CATCHUP_GAP_KINDS.map((kind) => kind.length));

/**
 * The most bytes one item of a page takes for a stored envelope of `envelopeBytes` bytes,
 * computed from the codec: `seq` at JSON_SEQUENCE_MAX's digits; `subject` at SUBJECT_MAX_BYTES
 * with every byte at its longest JSON escape, six bytes (`\u00xx`); `stored_at` at 30 characters;
 * and the envelope's base64, four characters for every three bytes or part of three.
 */
export function storedReadItemMaxBytes(envelopeBytes: number): number {
  if (!Number.isSafeInteger(envelopeBytes) || envelopeBytes < 0) {
    throw new RangeError(`${envelopeBytes} is not a byte count`);
  }
  return (
    `{"seq":,"subject":"","stored_at":"","envelope":""}`.length +
    JSON_SEQUENCE_DIGITS +
    6 * SUBJECT_MAX_BYTES +
    "2006-01-02T15:04:05.999999999Z".length +
    4 * Math.ceil(envelopeBytes / 3)
  );
}

/** The most bytes a page takes beside its items and the commas between them: the stream id at
 *  STREAM_ID_MAX_BYTES (whose characters JSON never escapes), `next_seq` at JSON_SEQUENCE_MAX's
 *  digits, the longest gap, `bound_ended: false` and `max_wait_ms`. */
export const STORED_READ_PAGE_METADATA_MAX_BYTES =
  `{"stream_id":"","messages":[],"next_seq":,"gap":,"bound_ended":false,"max_wait_ms":${STORED_READ_MAX_WAIT_MS}}`
    .length +
  STREAM_ID_MAX_BYTES +
  JSON_SEQUENCE_DIGITS +
  `{"kind":"","first_seq":}`.length +
  LONGEST_CATCHUP_GAP_KIND +
  JSON_SEQUENCE_DIGITS;

/** The page budget for the source limit: page metadata at its longest and one item
 *  holding a source of the largest admitted size, so every page the budget allows fits one such
 *  source. The deployed reply limit is at least this. */
export function storedReadPageBudgetBytes(sourceLimit: number): number {
  checkSourceLimit(sourceLimit);
  return STORED_READ_PAGE_METADATA_MAX_BYTES + storedReadItemMaxBytes(sourceLimit);
}

/**
 * How many of the next items, whose encoded sizes are `itemBytes` in stored order, a page of
 * `budgetBytes` takes: it stops before the item that would carry the page past the budget, with
 * the metadata counted at its longest and a comma between items, and at `maxItems` (at most
 * STORED_READ_PAGE_MAX_ITEMS). The service then answers `next_seq` at the first item it left.
 */
export function storedReadPageTake(
  itemBytes: readonly number[],
  budgetBytes: number,
  maxItems: number
): number {
  if (!Number.isSafeInteger(maxItems) || maxItems < 1 || maxItems > STORED_READ_PAGE_MAX_ITEMS) {
    throw new RangeError(`max ${maxItems} is not from 1 to ${STORED_READ_PAGE_MAX_ITEMS}`);
  }
  let used = STORED_READ_PAGE_METADATA_MAX_BYTES;
  let taken = 0;
  for (const bytes of itemBytes) {
    if (taken === maxItems) break;
    const next = used + bytes + (taken === 0 ? 0 : 1);
    if (next > budgetBytes) break;
    used = next;
    taken += 1;
  }
  return taken;
}
