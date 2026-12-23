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

export const ENVOY_MAILBOXES_STREAM = "ENVOY_MAILBOXES";
/** The control stream: the leading copies of fan-out's pass records, and catch-up's witnesses and
 *  confirmation records beside them. */
export const ENVOY_CONTROL_STREAM = "ENVOY_CONTROL";

export const NATS_STREAM_HEADER = "Nats-Stream";
export const NATS_SUBJECT_HEADER = "Nats-Subject";
export const NATS_SEQUENCE_HEADER = "Nats-Sequence";
export const NATS_TIME_STAMP_HEADER = "Nats-Time-Stamp";
export const NATS_LAST_SEQUENCE_HEADER = "Nats-Last-Sequence";
export const NATS_TTL_HEADER = "Nats-TTL";
export const NATS_MSG_ID_HEADER = "Nats-Msg-Id";
export const NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER = "Nats-Expected-Last-Subject-Sequence";
export const NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_SUBJECT_HEADER =
  "Nats-Expected-Last-Subject-Sequence-Subject";

export const ORIGIN_SUBJECT_HEADER = "Envoy-Origin-Subject";
export const ORIGIN_PROJECT_HEADER = "Envoy-Origin-Project";
export const MAILBOX_STREAM_ID_HEADER = "Envoy-Mailbox-Stream-Id";
/**
 * A session copy's or marker's predecessor on its mailbox subject, `<sequence> <unix
 * milliseconds>` (`formatMailboxPredecessor`, `parseMailboxPredecessor`): the sequence of the
 * message stored before it there and that message's write time, absent where the subject held
 * none; its header line is at most 63 bytes. The write time is fan-out's clock when the
 * predecessor's acknowledgement arrived, or when fan-out confirmed a duplicate answer as its own; a
 * term marker names the stored time of the message it follows. Fan-out writes it with no
 * condition, since a publish carries one subject condition.
 */
export const MAILBOX_PREDECESSOR_HEADER = "Envoy-Mailbox-Predecessor";
export const SOURCE_STREAM_ID_HEADER = "Envoy-Source-Stream-Id";
export const SOURCE_SEQ_HEADER = "Envoy-Source-Seq";
export const ROLE_PREDECESSOR_HEADER = "Envoy-Role-Predecessor";
export const FRAME_HEADER = "Envoy-Frame";
export const FRAME_REQUEST_HEADER = "Envoy-Frame-Request";
export const MARKER_HEADER = "Envoy-Marker";
export const GAP_KIND_HEADER = "Envoy-Gap-Kind";
export const GAP_SEQ_HEADER = "Envoy-Gap-Seq";
export const GAP_FROM_HEADER = "Envoy-Gap-From";
export const GAP_THROUGH_HEADER = "Envoy-Gap-Through";
export const GAP_FIRST_SEQ_HEADER = "Envoy-Gap-First-Seq";
export const GAP_CONTEXT_HEADER = "Envoy-Gap-Context";
export const GAP_LOSS_HEADER = "Envoy-Gap-Loss";
export const SESSION_CONTEXTS_HEADER = "Envoy-Session-Contexts";

export const FANOUT_COPY_TTL = "72h";
export const ROLE_COPY_TTL = "never";
export const FANOUT_MSG_ID_PREFIX = "envoy-fanout:";
export const ROLE_COPY_MSG_ID_PREFIX = "role-copy:";

