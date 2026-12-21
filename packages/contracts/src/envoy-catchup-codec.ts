import { hasControlCharacter } from "./dispatch-href";
import { utf8Bytes } from "./dispatch-text-rules";
import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import {
  CATCHUP_AUTHORITY_PART_MAX_BYTES,
  CATCHUP_AUTHORITY_PROJECTS_MAX,
  CATCHUP_BUDGET_RECORD_VERSION,
  CATCHUP_CONTEXT_CHANGE_KINDS,
  CATCHUP_CONTEXT_LOSS_MARKS,
  CATCHUP_CONTEXT_RECORD_KINDS,
  CATCHUP_CONTEXT_STATUSES,
  CATCHUP_CONTEXT_VALUE_VERSION,
  CATCHUP_DISPATCH_ASKER_KINDS,
  CATCHUP_DISPATCH_PERSON_ID_MAX_BYTES,
  CATCHUP_LIMITS,
  CATCHUP_PASS_OUTCOMES,
  CATCHUP_RECORD_PROTOCOL,
  CATCHUP_RECOVERY_METADATA_PREFIX,
  CATCHUP_REFUSAL_CODES,
  CATCHUP_REFUSAL_REASONS,
  CATCHUP_REPOSITORY_NAME_PATTERN,
  CATCHUP_REPOSITORY_OWNER_PATTERN,
  CATCHUP_RESOLUTION_OUTCOMES,
  CATCHUP_RETRY_REFUSALS,
  CATCHUP_SETTLE_OUTCOMES,
  CATCHUP_STORED_READ_KINDS,
  CATCHUP_TOPIC_REFUSALS,
  CATCHUP_VERBS,
  type CatchupContextChangeKind,
  type CatchupContextLossMark,
  type CatchupContextRecordKind,
  type CatchupContextStatus,
  type CatchupDispatchAskerKind,
  type CatchupPassOutcome,
  type CatchupRefusalCode,
  type CatchupRefusalReason,
  type CatchupResolutionOutcome,
  type CatchupSettleOutcome,
} from "./envoy-catchup";
import {
  CATCHUP_SHAPES,
  type CatchupClosedListName,
  type CatchupField,
  type CatchupFieldType,
  type CatchupNativePiece,
  type CatchupShape,
  type CatchupWireTypeName,
} from "./envoy-catchup-shapes";
import {
  decodeInheritedReadAnswer,
  decodeInheritedReadRequest,
  decodePredecessorMail,
  decodeProgressReport,
  encodeInheritedReadAnswer,
  encodeInheritedReadRequest,
  encodePredecessorMail,
  encodeProgressReport,
  type InheritedReadAnswer,
  type InheritedReadRequest,
  type PredecessorMail,
  type ProgressReport,
} from "./envoy-native-catchup";
import { ENVOY_CONTEXT_DOMAIN } from "./envoy-native-context";
import {
  decodeEnvoyContextBinding,
  decodeEnvoyContextChallenge,
  decodeEnvoyContextCommitAnswer,
  type EnvoyContextBinding,
  type EnvoyContextChallenge,
  type EnvoyContextCommitAnswer,
  encodeEnvoyContextBinding,
  encodeEnvoyContextChallenge,
  encodeEnvoyContextCommitAnswer,
} from "./envoy-native-context-records";
import { SEQUENCE_MAX } from "./envoy-native-digest";
import {
  type CatchupGap,
  decodeCatchupGap,
  decodeRestoredThrough,
  encodeStoredReadPage,
  formatNatsTimeStamp,
  isStreamId,
  JSON_SEQUENCE_MAX,
  parseCanonicalTime,
  parseNatsTimeStamp,
  parseSequence,
  STORED_READ_MAX_WAIT_MS,
  STORED_READ_PAGE_MAX_ITEMS,
  type StoredReadItem,
  type StoredReadPage,
} from "./envoy-native-frames";
import {
  ENVOY_CONTEXT_RECORDS_BUCKET,
  ENVOY_SESSION_MAILBOX_PREFIX,
  isContextId,
  isNativeSessionId,
  isSubjectToken,
  repositoryAuthoritySubject,
  roleMailboxSubject,
} from "./envoy-native-subjects";
import {
  BASE64_ALPHABET,
  base64,
  isDigestHex,
  isRandomId,
  isWellFormedText,
  isWholeNumber,
  readNativeJson,
  textBytes,
} from "./envoy-native-text";
import { PROJECT_VISIBILITIES } from "./envoy-native-token";
import { goBlankPattern } from "./go-blank";
import { sha256Hex } from "./sha256";
import { SUBJECT_MAX_BYTES } from "./subject";

/**
 * The decoder and encoder of every catch-up body and record, by its field table in
 * `src/envoy-catchup-shapes.ts`. The Go twin is packages/envoy/listenerwire/catchup.go, which reads
 * the same tables from catchup_generated.go, and both run the vectors under
 * packages/envoy/listenerwire/testdata/catchup/. A decoder reads JSON as `readNativeJson` does
 * (digits alone for a number, no lone surrogate), refuses a missing or malformed field and a value
 * past its bound, and keeps the compatibility rule of its shape's kind. The encoder writes each
 * field in table order as `JSON.stringify` writes it, and refuses what the decoder refuses, so no
 * writer sends or stores a value a reader cannot read. A field that is a native piece (the commit
 * answer, the binding, the challenge answer and the native shapes) is read by the piece's own
 * decoder from the member's own text, as the Go twin's json.RawMessage holds it, so the piece keeps
 * its byte bound and its refusal of a member named twice. Two values of a context's records are
 * bytes rather than JSON, and have codecs of their own here: a topic text
 * (`decodeCatchupTopicText`) and the authority parts (`decodeCatchupAuthorityParts`). A message of
 * an authority subject or of the pass subject, a record or a validation record, is read with its
 * sequence and header by `decodeCatchupChained`.
 */

/** A refusal: its code and the fields its code carries. */
export interface CatchupRefusal {
  readonly code: CatchupRefusalCode;
  readonly retry_after_ms?: number;
  readonly reason?: CatchupRefusalReason;
  readonly retirement_seq?: number;
  readonly subject?: string;
}

/** An answer: the request id of the attempt it answers, and its result or one refusal. */
export type CatchupAnswer<Result> =
  | { readonly request_id: string; readonly result: Result }
  | { readonly request_id: string; readonly refusal: CatchupRefusal };

export interface CatchupTailRequest {
  readonly request_id: string;
  readonly progress?: ProgressReport;
}

/** The identity, tail and time a read captures together. */
export interface CatchupCapture {
  readonly mailbox_stream_id: string;
  readonly tail_seq: number;
  readonly tail_at: string;
}

export interface CatchupTailResult extends CatchupCapture {
  readonly predecessor_mail: PredecessorMail;
  readonly restored_through?: number;
  readonly registration: CatchupTailRegistration;
}

/** A tail check's answer: its result, the native challenge answer, or one refusal. */
export type CatchupTailAnswer =
  | CatchupAnswer<CatchupTailResult>
  | { readonly request_id: string; readonly challenge: EnvoyContextChallenge };

/** The registration in force a registered tail check names: its change id, its resolved pair, its
 *  captured triple and the first watermark. */
export interface CatchupTailRegistration {
  readonly change: string;
  readonly seq: number;
  readonly stream: string;
  readonly watermark: CatchupHeadWatermark;
  readonly accounted_seq: number;
  readonly accounted_at?: string;
}

export type CatchupInheritedRequest = InheritedReadRequest;
export type CatchupInheritedAnswer = CatchupAnswer<InheritedReadAnswer>;

/** An own-mailbox read from mailbox_seq, or a merged-view read from read_seq. */
export type CatchupCatchupRequest =
  | { readonly request_id: string; readonly mailbox_seq: number }
  | { readonly request_id: string; readonly mailbox_stream_id: string; readonly read_seq: number };

export interface CatchupFramesResult extends CatchupCapture {
  readonly last_frame_seq: number;
  readonly gap: CatchupGap | null;
  readonly bound_ended: boolean;
}

