import { utf8Bytes } from "./dispatch-text-rules";
import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import {
  copyId,
  fanoutMarkerDigest,
  gapDigest,
  gapRangeDigest,
  isPublicationDigestHeader,
  PUBLICATION_DIGEST_HEADER,
  type PublicationId,
  publicationDigest,
  registrationMarkerDigest,
  SEQUENCE_MAX,
} from "./envoy-native-digest";
import {
  ENVOY_MAILBOX_FENCE_PREFIX,
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  ENVOY_ROLE_MAILBOX_PREFIX,
  ENVOY_SESSION_MAILBOX_PREFIX,
  isContextId,
  isNativeSessionId,
  isSubjectToken,
  parseSessionMailboxSubject,
} from "./envoy-native-subjects";
import {
  BASE64_ALPHABET,
  base64,
  DIGEST_HEX_LENGTH,
  isDigestHex,
  isRandomId,
  isWellFormedText,
  isWholeNumber,
  RANDOM_ID_HEX_LENGTH,
  readNativeJson,
  wholeNumberText,
} from "./envoy-native-text";
import { NATS_MAX_CONTROL_LINE_BYTES, SUBJECT_MAX_BYTES } from "./subject";

/**
 * The headers of Envoy's native mailbox copies and of the frames a client takes them in, with the
 * byte budget of each stage a message passes through. The Go twins are in
 * packages/envoy/listenerwire/native (header.go, frame.go and budget.go), and
 * fixtures/envoy-native/frames.json and fixtures/envoy-native/budgets.json are the vectors both
 * run.
 *
 * A copy's header block is rebuilt, never copied: fan-out writes only the headers its builder
 * names, whatever the source's own header block holds, so every copy header block has a bound
 * fixed by the context cap alone (`copyHeaderMaxBytes`). A frame is either one NATS republished
 * from ENVOY_MAILBOXES, which carries no `Envoy-Frame`, or a service frame that the catch-up or
 * role service published itself with `Envoy-Frame` and the headers NATS sets on a republish.
 * `decodeFrame` tells them apart and refuses a frame that lacks a header its kind needs or
 * carries one its kind does not allow. A gap reaches the reader as a gap, with no field a reader
 * could take for a handled message.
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
/**
 * A session copy's or marker's predecessor on its mailbox subject, `<sequence> <unix
 * milliseconds>` (`formatMailboxPredecessor`, `parseMailboxPredecessor`): the sequence of the
 * message stored before it there and that message's write time, absent where the subject held
 * none; its header line is at most 63 bytes. The write time is fan-out's clock when the
 * predecessor's acknowledgement arrived, or when fan-out confirmed a duplicate answer as its own; a
 * term marker names the stored time of the message it follows. Fan-out writes it with no
 * condition, since a publish carries one subject condition. A refusal marker carries none: it is
 * no link of its mailbox's predecessor chain.
 */
export const MAILBOX_PREDECESSOR_HEADER = "Envoy-Mailbox-Predecessor";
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
/** A session catch-up frame's retention gap before its copy: the first sequence after the gap,
 *  which is the copy's own `Nats-Sequence`, beside `Envoy-Gap-Kind: retention`. */
export const GAP_FIRST_SEQ_HEADER = "Envoy-Gap-First-Seq";
/** A `context_unknown` gap marker's context: the `ctx` of the context whose state can never be
 *  resolved, 64 lowercase hexadecimal characters. No other item carries it. */
export const GAP_CONTEXT_HEADER = "Envoy-Gap-Context";
/**
 * A `context_unknown` gap marker's loss identity, 64 lowercase hexadecimal characters: fan-out
 * derives one from the context and its exact unresolved state, its recovery identity included, so
 * every mailbox's marker of one loss carries the same identity, and a later loss of the context
 * another. The marker's id derives from it (`fanoutMarkerId`), and its report is kept under its
 * record key (`gapLossRecordKey`). No other item carries it.
 */
export const GAP_LOSS_HEADER = "Envoy-Gap-Loss";
/**
 * A session copy's `Envoy-Session-Contexts`: the context ids of the copy's session that fan-out
 * copies the same source to, the copy's own context among them, so a client that holds several of
 * them can tell one source's copies apart from another's. Each id is 64 lowercase hexadecimal
 * characters; the ids come once each, in bytewise order, joined by single commas
 * (`sessionContextsHeaderValue`, `parseSessionContextsHeader`).
 */
export const SESSION_CONTEXTS_HEADER = "Envoy-Session-Contexts";
/**
 * A refusal marker's count: how many copies to its mailbox fan-out refused since the session last
 * handled a refusal marker there, from 1 to SEQUENCE_MAX in a sequence's form, 1 to 20 decimal
 * digits with no leading zero. The marker's id derives from it and from `Envoy-Refusal-First`
 * (`fanoutMarkerId`). No other item carries it.
 */
export const REFUSAL_COUNT_HEADER = "Envoy-Refusal-Count";
/** The time of the first of the refusals a refusal marker counts, in milliseconds since the Unix
 *  epoch: `0` or a decimal with no leading zero, at most REFUSAL_TIME_MAX_MS. No other item
 *  carries it. */
export const REFUSAL_FIRST_HEADER = "Envoy-Refusal-First";
/** The time of the latest of the refusals a refusal marker counts, in `Envoy-Refusal-First`'s form
 *  and never before it. No other item carries it. */
export const REFUSAL_LAST_HEADER = "Envoy-Refusal-Last";
/** The limit the latest of a refusal marker's refusals hit, one of REFUSAL_LIMITS. No other item
 *  carries it. */
export const REFUSAL_LIMIT_HEADER = "Envoy-Refusal-Limit";

/** The age fan-out gives each session copy and each marker but a refusal marker. */
export const FANOUT_COPY_TTL = "72h";
/** The age the role service gives each role copy: none, since it deletes a role copy only once
 *  the copy is settled. */
export const ROLE_COPY_TTL = "never";
/** The age fan-out gives a refusal marker: none, since fan-out deletes it once the session's
 *  handled position passes it. */
export const REFUSAL_MARKER_TTL = "never";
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
export const MARKER_KINDS = ["registration", "rebuild_complete", "term", "gap", "refusal"] as const;
export type MarkerKind = (typeof MARKER_KINDS)[number];
/** The limits fan-out refuses a copy at, which a refusal marker names in `Envoy-Refusal-Limit`:
 *  `copies`, the number of a mailbox's copies (1,024), and `bytes`, their size as published
 *  (4 MiB). */
export const REFUSAL_LIMITS = ["copies", "bytes"] as const;
/** A limit of REFUSAL_LIMITS. */
export type RefusalLimit = (typeof REFUSAL_LIMITS)[number];
/** The gap kinds a session mailbox's gap marker names. A `context_unknown` marker also names its
 *  context and its loss (`Envoy-Gap-Context`, `Envoy-Gap-Loss`). */
export const SESSION_GAP_KINDS = [
  "retention",
  "stream_replaced",
  "repository_withheld",
  "context_unknown",
] as const;
/** The gap kinds of a role message, which a role frame, a role catch-up answer or a stored marker
 *  carries. */
export const ROLE_GAP_KINDS = ["expired", "lost", "retention"] as const;
/** The kinds a catch-up answer's `gap` names. */
export const CATCHUP_GAP_KINDS = ["retention", "stream_replaced", "expired", "lost"] as const;
/** The kinds of the gap a session catch-up frame carries itself, in `Envoy-Gap-Kind` beside
 *  `Envoy-Gap-First-Seq`: a `retention` gap before the frame's copy, and a `withheld` gap that
 *  stands in the place of a copy of the context's own mailbox that catch-up withholds. */
export const SESSION_FRAME_GAP_KINDS = ["retention", "withheld"] as const;
export type GapKind =
  | (typeof SESSION_GAP_KINDS)[number]
  | (typeof ROLE_GAP_KINDS)[number]
  | (typeof CATCHUP_GAP_KINDS)[number]
  | (typeof SESSION_FRAME_GAP_KINDS)[number];
export const GAP_FORMS = ["scalar", "range"] as const;
/** Why a frame, or the stored copy a frame is built from, was refused, beside the header named:
 *  for `forbidden_body`, the header whose value allows the frame no body. */