export const FRAME_KINDS = ["republished", "catchup", "role"] as const;
export type FrameKind = (typeof FRAME_KINDS)[number];
export const SERVICE_FRAME_KINDS = ["catchup", "role"] as const;
export type ServiceFrameKind = (typeof SERVICE_FRAME_KINDS)[number];
export const MAILBOX_KINDS = ["session", "role"] as const;
export type MailboxKind = (typeof MAILBOX_KINDS)[number];
export const FRAME_ITEM_TYPES = ["copy", "marker", "gap"] as const;
export const MARKER_KINDS = ["registration", "rebuild_complete", "term", "gap"] as const;
export type MarkerKind = (typeof MARKER_KINDS)[number];
export const SESSION_GAP_KINDS = [
  "retention",
  "stream_replaced",
  "repository_withheld",
  "context_unknown",
] as const;
export const ROLE_GAP_KINDS = ["expired", "lost", "retention"] as const;
export const CATCHUP_GAP_KINDS = ["retention", "stream_replaced", "expired", "lost"] as const;
export const SESSION_FRAME_GAP_KINDS = ["retention", "withheld"] as const;
export type GapKind =
  | (typeof SESSION_GAP_KINDS)[number]
  | (typeof ROLE_GAP_KINDS)[number]
  | (typeof CATCHUP_GAP_KINDS)[number]
  | (typeof SESSION_FRAME_GAP_KINDS)[number];
export const GAP_FORMS = ["scalar", "range"] as const;
export const FRAME_REFUSAL_REASONS = [
  "missing_header",
  "forbidden_header",
  "duplicate_header",
  "invalid_header",
  "forbidden_body",
] as const;
export type FrameRefusalReason = (typeof FRAME_REFUSAL_REASONS)[number];

export const STREAM_ID_MAX_BYTES = 64;
export const PROJECT_KEY_MAX_BYTES = 10;
export const JETSTREAM_HEADER_MAX_BYTES = 65535;
export const JSON_SEQUENCE_MAX = 2 ** 53 - 1;

export const STREAM_ID_PATTERN = new RegExp(`^[A-Za-z0-9._-]{1,${STREAM_ID_MAX_BYTES}}$`);
const DECIMAL = /^(0|[1-9][0-9]*)$/;
const HEADER_NAME = /^[!-9;-~]+$/;
const CANONICAL_TIME =
  /^([0-9]{4})-([0-9]{2})-([0-9]{2})T([0-9]{2}):([0-9]{2}):([0-9]{2})(?:\.([0-9]{0,8}[1-9]))?Z$/;
const DIGITS_U64 = SEQUENCE_MAX.toString().length;
const NS_PER_SECOND = 1_000_000_000n;
const INT64_MAX = 2n ** 63n - 1n;

export type NativeHeaders = readonly (readonly [name: string, value: string])[];

export interface FrameRefusal {
  readonly reason: FrameRefusalReason;
  readonly header: string;
}

export type FrameResult<T> =
  | { readonly ok: true; readonly value: T }
  | { readonly ok: false; readonly refusal: FrameRefusal };

export function isStreamId(value: string): boolean {
  return STREAM_ID_PATTERN.test(value);
}

export function isGapContextHeader(value: string): boolean {
  return isContextId(value);
}

export function isGapLossHeader(value: string): boolean {
  return isDigestHex(value);
}

function isOriginProject(value: string): boolean {
  return value === "" || PROJECT_KEY_PATTERN.test(value);
}

function isOriginSubject(value: string): boolean {
  return (
    value !== "" && utf8Bytes(value) <= SUBJECT_MAX_BYTES && value.split(".").every(isSubjectToken)
  );
}

function mailboxKindOf(subject: string): MailboxKind | undefined {
  if (parseSessionMailboxSubject(subject) !== undefined) return "session";
  if (!subject.startsWith(ENVOY_ROLE_MAILBOX_PREFIX) || utf8Bytes(subject) > SUBJECT_MAX_BYTES) {
    return undefined;
  }
  const tokens = subject.slice(ENVOY_ROLE_MAILBOX_PREFIX.length).split(".");
  return tokens.length === 2 && tokens.every(isSubjectToken) ? "role" : undefined;
}

export function formatSequence(seq: bigint): string {
  if (seq < 0n || seq > SEQUENCE_MAX) throw new RangeError(`${seq} is not a sequence`);
  return seq.toString();
}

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