export type CatchupCatchupAnswer = CatchupAnswer<CatchupFramesResult>;

/** A context's authority: the scope, read_only and projects of the token answer its context id
 *  hashes, which a registration names and the context's authority parts hold. */
export interface CatchupAuthority {
  readonly scope: string;
  readonly read_only: boolean;
  readonly projects: readonly string[];
}

export interface CatchupRegisterRequest extends CatchupAuthority {
  readonly request_id: string;
  readonly change: string;
  readonly topics: readonly string[];
  readonly start?: number;
  readonly acknowledges?: EnvoyContextBinding;
}

/** What a registration answers: its commit answer, whose watermark is the pair it captured and
 *  keeps, with what the commit answer does not hold. */
export interface CatchupRegisterResult {
  readonly commit: EnvoyContextCommitAnswer;
  readonly mailbox_stream_id: string;
  readonly accounted_seq: number;
  readonly accounted_at?: string;
  readonly transfer?: CatchupHeadTransfer;
}

export interface CatchupRecordResult {
  readonly record_seq: number;
}

export interface CatchupFollowRequest {
  readonly request_id: string;
  readonly change: string;
  readonly topics: readonly string[];
}

export type CatchupUnfollowRequest = CatchupFollowRequest;
export interface CatchupRetireRequest {
  readonly request_id: string;
  readonly change: string;
}

export interface CatchupDeadLetterRequest {
  readonly request_id: string;
  readonly mailbox_seq: number;
  readonly reason: string;
  readonly detail?: string;
}

export type CatchupDeadLetterAnswer = CatchupAnswer<CatchupRecordResult>;

export interface CatchupReserveRequest {
  readonly request_id: string;
  readonly publication_id: string;
  readonly source: string;
}

export interface CatchupReserveResult {
  readonly counted: boolean;
  /** The reservation's instance, which its settle names: a counted reservation's alone. */
  readonly instance?: string;
}

export type CatchupReserveAnswer = CatchupAnswer<CatchupReserveResult>;

export interface CatchupSettleRequest {
  readonly request_id: string;
  readonly publication_id: string;
  readonly instance: string;
  readonly outcome: CatchupSettleOutcome;
}

export interface CatchupSettleResult {
  readonly refunded: boolean;
}

export type CatchupSettleAnswer = CatchupAnswer<CatchupSettleResult>;

/** A read's start: a time, or a sequence of a stream. */
export type CatchupReadStart =
  | { readonly since: string }
  | { readonly stream_id: string; readonly after_seq: number };

export type CatchupStoredReadRequest = {
  readonly request_id: string;
  readonly subject: string;
  readonly wait_ms: number;
  readonly max: number;
} & CatchupReadStart;

export type CatchupStoredReadAnswer = CatchupAnswer<StoredReadPage>;

export type CatchupDaemonReadRequest = {
  readonly request_id: string;
  readonly wait_ms: number;
  readonly max: number;
} & (
  | { readonly session_id: string; readonly context_id: string }
  | { readonly project: string; readonly role: string }
) &
  CatchupReadStart;

export interface CatchupDaemonReadResult {
  readonly page: StoredReadPage;
  readonly held_back: number;
}

export type CatchupDaemonReadAnswer = CatchupAnswer<CatchupDaemonReadResult>;

export interface CatchupReplayRequest {
  readonly request_id: string;
  readonly session_id: string;
  readonly context_id: string;
  readonly after_seq: number;
}

export type CatchupReplayAnswer = CatchupAnswer<CatchupFramesResult>;

export interface CatchupDispatchUnfollowRequest {
  readonly request_id: string;
  readonly sid: string;
  readonly topics: readonly string[];
  readonly change: string;
  readonly asker: CatchupDispatchAsker;
}

export interface CatchupDispatchAsker {
  readonly kind: CatchupDispatchAskerKind;
  readonly id: string;
}

export interface CatchupDispatchUnfollowResult {
  readonly change: string;
  readonly contexts: number;
  readonly seq?: number;
}

export type CatchupDispatchUnfollowAnswer = CatchupAnswer<CatchupDispatchUnfollowResult>;

/** A queued read: exactly one of a catch-up request and an inherited read. */
export interface CatchupQueuedRequest {
  readonly session_id: string;
  readonly context_id: string;
  readonly request?: CatchupCatchupRequest;
  readonly inherited?: InheritedReadRequest;
  readonly reply_subject: string;
  readonly received_at: string;
}

export interface CatchupContextRecord extends CatchupAuthority {
  readonly session_id: string;
  readonly context_id: string;
  readonly kind: CatchupContextRecordKind;
  readonly change?: string;
  readonly topics: readonly string[];
  readonly registration_seq?: number;
  readonly registration_stream: string;
  readonly mailbox_stream_id: string;
  readonly tail_seq: number;
  readonly tail_at: string;
  readonly transfer?: CatchupHeadTransfer;
  readonly term?: number;
  readonly named_seq?: number;
}

export interface CatchupAuthorityRepository {
  readonly owner: string;
  readonly repo: string;
  readonly projects: readonly string[];
}

export interface CatchupRepositoryAuthorityRecord {
  readonly predecessor_seq: number;
  readonly repositories: readonly CatchupAuthorityRepository[];
}

export interface CatchupPassProject {
  readonly project: string;
  readonly outcome: CatchupPassOutcome;
  readonly last_succeeded_seq?: number;
  readonly visibility?: (typeof PROJECT_VISIBILITIES)[number];
  readonly visibility_revision?: number;
  readonly fanout_applied_revision?: number;
  readonly refused_added?: number;
}

export interface CatchupPassRecord {
  readonly predecessor_seq: number;
  readonly authority_index_seq: number;
  readonly projects: readonly CatchupPassProject[];
  readonly control_stream_id: string;
  readonly notifications_stream_id: string;
  readonly covered_seq: number;
  readonly covered_at: string;
}

export interface CatchupAuthorityIndexKey {
  readonly key: string;
  readonly seq: number;
}

export interface CatchupAuthorityIndex {
  readonly keys: readonly CatchupAuthorityIndexKey[];
}

export interface CatchupDeadLetterRecord {
  readonly recipient_session_id: string;
  readonly recipient_context_id: string;
  readonly mailbox_stream_id: string;
  readonly mailbox_subject: string;
  readonly mailbox_seq: number;
  readonly publication_digest: string;
  readonly origin_subject: string;
  readonly origin_project?: string;
  readonly reason: string;
  readonly detail?: string;
  readonly notice_subject?: string;
  readonly notice_nonce?: string;
}

export interface CatchupDeadLetterNotice {
  readonly recipient_session_id: string;
  readonly recipient_context_id: string;
  readonly mailbox_subject: string;
  readonly mailbox_seq: number;
  readonly publication_digest: string;
  readonly origin_subject: string;
  readonly reason: string;
  readonly detail?: string;
}

/** One entry of a budget record: `o` (open) or `c` (charged), exactly one, holds the time it was
 *  made in microseconds since 1970 UTC. */
export interface CatchupBudgetEntry {
  readonly k: string;
  readonly i: string;
  readonly o?: number;
  readonly c?: number;
}

/** A sender's budget record: its balance `b`, the time `t` its balance is refilled to in
 *  microseconds since 1970 UTC, and its entries `e`. */
export interface CatchupBudgetRecord {
  readonly b: number;
  readonly t: number;
  readonly e: readonly CatchupBudgetEntry[];
}

export interface CatchupHeadWatermark {
  readonly mailbox_stream_id: string;
  readonly seq: number;
  readonly at: string;
}

export interface CatchupHeadTransfer {
  readonly id: string;
  readonly start: number;
  readonly floor_unknown: boolean;
}

export interface CatchupHeadIdentity {
  readonly origin: string;
  /** Null in the first record of its logical commit. */
  readonly revision: number | null;
}

export interface CatchupHeadWitness {
  readonly identity: CatchupHeadIdentity;
  readonly stream: string;
  readonly seq: number;
}