export const FRAME_REFUSAL_REASONS = [
  "missing_header",
  "forbidden_header",
  "duplicate_header",
  "invalid_header",
  "forbidden_body",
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

/** A mailbox or source stream identity: 1 to STREAM_ID_MAX_BYTES letters, digits, `.`, `_` or
 *  `-`, none of which a header value or a JSON string escapes. */
export const STREAM_ID_PATTERN = new RegExp(`^[A-Za-z0-9._-]{1,${STREAM_ID_MAX_BYTES}}$`);
const DECIMAL = /^(0|[1-9][0-9]*)$/;
const HEADER_NAME = /^[!-9;-~]+$/;
/** A time's canonical text: RFC 3339 in UTC as Go's `time.RFC3339Nano` writes it, with no
 *  fraction or one of one to nine digits whose last is not 0. */
const CANONICAL_TIME =
  /^([0-9]{4})-([0-9]{2})-([0-9]{2})T([0-9]{2}):([0-9]{2}):([0-9]{2})(?:\.([0-9]{0,8}[1-9]))?Z$/;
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

/** Whether `value` is an `Envoy-Gap-Context` value: a context id, exactly 64 lowercase
 *  hexadecimal characters. */
export function isGapContextHeader(value: string): boolean {
  return isContextId(value);
}

/** Whether `value` is an `Envoy-Gap-Loss` value: exactly 64 lowercase hexadecimal characters. */
export function isGapLossHeader(value: string): boolean {
  return isDigestHex(value);
}

/** Whether `value` is an `Envoy-Refusal-Limit` value, one of REFUSAL_LIMITS. */
function isRefusalLimit(value: string): value is RefusalLimit {
  return (REFUSAL_LIMITS as readonly string[]).includes(value);
}

/** Whether `value` is an `Envoy-Origin-Project`: empty for a source of no project, else a
 *  project key. */
function isOriginProject(value: string): boolean {
  return value === "" || PROJECT_KEY_PATTERN.test(value);
}

function isOriginSubject(value: string): boolean {
  return (
    value !== "" && utf8Bytes(value) <= SUBJECT_MAX_BYTES && value.split(".").every(isSubjectToken)
  );
}

/** The mailbox kind of a mailbox subject, or undefined for any other subject: a session context's
 *  mailbox (`parseSessionMailboxSubject`) or a role mailbox
 *  `notifications.envoy.mailbox.role.<project>.<role>` of at most SUBJECT_MAX_BYTES bytes. */
function mailboxKindOf(subject: string): MailboxKind | undefined {
  if (parseSessionMailboxSubject(subject) !== undefined) return "session";
  if (!subject.startsWith(ENVOY_ROLE_MAILBOX_PREFIX) || utf8Bytes(subject) > SUBJECT_MAX_BYTES) {
    return undefined;
  }
  const tokens = subject.slice(ENVOY_ROLE_MAILBOX_PREFIX.length).split(".");
  return tokens.length === 2 && tokens.every(isSubjectToken) ? "role" : undefined;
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

/** The latest write time `Envoy-Mailbox-Predecessor` names, in milliseconds since the Unix epoch:
 *  the last whole millisecond of the largest stored time a stream keeps, a signed 64-bit count of
 *  nanoseconds. */
export const MAILBOX_PREDECESSOR_TIME_MAX_MS = Number(INT64_MAX / 1_000_000n);

/** The form of an `Envoy-Mailbox-Predecessor` value: a sequence above 0, one space, and a write
 *  time in milliseconds since the Unix epoch, each decimal with no sign and no leading zero. */
export const MAILBOX_PREDECESSOR_PATTERN = /^([1-9][0-9]{0,19}) (0|[1-9][0-9]{0,12})$/;

/** An `Envoy-Mailbox-Predecessor` value: the sequence of the message stored before a write on its
 *  mailbox subject, and that message's write time in milliseconds since the Unix epoch. */
export interface MailboxPredecessor {
  readonly seq: bigint;
  readonly unixMs: bigint;
}

/** The `Envoy-Mailbox-Predecessor` value of `predecessor`, `<sequence> <unix milliseconds>`. It
 *  throws for a sequence of 0 or past SEQUENCE_MAX and for a write time below 0 or past
 *  MAILBOX_PREDECESSOR_TIME_MAX_MS. The Go twin is `native.FormatMailboxPredecessor`. */
export function formatMailboxPredecessor(predecessor: MailboxPredecessor): string {
  const { seq, unixMs } = predecessor;
  if (seq < 1n || seq > SEQUENCE_MAX) throw new RangeError(`${seq} is no predecessor's sequence`);
  if (unixMs < 0n || unixMs > BigInt(MAILBOX_PREDECESSOR_TIME_MAX_MS)) {
    throw new RangeError(`${unixMs} ms is no stored time`);
  }
  return `${seq} ${unixMs}`;
}

/** The predecessor an `Envoy-Mailbox-Predecessor` value names, or undefined for any text
 *  `formatMailboxPredecessor` does not write: another separator or more than one, a sign, a
 *  leading zero, a sequence of 0, or a number past its range. A reader answers `unavailable` for a
 *  value it refuses. The Go twin is `native.ParseMailboxPredecessor`. */
export function parseMailboxPredecessor(value: string): MailboxPredecessor | undefined {
  const match = MAILBOX_PREDECESSOR_PATTERN.exec(value);
  if (match === null) return undefined;
  const seq = BigInt(match[1] as string);
  const unixMs = BigInt(match[2] as string);
  if (seq > SEQUENCE_MAX || unixMs > BigInt(MAILBOX_PREDECESSOR_TIME_MAX_MS)) return undefined;
  return { seq, unixMs };
}

/** The latest time `Envoy-Refusal-First` and `Envoy-Refusal-Last` name, in milliseconds since the
 *  Unix epoch: the last whole millisecond of the largest stored time a stream keeps, a signed
 *  64-bit count of nanoseconds. */
export const REFUSAL_TIME_MAX_MS = Number(INT64_MAX / 1_000_000n);

/** The time an `Envoy-Refusal-First` or `Envoy-Refusal-Last` value names, or undefined for
 *  anything but `0` or a decimal with no sign and no leading zero, at most REFUSAL_TIME_MAX_MS. */
function parseRefusalTime(value: string): bigint | undefined {
  const ms = parseSequence(value);
  return ms !== undefined && ms <= BigInt(REFUSAL_TIME_MAX_MS) ? ms : undefined;
}

/**
 * A stored time, in nanoseconds since the Unix epoch, as NATS writes `Nats-Time-Stamp` on a
 * republish: Go's `time.RFC3339Nano` in UTC, so the fraction drops its trailing zeros and is left
 * out when it is zero (`2026-12-11T22:37:00.1234Z`, `2026-12-11T22:37:00Z`). The time is from the
 * epoch to the largest a signed 64-bit nanosecond count holds, as a stream stores it, whose whole
 * milliseconds a JavaScript number holds exactly and whose years have four digits, so `Date` writes
 * the date and the second.
 */
export function formatNatsTimeStamp(ns: bigint): string {
  if (ns < 0n || ns > INT64_MAX) throw new RangeError(`${ns} ns is no stored time`);
  const seconds = ns / NS_PER_SECOND;
  const fraction = ns % NS_PER_SECOND;
  let text = new Date(Number(seconds) * 1000).toISOString().slice(0, "2006-01-02T15:04:05".length);
  if (fraction > 0n) text += `.${fraction.toString().padStart(9, "0").replace(/0+$/, "")}`;
  return `${text}Z`;
}

// Days since 1970-01-01 of a proleptic Gregorian date (the civil-days algorithm). `Date.UTC`
// would read the years 0 to 99 as 1900 to 1999.
function daysFromCivil(year: number, month: number, day: number): number {
  const y = month <= 2 ? year - 1 : year;
  const era = Math.floor(y / 400);
  const yoe = y - era * 400;
  const doy = Math.floor((153 * (month > 2 ? month - 3 : month + 9) + 2) / 5) + day - 1;
  const doe = yoe * 365 + Math.floor(yoe / 4) - Math.floor(yoe / 100) + doy;
  return era * 146097 + doe - 719468;
}

/**
 * The nanoseconds from the Unix epoch, negative before it, that a time's canonical text names:
 * RFC 3339 in UTC as Go's `time.RFC3339Nano` writes it (CANONICAL_TIME), a real date of the years
 * 0000 to 9999. Undefined refuses any other text, so every reader reads one text for one time.
 * A record's times and `Nats-Time-Stamp` are written so.
 */
export function parseCanonicalTime(value: string): bigint | undefined {
  const match = CANONICAL_TIME.exec(value);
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
  return seconds * NS_PER_SECOND + fraction;
}

/** The nanoseconds a `Nats-Time-Stamp` names, or undefined for any text `formatNatsTimeStamp`
 *  does not write. */
export function parseNatsTimeStamp(value: string): bigint | undefined {
  const ns = parseCanonicalTime(value);
  return ns !== undefined && ns >= 0n && ns <= INT64_MAX ? ns : undefined;
}

// A header block opens with `NATS/1.0\r\n`, writes `Name: value\r\n` for each header and ends with
// `\r\n`.
const HEADER_PREAMBLE = "NATS/1.0\r\n";
const NAME_SEPARATOR = ": ";
const LINE_END = "\r\n";
/** What stands between a fan-out copy id and its retry nonce in `Nats-Msg-Id`. */
const NONCE_SEPARATOR = ":";
/** The longest `Nats-Time-Stamp`: nine fraction digits. */
const NATS_TIME_STAMP_MAX_LENGTH = "2006-01-02T15:04:05.999999999Z".length;

function headerLineBytes(name: string, valueBytes: number): number {
  return utf8Bytes(name) + NAME_SEPARATOR.length + valueBytes + LINE_END.length;
}

/**
 * The header block NATS sends for `headers`: `NATS/1.0\r\n`, one `Name: value\r\n` line for
 * each entry in order, then `\r\n`. A name is printable ASCII without a colon; a value holds no
 * carriage return or line feed.
 */
export function encodeHeaderBlock(headers: NativeHeaders): string {
  let block = HEADER_PREAMBLE;
  for (const [name, value] of headers) {
    if (!HEADER_NAME.test(name)) throw new TypeError(`${JSON.stringify(name)} is no header name`);
    if (/[\r\n]/.test(value)) throw new TypeError(`header ${name} holds a line break`);
    block += `${name}${NAME_SEPARATOR}${value}${LINE_END}`;
  }
  return `${block}${LINE_END}`;
}

/** The UTF-8 bytes of `encodeHeaderBlock(headers)`. */
export function headerBlockBytes(headers: NativeHeaders): number {
  return utf8Bytes(encodeHeaderBlock(headers));
}

// The `Envoy-` lines of a stored data copy that a service frame carries over, at their longest:
// a data copy's are longer than any marker's, which holds no origin subject. A session copy's are
// its digest, origin subject, origin project, source stream identity and source sequence; a role
// copy's its digest, origin subject, origin project and stored predecessor.
const SESSION_COPY_ENVOY_BYTES =
  headerLineBytes(PUBLICATION_DIGEST_HEADER, DIGEST_HEX_LENGTH) +
  headerLineBytes(ORIGIN_SUBJECT_HEADER, SUBJECT_MAX_BYTES) +
  headerLineBytes(ORIGIN_PROJECT_HEADER, PROJECT_KEY_MAX_BYTES) +
  headerLineBytes(SOURCE_STREAM_ID_HEADER, STREAM_ID_MAX_BYTES) +
  headerLineBytes(SOURCE_SEQ_HEADER, DIGITS_U64);
const ROLE_COPY_ENVOY_BYTES =
  headerLineBytes(PUBLICATION_DIGEST_HEADER, DIGEST_HEX_LENGTH) +
  headerLineBytes(ORIGIN_SUBJECT_HEADER, SUBJECT_MAX_BYTES) +
  headerLineBytes(ORIGIN_PROJECT_HEADER, PROJECT_KEY_MAX_BYTES) +
  headerLineBytes(ROLE_PREDECESSOR_HEADER, DIGITS_U64);

/**
 * The exact encoded maximum of a fan-out session copy's header block but its
 * `Envoy-Session-Contexts` line, each line at its longest: `Nats-TTL: 72h`; `Nats-Msg-Id` with the
 * copy id and a retry nonce; the mailbox fence's expected last sequence (a sequence of at most 20
 * digits) and its subject (the fence prefix and a partition of at most 20 digits); the mailbox
 * stream identity at STREAM_ID_MAX_BYTES; the session copy's `Envoy-` lines at their longest:
 * `Envoy-Publication-Digest` (64 hex), `Envoy-Origin-Subject` at SUBJECT_MAX_BYTES,
 * `Envoy-Origin-Project` at PROJECT_KEY_MAX_BYTES, the source stream identity at
 * STREAM_ID_MAX_BYTES and the source sequence at 20 digits; and `Envoy-Mailbox-Predecessor` at
 * its longest, a 20-digit sequence and the latest write time, which fan-out writes beside the
 * builder's lines on every copy and marker that follows another message on its mailbox subject.
 */
export const FANOUT_COPY_HEADER_BASE_BYTES =
  HEADER_PREAMBLE.length +
  headerLineBytes(NATS_TTL_HEADER, FANOUT_COPY_TTL.length) +
  // envoy-fanout:<copy id>:<nonce>, the longer of the two forms.
  headerLineBytes(
    NATS_MSG_ID_HEADER,
    FANOUT_MSG_ID_PREFIX.length + DIGEST_HEX_LENGTH + NONCE_SEPARATOR.length + RANDOM_ID_HEX_LENGTH
  ) +
  headerLineBytes(NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER, DIGITS_U64) +
  headerLineBytes(
    NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_SUBJECT_HEADER,
    ENVOY_MAILBOX_FENCE_PREFIX.length + DIGITS_U64
  ) +
  headerLineBytes(MAILBOX_STREAM_ID_HEADER, STREAM_ID_MAX_BYTES) +
  SESSION_COPY_ENVOY_BYTES +
  headerLineBytes(
    MAILBOX_PREDECESSOR_HEADER,
    DIGITS_U64 + 1 + String(MAILBOX_PREDECESSOR_TIME_MAX_MS).length
  ) +
  LINE_END.length;

/**
 * The exact encoded maximum of a role copy's header block: `Nats-TTL: never`; `Nats-Msg-Id`
 * `role-copy:` and the publication digest; the role mailbox subject's expected last sequence at 20
 * digits; the mailbox stream identity at its longest; and the role copy's `Envoy-` lines at their
 * longest, the digest, origin subject and origin project as on a session copy and
 * `Envoy-Role-Predecessor`, the expected sequence, at 20 digits.
 */
export const ROLE_COPY_HEADER_MAX_BYTES =
  HEADER_PREAMBLE.length +
  headerLineBytes(NATS_TTL_HEADER, ROLE_COPY_TTL.length) +
  headerLineBytes(NATS_MSG_ID_HEADER, ROLE_COPY_MSG_ID_PREFIX.length + DIGEST_HEX_LENGTH) +
  headerLineBytes(NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER, DIGITS_U64) +
  headerLineBytes(MAILBOX_STREAM_ID_HEADER, STREAM_ID_MAX_BYTES) +
  ROLE_COPY_ENVOY_BYTES +
  LINE_END.length;

/** The five headers NATS adds when it republishes a stored copy of a mailbox subject of
 *  `subjectBytes`, which a service frame sets itself, at their longest: `Nats-Stream:
 *  ENVOY_MAILBOXES`, `Nats-Subject`, `Nats-Sequence` and `Nats-Last-Sequence` at 20 digits, and
 *  `Nats-Time-Stamp` at its longest RFC 3339 form, 30 characters with nine fraction digits. */
function republishLinesBytes(subjectBytes: number): number {
  return (
    headerLineBytes(NATS_STREAM_HEADER, ENVOY_MAILBOXES_STREAM.length) +
    headerLineBytes(NATS_SUBJECT_HEADER, subjectBytes) +
    headerLineBytes(NATS_SEQUENCE_HEADER, DIGITS_U64) +
    headerLineBytes(NATS_TIME_STAMP_HEADER, NATS_TIME_STAMP_MAX_LENGTH) +
    headerLineBytes(NATS_LAST_SEQUENCE_HEADER, DIGITS_U64)
  );
}

/** The five headers NATS adds when it republishes a stored copy, at their longest, `Nats-Subject`
 *  at SUBJECT_MAX_BYTES (`republishLinesBytes`). */
export const REPUBLISH_HEADER_GROWTH_BYTES = republishLinesBytes(SUBJECT_MAX_BYTES);

/** The longest session mailbox subject: the prefix, a session id at the native path's longest,
 *  ENVOY_NATIVE_SESSION_ID_MAX_BYTES, a dot and a context id. */
const SESSION_MAILBOX_SUBJECT_MAX_BYTES =
  ENVOY_SESSION_MAILBOX_PREFIX.length + ENVOY_NATIVE_SESSION_ID_MAX_BYTES + 1 + DIGEST_HEX_LENGTH;

/** What stands between two context ids of an `Envoy-Session-Contexts` value. */
export const SESSION_CONTEXTS_SEPARATOR = ",";

/** The `Envoy-Session-Contexts` line of `ids` context ids: a value of 64 hex characters for each
 *  and one comma between two, 65·ids − 1 bytes. */
function sessionContextsLineBytes(ids: number): number {
  return headerLineBytes(
    SESSION_CONTEXTS_HEADER,
    (DIGEST_HEX_LENGTH + SESSION_CONTEXTS_SEPARATOR.length) * ids -
      SESSION_CONTEXTS_SEPARATOR.length
  );
}

/** The longest role holder a role frame's request names: a role lease's holder is a session of the
 *  native path, whose id is at most ENVOY_NATIVE_SESSION_ID_MAX_BYTES bytes. */
const ROLE_HOLDER_MAX_BYTES = ENVOY_NATIVE_SESSION_ID_MAX_BYTES;

function serviceFrameHeaderMax(
  kind: ServiceFrameKind,
  mailboxSubjectBytes: number,
  copyEnvoyBytes: number
): number {
  const request =
    kind === "catchup"
      ? RANDOM_ID_HEX_LENGTH
      : ROLE_HOLDER_MAX_BYTES + 1 + DIGITS_U64 + 1 + DIGITS_U64;
  return (
    HEADER_PREAMBLE.length +
    republishLinesBytes(mailboxSubjectBytes) +
    headerLineBytes(MAILBOX_STREAM_ID_HEADER, STREAM_ID_MAX_BYTES) +
    headerLineBytes(FRAME_HEADER, kind.length) +
    headerLineBytes(FRAME_REQUEST_HEADER, request) +
    copyEnvoyBytes +
    LINE_END.length
  );
}

/** The read's retention gap a session catch-up frame carries on its first copy above the
 *  context's `accounted_seq`, at its longest: `Envoy-Gap-Kind: retention` and
 *  `Envoy-Gap-First-Seq`, the copy's sequence, at 20 digits. */
const SESSION_RETENTION_GAP_BYTES =
  headerLineBytes(GAP_KIND_HEADER, "retention".length) +
  headerLineBytes(GAP_FIRST_SEQ_HEADER, DIGITS_U64);

/**
 * The exact encoded maximum of a service frame of a session copy but its `Envoy-Session-Contexts`
 * line: a catch-up frame (a role frame is a role mailbox's) of the longest session mailbox subject,
 * with the other republish headers at their longest, `Envoy-Mailbox-Stream-Id`, `Envoy-Frame`,
 * `Envoy-Frame-Request` (a request id), the session copy's other `Envoy-` lines at their longest,
 * and the read's retention gap, `Envoy-Gap-Kind: retention` and `Envoy-Gap-First-Seq` at 20 digits.
 */
export const SESSION_SERVICE_FRAME_HEADER_BASE_BYTES = serviceFrameHeaderMax(
  "catchup",
  SESSION_MAILBOX_SUBJECT_MAX_BYTES,
  SESSION_COPY_ENVOY_BYTES + SESSION_RETENTION_GAP_BYTES
);

/**
 * The exact encoded maximum of a service frame of a role copy, which carries no
 * `Envoy-Session-Contexts`: the larger of a catch-up frame and a role frame whose holder is at its
 * longest, each with the republish headers at their longest (a role mailbox subject reaches
 * SUBJECT_MAX_BYTES), `Envoy-Mailbox-Stream-Id`, `Envoy-Frame`, `Envoy-Frame-Request` and the role
 * copy's `Envoy-` lines at their longest.
 */
export const ROLE_SERVICE_FRAME_HEADER_MAX_BYTES = Math.max(
  serviceFrameHeaderMax("catchup", SUBJECT_MAX_BYTES, ROLE_COPY_ENVOY_BYTES),
  serviceFrameHeaderMax("role", SUBJECT_MAX_BYTES, ROLE_COPY_ENVOY_BYTES)
);

/**
 * The most context ids one `Envoy-Session-Contexts` value can hold, so the largest context cap a
 * copy header admits: the largest count whose fan-out copy header with the five headers NATS adds
 * when it republishes the copy, and whose service frame of that copy, both stay within JetStream's
 * header limit. The context cap itself is the deployment's to state.
 */
export const SESSION_CONTEXTS_MAX_IDS = Math.floor(
  (JETSTREAM_HEADER_MAX_BYTES -
    Math.max(
      REPUBLISH_HEADER_GROWTH_BYTES + FANOUT_COPY_HEADER_BASE_BYTES,
      SESSION_SERVICE_FRAME_HEADER_BASE_BYTES
    ) -
    sessionContextsLineBytes(0)) /
    (DIGEST_HEX_LENGTH + SESSION_CONTEXTS_SEPARATOR.length)
);

function isContextCap(contextCap: number): boolean {
  return (
    Number.isSafeInteger(contextCap) && contextCap >= 1 && contextCap <= SESSION_CONTEXTS_MAX_IDS
  );
}

function checkContextCap(contextCap: number): void {
  if (!isContextCap(contextCap)) {
    throw new RangeError(`context cap ${contextCap} is not from 1 to ${SESSION_CONTEXTS_MAX_IDS}`);
  }
}

/**
 * The exact encoded maximum of a fan-out session copy's header block under a context cap:
 * FANOUT_COPY_HEADER_BASE_BYTES and the `Envoy-Session-Contexts` line of `contextCap` ids, whose
 * value is 64 hex characters for each id and a comma between two, 65·contextCap − 1 bytes, after
 * the name and `: ` and before `\r\n`. So the bound is
 * FANOUT_COPY_HEADER_BASE_BYTES + 26 + 65·contextCap − 1 bytes, 26 being the line's name,
 * separator and end. A cap outside 1 to SESSION_CONTEXTS_MAX_IDS is refused.
 */
export function fanoutCopyHeaderMaxBytes(contextCap: number): number {
  checkContextCap(contextCap);
  return FANOUT_COPY_HEADER_BASE_BYTES + sessionContextsLineBytes(contextCap);
}

/** The exact encoded maximum of any copy's header block under a context cap: the larger of the two
 *  writers' forms. With the source limit (ENVOY_NOTIFICATIONS' `max_msg_size`) it sets
 *  ENVOY_MAILBOXES' `max_msg_size` (`mailboxMaxMsgSize`). */
export function copyHeaderMaxBytes(contextCap: number): number {
  return Math.max(fanoutCopyHeaderMaxBytes(contextCap), ROLE_COPY_HEADER_MAX_BYTES);
}

/** Whether a copy header block of `bytes` encoded bytes keeps the bound of `contextCap`; false
 *  for a cap that has no bound (`fanoutCopyHeaderMaxBytes`). */
export function copyHeaderFits(bytes: number, contextCap: number): boolean {
  return isContextCap(contextCap) && bytes <= copyHeaderMaxBytes(contextCap);
}

/**
 * The exact encoded maximum of a service frame's header block under a context cap: the larger of
 * a service frame of a session copy, SESSION_SERVICE_FRAME_HEADER_BASE_BYTES with the
 * `Envoy-Session-Contexts` line of `contextCap` ids (65·contextCap − 1 bytes of value, 26 of name,
 * separator and end), and ROLE_SERVICE_FRAME_HEADER_MAX_BYTES. A cap outside 1 to
 * SESSION_CONTEXTS_MAX_IDS is refused.
 */
export function serviceFrameHeaderMaxBytes(contextCap: number): number {
  checkContextCap(contextCap);
  return Math.max(
    SESSION_SERVICE_FRAME_HEADER_BASE_BYTES + sessionContextsLineBytes(contextCap),
    ROLE_SERVICE_FRAME_HEADER_MAX_BYTES
  );
}

/**
 * The least source limit of ENVOY_NOTIFICATIONS, its `max_msg_size`, which every budget below takes
 * as `sourceLimit`: the largest message the source of `envoy_context_records` stores there, a
 * sourced head, fits it. nats-server compares a message's header block and payload with
 * `max_msg_size`, never its subject (v2.15.3, `server/stream.go`, line 7721), so the head subject,
 * at most SUBJECT_MAX_BYTES, counts toward no size. A sourced head is a head value of at most
 * 83,154 bytes, the size with every field at its longest, whose encoding the catch-up service's
 * contracts declare, under a header block of at most 4,608 bytes: the 256 bytes of headers any
 * context record carries and the source's `Nats-Stream-Source` header, whose fields are the bucket
 * stream's name, the revision, the source's two filters and two transforms, the origin subject, as
 * long as the head subject, and the bucket's identity. So the limit is 83,154 + 4,608 = 87,762
 * bytes. A deployment may set a higher one, and each budget below takes it.
 */
export const NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES = 83_154 + 4_608;

function checkSourceLimit(sourceLimit: number): void {
  if (!Number.isSafeInteger(sourceLimit) || sourceLimit < 1) {
    throw new RangeError(`source limit ${sourceLimit} is not a positive byte count`);
  }
}

/**
 * `bytes`, the budget an input of `value` bytes gives, refused past JSON_SEQUENCE_MAX (2^53 − 1):
 * past it a JavaScript number no longer holds every whole number, so a budget here would round
 * where Go's is exact, and both languages refuse the input rather than answer apart. The
 * comparison is exact: each budget is a sum of whole numbers that a number holds exactly, which
 * is exact while it stays at JSON_SEQUENCE_MAX or below, and a sum past it rounds to 2^53 or more,
 * never back below.
 */
function checkBudget(bytes: number, input: string, value: number): number {
  if (bytes > JSON_SEQUENCE_MAX) {
    throw new RangeError(`${input} ${value} gives a budget past ${JSON_SEQUENCE_MAX} bytes`);
  }
  return bytes;
}

/** ENVOY_MAILBOXES' `max_msg_size` for the source limit (ENVOY_NOTIFICATIONS' `max_msg_size`,
 *  the largest source it admits, header block and body together) and the context cap: a copy is
 *  its rebuilt header block, at most `copyHeaderMaxBytes(contextCap)`, and the source's body,
 *  which the source limit bounds. A source limit whose budget passes JSON_SEQUENCE_MAX is
 *  refused (`checkBudget`). */
export function mailboxMaxMsgSize(sourceLimit: number, contextCap: number): number {
  checkSourceLimit(sourceLimit);
  return checkBudget(copyHeaderMaxBytes(contextCap) + sourceLimit, "source limit", sourceLimit);
}

/** The largest message NATS republishes from ENVOY_MAILBOXES: a session copy at the mailbox limit
 *  and the five headers NATS adds. A source limit whose budget passes JSON_SEQUENCE_MAX is
 *  refused (`checkBudget`). */
export function republishedFrameMaxBytes(sourceLimit: number, contextCap: number): number {
  return checkBudget(
    mailboxMaxMsgSize(sourceLimit, contextCap) + REPUBLISH_HEADER_GROWTH_BYTES,
    "source limit",
    sourceLimit
  );
}

/** The largest service frame under the source limit and the context cap: its header block at
 *  `serviceFrameHeaderMaxBytes(contextCap)` and the stored copy's body, which the source limit
 *  bounds. A source limit whose budget passes JSON_SEQUENCE_MAX is refused (`checkBudget`). */
export function serviceFrameMaxBytes(sourceLimit: number, contextCap: number): number {
  checkSourceLimit(sourceLimit);
  return checkBudget(
    serviceFrameHeaderMaxBytes(contextCap) + sourceLimit,
    "source limit",
    sourceLimit
  );
}

/**
 * The encoded size of the largest role service frame with its wire overhead, the least byte bound
 * an ordered role catch-up request names (`RoleCatchupRequest.max_bytes`):
 * ROLE_SERVICE_FRAME_HEADER_MAX_BYTES + NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES +
 * NATS_MAX_CONTROL_LINE_BYTES + 2 = 10,526 + 87,762 + 4,096 + 2 = 102,386 bytes.
 * - The header block is the largest a service frame of a role copy carries. A role copy carries no
 *   `Envoy-Session-Contexts`, so that block does not depend on the context cap: its value at the
 *   largest cap the contracts admit, SESSION_CONTEXTS_MAX_IDS, is its value at every cap.
 * - The body is the stored copy's, which the source limit bounds, here at the contracts' floor of
 *   it, so one value serves every deployment.
 * - The wire overhead is the NATS framing of the frame's delivery, one control line, which
 *   NATS_MAX_CONTROL_LINE_BYTES bounds with its CRLF, and the CRLF after the payload, so the bound
 *   admits one frame however a reader counts its bytes: header block and payload alone, or the
 *   whole message as it arrives.
 */
export const ROLE_SERVICE_FRAME_MAX_BYTES =
  ROLE_SERVICE_FRAME_HEADER_MAX_BYTES +
  NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES +
  NATS_MAX_CONTROL_LINE_BYTES +
  LINE_END.length;

/**
 * The `Envoy-Session-Contexts` value of `contexts`: each context id once, in bytewise order, joined
 * by single commas. Throws for no id, an id that is not 64 lowercase hexadecimal characters, an id
 * named twice, more ids than `contextCap`, or a cap outside 1 to SESSION_CONTEXTS_MAX_IDS.
 */
export function sessionContextsHeaderValue(
  contexts: readonly string[],
  contextCap: number
): string {
  checkContextCap(contextCap);
  if (contexts.length < 1 || contexts.length > contextCap) {
    throw new RangeError(`${contexts.length} context ids, not from 1 to the cap ${contextCap}`);
  }
  for (const ctx of contexts) {
    if (!isContextId(ctx)) throw new TypeError(`${JSON.stringify(ctx)} is no context id`);
  }
  // Context ids are ASCII, so the order of their UTF-16 units is their bytewise order.
  const sorted = [...contexts].sort();
  for (let i = 1; i < sorted.length; i++) {
    if (sorted[i] === sorted[i - 1]) throw new TypeError(`context id ${sorted[i]} is named twice`);
  }
  return sorted.join(SESSION_CONTEXTS_SEPARATOR);
}

/**
 * The context ids an `Envoy-Session-Contexts` value names, or undefined for a value
 * `sessionContextsHeaderValue` does not write under `contextCap`: an empty value, an id of another
 * length or alphabet, a repeated id, ids out of bytewise order, or more ids than the cap. Throws
 * for a cap outside 1 to SESSION_CONTEXTS_MAX_IDS.
 */
export function parseSessionContextsHeader(
  value: string,
  contextCap: number
): string[] | undefined {
  checkContextCap(contextCap);
  const contexts = value.split(SESSION_CONTEXTS_SEPARATOR);
  if (contexts.length > contextCap) return undefined;
  for (let i = 0; i < contexts.length; i++) {
    const ctx = contexts[i] as string;
    if (!isContextId(ctx)) return undefined;
    if (i > 0 && (contexts[i - 1] as string) >= ctx) return undefined;
  }
  return contexts;
}

/** A fan-out session copy: the source as fan-out read it, and where the copy goes. */
export interface FanoutCopyInput {
  /** The source's subject, its original destination: `Envoy-Origin-Subject` and the digest's
   *  destination subject. */
  readonly sourceSubject: string;
  readonly sourceStreamId: string;
  readonly sourceSeq: bigint;
  /** The source's stated sender and publication id (`publicationDigest`). */
  readonly sender: string;
  readonly publicationId: PublicationId;
  /** The project fan-out resolved for the source, empty for none. */
  readonly originProject: string;
  readonly mailboxSubject: string;
  readonly mailboxStreamId: string;
  /** The context ids of the copy's session that fan-out copies the source to, the mailbox's own
   *  among them, and the deployment's context cap, which they keep. */
  readonly sessionContexts: readonly string[];
  readonly contextCap: number;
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
  readonly publicationId: PublicationId;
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
 * The lines every fan-out write opens with, the lines NATS reads, in this order: `Nats-TTL`
 * (`ttl`: FANOUT_COPY_TTL, or REFUSAL_MARKER_TTL on a refusal marker),
 * `Nats-Msg-Id: envoy-fanout:<id>` (with `:<nonce>` on a retry under a nonce), and the mailbox
 * fence's `Nats-Expected-Last-Subject-Sequence` (`fenceSeq`) and
 * `Nats-Expected-Last-Subject-Sequence-Subject` (the fence subject of `fencePartition`). A copy and
 * a marker share them, so both carry them in one order and form.
 */
function fanoutWriterHeaders(
  ttl: string,
  id: string,
  nonce: string | undefined,
  fencePartition: bigint,
  fenceSeq: bigint
): [string, string][] {
  return [
    [NATS_TTL_HEADER, ttl],
    [
      NATS_MSG_ID_HEADER,
      `${FANOUT_MSG_ID_PREFIX}${id}${nonce === undefined ? "" : `${NONCE_SEPARATOR}${nonce}`}`,
    ],
    [NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER, formatSequence(fenceSeq)],
    [
      NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_SUBJECT_HEADER,
      `${ENVOY_MAILBOX_FENCE_PREFIX}${formatSequence(fencePartition)}`,
    ],
  ];
}

/**
 * The header block fan-out writes on a session copy, in this order: `Nats-TTL: 72h`,
 * `Nats-Msg-Id: envoy-fanout:<copy id>` (with `:<nonce>` on a retry under a nonce), the mailbox
 * fence's `Nats-Expected-Last-Subject-Sequence` and `Nats-Expected-Last-Subject-Sequence-Subject`,
 * `Envoy-Publication-Digest`, `Envoy-Origin-Subject`, `Envoy-Origin-Project`,
 * `Envoy-Mailbox-Stream-Id`, `Envoy-Source-Stream-Id`, `Envoy-Source-Seq` and
 * `Envoy-Session-Contexts`, which names the mailbox's own context among the session's. It computes
 * the digest from the stated sender, the publication id and the source subject, and takes nothing
 * from the source's headers, a source-supplied `Envoy-Publication-Digest` included, so the block
 * keeps `fanoutCopyHeaderMaxBytes(contextCap)` whatever the source held.
 */
export function buildFanoutCopyHeader(input: FanoutCopyInput): NativeHeaders {
  checkCopyCommon(input.sourceSubject, input.originProject, input.mailboxStreamId);
  const mailbox = parseSessionMailboxSubject(input.mailboxSubject);
  if (mailbox === undefined) throw new TypeError("a fan-out copy goes to a session mailbox");
  if (!isStreamId(input.sourceStreamId))
    throw new TypeError("the source stream id is no stream id");
  if (input.sourceSeq < 1n) throw new RangeError("a source is stored at a sequence above 0");
  if (input.nonce !== undefined && !isRandomId(input.nonce)) {
    throw new TypeError("a retry nonce is 32 lowercase hex characters");
  }
  const contexts = sessionContextsHeaderValue(input.sessionContexts, input.contextCap);
  if (!input.sessionContexts.includes(mailbox.ctx)) {
    throw new TypeError("the session's contexts do not name the mailbox's own");
  }
  const digest = publicationDigest(input.sender, input.publicationId, input.sourceSubject);
  const id = copyId(digest, input.mailboxSubject);
  return [
    ...fanoutWriterHeaders(FANOUT_COPY_TTL, id, input.nonce, input.fencePartition, input.fenceSeq),
    [PUBLICATION_DIGEST_HEADER, digest],
    [ORIGIN_SUBJECT_HEADER, input.sourceSubject],
    [ORIGIN_PROJECT_HEADER, input.originProject],
    [MAILBOX_STREAM_ID_HEADER, input.mailboxStreamId],
    [SOURCE_STREAM_ID_HEADER, input.sourceStreamId],
    [SOURCE_SEQ_HEADER, formatSequence(input.sourceSeq)],
    [SESSION_CONTEXTS_HEADER, contexts],
  ];
}

/** The kinds of marker fan-out writes into a session mailbox: a registration, the end of a
 *  partition's rebuild, the content-free term marker of an owner term's first write to the mailbox,
 *  the copies fan-out refused to the mailbox, and each session gap kind, which a gap marker carries
 *  in `Envoy-Gap-Kind` under `Envoy-Marker: gap`. */
export type FanoutMarkerKind =
  | "registration"
  | "rebuild_complete"
  | "term"
  | "refusal"
  | (typeof SESSION_GAP_KINDS)[number];

/**
 * A marker fan-out writes into a session mailbox, and the inputs its id derives from. Each kind
 * reads its own inputs and refuses those of another kind; an empty text or a 0 sequence names no
 * input, as an absent one does. The Go twin is `native.FanoutMarker`.
 */
export interface FanoutMarkerInput {
  readonly kind: FanoutMarkerKind;
  readonly mailboxSubject: string;
  readonly mailboxStreamId: string;
  /** A registration marker's resolved pair, the pair `ResolveRegistration` returns for its
   *  registration: a position in ENVOY_NOTIFICATIONS, which the marker carries in
   *  `Envoy-Source-Stream-Id` and `Envoy-Source-Seq` (`MarkerSource`). */
  readonly sourceStreamId?: string;
  readonly sourceSeq?: bigint;
  /** A registration marker's registration identity, its origin and its revision (the positive
   *  revision it names, never null and never 0), and the identity of ENVOY_NOTIFICATIONS under which
   *  fan-out resolved the pair it carries. Its id derives from these and the pair
   *  (`registrationMarkerDigest`). */
  readonly registrationOrigin?: string;
  readonly registrationRevision?: bigint;
  readonly notificationsStreamId?: string;
  /** A rebuild_complete marker's recovery: the recovery id of the restore whose boundary the
   *  partition's rebuild passed. */
  readonly recoveryId?: string;
  /** A gap marker's stream identity and the first sequence the gap covers, for each session gap
   *  kind but `context_unknown`. */
  readonly gapStreamId?: string;
  readonly gapFirstSeq?: bigint;
  /** A `context_unknown` marker's context id and loss identity, which it carries in
   *  `Envoy-Gap-Context` and `Envoy-Gap-Loss`. */
  readonly gapContext?: string;
  readonly gapLoss?: string;
  /** A refusal marker's count of refused copies and the time of the first of them, in milliseconds
   *  since the Unix epoch, which its id derives from, and the time of the latest of them and the
   *  limit it hit. It carries the four in `Envoy-Refusal-Count`, `Envoy-Refusal-First`,
   *  `Envoy-Refusal-Last` and `Envoy-Refusal-Limit`; an absent time is 0, the epoch. */
  readonly refusalCount?: bigint;
  readonly refusalFirstMs?: bigint;
  readonly refusalLastMs?: bigint;
  readonly refusalLimit?: RefusalLimit;
  /** For every kind but `term`, the partition whose mailbox fence the publish checks, and the
   *  fence's sequence; a term marker names neither. */
  readonly fencePartition: bigint;
  readonly fenceSeq: bigint;
  /** A term marker's condition: the last sequence of its own mailbox subject that its writer
   *  read, which the publish expects there, 0 for a subject that holds none. */
  readonly expectedSeq?: bigint;
  /** The retry nonce fan-out recorded before a re-store under the marker's id, or, on a term
   *  marker, the fresh nonce of each publish: 32 lowercase hex characters. */
  readonly nonce?: string;
}

/** A recovery id: one word of characters that print, with no white space, as Go's
 *  `unicode.IsGraphic` and `unicode.IsSpace` read them: letters, marks, numbers, punctuation and
 *  symbols, since every other character `IsGraphic` takes is a space. */
const RECOVERY_ID = /^[\p{L}\p{M}\p{N}\p{P}\p{S}]+$/u;

function isSessionGapKind(kind: string): kind is (typeof SESSION_GAP_KINDS)[number] {
  return (SESSION_GAP_KINDS as readonly string[]).includes(kind);
}

/** Refuses `input` unless it is a marker of a fan-out kind into a session mailbox, holding each
 *  input its kind reads and none of another kind's. */
function checkFanoutMarker(input: FanoutMarkerInput): void {
  if (parseSessionMailboxSubject(input.mailboxSubject) === undefined) {
    throw new TypeError("a fan-out marker goes to a session mailbox");
  }
  const sourceStreamId = input.sourceStreamId ?? "";
  const sourceSeq = input.sourceSeq ?? 0n;
  const gapStreamId = input.gapStreamId ?? "";
  const gapFirstSeq = input.gapFirstSeq ?? 0n;
  const gapContext = input.gapContext ?? "";
  const gapLoss = input.gapLoss ?? "";
  const origin = input.registrationOrigin ?? "";
  const revision = input.registrationRevision;
  const notificationsStreamId = input.notificationsStreamId ?? "";
  const registration =
    sourceStreamId !== "" ||
    sourceSeq !== 0n ||
    origin !== "" ||
    (revision ?? 0n) !== 0n ||
    notificationsStreamId !== "";
  const rebuild = (input.recoveryId ?? "") !== "";
  const gap = gapStreamId !== "" || gapFirstSeq !== 0n;
  const loss = gapContext !== "" || gapLoss !== "";
  const refusalCount = input.refusalCount ?? 0n;
  const refusalFirstMs = input.refusalFirstMs ?? 0n;
  const refusalLastMs = input.refusalLastMs ?? 0n;
  const refusalLimit: string = input.refusalLimit ?? "";
  const refusal =
    refusalCount !== 0n || refusalFirstMs !== 0n || refusalLastMs !== 0n || refusalLimit !== "";
  const fenced = input.fencePartition !== 0n || input.fenceSeq !== 0n;
  if (input.kind === "term") {
    if (registration || rebuild || gap || loss || fenced) {
      throw new TypeError(
        "a term marker names no registration record, recovery, gap, loss or fence: its one condition is its own mailbox subject's last sequence"
      );
    }
    return;
  }
  if ((input.expectedSeq ?? 0n) !== 0n) {
    throw new TypeError("only a term marker names an expected sequence of its own mailbox subject");
  }
  if (input.kind === "registration") {
    if (
      !isStreamId(sourceStreamId) ||
      sourceSeq < 1n ||
      !isStreamId(origin) ||
      revision === undefined ||
      revision < 1n ||
      revision > BigInt(JSON_SEQUENCE_MAX) ||
      !isStreamId(notificationsStreamId) ||
      rebuild ||
      gap ||
      loss ||
      refusal
    ) {
      throw new TypeError(
        "a registration marker names its registration's resolved pair, a stream identity and a sequence above 0, its registration's origin and a revision from 1 to JSON_SEQUENCE_MAX, and the ENVOY_NOTIFICATIONS identity it was resolved under, and no recovery, gap, loss or refusal"
      );
    }
  } else if (input.kind === "rebuild_complete") {
    if (!RECOVERY_ID.test(input.recoveryId ?? "") || registration || gap || loss || refusal) {
      throw new TypeError(
        "a rebuild_complete marker names its recovery id, and no registration record, gap, loss or refusal"
      );
    }
  } else if (input.kind === "refusal") {
    if (
      refusalCount < 1n ||
      refusalCount > SEQUENCE_MAX ||
      refusalFirstMs < 0n ||
      refusalLastMs < refusalFirstMs ||
      refusalLastMs > BigInt(REFUSAL_TIME_MAX_MS) ||
      !isRefusalLimit(refusalLimit) ||
      registration ||
      rebuild ||
      gap ||
      loss
    ) {
      throw new TypeError(
        "a refusal marker names a count from 1 to SEQUENCE_MAX, the times of its first and its latest refusal from 0 to REFUSAL_TIME_MAX_MS, the latest no earlier than the first, and a limit of REFUSAL_LIMITS, and no registration record, recovery, gap or loss"
      );
    }
  } else if (input.kind === "context_unknown") {
    if (
      !isGapContextHeader(gapContext) ||
      !isGapLossHeader(gapLoss) ||
      registration ||
      rebuild ||
      gap ||
      refusal
    ) {
      throw new TypeError(
        "a context_unknown marker names its context id and its loss identity, each 64 lowercase hex characters, and no registration record, recovery, gap position or refusal"
      );
    }
  } else if (isSessionGapKind(input.kind)) {
    if (
      !isStreamId(gapStreamId) ||
      gapFirstSeq < 1n ||
      registration ||
      rebuild ||
      loss ||
      refusal
    ) {
      throw new TypeError(
        "a gap marker names its stream identity and a first sequence above 0, and no registration record, recovery, loss or refusal"
      );
    }
  } else {
    throw new TypeError(`${JSON.stringify(input.kind)} is no kind of fan-out marker`);
  }
}

/**
 * The id of a fan-out marker, in lowercase hex. A registration marker's is
 * `registrationMarkerDigest` of its registration identity's origin and revision, the pair it
 * carries and the identity of ENVOY_NOTIFICATIONS under which fan-out resolved that pair, under a
 * tag of its own. Every other marker's is SHA-256 over `FANOUT_MARKER_ID_TAG`, the marker's kind,
 * the inputs of its kind and its mailbox subject, framed as every native digest is
 * (`fanoutMarkerDigest`): a rebuild_complete marker's recovery id, a refusal marker's count and
 * first time, each as a sequence, a `context_unknown` marker's loss identity, as its 32 bytes, as a
 * copy's id takes its publication digest, any other gap marker's stream identity and first
 * sequence, and none for a term marker. So a retried registration, rebuild, refusal marker or gap
 * writes the same id into the same mailbox, and the duplicate window stores it once, while each
 * mailbox's marker has an id of its own, a change of a registration's pair, a refusal marker that
 * counts more refusals or a later loss of one context another; each publish of a term marker takes
 * a nonce of its own. A refusal marker's frame carries each input of its id, republished or in a
 * catch-up frame, so a library computes the id from the frame. The Go twin is
 * `native.FanoutMarkerID`.
 */
export function fanoutMarkerId(input: FanoutMarkerInput): string {
  checkFanoutMarker(input);
  if (input.kind === "registration") {
    return registrationMarkerDigest(
      input.registrationOrigin as string,
      input.registrationRevision as bigint,
      input.sourceStreamId as string,
      input.sourceSeq as bigint,
      input.notificationsStreamId as string,
      input.mailboxSubject
    );
  }
  const kindInputs =
    input.kind === "term"
      ? []
      : input.kind === "rebuild_complete"
        ? [input.recoveryId as string]
        : input.kind === "refusal"
          ? [input.refusalCount as bigint, input.refusalFirstMs ?? 0n]
          : input.kind === "context_unknown"
            ? [{ digest: input.gapLoss as string }]
            : [input.gapStreamId as string, input.gapFirstSeq as bigint];
  return fanoutMarkerDigest(input.kind, kindInputs, input.mailboxSubject);
}

/**
 * The header block fan-out writes on a marker, in this order: the lines `buildFanoutCopyHeader`
 * opens a copy with (`Nats-TTL: 72h`, or `Nats-TTL: never` on a refusal marker,
 * `Nats-Msg-Id: envoy-fanout:<marker id>` with `:<nonce>` on a re-store under a nonce, and the
 * mailbox fence's `Nats-Expected-Last-Subject-Sequence` and
 * `Nats-Expected-Last-Subject-Sequence-Subject`), then `Envoy-Mailbox-Stream-Id`, `Envoy-Marker`,
 * and a registration marker's `Envoy-Source-Stream-Id` and `Envoy-Source-Seq`, a refusal marker's
 * `Envoy-Refusal-Count`, `Envoy-Refusal-First`, `Envoy-Refusal-Last` and `Envoy-Refusal-Limit`, or
 * a gap marker's `Envoy-Gap-Kind`, which a `context_unknown` marker follows with
 * `Envoy-Gap-Context` and `Envoy-Gap-Loss`. A term marker carries its nonce on every publish, and
 * its condition is its own mailbox subject's last sequence, `expectedSeq`, in place of the fence's.
 * It carries no `Envoy-Publication-Digest`, origin, `Envoy-Session-Contexts` or
 * `Envoy-Mailbox-Predecessor` line, so `decodeFrame` takes it as the marker it is, and its block
 * keeps `copyHeaderMaxBytes` of every context cap. It refuses a marker `fanoutMarkerId` refuses, a
 * mailbox stream id that is no stream id, a nonce that is no random id and a term marker with no
 * nonce. The Go twin is `native.BuildFanoutMarkerHeader`.
 */
export function buildFanoutMarkerHeader(input: FanoutMarkerInput): NativeHeaders {
  const id = fanoutMarkerId(input);
  if (!isStreamId(input.mailboxStreamId)) {
    throw new TypeError("the mailbox stream id is no stream id");
  }
  if (input.nonce !== undefined && !isRandomId(input.nonce)) {
    throw new TypeError("a retry nonce is 32 lowercase hex characters");
  }
  if (input.kind === "term" && input.nonce === undefined) {
    throw new TypeError("each publish of a term marker carries a nonce of its own");
  }
  const gapKind = isSessionGapKind(input.kind) ? input.kind : undefined;
  const ttl = input.kind === "refusal" ? REFUSAL_MARKER_TTL : FANOUT_COPY_TTL;
  const headers = fanoutWriterHeaders(ttl, id, input.nonce, input.fencePartition, input.fenceSeq);
  if (input.kind === "term") {
    headers[2] = [
      NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER,
      formatSequence(input.expectedSeq ?? 0n),
    ];
    headers[3] = [NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_SUBJECT_HEADER, input.mailboxSubject];
  }
  headers.push(
    [MAILBOX_STREAM_ID_HEADER, input.mailboxStreamId],
    [MARKER_HEADER, gapKind === undefined ? input.kind : "gap"]
  );
  if (input.kind === "registration") {
    headers.push(
      [SOURCE_STREAM_ID_HEADER, input.sourceStreamId as string],
      [SOURCE_SEQ_HEADER, formatSequence(input.sourceSeq as bigint)]
    );
  } else if (input.kind === "refusal") {
    headers.push(
      [REFUSAL_COUNT_HEADER, formatSequence(input.refusalCount as bigint)],
      [REFUSAL_FIRST_HEADER, (input.refusalFirstMs ?? 0n).toString()],
      [REFUSAL_LAST_HEADER, (input.refusalLastMs ?? 0n).toString()],
      [REFUSAL_LIMIT_HEADER, input.refusalLimit as RefusalLimit]
    );
  } else if (gapKind !== undefined) {
    headers.push([GAP_KIND_HEADER, gapKind]);
    if (gapKind === "context_unknown") {
      headers.push(
        [GAP_CONTEXT_HEADER, input.gapContext as string],
        [GAP_LOSS_HEADER, input.gapLoss as string]
      );
    }
  }
  return headers;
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

interface CopyOrigin {
  readonly publication_digest: string;
  readonly origin_subject: string;
  readonly origin_project: string;
}

/** A data copy as a frame carries it. A session copy names its source and its
 *  `Envoy-Session-Contexts`, which every session copy carries; a role copy names neither. */
export type FrameCopy =
  | (CopyOrigin & {
      readonly source_stream_id: string;
      readonly source_seq: bigint;
      readonly session_contexts: readonly string[];
    })
  | (CopyOrigin & {
      readonly source_stream_id?: never;
      readonly source_seq?: never;
      readonly session_contexts?: never;
    });

/**
 * A gap as a frame carries it, which names no publication digest, so no reader can take it for a
 * handled message. A session mailbox's gap names only its kind, but for a `context_unknown` gap,
 * which also names the context it reports by its `ctx` (`context`, from `Envoy-Gap-Context`) and
 * its loss identity (`loss`, from `Envoy-Gap-Loss`), whose record key (`gapLossRecordKey`) the
 * report is kept under. A session catch-up frame's retention gap before its copy
 * (`NativeFrame.gap_before`) names its kind and `first_seq`, the copy's own sequence, and so does
 * the `withheld` gap a session catch-up frame stands as, as its item, in the place of a copy that
 * catch-up withholds, `first_seq` being the withheld copy's sequence. A role gap names its form and
 * its gap digest: a scalar gap its covered sequence (a `lost` gap's is its own marker's sequence),
 * a range gap the descriptor's interval (`from`, `through`].
 */
export interface FrameGap {
  readonly kind: GapKind;
  readonly form?: (typeof GAP_FORMS)[number];
  readonly first_seq?: bigint;
  readonly covered_seq?: bigint;
  readonly from?: bigint;
  readonly through?: bigint;
  readonly digest?: string;
  readonly context?: string;
  readonly loss?: string;
}

/** The resolved pair a registration marker carries, the pair `ResolveRegistration` returns for its
 *  registration: a position in ENVOY_NOTIFICATIONS, from the marker's `Envoy-Source-Stream-Id` and
 *  `Envoy-Source-Seq`. The marker's id derives from that pair, so a library knows the marker of its
 *  registration in force by it. */
export interface MarkerSource {
  readonly stream_id: string;
  readonly seq: bigint;
}

/**
 * The refusals a refusal marker reports for its mailbox, and no refused message: how many copies to
 * the mailbox fan-out refused since the session last handled a refusal marker there (`count`, from
 * `Envoy-Refusal-Count`), the times of the first and the latest of them in milliseconds since the
 * Unix epoch (`first_ms` and `last_ms`, from `Envoy-Refusal-First` and `Envoy-Refusal-Last`), and
 * the limit the latest hit (`limit`, from `Envoy-Refusal-Limit`). The marker's id derives from its
 * mailbox subject, `count` and `first_ms` (`fanoutMarkerId`), so a library computes it from either
 * frame of the marker. The Go twin is `native.RefusedCopies`.
 */
export interface MarkerRefusal {
  readonly count: bigint;
  readonly first_ms: bigint;
  readonly last_ms: bigint;
  readonly limit: RefusalLimit;
}

export type FrameItem =
  | { readonly type: "copy"; readonly copy: FrameCopy }
  | {
      readonly type: "marker";
      readonly marker: "registration";
      readonly marker_source: MarkerSource;
    }
  | { readonly type: "marker"; readonly marker: "rebuild_complete" | "term" }
  | { readonly type: "marker"; readonly marker: "refusal"; readonly refusal: MarkerRefusal }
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
  /** The session and context a session mailbox's subject names (`parseSessionMailboxSubject`): the
   *  context's own mailbox, another of its session's, or, in an inherited read's catch-up frame, a
   *  predecessor's. A role mailbox's frame names neither. */
  readonly mailbox_session?: string;
  readonly mailbox_context?: string;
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
  /** The read's retention gap that a session catch-up frame carries on the first copy the read
   *  returns above the context's `accounted_seq` (`Envoy-Gap-Kind: retention` and
   *  `Envoy-Gap-First-Seq`), which the library reports before it hands `item`, the copy, to its
   *  host. */
  readonly gap_before?: FrameGap;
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
/** The headers a `context_unknown` gap marker alone carries. */
const LOSS_HEADERS = [GAP_CONTEXT_HEADER, GAP_LOSS_HEADER];
const GAP_HEADERS = [
  GAP_KIND_HEADER,
  GAP_SEQ_HEADER,
  GAP_FROM_HEADER,
  GAP_THROUGH_HEADER,
  ...LOSS_HEADERS,
];
/** The headers a refusal marker alone carries. */
const REFUSAL_HEADERS = [
  REFUSAL_COUNT_HEADER,
  REFUSAL_FIRST_HEADER,
  REFUSAL_LAST_HEADER,
  REFUSAL_LIMIT_HEADER,
];
/** The stored copy's `Envoy-` headers a service frame carries over, in the order it writes them. */
const ITEM_HEADERS = [
  PUBLICATION_DIGEST_HEADER,
  ORIGIN_SUBJECT_HEADER,
  ORIGIN_PROJECT_HEADER,
  SOURCE_STREAM_ID_HEADER,
  SOURCE_SEQ_HEADER,
  SESSION_CONTEXTS_HEADER,
  ROLE_PREDECESSOR_HEADER,
  MARKER_HEADER,
  ...GAP_HEADERS,
  ...REFUSAL_HEADERS,
];
/** ITEM_HEADERS but `Envoy-Gap-Kind`: a withheld gap names none of the withheld copy's own
 *  headers, so no origin, publication digest, session contexts or source reaches its reader. */
const WITHHELD_FORBIDDEN_HEADERS = ITEM_HEADERS.filter((name) => name !== GAP_KIND_HEADER);
const COPY_ONLY_HEADERS = [
  ORIGIN_SUBJECT_HEADER,
  ORIGIN_PROJECT_HEADER,
  SOURCE_STREAM_ID_HEADER,
  SOURCE_SEQ_HEADER,
  SESSION_CONTEXTS_HEADER,
];
/** COPY_ONLY_HEADERS but the source pair, in which a registration marker carries its registration's
 *  resolved pair. */
const REGISTRATION_FORBIDDEN_HEADERS = [
  ORIGIN_SUBJECT_HEADER,
  ORIGIN_PROJECT_HEADER,
  SESSION_CONTEXTS_HEADER,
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
  if (!isNativeSessionId(holder) || holderGeneration === undefined || holderEpoch === undefined) {
    return undefined;
  }
  return { holder, holder_generation: holderGeneration, holder_epoch: holderEpoch };
}

/** A session copy's `Envoy-Session-Contexts` on a frame of `subject`: a value
 *  `parseSessionContextsHeader` reads under the largest cap, since a frame names no deployment's
 *  cap, that names the mailbox's own context, as fan-out writes it. */
function readSessionContexts(value: string, subject: string): readonly string[] {
  const contexts = parseSessionContextsHeader(value, SESSION_CONTEXTS_MAX_IDS);
  const mailbox = parseSessionMailboxSubject(subject);
  if (contexts === undefined || mailbox === undefined || !contexts.includes(mailbox.ctx)) {
    refuse("invalid_header", SESSION_CONTEXTS_HEADER);
  }
  return contexts;
}

/**
 * The read's retention gap a session catch-up frame of a data copy carries, or undefined where it
 * carries neither of its headers: `Envoy-Gap-Kind: retention` with `Envoy-Gap-First-Seq`, which is
 * the frame's own `Nats-Sequence`, since the gap comes before the first copy the read returns above
 * the context's `accounted_seq`. Either header alone, another kind or another sequence is refused.
 */
function readGapBefore(map: Map<string, string>, sequence: bigint): FrameGap | undefined {
  if (!map.has(GAP_KIND_HEADER) && !map.has(GAP_FIRST_SEQ_HEADER)) return undefined;
  requiredValue(map, GAP_KIND_HEADER, (value) => value === "retention");
  const firstSeq = requiredSequence(map, GAP_FIRST_SEQ_HEADER);
  if (firstSeq !== sequence) refuse("invalid_header", GAP_FIRST_SEQ_HEADER);
  return { kind: "retention", first_seq: firstSeq };
}

/**
 * The `withheld` gap a session catch-up frame stands as, in the place of a copy of the context's
 * own mailbox that catch-up withholds: `Envoy-Gap-Kind: withheld` with `Envoy-Gap-First-Seq`, the
 * frame's own `Nats-Sequence`, which is the withheld copy's, none of the stored copy's own `Envoy-`
 * headers and an empty body. Another sequence, any of those headers or a body is refused.
 */
function readWithheld(map: Map<string, string>, sequence: bigint, body: Uint8Array): FrameItem {
  forbid(map, WITHHELD_FORBIDDEN_HEADERS);
  const firstSeq = requiredSequence(map, GAP_FIRST_SEQ_HEADER);
  if (firstSeq !== sequence) refuse("invalid_header", GAP_FIRST_SEQ_HEADER);
  if (body.length > 0) refuse("forbidden_body", GAP_KIND_HEADER);
  return { type: "gap", gap: { kind: "withheld", first_seq: firstSeq } };
}

/**
 * A refusal marker's refusals: `Envoy-Refusal-Count`, a sequence above 0; `Envoy-Refusal-First` and
 * `Envoy-Refusal-Last`, each a time `parseRefusalTime` reads, the latest no earlier than the first;
 * and `Envoy-Refusal-Limit`, one of REFUSAL_LIMITS. The marker is no link of its mailbox's
 * predecessor chain and has an empty body, so `Envoy-Mailbox-Predecessor`, a missing header, any
 * other value and a body are refused.
 */
function readRefusal(map: Map<string, string>, body: Uint8Array): MarkerRefusal {
  forbid(map, [MAILBOX_PREDECESSOR_HEADER]);
  const count = requiredSequence(map, REFUSAL_COUNT_HEADER);
  if (count < 1n) refuse("invalid_header", REFUSAL_COUNT_HEADER);
  const time = (name: string) => {
    const ms = parseRefusalTime(required(map, name));
    if (ms === undefined) refuse("invalid_header", name);
    return ms;
  };
  const firstMs = time(REFUSAL_FIRST_HEADER);
  const lastMs = time(REFUSAL_LAST_HEADER);
  if (lastMs < firstMs) refuse("invalid_header", REFUSAL_LAST_HEADER);
  const limit = requiredValue(map, REFUSAL_LIMIT_HEADER, isRefusalLimit) as RefusalLimit;
  if (body.length > 0) refuse("forbidden_body", MARKER_HEADER);
  return { count, first_ms: firstMs, last_ms: lastMs, limit };
}

/** The item a stored copy's `Envoy-` headers describe, with `body`, its message's. A data copy
 *  carries no gap header but the retention gap's `Envoy-Gap-Kind`, where `gapBefore` says its frame
 *  carries one, and no item but a refusal marker carries a refusal header. */
function readItem(
  map: Map<string, string>,
  mailbox: MailboxKind,
  subject: string,
  sequence: bigint,
  streamId: string,
  gapBefore: boolean,
  body: Uint8Array
): FrameItem {
  const marker = map.get(MARKER_HEADER);
  if (marker !== "refusal") forbid(map, REFUSAL_HEADERS);
  if (marker === undefined) {
    forbid(
      map,
      gapBefore
        ? [GAP_SEQ_HEADER, GAP_FROM_HEADER, GAP_THROUGH_HEADER, ...LOSS_HEADERS]
        : GAP_HEADERS
    );
    const origin: CopyOrigin = {
      publication_digest: requiredValue(map, PUBLICATION_DIGEST_HEADER, isPublicationDigestHeader),
      origin_subject: requiredValue(map, ORIGIN_SUBJECT_HEADER, isOriginSubject),
      origin_project: requiredValue(map, ORIGIN_PROJECT_HEADER, isOriginProject),
    };
    if (mailbox === "role") {
      forbid(map, [SOURCE_STREAM_ID_HEADER, SOURCE_SEQ_HEADER, SESSION_CONTEXTS_HEADER]);
      return { type: "copy", copy: origin };
    }
    const sourceStreamId = requiredValue(map, SOURCE_STREAM_ID_HEADER, isStreamId);
    const sourceSeq = requiredSequence(map, SOURCE_SEQ_HEADER);
    if (sourceSeq < 1n) refuse("invalid_header", SOURCE_SEQ_HEADER);
    const contexts = readSessionContexts(required(map, SESSION_CONTEXTS_HEADER), subject);
    return {
      type: "copy",
      copy: {
        ...origin,
        source_stream_id: sourceStreamId,
        source_seq: sourceSeq,
        session_contexts: contexts,
      },
    };
  }
  // A role mailbox holds role copies and the role service's gap markers; registration, rebuild,
  // term and refusal markers are fan-out's, in session mailboxes.
  if (
    !(MARKER_KINDS as readonly string[]).includes(marker) ||
    (mailbox === "role" && marker !== "gap")
  ) {
    refuse("invalid_header", MARKER_HEADER);
  }
  // A registration marker names its registration's resolved pair, a position in
  // ENVOY_NOTIFICATIONS; no other marker names a source.
  forbid(map, marker === "registration" ? REGISTRATION_FORBIDDEN_HEADERS : COPY_ONLY_HEADERS);
  // A role gap marker may keep the digest its id is made from; no other marker names one.
  if (mailbox === "role") {
    const digest = map.get(PUBLICATION_DIGEST_HEADER);
    if (digest !== undefined && !isPublicationDigestHeader(digest)) {
      refuse("invalid_header", PUBLICATION_DIGEST_HEADER);
    }
  } else {
    forbid(map, [PUBLICATION_DIGEST_HEADER]);
  }
  if (marker === "registration") {
    forbid(map, GAP_HEADERS);
    const sourceStreamId = requiredValue(map, SOURCE_STREAM_ID_HEADER, isStreamId);
    const seq = requiredSequence(map, SOURCE_SEQ_HEADER);
    if (seq < 1n) refuse("invalid_header", SOURCE_SEQ_HEADER);
    return { type: "marker", marker, marker_source: { stream_id: sourceStreamId, seq } };
  }
  if (marker === "rebuild_complete" || marker === "term") {
    forbid(map, GAP_HEADERS);
    return { type: "marker", marker };
  }
  if (marker === "refusal") {
    forbid(map, GAP_HEADERS);
    return { type: "marker", marker, refusal: readRefusal(map, body) };
  }
  const kinds: readonly string[] = mailbox === "session" ? SESSION_GAP_KINDS : ROLE_GAP_KINDS;
  const kind = requiredValue(map, GAP_KIND_HEADER, (value) => kinds.includes(value)) as GapKind;
  if (mailbox === "session") {
    forbid(map, [GAP_SEQ_HEADER, GAP_FROM_HEADER, GAP_THROUGH_HEADER]);
    if (kind !== "context_unknown") {
      forbid(map, LOSS_HEADERS);
      return { type: "gap", gap: { kind } };
    }
    const context = requiredValue(map, GAP_CONTEXT_HEADER, isGapContextHeader);
    const loss = requiredValue(map, GAP_LOSS_HEADER, isGapLossHeader);
    return { type: "gap", gap: { kind, context, loss } };
  }
  forbid(map, LOSS_HEADERS);
  if (kind === "lost") {
    // A lost marker stands for a message outside the current history: its own sequence is the
    // only current coordinate, never the old one.
    forbid(map, [GAP_SEQ_HEADER, GAP_FROM_HEADER, GAP_THROUGH_HEADER]);
    return { type: "gap", gap: scalarGap(kind, subject, streamId, sequence) };
  }
  if (kind === "retention" && (map.has(GAP_FROM_HEADER) || map.has(GAP_THROUGH_HEADER))) {
    forbid(map, [GAP_SEQ_HEADER]);
    const from = requiredSequence(map, GAP_FROM_HEADER);
    const through = requiredSequence(map, GAP_THROUGH_HEADER);
    if (from >= through) refuse("invalid_header", GAP_THROUGH_HEADER);
    return {
      type: "gap",
      gap: {
        kind,
        form: "range",
        from,
        through,
        digest: gapRangeDigest(subject, streamId, from, through),
      },
    };
  }
  forbid(map, [GAP_FROM_HEADER, GAP_THROUGH_HEADER]);
  const covered = requiredSequence(map, GAP_SEQ_HEADER);
  if (covered < 1n || covered > sequence) refuse("invalid_header", GAP_SEQ_HEADER);
  return { type: "gap", gap: scalarGap(kind, subject, streamId, covered) };
}

function scalarGap(kind: GapKind, subject: string, streamId: string, covered: bigint): FrameGap {
  return {
    kind,
    form: "scalar",
    covered_seq: covered,
    digest: gapDigest(subject, streamId, covered),
  };
}

function decode(headers: NativeHeaders, body: Uint8Array): NativeFrame {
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
    catchupRequestId = requiredValue(map, FRAME_REQUEST_HEADER, isRandomId);
  } else if (kind === "role") {
    roleRequest = parseRoleRequest(required(map, FRAME_REQUEST_HEADER));
    if (roleRequest === undefined) refuse("invalid_header", FRAME_REQUEST_HEADER);
  }
  let rolePredecessor: bigint | undefined;
  if (mailbox === "role") {
    rolePredecessor = requiredSequence(map, ROLE_PREDECESSOR_HEADER);
    if (rolePredecessor >= sequence) refuse("invalid_header", ROLE_PREDECESSOR_HEADER);
  } else {
    forbid(map, [ROLE_PREDECESSOR_HEADER]);
  }
  // The first copy a session catch-up read returns above the context's accounted_seq may carry
  // the read's retention gap, which the frame gives before its copy, and a session catch-up frame
  // may stand as a withheld gap in the place of a copy; no other frame or item carries
  // Envoy-Gap-First-Seq.
  const sessionCatchup = kind === "catchup" && mailbox === "session";
  let gapBefore: FrameGap | undefined;
  let item: FrameItem;
  if (sessionCatchup && map.get(GAP_KIND_HEADER) === "withheld") {
    item = readWithheld(map, sequence, body);
  } else {
    gapBefore =
      sessionCatchup && !map.has(MARKER_HEADER) ? readGapBefore(map, sequence) : undefined;
    if (gapBefore === undefined) forbid(map, [GAP_FIRST_SEQ_HEADER]);
    item = readItem(map, mailbox, subject, sequence, streamId, gapBefore !== undefined, body);
  }
  // A live role frame's predecessor is its copy's stored one, which witnesses stored order.
  if (kind === "role" && lastSequence !== rolePredecessor) {
    refuse("invalid_header", NATS_LAST_SEQUENCE_HEADER);
  }
  // A session mailbox names the session and context it is a mailbox of; mailboxKindOf parsed it.
  const owner = mailbox === "session" ? parseSessionMailboxSubject(subject) : undefined;
  return {
    kind,
    mailbox,
    subject,
    ...(owner === undefined ? {} : { mailbox_session: owner.sid, mailbox_context: owner.ctx }),
    sequence,
    stored_at_ns: storedAt,
    last_sequence: lastSequence,
    mailbox_stream_id: streamId,
    ...(catchupRequestId === undefined ? {} : { catchup_request_id: catchupRequestId }),
    ...(roleRequest === undefined ? {} : { role_request: roleRequest }),
    ...(rolePredecessor === undefined ? {} : { role_predecessor: rolePredecessor }),
    ...(gapBefore === undefined ? {} : { gap_before: gapBefore }),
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
 * The frame a received message's `headers` and `body` describe, or the refusal of a frame a client
 * drops and counts. A frame with no `Envoy-Frame` is republished: it may carry the stored copy's
 * `Nats-TTL`, `Nats-Msg-Id` and expectations, and no `Envoy-Frame-Request`. A service frame
 * carries `Envoy-Frame` (`catchup` or `role`) and its request, and none of those four. Every frame
 * carries `Nats-Stream: ENVOY_MAILBOXES`, a mailbox `Nats-Subject`, `Nats-Sequence`,
 * `Nats-Time-Stamp`, `Nats-Last-Sequence` and `Envoy-Mailbox-Stream-Id`; a role mailbox's item its
 * `Envoy-Role-Predecessor`, which a live role frame's `Nats-Last-Sequence` equals. A session
 * mailbox's frame gives the session and context its `Nats-Subject` names, as `mailbox_session`
 * and `mailbox_context`, which a predecessor's mailbox in an inherited read's frame names too;
 * whether the context may read that mailbox is `acceptFrameMailbox`'s to decide. A session
 * catch-up frame of a data copy may carry the read's retention gap, `Envoy-Gap-Kind: retention`
 * with `Envoy-Gap-First-Seq` equal to its own `Nats-Sequence`, which it gives as `gap_before`,
 * before its item; either header alone is refused. A session catch-up frame may instead stand as
 * a withheld gap in the place of a copy catch-up withholds, `Envoy-Gap-Kind: withheld` with
 * `Envoy-Gap-First-Seq` equal to its own `Nats-Sequence` and none of the copy's own `Envoy-`
 * headers, which it gives as its item, a gap at that sequence; `withheld` on any other frame is
 * refused, and so is a body on a withheld gap (`forbidden_body`). A refusal marker is a session
 * mailbox's alone, republished or in a session catch-up frame: it carries its four
 * `Envoy-Refusal-` headers, which no other item carries, and neither `Envoy-Mailbox-Predecessor`
 * nor a body (`forbidden_body`), and it gives them as its item's `refusal`. The body is judged for
 * those two alone: a copy's body is its envelope, which the envelope's decoder reads. A header of
 * neither family is refused; an `Envoy-` header the contract does not name is passed over, so a
 * writer can add one without breaking a deployed reader.
 */
export function decodeFrame(headers: NativeHeaders, body: Uint8Array): FrameResult<NativeFrame> {
  return attempt(() => decode(headers, body));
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
      /** Whether this frame carries the read's retention gap: it is a session copy's, the first
       *  the read returns above the context's `accounted_seq`, of a read that reports one. */
      readonly retentionGap?: boolean;
      /** Whether this frame stands as a withheld gap in the place of `stored`, a copy of the
       *  context's own mailbox that catch-up withholds because the context's token no longer lists
       *  the copy's project. */
      readonly withheld?: boolean;
    }
  | {
      readonly kind: "role";
      readonly stored: StoredCopy;
      readonly readStreamId: string;
      readonly holder: string;
      readonly holderGeneration: bigint;
      readonly holderEpoch: bigint;
    };

// The builder writes a header block alone: its body is the stored copy's, which no frame judges but
// a withheld gap's and a refusal marker's, and those are empty.
const NO_BODY = new Uint8Array(0);

/**
 * The headers of a service frame of `stored`, in this order: `Nats-Stream: ENVOY_MAILBOXES`,
 * `Nats-Subject`, `Nats-Sequence`, `Nats-Time-Stamp`, `Nats-Last-Sequence`,
 * `Envoy-Mailbox-Stream-Id` (the read stream's), `Envoy-Frame`, `Envoy-Frame-Request`, then the
 * stored copy's own `Envoy-` headers this contract names, unchanged, in ITEM_HEADERS' order, a
 * session copy's `Envoy-Session-Contexts` and a refusal marker's `Envoy-Refusal-` headers among
 * them, and last, on a catch-up frame that carries the read's retention gap,
 * `Envoy-Gap-Kind: retention` and `Envoy-Gap-First-Seq`, the copy's own sequence. A catch-up frame
 * that stands as a withheld gap carries none of the stored copy's `Envoy-` headers and ends with
 * `Envoy-Gap-Kind: withheld` and `Envoy-Gap-First-Seq`, the withheld copy's sequence; its message
 * has an empty body. A catch-up frame's `Nats-Last-Sequence` is the request chain's previous frame;
 * a role frame's is the copy's stored `Envoy-Role-Predecessor`, so a role frame of a copy without
 * one is refused. The stored copy's `Nats-` headers and its own `Envoy-Mailbox-Stream-Id` are not
 * carried, nor an `Envoy-` header the contract does not name, so the block keeps
 * `serviceFrameHeaderMaxBytes` of the cap the copy was written under. A stored copy the frame's
 * decoder would refuse is refused here, naming the same header, and so is a retention gap or a
 * withheld gap on any frame but a catch-up frame of a session mailbox's data copy: a withheld gap in
 * the place of a role mailbox's copy is refused for its `Nats-Subject`, and one in the place of a
 * marker for its `Envoy-Marker`.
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
    const withheld = input.kind === "catchup" && input.withheld === true;
    const sequence = formatSequence(input.stored.sequence);
    const headers: [string, string][] = [
      [NATS_STREAM_HEADER, ENVOY_MAILBOXES_STREAM],
      [NATS_SUBJECT_HEADER, input.stored.subject],
      [NATS_SEQUENCE_HEADER, sequence],
      [NATS_TIME_STAMP_HEADER, formatNatsTimeStamp(input.stored.storedAtNs)],
      [NATS_LAST_SEQUENCE_HEADER, formatSequence(lastSequence)],
      [MAILBOX_STREAM_ID_HEADER, input.readStreamId],
      [FRAME_HEADER, input.kind],
      [FRAME_REQUEST_HEADER, request],
    ];
    if (withheld) {
      if (mailboxKindOf(input.stored.subject) !== "session") {
        refuse("invalid_header", NATS_SUBJECT_HEADER);
      }
      forbid(stored, [MARKER_HEADER]);
    } else {
      for (const name of ITEM_HEADERS) {
        const value = stored.get(name);
        if (value !== undefined) headers.push([name, value]);
      }
    }
    if (input.kind === "catchup" && input.retentionGap === true) {
      headers.push([GAP_KIND_HEADER, "retention"], [GAP_FIRST_SEQ_HEADER, sequence]);
    }
    if (withheld) headers.push([GAP_KIND_HEADER, "withheld"], [GAP_FIRST_SEQ_HEADER, sequence]);
    decode(headers, NO_BODY);
    return headers;
  });
}

/** A catch-up answer's `gap`: the first sequence the gap covers and its kind. */
export interface CatchupGap {
  readonly kind: (typeof CATCHUP_GAP_KINDS)[number];
  readonly first_seq: bigint;
}

/** A catch-up answer's `gap`, decoded from its JSON text as every native decoder reads it
 *  (`readNativeJson`): null for none, else `{kind, first_seq}` with a kind of CATCHUP_GAP_KINDS
 *  and a first sequence from 1 to JSON_SEQUENCE_MAX. Undefined refuses it. */
export function decodeCatchupGap(text: string): CatchupGap | null | undefined {
  let value: unknown;
  try {
    value = readNativeJson(text);
  } catch {
    return undefined;
  }
  if (value === null) return null;
  if (typeof value !== "object" || Array.isArray(value)) return undefined;
  const kind = "kind" in value ? value.kind : undefined;
  const firstSeq = "first_seq" in value ? value.first_seq : undefined;
  if (typeof kind !== "string" || !(CATCHUP_GAP_KINDS as readonly string[]).includes(kind)) {
    return undefined;
  }
  if (!isWholeNumber(firstSeq, JSON_SEQUENCE_MAX) || firstSeq < 1) return undefined;
  return { kind: kind as CatchupGap["kind"], first_seq: BigInt(firstSeq) };
}

/** The JSON text of a catch-up answer's `gap` as a page and an answer carry it: null for none,
 *  else `{kind, first_seq}`. It throws for a kind outside CATCHUP_GAP_KINDS and a first sequence
 *  past JSON_SEQUENCE_MAX; `decodeCatchupGap` reads back what it writes. The Go twin is
 *  `native.AppendCatchupGap`. */
export function encodeCatchupGap(gap: CatchupGap | null): string {
  if (gap === null) return "null";
  if (!CATCHUP_GAP_KINDS.includes(gap.kind))
    throw new TypeError(`${gap.kind} is no catch-up gap kind`);
  return `{"kind":${jsonString(gap.kind)},"first_seq":${wholeNumberText(gap.first_seq, JSON_SEQUENCE_MAX)}}`;
}

/**
 * The field of a catch-up tail answer that names `restored_through`: the last sequence of
 * ENVOY_MAILBOXES that a restore recovered while writers were held, from the restore's recovery
 * record, so the library knows which copies the restore kept, every copy at or below it. A tail
 * answer carries it only where its `mailbox_stream_id` is an identity that a restore created.
 */
export const RESTORED_THROUGH_FIELD = "restored_through" as const;

/**
 * A catch-up tail answer's `restored_through`, read from its field's JSON text as every native
 * decoder reads it (`readNativeJson`), against the answer's mailbox stream identity and tail, which
 * the tail answer's decoder reads and passes: null where the answer carries no such field
 * (`text` undefined), as for an identity no restore created, else a whole number from 0 to the
 * tail. Undefined refuses it: a `restored_through` above the tail, any other value, JSON null
 * among them, and an identity that is no stream identity.
 */
export function decodeRestoredThrough(
  mailboxStreamId: string,
  tail: bigint,
  text: string | undefined
): bigint | null | undefined {
  if (!isStreamId(mailboxStreamId)) return undefined;
  if (text === undefined) return null;
  let value: unknown;
  try {
    value = readNativeJson(text);
  } catch {
    return undefined;
  }
  if (!isWholeNumber(value, JSON_SEQUENCE_MAX) || BigInt(value) > tail) return undefined;
  return BigInt(value);
}

/** The JSON text of a tail answer's `restored_through` for an identity a restore created, which
 *  `decodeRestoredThrough` takes back. It throws for what that decoder refuses: a
 *  `restored_through` above the tail, or an identity that is no stream identity. */
export function encodeRestoredThrough(
  mailboxStreamId: string,
  tail: bigint,
  restoredThrough: bigint
): string {
  const text = wholeNumberText(restoredThrough, JSON_SEQUENCE_MAX);
  if (decodeRestoredThrough(mailboxStreamId, tail, text) === undefined) {
    throw new RangeError(
      `restored_through ${restoredThrough} of ${JSON.stringify(mailboxStreamId)} is above the tail ${tail}, or the identity is no stream identity`
    );
  }
  return text;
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

// A JSON string as ECMAScript's JSON.stringify writes it: `"` and `\` escaped, the short escapes
// for backspace, form feed, line feed, carriage return and tab, every other code point below
// U+0020 as \u00xx, and nothing else escaped. At most six bytes stand for one byte of input.
function jsonString(text: string): string {
  if (!isWellFormedText(text)) throw new TypeError("a JSON string holds a lone surrogate");
  return JSON.stringify(text);
}

function encodeItem(item: StoredReadItem): string {
  return `{"seq":${wholeNumberText(item.seq, JSON_SEQUENCE_MAX)},"subject":${jsonString(item.subject)},"stored_at":"${formatNatsTimeStamp(item.stored_at_ns)}","envelope":"${base64(item.envelope, BASE64_ALPHABET, true)}"}`;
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
  return `{"stream_id":${jsonString(page.stream_id)},"messages":[${page.messages.map(encodeItem).join(",")}],"next_seq":${wholeNumberText(page.next_seq, JSON_SEQUENCE_MAX)},"gap":${encodeCatchupGap(page.gap)},"bound_ended":${page.bound_ended},"max_wait_ms":${STORED_READ_MAX_WAIT_MS}}`;
}

/** A JSON value of a page read as an object of the fields named K, each possibly absent. */
type PageFields<K extends string> = { readonly [P in K]?: unknown };

function pageObject<K extends string>(what: string, value: unknown): PageFields<K> {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new TypeError(`${what} is not a JSON object`);
  }
  return value as PageFields<K>;
}

/** The bytes of standard base64 with padding, refused unless `text` is their one encoding. */
function canonicalBase64(what: string, text: string): Uint8Array {
  let bytes: Uint8Array;
  try {
    bytes = Uint8Array.from(atob(text), (character) => character.charCodeAt(0));
  } catch {
    throw new TypeError(`${what} is not standard base64`);
  }
  if (base64(bytes, BASE64_ALPHABET, true) !== text)
    throw new TypeError(`${what} is not canonical base64`);
  return bytes;
}

/**
 * A stored-read page read from its JSON text as `encodeStoredReadPage` writes it, ignoring a field
 * it does not know: a `stream_id`, at most STORED_READ_PAGE_MAX_ITEMS messages, each with its
 * `seq`, a `subject` of 1 to SUBJECT_MAX_BYTES bytes, `stored_at` in `Nats-Time-Stamp`'s form and
 * its `envelope` in canonical standard base64, `next_seq`, `gap` (`decodeCatchupGap`),
 * `bound_ended` and `max_wait_ms: 30000`. It throws for anything else. The Go twin is
 * `native.DecodeStoredReadPage`.
 */
export function decodeStoredReadPage(text: string): StoredReadPage {
  const page = pageObject<
    "stream_id" | "messages" | "next_seq" | "gap" | "bound_ended" | "max_wait_ms"
  >("a stored-read page", readNativeJson(text));
  const streamId = page.stream_id;
  if (typeof streamId !== "string" || !isStreamId(streamId)) {
    throw new TypeError("the page's stream_id is no stream id");
  }
  const messages = page.messages;
  if (!Array.isArray(messages) || messages.length > STORED_READ_PAGE_MAX_ITEMS) {
    throw new TypeError(
      `the page's messages is not a list of at most ${STORED_READ_PAGE_MAX_ITEMS}`
    );
  }
  const items = messages.map((entry, i): StoredReadItem => {
    const what = `the page's messages[${i}]`;
    const item = pageObject<"seq" | "subject" | "stored_at" | "envelope">(what, entry);
    if (!isWholeNumber(item.seq, JSON_SEQUENCE_MAX))
      throw new TypeError(`${what} seq is not a sequence`);
    const subject = item.subject;
    if (typeof subject !== "string" || subject === "" || utf8Bytes(subject) > SUBJECT_MAX_BYTES) {
      throw new TypeError(`${what} subject is not a subject`);
    }
    const stamp = item.stored_at;
    const storedAt = typeof stamp === "string" ? parseNatsTimeStamp(stamp) : undefined;
    if (storedAt === undefined || formatNatsTimeStamp(storedAt) !== stamp) {
      throw new TypeError(`${what} stored_at is not a Nats-Time-Stamp`);
    }
    const envelope = item.envelope;
    if (typeof envelope !== "string") throw new TypeError(`${what} envelope is not base64`);
    return {
      seq: BigInt(item.seq),
      subject,
      stored_at_ns: storedAt,
      envelope: canonicalBase64(`${what} envelope`, envelope),
    };
  });
  if (!isWholeNumber(page.next_seq, JSON_SEQUENCE_MAX)) {
    throw new TypeError("the page's next_seq is not a sequence");
  }
  if (!("gap" in page)) throw new TypeError("the page has no gap");
  const gap = decodeCatchupGap(JSON.stringify(page.gap));
  if (gap === undefined) throw new TypeError("the page's gap is not a catch-up gap or null");
  if (typeof page.bound_ended !== "boolean") {
    throw new TypeError("the page's bound_ended is not true or false");
  }
  if (page.max_wait_ms !== STORED_READ_MAX_WAIT_MS) {
    throw new TypeError(`the page's max_wait_ms is not ${STORED_READ_MAX_WAIT_MS}`);
  }
  return {
    stream_id: streamId,
    messages: items,
    next_seq: BigInt(page.next_seq),
    gap,
    bound_ended: page.bound_ended,
  };
}

/** The encoded bytes `item` takes in a page, before the comma between it and the next: the item
 *  with no envelope, and the envelope's padded base64, which is ASCII of four characters for every
 *  three bytes or part of three, so the envelope is never encoded to be measured. */
export function storedReadItemBytes(item: StoredReadItem): number {
  return (
    utf8Bytes(encodeItem({ ...item, envelope: new Uint8Array(0) })) +
    4 * Math.ceil(item.envelope.length / 3)
  );
}

const JSON_SEQUENCE_DIGITS = JSON_SEQUENCE_MAX.toString().length;
const LONGEST_CATCHUP_GAP_KIND = Math.max(...CATCHUP_GAP_KINDS.map((kind) => kind.length));

/**
 * The most bytes one item of a page takes beside its envelope's base64, computed from the codec:
 * `seq` at JSON_SEQUENCE_MAX's digits, `subject` at SUBJECT_MAX_BYTES with every byte at its
 * longest JSON escape, six bytes (`\u00xx`), and `stored_at` at 30 characters.
 */
export const STORED_READ_ITEM_FIXED_MAX_BYTES =
  `{"seq":,"subject":"","stored_at":"","envelope":""}`.length +
  JSON_SEQUENCE_DIGITS +
  6 * SUBJECT_MAX_BYTES +
  NATS_TIME_STAMP_MAX_LENGTH;

/**
 * The most bytes one item of a page takes for a stored envelope of `envelopeBytes` bytes:
 * STORED_READ_ITEM_FIXED_MAX_BYTES and the envelope's base64, four characters for every three
 * bytes or part of three. An envelope size whose bound passes JSON_SEQUENCE_MAX is refused
 * (`checkBudget`); `Math.ceil` of a third of a safe integer is exact, since below 2^52 the
 * quotient's third or two thirds never rounds to a whole number.
 */
export function storedReadItemMaxBytes(envelopeBytes: number): number {
  if (!Number.isSafeInteger(envelopeBytes) || envelopeBytes < 0) {
    throw new RangeError(`${envelopeBytes} is not a byte count`);
  }
  return checkBudget(
    STORED_READ_ITEM_FIXED_MAX_BYTES + 4 * Math.ceil(envelopeBytes / 3),
    "envelope size",
    envelopeBytes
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
 *  source. The deployed reply limit is at least this. A source limit whose budget passes
 *  JSON_SEQUENCE_MAX is refused (`checkBudget`). */
export function storedReadPageBudgetBytes(sourceLimit: number): number {
  checkSourceLimit(sourceLimit);
  return checkBudget(
    STORED_READ_PAGE_METADATA_MAX_BYTES + storedReadItemMaxBytes(sourceLimit),
    "source limit",
    sourceLimit
  );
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