export function formatNatsTimeStamp(ns: bigint): string {
  if (ns < 0n || ns > INT64_MAX) throw new RangeError(`${ns} ns is no stored time`);
  const seconds = ns / NS_PER_SECOND;
  const fraction = ns % NS_PER_SECOND;
  let text = new Date(Number(seconds) * 1000).toISOString().slice(0, "2006-01-02T15:04:05".length);
  if (fraction > 0n) text += `.${fraction.toString().padStart(9, "0").replace(/0+$/, "")}`;
  return `${text}Z`;
}

function daysFromCivil(year: number, month: number, day: number): number {
  const y = month <= 2 ? year - 1 : year;
  const era = Math.floor(y / 400);
  const yoe = y - era * 400;
  const doy = Math.floor((153 * (month > 2 ? month - 3 : month + 9) + 2) / 5) + day - 1;
  const doe = yoe * 365 + Math.floor(yoe / 4) - Math.floor(yoe / 100) + doy;
  return era * 146097 + doe - 719468;
}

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

export function parseNatsTimeStamp(value: string): bigint | undefined {
  const ns = parseCanonicalTime(value);
  return ns !== undefined && ns >= 0n && ns <= INT64_MAX ? ns : undefined;
}

const HEADER_PREAMBLE = "NATS/1.0\r\n";
const NAME_SEPARATOR = ": ";
const LINE_END = "\r\n";
const NONCE_SEPARATOR = ":";
const NATS_TIME_STAMP_MAX_LENGTH = "2006-01-02T15:04:05.999999999Z".length;

function headerLineBytes(name: string, valueBytes: number): number {
  return utf8Bytes(name) + NAME_SEPARATOR.length + valueBytes + LINE_END.length;
}

export function encodeHeaderBlock(headers: NativeHeaders): string {
  let block = HEADER_PREAMBLE;
  for (const [name, value] of headers) {
    if (!HEADER_NAME.test(name)) throw new TypeError(`${JSON.stringify(name)} is no header name`);
    if (/[\r\n]/.test(value)) throw new TypeError(`header ${name} holds a line break`);
    block += `${name}${NAME_SEPARATOR}${value}${LINE_END}`;
  }
  return `${block}${LINE_END}`;
}

export function headerBlockBytes(headers: NativeHeaders): number {
  return utf8Bytes(encodeHeaderBlock(headers));
}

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

export const FANOUT_COPY_HEADER_BASE_BYTES =
  HEADER_PREAMBLE.length +
  headerLineBytes(NATS_TTL_HEADER, FANOUT_COPY_TTL.length) +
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

export const ROLE_COPY_HEADER_MAX_BYTES =
  HEADER_PREAMBLE.length +
  headerLineBytes(NATS_TTL_HEADER, ROLE_COPY_TTL.length) +
  headerLineBytes(NATS_MSG_ID_HEADER, ROLE_COPY_MSG_ID_PREFIX.length + DIGEST_HEX_LENGTH) +
  headerLineBytes(NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER, DIGITS_U64) +
  headerLineBytes(MAILBOX_STREAM_ID_HEADER, STREAM_ID_MAX_BYTES) +
  ROLE_COPY_ENVOY_BYTES +
  LINE_END.length;

function republishLinesBytes(subjectBytes: number): number {
  return (
    headerLineBytes(NATS_STREAM_HEADER, ENVOY_MAILBOXES_STREAM.length) +
    headerLineBytes(NATS_SUBJECT_HEADER, subjectBytes) +
    headerLineBytes(NATS_SEQUENCE_HEADER, DIGITS_U64) +
    headerLineBytes(NATS_TIME_STAMP_HEADER, NATS_TIME_STAMP_MAX_LENGTH) +
    headerLineBytes(NATS_LAST_SEQUENCE_HEADER, DIGITS_U64)
  );
}