export interface CatchupHeadRegistration {
  /** registration_seq, null in the commit and null together with stream. */
  readonly seq: number | null;
  /** registration_stream, null together with seq. */
  readonly stream: string | null;
  readonly id: string;
  readonly identity: CatchupHeadIdentity;
  /** Null until a reader writes it. */
  readonly witness: CatchupHeadWitness | null;
  readonly accepted: readonly string[];
  readonly watermark: CatchupHeadWatermark;
  readonly transfer?: CatchupHeadTransfer;
}

export interface CatchupHeadTouch {
  readonly t: string;
  readonly f: boolean;
  readonly b: boolean;
}

export interface CatchupHeadChange {
  readonly id: string;
  readonly identity: CatchupHeadIdentity;
  readonly kind: CatchupContextChangeKind;
  readonly topics: readonly CatchupHeadTouch[];
}

export interface CatchupHeadRetirement {
  readonly term: number;
  readonly revision: number;
}

export interface CatchupHeadCollect {
  readonly keys: number;
}

export interface CatchupContextHead {
  readonly status: CatchupContextStatus;
  readonly status_before: CatchupContextStatus;
  readonly registration: CatchupHeadRegistration;
  readonly follows: readonly string[];
  readonly change: CatchupHeadChange;
  readonly parts: number;
  readonly retirement?: CatchupHeadRetirement;
  readonly collect?: CatchupHeadCollect;
  readonly lost?: CatchupContextLossMark;
}

export interface CatchupContextCreation {
  readonly create: true;
  readonly collect?: CatchupHeadCollect;
}

export interface CatchupContextSync {
  readonly nonce: string;
}

export interface CatchupOwnerRetirementRequest {
  readonly sid: string;
  readonly ctx: string;
  readonly term: number;
  readonly revision: number;
}

/** An unversioned restore record in a stream's configuration metadata. */
export interface CatchupRecoveryRecord {
  readonly recovery_id: string;
  readonly previous_stream_id: string;
  readonly stream_id: string;
  readonly restored_through: number;
}

/** The context bucket's restore also names its source epoch and pre-restore sync result. */
export interface CatchupBucketRecoveryRecord extends CatchupRecoveryRecord {
  readonly epoch: number;
  readonly sync_completed: boolean;
}

export interface CatchupPredecessorProgress {
  readonly mailbox_stream_id: string;
  readonly progress: number;
  readonly sent_through: number;
}

export interface CatchupHeadPair {
  readonly seq: number;
  readonly stream: string;
}

export interface CatchupResolutionHistory {
  readonly identity: string;
  readonly restores: readonly CatchupRecoveryRecord[];
}

export interface CatchupResolutionRecord {
  readonly seq: number;
  readonly revision: number;
  readonly head: CatchupContextHead | null;
  readonly corrupt: boolean;
}

export interface CatchupResolutionAgain {
  readonly head_revision: number;
  readonly notifications: string;
  readonly generation: string;
}

export interface CatchupResolutionEvidence {
  readonly head: CatchupContextHead | null;
  readonly head_revision: number;
  readonly generation: string;
  readonly landed: boolean;
  readonly history: CatchupResolutionHistory;
  readonly history_read: boolean;
  readonly records: readonly CatchupResolutionRecord[];
  readonly records_read: boolean;
  readonly first_seq: number;
  readonly first_seq_again: number;
  readonly again: CatchupResolutionAgain;
}

export interface CatchupResolutionResult {
  readonly outcome: CatchupResolutionOutcome;
  readonly row: number;
  readonly pair?: CatchupHeadPair;
}

export interface CatchupResolutionVector {
  readonly name: string;
  readonly descriptor: CatchupHeadRegistration;
  readonly identity: CatchupHeadIdentity;
  readonly evidence: CatchupResolutionEvidence;
  readonly want: CatchupResolutionResult;
}

/** Each catch-up wire type by its name, which `decodeCatchup` and `encodeCatchup` take. */
export interface CatchupWireTypes {
  CatchupTailRequest: CatchupTailRequest;
  CatchupTailAnswer: CatchupTailAnswer;
  CatchupCatchupRequest: CatchupCatchupRequest;
  CatchupCatchupAnswer: CatchupCatchupAnswer;
  CatchupInheritedRequest: CatchupInheritedRequest;
  CatchupInheritedAnswer: CatchupInheritedAnswer;
  CatchupRegisterRequest: CatchupRegisterRequest;
  CatchupRegisterResult: CatchupRegisterResult;
  CatchupFollowRequest: CatchupFollowRequest;
  CatchupUnfollowRequest: CatchupUnfollowRequest;
  CatchupRetireRequest: CatchupRetireRequest;
  CatchupDeadLetterRequest: CatchupDeadLetterRequest;
  CatchupDeadLetterAnswer: CatchupDeadLetterAnswer;
  CatchupReserveRequest: CatchupReserveRequest;
  CatchupReserveAnswer: CatchupReserveAnswer;
  CatchupSettleRequest: CatchupSettleRequest;
  CatchupSettleAnswer: CatchupSettleAnswer;
  CatchupStoredReadRequest: CatchupStoredReadRequest;
  CatchupStoredReadAnswer: CatchupStoredReadAnswer;
  CatchupDaemonReadRequest: CatchupDaemonReadRequest;
  CatchupDaemonReadAnswer: CatchupDaemonReadAnswer;
  CatchupReplayRequest: CatchupReplayRequest;
  CatchupReplayAnswer: CatchupReplayAnswer;
  CatchupQueuedRequest: CatchupQueuedRequest;
  CatchupContextRecord: CatchupContextRecord;
  CatchupRepositoryAuthorityRecord: CatchupRepositoryAuthorityRecord;
  CatchupPassRecord: CatchupPassRecord;
  CatchupAuthorityIndex: CatchupAuthorityIndex;
  CatchupDeadLetterRecord: CatchupDeadLetterRecord;
  CatchupDeadLetterNotice: CatchupDeadLetterNotice;
  CatchupBudgetRecord: CatchupBudgetRecord;
  CatchupContextHead: CatchupContextHead;
  CatchupContextCreation: CatchupContextCreation;
  CatchupContextSync: CatchupContextSync;
  CatchupOwnerRetirementRequest: CatchupOwnerRetirementRequest;
  CatchupRecoveryRecord: CatchupRecoveryRecord;
  CatchupBucketRecoveryRecord: CatchupBucketRecoveryRecord;
  CatchupPredecessorProgress: CatchupPredecessorProgress;
  CatchupResolutionVector: CatchupResolutionVector;
  CatchupDispatchUnfollowRequest: CatchupDispatchUnfollowRequest;
  CatchupDispatchUnfollowAnswer: CatchupDispatchUnfollowAnswer;
  CatchupDispatchUnfollowResult: CatchupDispatchUnfollowResult;
}

/** The words of each closed list a field names. */
export const CATCHUP_CLOSED_LISTS: Record<CatchupClosedListName, readonly string[]> = {
  verb: CATCHUP_VERBS,
  refusal_code: CATCHUP_REFUSAL_CODES,
  refusal_reason: CATCHUP_REFUSAL_REASONS,
  context_record_kind: CATCHUP_CONTEXT_RECORD_KINDS,
  stored_read_kind: CATCHUP_STORED_READ_KINDS,
  settle_outcome: CATCHUP_SETTLE_OUTCOMES,
  pass_outcome: CATCHUP_PASS_OUTCOMES,
  project_visibility: PROJECT_VISIBILITIES,
  context_status: CATCHUP_CONTEXT_STATUSES,
  context_change_kind: CATCHUP_CONTEXT_CHANGE_KINDS,
  context_loss_mark: CATCHUP_CONTEXT_LOSS_MARKS,
  resolution_outcome: CATCHUP_RESOLUTION_OUTCOMES,
  dispatch_asker_kind: CATCHUP_DISPATCH_ASKER_KINDS,
};