export const REPUBLISH_HEADER_GROWTH_BYTES = republishLinesBytes(SUBJECT_MAX_BYTES);

const SESSION_MAILBOX_SUBJECT_MAX_BYTES =
  ENVOY_SESSION_MAILBOX_PREFIX.length + ENVOY_NATIVE_SESSION_ID_MAX_BYTES + 1 + DIGEST_HEX_LENGTH;

export const SESSION_CONTEXTS_SEPARATOR = ",";

function sessionContextsLineBytes(ids: number): number {
  return headerLineBytes(
    SESSION_CONTEXTS_HEADER,
    (DIGEST_HEX_LENGTH + SESSION_CONTEXTS_SEPARATOR.length) * ids -
      SESSION_CONTEXTS_SEPARATOR.length
  );
}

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

const SESSION_RETENTION_GAP_BYTES =
  headerLineBytes(GAP_KIND_HEADER, "retention".length) +
  headerLineBytes(GAP_FIRST_SEQ_HEADER, DIGITS_U64);

export const SESSION_SERVICE_FRAME_HEADER_BASE_BYTES = serviceFrameHeaderMax(
  "catchup",
  SESSION_MAILBOX_SUBJECT_MAX_BYTES,
  SESSION_COPY_ENVOY_BYTES + SESSION_RETENTION_GAP_BYTES
);

export const ROLE_SERVICE_FRAME_HEADER_MAX_BYTES = Math.max(
  serviceFrameHeaderMax("catchup", SUBJECT_MAX_BYTES, ROLE_COPY_ENVOY_BYTES),
  serviceFrameHeaderMax("role", SUBJECT_MAX_BYTES, ROLE_COPY_ENVOY_BYTES)
);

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

export function fanoutCopyHeaderMaxBytes(contextCap: number): number {
  checkContextCap(contextCap);
  return FANOUT_COPY_HEADER_BASE_BYTES + sessionContextsLineBytes(contextCap);
}

export function copyHeaderMaxBytes(contextCap: number): number {
  return Math.max(fanoutCopyHeaderMaxBytes(contextCap), ROLE_COPY_HEADER_MAX_BYTES);
}

export function copyHeaderFits(bytes: number, contextCap: number): boolean {
  return isContextCap(contextCap) && bytes <= copyHeaderMaxBytes(contextCap);
}

export function serviceFrameHeaderMaxBytes(contextCap: number): number {
  checkContextCap(contextCap);
  return Math.max(
    SESSION_SERVICE_FRAME_HEADER_BASE_BYTES + sessionContextsLineBytes(contextCap),
    ROLE_SERVICE_FRAME_HEADER_MAX_BYTES
  );
}

export const NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES = 83_154 + 4_608;

function checkSourceLimit(sourceLimit: number): void {
  if (!Number.isSafeInteger(sourceLimit) || sourceLimit < 1) {
    throw new RangeError(`source limit ${sourceLimit} is not a positive byte count`);
  }
}

function checkBudget(bytes: number, input: string, value: number): number {
  if (bytes > JSON_SEQUENCE_MAX) {
    throw new RangeError(`${input} ${value} gives a budget past ${JSON_SEQUENCE_MAX} bytes`);
  }
  return bytes;
}

export function mailboxMaxMsgSize(sourceLimit: number, contextCap: number): number {
  checkSourceLimit(sourceLimit);
  return checkBudget(copyHeaderMaxBytes(contextCap) + sourceLimit, "source limit", sourceLimit);
}

export function republishedFrameMaxBytes(sourceLimit: number, contextCap: number): number {
  return checkBudget(
    mailboxMaxMsgSize(sourceLimit, contextCap) + REPUBLISH_HEADER_GROWTH_BYTES,
    "source limit",
    sourceLimit
  );
}

export function serviceFrameMaxBytes(sourceLimit: number, contextCap: number): number {
  checkSourceLimit(sourceLimit);
  return checkBudget(
    serviceFrameHeaderMaxBytes(contextCap) + sourceLimit,
    "source limit",
    sourceLimit
  );
}

export const ROLE_SERVICE_FRAME_MAX_BYTES =
  ROLE_SERVICE_FRAME_HEADER_MAX_BYTES +
  NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES +
  NATS_MAX_CONTROL_LINE_BYTES +
  LINE_END.length;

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
  const sorted = [...contexts].sort();
  for (let i = 1; i < sorted.length; i++) {
    if (sorted[i] === sorted[i - 1]) throw new TypeError(`context id ${sorted[i]} is named twice`);
  }
  return sorted.join(SESSION_CONTEXTS_SEPARATOR);
}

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

export interface FanoutCopyInput {
  readonly sourceSubject: string;
  readonly sourceStreamId: string;
  readonly sourceSeq: bigint;
  readonly sender: string;
  readonly publicationId: PublicationId;
  readonly originProject: string;
  readonly mailboxSubject: string;
  readonly mailboxStreamId: string;
  readonly sessionContexts: readonly string[];
  readonly contextCap: number;
  readonly fencePartition: bigint;
  readonly fenceSeq: bigint;
  readonly nonce?: string;
}

export interface RoleCopyInput {
  readonly originSubject: string;
  readonly sender: string;
  readonly publicationId: PublicationId;
  readonly originProject: string;
  readonly mailboxSubject: string;
  readonly mailboxStreamId: string;
  readonly predecessor: bigint;
}

function checkCopyCommon(originSubject: string, originProject: string, mailboxStreamId: string) {
  if (!isOriginSubject(originSubject)) throw new TypeError("the origin subject is no subject");
  if (!isOriginProject(originProject)) {
    throw new TypeError("the origin project is neither empty nor a project key");
  }
  if (!isStreamId(mailboxStreamId)) throw new TypeError("the mailbox stream id is no stream id");
}

function fanoutWriterHeaders(
  id: string,
  nonce: string | undefined,
  fencePartition: bigint,
  fenceSeq: bigint
): [string, string][] {
  return [
    [NATS_TTL_HEADER, FANOUT_COPY_TTL],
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
    ...fanoutWriterHeaders(id, input.nonce, input.fencePartition, input.fenceSeq),
    [PUBLICATION_DIGEST_HEADER, digest],
    [ORIGIN_SUBJECT_HEADER, input.sourceSubject],
    [ORIGIN_PROJECT_HEADER, input.originProject],
    [MAILBOX_STREAM_ID_HEADER, input.mailboxStreamId],
    [SOURCE_STREAM_ID_HEADER, input.sourceStreamId],
    [SOURCE_SEQ_HEADER, formatSequence(input.sourceSeq)],
    [SESSION_CONTEXTS_HEADER, contexts],
  ];
}

export type FanoutMarkerKind =
  | "registration"
  | "rebuild_complete"
  | "term"
  | (typeof SESSION_GAP_KINDS)[number];

export interface FanoutMarkerInput {
  readonly kind: FanoutMarkerKind;
  readonly mailboxSubject: string;
  readonly mailboxStreamId: string;
  readonly sourceStreamId?: string;
  readonly sourceSeq?: bigint;
  readonly registrationOrigin?: string;
  readonly registrationRevision?: bigint;
  readonly notificationsStreamId?: string;
  readonly recoveryId?: string;
  readonly gapStreamId?: string;
  readonly gapFirstSeq?: bigint;
  readonly gapContext?: string;
  readonly gapLoss?: string;
  readonly fencePartition: bigint;
  readonly fenceSeq: bigint;
  /** A term marker's condition: the last sequence of its own mailbox subject that its writer
   *  read, which the publish expects there, 0 for a subject that holds none. */
  readonly expectedSeq?: bigint;
  readonly nonce?: string;
}