/** Go's zero time, which a Go value writes for no time at all. */
const GO_ZERO_TIME = "0001-01-01T00:00:00Z";
const WORD = /^[a-z][a-z0-9_-]*$/;
// Go's unicode.IsGraphic minus unicode.IsSpace: the same alphabet native's marker digest takes.
const RECOVERY_ID = /^[\p{L}\p{M}\p{N}\p{P}\p{S}]+$/u;

type Fields = Record<string, unknown>;

class CatchupRefused extends Error {}

function fail(what: string, reason: string): never {
  throw new CatchupRefused(`${what}: ${reason}`);
}

/**
 * Whether `subject` is a followed subject: under `notifications.`, of at most
 * CATCHUP_LIMITS.topic_bytes, its tokens non-empty with `*` and `>` only as whole tokens and `>`
 * only last, with no white space as Go's `unicode.IsSpace` reads it or control character. The rule
 * a transfer's topic key holds its subject to (`decodeEnvoyTransferTopic`), restated here because
 * its module does not export it.
 */
function isTopic(subject: string): boolean {
  if (!subject.startsWith("notifications.") || utf8Bytes(subject) > CATCHUP_LIMITS.topic_bytes) {
    return false;
  }
  if (!isWellFormedText(subject) || hasControlCharacter(subject)) return false;
  if (Array.from(subject).some((character) => goBlankPattern.test(character))) return false;
  const tokens = subject.split(".");
  return tokens.every(
    (token, i) =>
      token !== "" &&
      (!token.includes("*") || token === "*") &&
      (!token.includes(">") || (token === ">" && i === tokens.length - 1))
  );
}

/** Whether `subject` is a subject with no wildcard: subject tokens joined by `.`. */
function isConcreteSubject(subject: string): boolean {
  return utf8Bytes(subject) <= SUBJECT_MAX_BYTES && subject.split(".").every(isSubjectToken);
}

/** Orders two strings by their UTF-8 bytes, which is the order of their code points. */
function compareUTF8(left: string, right: string): number {
  const a = Array.from(left, (character) => character.codePointAt(0) ?? 0);
  const b = Array.from(right, (character) => character.codePointAt(0) ?? 0);
  for (let i = 0; i < a.length && i < b.length; i++) {
    if (a[i] !== b[i]) return (a[i] ?? 0) - (b[i] ?? 0);
  }
  return a.length - b.length;
}

function asObject(what: string, value: unknown): Fields {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    fail(what, "not a JSON object");
  }
  return value as Fields;
}

/** The bytes of standard base64 with padding, refused unless `text` is their one encoding. */
function decodeBase64(what: string, text: string): Uint8Array {
  let bytes: Uint8Array;
  try {
    bytes = Uint8Array.from(atob(text), (character) => character.charCodeAt(0));
  } catch {
    fail(what, "not standard base64");
  }
  if (base64(bytes, BASE64_ALPHABET, true) !== text) fail(what, "not canonical base64");
  return bytes;
}

/** A JSON object read as the fields named K, each of any JSON type and possibly absent. */
type Named<K extends string> = { readonly [P in K]?: unknown };

/** A stored-read page, as `encodeStoredReadPage` writes it. */
function decodePage(what: string, value: unknown): StoredReadPage {
  const page = asObject(what, value) as Named<
    "stream_id" | "messages" | "next_seq" | "gap" | "bound_ended" | "max_wait_ms"
  >;
  const streamId = page.stream_id;
  if (typeof streamId !== "string" || !isStreamId(streamId))
    fail(what, "stream_id is no stream id");
  const messages = page.messages;
  if (!Array.isArray(messages) || messages.length > STORED_READ_PAGE_MAX_ITEMS) {
    fail(what, `messages is not a list of at most ${STORED_READ_PAGE_MAX_ITEMS}`);
  }
  const items = messages.map((entry, i): StoredReadItem => {
    const itemWhat = `${what} messages[${i}]`;
    const item = asObject(itemWhat, entry) as Named<"seq" | "subject" | "stored_at" | "envelope">;
    if (!isWholeNumber(item.seq, JSON_SEQUENCE_MAX)) fail(itemWhat, "seq is not a sequence");
    const subject = item.subject;
    if (typeof subject !== "string" || subject === "" || utf8Bytes(subject) > SUBJECT_MAX_BYTES) {
      fail(itemWhat, "subject is not a subject");
    }
    const stamp = item.stored_at;
    const storedAt = typeof stamp === "string" ? parseNatsTimeStamp(stamp) : undefined;
    if (storedAt === undefined || formatNatsTimeStamp(storedAt) !== stamp) {
      fail(itemWhat, "stored_at is not a Nats-Time-Stamp");
    }
    const envelope = item.envelope;
    if (typeof envelope !== "string") fail(itemWhat, "envelope is not base64");
    return {
      seq: BigInt(item.seq),
      subject,
      stored_at_ns: storedAt,
      envelope: decodeBase64(`${itemWhat} envelope`, envelope),
    };
  });
  if (!isWholeNumber(page.next_seq, JSON_SEQUENCE_MAX)) fail(what, "next_seq is not a sequence");
  if (!("gap" in page)) fail(what, "missing field gap");
  const gap = decodeCatchupGap(JSON.stringify(page.gap));
  if (gap === undefined) fail(what, "gap is not a catch-up gap or null");
  if (typeof page.bound_ended !== "boolean") fail(what, "bound_ended is not true or false");
  if (page.max_wait_ms !== STORED_READ_MAX_WAIT_MS) {
    fail(what, `max_wait_ms is not ${STORED_READ_MAX_WAIT_MS}`);
  }
  return {
    stream_id: streamId,
    messages: items,
    next_seq: BigInt(page.next_seq),
    gap,
    bound_ended: page.bound_ended,
  };
}

/** The value of one field, read by its type. */
function decodeValue(what: string, type: CatchupFieldType, value: unknown, raw?: string): unknown {
  const text = (valid: (text: string) => boolean, rule: string): string => {
    if (typeof value !== "string" || !valid(value)) fail(what, `not ${rule}`);
    return value;
  };
  switch (type.of) {
    case "random_id":
      return text(isRandomId, "128 random bits as 32 lowercase hexadecimal characters");
    case "digest":
      return text(isDigestHex, "a digest of 64 lowercase hexadecimal characters");
    case "session":
      return text(isNativeSessionId, "a session id of the native path");
    case "context":
      return text(isContextId, "a context id");
    case "stream_id":
      return text((t) => (type.allowEmpty && t === "") || isStreamId(t), "a stream identity");
    case "recovery_id":
      return text(
        (t) => RECOVERY_ID.test(t) && utf8Bytes(t) <= type.maxBytes,
        `one graphic word of at most ${type.maxBytes} UTF-8 bytes`
      );
    case "count":
      if (!isWholeNumber(value, type.max) || value < type.min) {
        fail(what, `not a whole number from ${type.min} to ${type.max}`);
      }
      return value;
    case "bool":
      if (typeof value !== "boolean") fail(what, "not true or false");
      return value;
    case "time":
      return text(
        (t) => t !== GO_ZERO_TIME && parseCanonicalTime(t) !== undefined,
        "a canonical RFC 3339 time in UTC"
      );
    case "text": {
      const max = type.maxBytes ?? Number.POSITIVE_INFINITY;
      return text(
        (t) => t !== "" && isWellFormedText(t) && !hasControlCharacter(t) && utf8Bytes(t) <= max,
        `non-empty text of at most ${max} bytes with no control character`
      );
    }
    case "word":
      return text(
        (t) => WORD.test(t) && t.length <= type.maxBytes,
        `one lowercase word of at most ${type.maxBytes} bytes`
      );
    case "segment":
      return text(isSubjectToken, "one subject token");
    case "project":
      return text((t) => PROJECT_KEY_PATTERN.test(t), "a project key");
    case "repository_owner":
      return text(
        (t) => CATCHUP_REPOSITORY_OWNER_PATTERN.test(t),
        "a repository owner in lower case"
      );
    case "repository_name":
      return text(
        (t) => CATCHUP_REPOSITORY_NAME_PATTERN.test(t) && t !== "." && t !== "..",
        "a repository name in lower case"
      );
    case "subject":
      return text(isConcreteSubject, "a subject with no wildcard");
    case "topic":
      return text(isTopic, "a followed subject under notifications.");
    case "enum": {
      const list = CATCHUP_CLOSED_LISTS[type.list];
      return text((t) => list.includes(t), `one of ${list.join(", ")}`);
    }
    case "object":
      return decodeShape(what, type.shape, value, raw);
    case "list": {
      if (!Array.isArray(value)) fail(what, "not a list");
      const max = type.maxItems ?? Number.POSITIVE_INFINITY;
      if (value.length < type.minItems || value.length > max) {
        fail(what, `not a list of ${type.minItems} to ${max} items`);
      }
      const items = value.map((item, i) => decodeValue(`${what}[${i}]`, type.item, item));
      const keys = items.map((item) =>
        type.by === undefined ? (item as string) : ((item as Fields)[type.by] as string)
      );
      for (let i = 1; i < keys.length; i++) {
        const order = compareUTF8(keys[i - 1] as string, keys[i] as string);
        if (type.sorted && order >= 0) fail(what, "not each once in ascending order");
      }
      if (type.unique && new Set(keys).size !== keys.length) fail(what, "names an item twice");
      return items;
    }
    case "gap": {
      const gap = decodeCatchupGap(JSON.stringify(value));
      if (gap === undefined) fail(what, "not a catch-up gap or null");
      return gap;
    }
    case "page":
      return decodePage(what, value);
    case "binding":
    case "challenge":
    case "commit":
      try {
        return NATIVE_FIELDS[type.of](raw ?? JSON.stringify(asObject(what, value)));
      } catch (error) {
        return fail(what, (error as Error).message);
      }
  }
}

/** The version field a stored value of `shape` carries first, with the one value a decoder takes:
 *  a record's protocol (its own, else CATCHUP_RECORD_PROTOCOL) and a context value's or a budget
 *  record's v. */
function versionOf(shape: CatchupShape): readonly [string, number] | undefined {
  switch (shape.kind) {
    case "record":
      return ["protocol", shape.protocol ?? CATCHUP_RECORD_PROTOCOL];
    case "context_value":
      return ["v", CATCHUP_CONTEXT_VALUE_VERSION];
    case "budget_record":
      return ["v", CATCHUP_BUDGET_RECORD_VERSION];
  }
  return undefined;
}

/** The codec of each piece of the native catch-up codec a `native` shape is: the piece's own
 *  decoder of its JSON text and its own encoder. */
const NATIVE_PIECES: Record<
  CatchupNativePiece,
  { readonly decode: (text: string) => unknown; readonly encode: (value: never) => string }
> = {
  progress_report: { decode: decodeProgressReport, encode: encodeProgressReport },
  predecessor_mail: { decode: decodePredecessorMail, encode: encodePredecessorMail },
  inherited_request: { decode: decodeInheritedReadRequest, encode: encodeInheritedReadRequest },
  inherited_answer: { decode: decodeInheritedReadAnswer, encode: encodeInheritedReadAnswer },
};

const NATIVE_FIELDS: Record<"binding" | "challenge" | "commit", (text: string) => unknown> = {
  binding: decodeEnvoyContextBinding,
  challenge: decodeEnvoyContextChallenge,
  commit: decodeEnvoyContextCommitAnswer,
};

/** The native piece `shape` is, which names it. */
function nativePiece(shapeName: string, shape: CatchupShape): CatchupNativePiece {
  if (shape.native === undefined) throw new Error(`the native shape ${shapeName} names no piece`);
  return shape.native;
}

/**
 * The text of each member of the JSON object `text`, which `readNativeJson` has read whole, by its
 * name: the last of a name given twice, as the parse keeps it.
 */
function memberTexts(text: string): Map<string, string> {
  const members = new Map<string, string>();
  let at = text.indexOf("{") + 1;
  const skipBlank = () => {
    while (" \t\n\r".includes(text[at] as string)) at++;
  };
  const skipString = () => {
    for (at++; text[at] !== '"'; at++) {
      if (text[at] === "\\") at++;
    }
    at++;
  };
  skipBlank();
  while (text[at] === '"') {
    const nameAt = at;
    skipString();
    const name = JSON.parse(text.slice(nameAt, at)) as string;
    skipBlank();
    at++;
    skipBlank();
    const valueAt = at;
    for (let depth = 0; depth > 0 || !",}] \t\n\r".includes(text[at] as string); ) {
      if (text[at] === '"') {
        skipString();
        continue;
      }
      if (text[at] === "{" || text[at] === "[") depth++;
      if (text[at] === "}" || text[at] === "]") depth--;
      at++;
    }
    members.set(name, text.slice(valueAt, at));
    skipBlank();
    if (text[at] === ",") at++;
    skipBlank();
  }
  return members;
}

/** The fields of `value` that `shapeName` declares, each read by its type, then its shape's rule;
 *  for a `native` shape, the piece its own decoder reads. `raw` is `value`'s own JSON text where
 *  the caller holds it, from which each native piece is read. */
function decodeShape(what: string, shapeName: string, value: unknown, raw?: string): unknown {
  const shape: CatchupShape | undefined = (CATCHUP_SHAPES as Record<string, CatchupShape>)[
    shapeName
  ];
  if (shape === undefined) throw new Error(`no catch-up shape ${shapeName}`);
  if (shape.kind === "native") {
    try {
      return NATIVE_PIECES[nativePiece(shapeName, shape)].decode(raw ?? JSON.stringify(value));
    } catch (error) {
      return fail(what, (error as Error).message);
    }
  }
  const fields = asObject(what, value);
  const members = raw === undefined ? undefined : memberTexts(raw);
  const known = new Set(shape.fields.map((field) => field.name));
  const version = versionOf(shape);
  if (version !== undefined) {
    const [name, number] = version;
    known.add(name);
    if (fields[name] !== number) {
      fail(what, `unknown ${name} version ${JSON.stringify(fields[name])}`);
    }
  }
  if (shapeName === "CatchupRecoveryRecord") refuseBucketRecoveryFields(what, fields);
  if (shape.kind !== "body" && shape.kind !== "recovery_record") {
    for (const key of Object.keys(fields)) {
      if (!known.has(key)) fail(what, `unknown field ${key}`);
    }
  }
  const out: Fields = {};
  for (const field of shape.fields) {
    // The existing recovery reader treats an omitted or null previous identity as empty.
    // Encoders still write the explicit empty string in the four-field form.
    if (field.type.of === "stream_id" && field.type.allowEmpty && fields[field.name] == null) {
      out[field.name] = "";
      continue;
    }
    if (!(field.name in fields)) {
      if (field.optional) continue;
      fail(what, `missing field ${field.name}`);
    }
    if (field.nullable && fields[field.name] === null) {
      out[field.name] = null;
      continue;
    }
    out[field.name] = decodeValue(
      `${what} ${field.name}`,
      field.type,
      fields[field.name],
      members?.get(field.name)
    );
  }
  if (shape.answer) {
    const arms = shape.fields.map((field) => field.name).filter((name) => name !== "request_id");
    if (arms.filter((arm) => arm in out).length !== 1) {
      fail(what, `an answer carries exactly one of ${arms.join(", ")}`);
    }
  }
  RULES[shapeName]?.(what, out);
  return out;
}

/** Whether `out` holds each of `keys` (1), none of them (0), or some (a partial form). */
function form(out: Fields, ...keys: string[]): 0 | 1 | "partial" {
  const held = keys.filter((key) => key in out).length;
  return held === 0 ? 0 : held === keys.length ? 1 : "partial";
}

/** Refuses a value that holds not exactly one of `forms`, each a group of fields that come together. */
function exactlyOne(what: string, out: Fields, forms: readonly (readonly string[])[]): void {
  const held = forms.map((keys) => form(out, ...keys));
  if (held.includes("partial") || held.filter((h) => h === 1).length !== 1) {
    fail(what, `not exactly one of ${forms.map((keys) => keys.join(" and ")).join(", ")}`);
  }
}