const RECOVERY_ID = /^[\p{L}\p{M}\p{N}\p{P}\p{S}]+$/u;

function isSessionGapKind(kind: string): kind is (typeof SESSION_GAP_KINDS)[number] {
  return (SESSION_GAP_KINDS as readonly string[]).includes(kind);
}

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
      loss
    ) {
      throw new TypeError(
        "a registration marker names its registration's resolved pair, a stream identity and a sequence above 0, its registration's origin and a revision from 1 to JSON_SEQUENCE_MAX, and the ENVOY_NOTIFICATIONS identity it was resolved under, and no recovery, gap or loss"
      );
    }
  } else if (input.kind === "rebuild_complete") {
    if (!RECOVERY_ID.test(input.recoveryId ?? "") || registration || gap || loss) {
      throw new TypeError(
        "a rebuild_complete marker names its recovery id, and no registration record, gap or loss"
      );
    }
  } else if (input.kind === "context_unknown") {
    if (
      !isGapContextHeader(gapContext) ||
      !isGapLossHeader(gapLoss) ||
      registration ||
      rebuild ||
      gap
    ) {
      throw new TypeError(
        "a context_unknown marker names its context id and its loss identity, each 64 lowercase hex characters, and no registration record, recovery or gap position"
      );
    }
  } else if (isSessionGapKind(input.kind)) {
    if (!isStreamId(gapStreamId) || gapFirstSeq < 1n || registration || rebuild || loss) {
      throw new TypeError(
        "a gap marker names its stream identity and a first sequence above 0, and no registration record, recovery or loss"
      );
    }
  } else {
    throw new TypeError(`${JSON.stringify(input.kind)} is no kind of fan-out marker`);
  }
}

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
        : input.kind === "context_unknown"
          ? [{ digest: input.gapLoss as string }]
          : [input.gapStreamId as string, input.gapFirstSeq as bigint];
  return fanoutMarkerDigest(input.kind, kindInputs, input.mailboxSubject);
}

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
  const headers = fanoutWriterHeaders(id, input.nonce, input.fencePartition, input.fenceSeq);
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

export interface MarkerSource {
  readonly stream_id: string;
  readonly seq: bigint;
}

export type FrameItem =
  | { readonly type: "copy"; readonly copy: FrameCopy }
  | {
      readonly type: "marker";
      readonly marker: "registration";
      readonly marker_source: MarkerSource;
    }
  | { readonly type: "marker"; readonly marker: "rebuild_complete" | "term" }
  | { readonly type: "gap"; readonly gap: FrameGap };

export interface RoleFrameRequest {
  readonly holder: string;
  readonly holder_generation: bigint;
  readonly holder_epoch: bigint;
}

export interface NativeFrame {
  readonly kind: FrameKind;
  readonly mailbox: MailboxKind;
  readonly subject: string;
  readonly mailbox_session?: string;
  readonly mailbox_context?: string;
  readonly sequence: bigint;
  readonly stored_at_ns: bigint;
  readonly last_sequence: bigint;
  readonly mailbox_stream_id: string;
  readonly catchup_request_id?: string;
  readonly role_request?: RoleFrameRequest;
  readonly role_predecessor?: bigint;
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
const LOSS_HEADERS = [GAP_CONTEXT_HEADER, GAP_LOSS_HEADER];
const GAP_HEADERS = [
  GAP_KIND_HEADER,
  GAP_SEQ_HEADER,
  GAP_FROM_HEADER,
  GAP_THROUGH_HEADER,
  ...LOSS_HEADERS,
];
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
];
const WITHHELD_FORBIDDEN_HEADERS = ITEM_HEADERS.filter((name) => name !== GAP_KIND_HEADER);
const COPY_ONLY_HEADERS = [
  ORIGIN_SUBJECT_HEADER,
  ORIGIN_PROJECT_HEADER,
  SOURCE_STREAM_ID_HEADER,
  SOURCE_SEQ_HEADER,
  SESSION_CONTEXTS_HEADER,
];
const REGISTRATION_FORBIDDEN_HEADERS = [
  ORIGIN_SUBJECT_HEADER,
  ORIGIN_PROJECT_HEADER,
  SESSION_CONTEXTS_HEADER,
];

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