/** Refuses `key` present when `allowed` is false, and missing when `required` is true. */
function onlyWhen(
  what: string,
  out: Fields,
  key: string,
  allowed: boolean,
  required: boolean
): void {
  if (!allowed && key in out) fail(what, `${key} does not come with this value`);
  if (required && !(key in out)) fail(what, `missing field ${key}`);
}

/** Refuses a mailbox subject that is not a session mailbox: the recipient's own, or a
 *  predecessor's whose copy an inherited read sent the recipient. */
function sessionMailbox(what: string, subject: string): void {
  const [sid = "", ctx = "", ...rest] = subject.startsWith(ENVOY_SESSION_MAILBOX_PREFIX)
    ? subject.slice(ENVOY_SESSION_MAILBOX_PREFIX.length).split(".")
    : [];
  if (rest.length > 0 || !isNativeSessionId(sid) || !isContextId(ctx)) {
    fail(what, "mailbox_subject is not a session mailbox");
  }
}

function firstWatermarkRule(what: string, out: Fields): void {
  const { accounted_seq: accountedSeq } = out as Named<"accounted_seq">;
  if ((accountedSeq as number) > 0 && !("accounted_at" in out)) {
    fail(what, "accounted_seq is above 0 with no accounted_at");
  }
}

const READ_STARTS = [["since"], ["stream_id", "after_seq"]] as const;

function refuseBucketRecoveryFields(what: string, fields: object): void {
  for (const key of ["epoch", "sync_completed"]) {
    if (key in fields) fail(what, `${key} belongs only to the context bucket`);
  }
}

/** A restore replaces an identity, never the identity with itself. */
function recoveryRecordRule(what: string, out: Fields): void {
  const record = out as Named<"previous_stream_id" | "stream_id">;
  if (record.previous_stream_id === record.stream_id) fail(what, "a restore replaces itself");
}

/** The rule of each shape beyond its fields' own. */
const RULES: Record<string, (what: string, out: Fields) => void> = {
  CatchupRecoveryRecord: recoveryRecordRule,
  CatchupBucketRecoveryRecord: recoveryRecordRule,
  CatchupPredecessorProgress(what, out) {
    const value = out as Named<"progress" | "sent_through">;
    if ((value.progress as number) > (value.sent_through as number)) {
      fail(what, "progress is past sent_through");
    }
  },
  CatchupRefusal(what, out) {
    const code = (out as Named<"code">).code as CatchupRefusalCode;
    const retry = (CATCHUP_RETRY_REFUSALS as readonly string[]).includes(code);
    onlyWhen(what, out, "retry_after_ms", retry, retry);
    onlyWhen(what, out, "reason", code === "unavailable", false);
    onlyWhen(what, out, "retirement_seq", code === "retired", code === "retired");
    const topic = (CATCHUP_TOPIC_REFUSALS as readonly string[]).includes(code);
    onlyWhen(what, out, "subject", topic, false);
  },
  CatchupReserveResult(what, out) {
    const { counted } = out as Named<"counted">;
    onlyWhen(what, out, "instance", counted === true, counted === true);
  },
  CatchupBudgetEntry(what, out) {
    exactlyOne(what, out, [["o"], ["c"]]);
  },
  CatchupCatchupRequest(what, out) {
    exactlyOne(what, out, [["mailbox_seq"], ["mailbox_stream_id", "read_seq"]]);
  },
  CatchupQueuedRequest(what, out) {
    exactlyOne(what, out, [["request"], ["inherited"]]);
    const { inherited } = out as Named<"inherited">;
    if (inherited !== undefined && (inherited as InheritedReadRequest).progress.length > 0) {
      fail(what, "a queued inherited read carries a progress report, which its endpoint stores");
    }
  },
  CatchupTailResult(what, out) {
    const result = out as Named<"mailbox_stream_id" | "tail_seq" | "restored_through">;
    if (
      result.restored_through !== undefined &&
      decodeRestoredThrough(
        result.mailbox_stream_id as string,
        BigInt(result.tail_seq as number),
        String(result.restored_through)
      ) === undefined
    ) {
      fail(what, "restored_through is above tail_seq");
    }
  },
  CatchupInheritedAnswer(what, out) {
    const { request_id: requestId, result } = out as Named<"request_id" | "result">;
    if (result !== undefined && (result as InheritedReadAnswer).request !== requestId) {
      fail(what, "result answers another request than request_id");
    }
  },
  CatchupStoredReadRequest(what, out) {
    exactlyOne(what, out, READ_STARTS);
  },
  CatchupDaemonReadRequest(what, out) {
    exactlyOne(what, out, READ_STARTS);
    exactlyOne(what, out, [
      ["session_id", "context_id"],
      ["project", "role"],
    ]);
    const { project, role } = out as Named<"project" | "role">;
    if (project !== undefined) {
      try {
        roleMailboxSubject(project as string, role as string);
      } catch (error) {
        fail(what, (error as Error).message);
      }
    }
  },
  CatchupTailRegistration: firstWatermarkRule,
  CatchupResolutionResult(what, out) {
    const pair = (out as Named<"outcome">).outcome === "pair";
    onlyWhen(what, out, "pair", pair, pair);
  },
  CatchupRegisterResult(what, out) {
    const { commit } = out as Named<"commit">;
    const answer = commit as EnvoyContextCommitAnswer;
    if (answer.seq !== answer.registration_seq) {
      fail(what, "the commit answer's seq is not its registration_seq");
    }
    firstWatermarkRule(what, out);
  },
  CatchupContextRecord(what, out) {
    const { kind } = out as Named<"kind">;
    const owner = kind === "owner_retirement";
    onlyWhen(what, out, "change", !owner, !owner);
    onlyWhen(what, out, "registration_seq", kind !== "registration", kind !== "registration");
    onlyWhen(what, out, "term", owner, owner);
    onlyWhen(what, out, "named_seq", owner, owner);
  },
  CatchupPassProject(what, out) {
    const line = out as Named<"outcome" | "visibility_revision" | "fanout_applied_revision">;
    onlyWhen(what, out, "last_succeeded_seq", line.outcome === "failed", false);
    if (form(out, "visibility", "visibility_revision") === "partial") {
      fail(what, "visibility and visibility_revision come together");
    }
    onlyWhen(what, out, "fanout_applied_revision", "visibility_revision" in out, false);
    if ((line.fanout_applied_revision as number) > (line.visibility_revision as number)) {
      fail(what, "fanout_applied_revision is above visibility_revision");
    }
  },
  CatchupRepositoryAuthorityRecord(what, out) {
    const { repositories } = out as Named<"repositories">;
    const keys = (repositories as readonly CatchupAuthorityRepository[]).map(({ owner, repo }) =>
      repositoryAuthoritySubject(owner, repo)
    );
    if (new Set(keys).size > 1) fail(what, "repositories of more than one key");
    const named = (repositories as readonly CatchupAuthorityRepository[]).reduce(
      (sum, repository) => sum + repository.projects.length,
      0
    );
    if (named > CATCHUP_AUTHORITY_PROJECTS_MAX) {
      fail(what, `more than ${CATCHUP_AUTHORITY_PROJECTS_MAX} projects in all`);
    }
  },
  CatchupAuthorityIndexKey(what, out) {
    const [owner = "", name = "", ...rest] = ((out as Named<"key">).key as string).split(".");
    if (
      rest.length > 0 ||
      !CATCHUP_REPOSITORY_OWNER_PATTERN.test(owner) ||
      !CATCHUP_REPOSITORY_NAME_PATTERN.test(name)
    ) {
      fail(what, "key is not an owner and a name in lower case, a dot of the name written _");
    }
  },
  CatchupDeadLetterRecord(what, out) {
    sessionMailbox(what, (out as Named<"mailbox_subject">).mailbox_subject as string);
    if (form(out, "notice_subject", "notice_nonce") === "partial") {
      fail(what, "notice_subject and notice_nonce come together");
    }
  },
  CatchupDeadLetterNotice(what, out) {
    sessionMailbox(what, (out as Named<"mailbox_subject">).mailbox_subject as string);
  },
  CatchupContextHead(what, out) {
    const head = out as unknown as CatchupContextHead;
    if (head.status === "unknown") fail(what, "status is unknown, which only status_before is");
    onlyWhen(what, out, "retirement", head.change.kind === "retirement", false);
  },
  CatchupHeadRegistration(what, out) {
    const { seq, stream } = out as Named<"seq" | "stream">;
    if ((seq === null) !== (stream === null)) fail(what, "seq and stream are null together");
  },
  CatchupContextCreation(what, out) {
    if ((out as Named<"create">).create !== true) fail(what, "create is not true");
  },
  CatchupDispatchAsker(what, out) {
    const { kind, id } = out as Named<"kind" | "id">;
    if (kind === "person" && utf8Bytes(id as string) > CATCHUP_DISPATCH_PERSON_ID_MAX_BYTES) {
      fail(what, `a person's id past ${CATCHUP_DISPATCH_PERSON_ID_MAX_BYTES} bytes`);
    }
  },
  CatchupDispatchUnfollowRequest(what, out) {
    const { sid, asker } = out as Named<"sid" | "asker">;
    const { kind, id } = asker as CatchupDispatchAsker;
    if (kind === "session" && id !== sid) fail(what, "a session asker's id is not sid");
  },
  CatchupDispatchUnfollowResult(what, out) {
    const { contexts } = out as Named<"contexts">;
    onlyWhen(what, out, "seq", contexts !== 0, false);
  },
};

/**
 * The catch-up value of type `type` that JSON `text` holds. Throws for text its type refuses: not
 * one JSON value, a missing or malformed field, a value past its bound, an answer with neither or
 * both of result and refusal, a form its type does not allow, and for a record or a context value
 * a field it does not know, another protocol or `v`, or an encoding past its shape's bound, or past
 * its shape's refusal bound for an answer that carries a refusal.
 */
export function decodeCatchup<K extends CatchupWireTypeName>(
  type: K,
  text: string
): CatchupWireTypes[K] {
  const shape: CatchupShape = CATCHUP_SHAPES[type];
  if (shape.maxBytes !== undefined && utf8Bytes(text) > shape.maxBytes) {
    fail(type, `an encoding longer than ${shape.maxBytes} bytes`);
  }
  let value: unknown;
  try {
    value = readNativeJson(text);
  } catch (error) {
    fail(type, `not JSON: ${(error as Error).message}`);
  }
  const decoded = decodeShape(type, type, value, text) as Fields;
  if (
    shape.refusalMaxBytes !== undefined &&
    "refusal" in decoded &&
    utf8Bytes(text) > shape.refusalMaxBytes
  ) {
    fail(type, `a refusal answer longer than ${shape.refusalMaxBytes} bytes`);
  }
  return decoded as unknown as CatchupWireTypes[K];
}

function jsonText(text: string): string {
  if (!isWellFormedText(text)) throw new TypeError("a JSON string holds a lone surrogate");
  return JSON.stringify(text);
}

function jsonNumber(value: unknown): string {
  if (!isWholeNumber(value, JSON_SEQUENCE_MAX)) {
    throw new RangeError(`${String(value)} is not a whole number from 0 to ${JSON_SEQUENCE_MAX}`);
  }
  return String(value);
}

function encodeValue(type: CatchupFieldType, value: unknown): string {
  switch (type.of) {
    case "count":
      return jsonNumber(value);
    case "bool":
      if (typeof value !== "boolean") throw new TypeError("not true or false");
      return String(value);
    case "object":
      return encodeShape(type.shape, value);
    case "list":
      if (!Array.isArray(value)) throw new TypeError("not a list");
      return `[${value.map((item) => encodeValue(type.item, item)).join(",")}]`;
    case "gap": {
      if (value === null) return "null";
      const gap = value as CatchupGap;
      return `{"kind":${jsonText(gap.kind)},"first_seq":${jsonNumber(Number(gap.first_seq))}}`;
    }
    case "page":
      return encodeStoredReadPage(value as StoredReadPage);
    case "commit":
      return encodeEnvoyContextCommitAnswer(value as EnvoyContextCommitAnswer);
    case "binding":
      return encodeEnvoyContextBinding(value as EnvoyContextBinding);
    case "challenge":
      return encodeEnvoyContextChallenge(value as EnvoyContextChallenge);
    default:
      if (typeof value !== "string") throw new TypeError("not a string");
      return jsonText(value);
  }
}

function encodeShape(shapeName: string, value: unknown): string {
  const shape: CatchupShape = (CATCHUP_SHAPES as Record<string, CatchupShape>)[
    shapeName
  ] as CatchupShape;
  if (shape.kind === "native") {
    return NATIVE_PIECES[nativePiece(shapeName, shape)].encode(value as never);
  }
  const fields = value as Fields;
  const version = versionOf(shape);
  const parts = version === undefined ? [] : [`${jsonText(version[0])}:${version[1]}`];
  for (const field of shape.fields as readonly CatchupField[]) {
    const item = fields[field.name];
    if (item === undefined) {
      if (field.optional) continue;
      throw new TypeError(`${shapeName}: missing field ${field.name}`);
    }
    const encoded = item === null && field.nullable ? "null" : encodeValue(field.type, item);
    parts.push(`${jsonText(field.name)}:${encoded}`);
  }
  return `{${parts.join(",")}}`;
}

/**
 * The JSON text of `value`, a catch-up value of type `type`: its fields in table order, each as
 * `JSON.stringify` writes it, a record's protocol or a context value's `v` first. It refuses what
 * `decodeCatchup` refuses, so `decodeCatchup` takes back what it writes.
 */
export function encodeCatchup<K extends CatchupWireTypeName>(
  type: K,
  value: CatchupWireTypes[K]
): string {
  if (type === "CatchupRecoveryRecord") refuseBucketRecoveryFields(type, value);
  const text = encodeShape(type, value);
  decodeCatchup(type, text);
  return text;
}

/** The records fan-out's owner of partition 0 chains on their subjects, each naming the message
 *  stored just before it as its `predecessor_seq`. */
export type CatchupChainedTypeName = "CatchupRepositoryAuthorityRecord" | "CatchupPassRecord";

/** A message of an authority subject or of the pass subject as `decodeCatchupChained` reads it: a
 *  validation record or a record, and the sequence of the message it names. */
export type CatchupChainLink<K extends CatchupChainedTypeName> =
  | { readonly validation: true; readonly names: bigint }
  | { readonly validation: false; readonly record: CatchupWireTypes[K]; readonly names: bigint };

/**
 * The message stored at `seq` in ENVOY_NOTIFICATIONS on a subject whose records are of type
 * `type`, a repository key's authority subject or the pass subject, with the values of its
 * CATCHUP_AUTHORITY_VALIDATION_HEADER, `validation`, and its body. A message with a value of that
 * header is a validation record: it holds exactly one value, in `formatSequence`'s form, and an
 * empty body, and names the sequence that value is. A message with none is a record `decodeCatchup`
 * reads from its body, and names its `predecessor_seq`. Throws for anything else, and for a message
 * at sequence 0 or naming a sequence not below its own. It reads no other message: a reader or a
 * walk that reaches a validation record reads the message at the sequence it names in its place,
 * none where it names 0, once the record's claim holds as CATCHUP_AUTHORITY_VALIDATION_HEADER
 * states. The Go twin is listenerwire.DecodeCatchupChained, and both run
 * testdata/catchup/CatchupAuthorityChain.json.
 */