function readSessionContexts(value: string, subject: string): readonly string[] {
  const contexts = parseSessionContextsHeader(value, SESSION_CONTEXTS_MAX_IDS);
  const mailbox = parseSessionMailboxSubject(subject);
  if (contexts === undefined || mailbox === undefined || !contexts.includes(mailbox.ctx)) {
    refuse("invalid_header", SESSION_CONTEXTS_HEADER);
  }
  return contexts;
}

function readGapBefore(map: Map<string, string>, sequence: bigint): FrameGap | undefined {
  if (!map.has(GAP_KIND_HEADER) && !map.has(GAP_FIRST_SEQ_HEADER)) return undefined;
  requiredValue(map, GAP_KIND_HEADER, (value) => value === "retention");
  const firstSeq = requiredSequence(map, GAP_FIRST_SEQ_HEADER);
  if (firstSeq !== sequence) refuse("invalid_header", GAP_FIRST_SEQ_HEADER);
  return { kind: "retention", first_seq: firstSeq };
}

function readWithheld(map: Map<string, string>, sequence: bigint, body: Uint8Array): FrameItem {
  forbid(map, WITHHELD_FORBIDDEN_HEADERS);
  const firstSeq = requiredSequence(map, GAP_FIRST_SEQ_HEADER);
  if (firstSeq !== sequence) refuse("invalid_header", GAP_FIRST_SEQ_HEADER);
  if (body.length > 0) refuse("forbidden_body", GAP_KIND_HEADER);
  return { type: "gap", gap: { kind: "withheld", first_seq: firstSeq } };
}

function readItem(
  map: Map<string, string>,
  mailbox: MailboxKind,
  subject: string,
  sequence: bigint,
  streamId: string,
  gapBefore: boolean
): FrameItem {
  const marker = map.get(MARKER_HEADER);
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
  if (
    !(MARKER_KINDS as readonly string[]).includes(marker) ||
    (mailbox === "role" && marker !== "gap")
  ) {
    refuse("invalid_header", MARKER_HEADER);
  }
  forbid(map, marker === "registration" ? REGISTRATION_FORBIDDEN_HEADERS : COPY_ONLY_HEADERS);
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
  const sessionCatchup = kind === "catchup" && mailbox === "session";
  let gapBefore: FrameGap | undefined;
  let item: FrameItem;
  if (sessionCatchup && map.get(GAP_KIND_HEADER) === "withheld") {
    item = readWithheld(map, sequence, body);
  } else {
    gapBefore =
      sessionCatchup && !map.has(MARKER_HEADER) ? readGapBefore(map, sequence) : undefined;
    if (gapBefore === undefined) forbid(map, [GAP_FIRST_SEQ_HEADER]);
    item = readItem(map, mailbox, subject, sequence, streamId, gapBefore !== undefined);
  }
  if (kind === "role" && lastSequence !== rolePredecessor) {
    refuse("invalid_header", NATS_LAST_SEQUENCE_HEADER);
  }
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

export function decodeFrame(headers: NativeHeaders, body: Uint8Array): FrameResult<NativeFrame> {
  return attempt(() => decode(headers, body));
}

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
      readonly readStreamId: string;
      readonly requestId: string;
      readonly lastSequence: bigint;
      readonly retentionGap?: boolean;
      readonly withheld?: boolean;
      /** Whether this frame stands as a retention gap item in the place of `stored`, a copy of a
       *  predecessor's mailbox in an inherited read that is not for the successor, before which
       *  the predecessor check told a retention gap. */
      readonly retentionGapItem?: boolean;
    }
  | {
      readonly kind: "role";
      readonly stored: StoredCopy;
      readonly readStreamId: string;
      readonly holder: string;
      readonly holderGeneration: bigint;
      readonly holderEpoch: bigint;
    };