export function decodeCatchupChained<K extends CatchupChainedTypeName>(
  type: K,
  seq: bigint,
  validation: readonly string[],
  body: string
): CatchupChainLink<K> {
  if (seq < 1n || seq > SEQUENCE_MAX) fail(type, `${seq} is no sequence of a stored message`);
  if (validation.length > 0) {
    const [value = ""] = validation;
    const names = parseSequence(value);
    if (validation.length !== 1) fail(type, `a validation record of ${validation.length} values`);
    if (body !== "") fail(type, "a validation record with a body");
    if (names === undefined) {
      fail(type, `a validation value ${JSON.stringify(value)} not in formatSequence's form`);
    }
    if (names >= seq) fail(type, `a validation record at ${seq} naming ${names}, not below it`);
    return { validation: true, names };
  }
  const record = decodeCatchup(type, body);
  const names = BigInt(record.predecessor_seq);
  if (names >= seq) fail(type, `a record at ${seq} whose predecessor_seq ${names} is not below it`);
  return { validation: false, record, names };
}

/** Decode one metadata entry for its stream. The key must name the record's destination.
 * Only the context bucket takes epoch and sync_completed. Unknown fields keep the existing
 * recovery reader's compatibility; the canonical encoder writes only the declared fields. */
export function decodeCatchupRecoveryRecord(
  stream: string,
  key: string,
  text: string
): CatchupRecoveryRecord | CatchupBucketRecoveryRecord {
  const type =
    stream === `KV_${ENVOY_CONTEXT_RECORDS_BUCKET}`
      ? "CatchupBucketRecoveryRecord"
      : "CatchupRecoveryRecord";
  const record = decodeCatchup(type, text);
  if (key !== CATCHUP_RECOVERY_METADATA_PREFIX + record.stream_id) {
    fail(type, "metadata key does not name stream_id");
  }
  return record;
}

function sameBytes(left: Uint8Array, right: Uint8Array): boolean {
  return left.length === right.length && left.every((byte, i) => byte === right[i]);
}

/** The text whose UTF-8 encoding `bytes` is, refused unless `bytes` is that one encoding. */
function utf8Text(what: string, bytes: Uint8Array): string {
  let text = "";
  try {
    text = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(bytes);
  } catch {
    fail(what, "bytes that are not UTF-8");
  }
  if (!sameBytes(textBytes(text), bytes)) fail(what, "bytes that are not UTF-8");
  return text;
}

/**
 * The value of a topic text's key, `<ckey>.topic.<topic>` of `envoy_context_records`: the topic's
 * UTF-8 bytes and nothing else, so the digest its key names proves it. Throws for a topic that is
 * not a followed subject of at most CATCHUP_LIMITS.topic_bytes.
 */
export function encodeCatchupTopicText(topic: string): Uint8Array {
  if (!isTopic(topic)) fail("CatchupTopicText", "not a followed subject under notifications.");
  return textBytes(topic);
}

/** The topic a topic text's value holds. Throws for bytes that are not UTF-8, or not a followed
 *  subject of at most CATCHUP_LIMITS.topic_bytes. */
export function decodeCatchupTopicText(value: Uint8Array): string {
  if (value.length > CATCHUP_LIMITS.topic_bytes) {
    fail("CatchupTopicText", `more than ${CATCHUP_LIMITS.topic_bytes} bytes`);
  }
  const topic = utf8Text("CatchupTopicText", value);
  if (!isTopic(topic)) fail("CatchupTopicText", "not a followed subject under notifications.");
  return topic;
}

/** The type of a registration's field `name`, whose rule an authority's field of that name keeps. */
function registrationField(name: keyof CatchupAuthority): CatchupFieldType {
  const fields: readonly CatchupField[] = CATCHUP_SHAPES.CatchupRegisterRequest.fields;
  const field = fields.find((candidate) => candidate.name === name);
  if (field === undefined) throw new Error(`a registration has no field ${name}`);
  return field.type;
}

/** The UTF-8 JSON text a context id hashes, as `contextId` writes it for an authority whose
 *  projects are each once and in order. */
function authorityBytes(sid: string, authority: CatchupAuthority): Uint8Array {
  const { scope, read_only: readOnly, projects } = authority;
  return textBytes(JSON.stringify([ENVOY_CONTEXT_DOMAIN, sid, scope, readOnly, projects]));
}

/**
 * The authority of context `ctx` of session `sid` that its parts hold, the values of
 * `<ckey>.authority.<n>` in order (or of a change's staged parts, `<ckey>.staged.<change>.<n>`,
 * which hold the same bytes): bytes n × CATCHUP_AUTHORITY_PART_MAX_BYTES up to (n + 1) ×
 * CATCHUP_AUTHORITY_PART_MAX_BYTES of the UTF-8 JSON text `contextId` hashes,
 * `["envoy-context-v1", sid, scope, read_only, projects]`. Throws for no part, an empty part, a
 * part past CATCHUP_AUTHORITY_PART_MAX_BYTES or one before the last short of it, parts whose
 * SHA-256 is not `ctx`, and for any text but that array's one encoding with another session or
 * domain, or a scope, read_only or projects a registration refuses.
 */
export function decodeCatchupAuthorityParts(
  sid: string,
  ctx: string,
  parts: readonly Uint8Array[]
): CatchupAuthority {
  const what = "CatchupAuthorityParts";
  if (!isNativeSessionId(sid)) fail(what, "not a session id of the native path");
  if (!isContextId(ctx)) fail(what, "not a context id");
  if (parts.length === 0) fail(what, "no part");
  for (const [i, part] of parts.entries()) {
    const full = part.length === CATCHUP_AUTHORITY_PART_MAX_BYTES;
    if (part.length === 0 || part.length > CATCHUP_AUTHORITY_PART_MAX_BYTES) {
      fail(`${what} part ${i}`, `not 1 to ${CATCHUP_AUTHORITY_PART_MAX_BYTES} bytes`);
    }
    if (i < parts.length - 1 && !full) {
      fail(
        `${what} part ${i}`,
        `before the last part, not ${CATCHUP_AUTHORITY_PART_MAX_BYTES} bytes`
      );
    }
  }
  const bytes = new Uint8Array(parts.reduce((total, part) => total + part.length, 0));
  let at = 0;
  for (const part of parts) {
    bytes.set(part, at);
    at += part.length;
  }
  if (sha256Hex(bytes) !== ctx) fail(what, "the parts do not hash to the context id");
  let members: unknown;
  try {
    members = readNativeJson(utf8Text(what, bytes));
  } catch (error) {
    if (error instanceof CatchupRefused) throw error;
    fail(what, `not JSON: ${(error as Error).message}`);
  }
  if (!Array.isArray(members) || members.length !== 5) {
    fail(what, "not the array [domain, sid, scope, read_only, projects]");
  }
  const [domain, named, scope, readOnly, projects] = members;
  if (domain !== ENVOY_CONTEXT_DOMAIN) fail(what, `not under ${ENVOY_CONTEXT_DOMAIN}`);
  if (named !== sid) fail(what, "the authority of another session");
  const authority: CatchupAuthority = {
    scope: decodeValue(`${what} scope`, registrationField("scope"), scope) as string,
    read_only: decodeValue(
      `${what} read_only`,
      registrationField("read_only"),
      readOnly
    ) as boolean,
    projects: decodeValue(`${what} projects`, registrationField("projects"), projects) as string[],
  };
  if (!sameBytes(authorityBytes(sid, authority), bytes)) {
    fail(what, "not the one encoding of its authority");
  }
  return authority;
}

/** The authority parts of session `sid`'s context of `authority`, as `decodeCatchupAuthorityParts`
 *  reads them: every part but the last of CATCHUP_AUTHORITY_PART_MAX_BYTES, their bytes' SHA-256
 *  the context id. It refuses what that decoder refuses. */
export function encodeCatchupAuthorityParts(
  sid: string,
  authority: CatchupAuthority
): Uint8Array[] {
  const bytes = authorityBytes(sid, authority);
  const parts: Uint8Array[] = [];
  for (let at = 0; at < bytes.length; at += CATCHUP_AUTHORITY_PART_MAX_BYTES) {
    parts.push(bytes.slice(at, at + CATCHUP_AUTHORITY_PART_MAX_BYTES));
  }
  decodeCatchupAuthorityParts(sid, sha256Hex(bytes), parts);
  return parts;
}