const NO_BODY = new Uint8Array(0);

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
    const gapItem = input.kind === "catchup" && input.retentionGapItem === true;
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
    if (withheld || gapItem) {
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
    if (gapItem) headers.push([MARKER_HEADER, "gap"], [GAP_KIND_HEADER, "retention"]);
    if (input.kind === "catchup" && input.retentionGap === true) {
      headers.push([GAP_KIND_HEADER, "retention"], [GAP_FIRST_SEQ_HEADER, sequence]);
    }
    if (withheld) headers.push([GAP_KIND_HEADER, "withheld"], [GAP_FIRST_SEQ_HEADER, sequence]);
    decode(headers, NO_BODY);
    return headers;
  });
}

export interface CatchupGap {
  readonly kind: (typeof CATCHUP_GAP_KINDS)[number];
  readonly first_seq: bigint;
}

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

export const RESTORED_THROUGH_FIELD = "restored_through" as const;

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

export const STORED_READ_PAGE_MAX_ITEMS = 100;
export const STORED_READ_MAX_WAIT_MS = 30000;

export interface StoredReadItem {
  readonly seq: bigint;
  readonly subject: string;
  readonly stored_at_ns: bigint;
  readonly envelope: Uint8Array;
}

export interface StoredReadPage {
  readonly stream_id: string;
  readonly messages: readonly StoredReadItem[];
  readonly next_seq: bigint;
  readonly gap: CatchupGap | null;
  readonly bound_ended: boolean;
}

function jsonString(text: string): string {
  if (!isWellFormedText(text)) throw new TypeError("a JSON string holds a lone surrogate");
  return JSON.stringify(text);
}

function encodeItem(item: StoredReadItem): string {
  return `{"seq":${wholeNumberText(item.seq, JSON_SEQUENCE_MAX)},"subject":${jsonString(item.subject)},"stored_at":"${formatNatsTimeStamp(item.stored_at_ns)}","envelope":"${base64(item.envelope, BASE64_ALPHABET, true)}"}`;
}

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

export function storedReadItemBytes(item: StoredReadItem): number {
  return (
    utf8Bytes(encodeItem({ ...item, envelope: new Uint8Array(0) })) +
    4 * Math.ceil(item.envelope.length / 3)
  );
}

const JSON_SEQUENCE_DIGITS = JSON_SEQUENCE_MAX.toString().length;
const LONGEST_CATCHUP_GAP_KIND = Math.max(...CATCHUP_GAP_KINDS.map((kind) => kind.length));

export const STORED_READ_ITEM_FIXED_MAX_BYTES =
  `{"seq":,"subject":"","stored_at":"","envelope":""}`.length +
  JSON_SEQUENCE_DIGITS +
  6 * SUBJECT_MAX_BYTES +
  NATS_TIME_STAMP_MAX_LENGTH;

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

export const STORED_READ_PAGE_METADATA_MAX_BYTES =
  `{"stream_id":"","messages":[],"next_seq":,"gap":,"bound_ended":false,"max_wait_ms":${STORED_READ_MAX_WAIT_MS}}`
    .length +
  STREAM_ID_MAX_BYTES +
  JSON_SEQUENCE_DIGITS +
  `{"kind":"","first_seq":}`.length +
  LONGEST_CATCHUP_GAP_KIND +
  JSON_SEQUENCE_DIGITS;

export function storedReadPageBudgetBytes(sourceLimit: number): number {
  checkSourceLimit(sourceLimit);
  return checkBudget(
    STORED_READ_PAGE_METADATA_MAX_BYTES + storedReadItemMaxBytes(sourceLimit),
    "source limit",
    sourceLimit
  );
}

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
