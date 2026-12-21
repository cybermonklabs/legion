import {
  CATCHUP_AUTHORITY_INDEX_KEYS_MAX,
  CATCHUP_AUTHORITY_PROJECTS_MAX,
  CATCHUP_AUTHORITY_REPOSITORIES_MAX,
  CATCHUP_BUDGET_ENTRIES_MAX,
  CATCHUP_BUDGET_RECORD_MAX_BYTES,
  CATCHUP_CONTEXT_CREATION_MAX_BYTES,
  CATCHUP_CONTEXT_HEAD_MAX_BYTES,
  CATCHUP_CONTEXT_SYNC_MAX_BYTES,
  CATCHUP_DISPATCH_UNFOLLOW_REFUSAL_ANSWER_MAX_BYTES,
  CATCHUP_DISPATCH_UNFOLLOW_REQUEST_MAX_BYTES,
  CATCHUP_DISPATCH_UNFOLLOW_RESULT_ANSWER_MAX_BYTES,
  CATCHUP_DISPATCH_UNFOLLOW_TOPICS_MAX,
  CATCHUP_LIMITS,
  CATCHUP_OWNER_RETIREMENT_REQUEST_MAX_BYTES,
  CATCHUP_PREDECESSOR_PROGRESS_MAX_BYTES,
  CATCHUP_RECOVERY_ID_MAX_BYTES,
  CATCHUP_SENDER_BURST_MAX,
  type CatchupVerb,
} from "./envoy-catchup";
import type {
  CatchupContextHead,
  CatchupHeadPair,
  CatchupResolutionAgain,
  CatchupResolutionEvidence,
  CatchupResolutionResult,
  CatchupResolutionVector,
} from "./envoy-catchup-codec";
import { PREDECESSOR_MAIL_FIELD, PROGRESS_REPORT_FIELD } from "./envoy-native-catchup";
import {
  JSON_SEQUENCE_MAX,
  RESTORED_THROUGH_FIELD,
  STORED_READ_MAX_WAIT_MS,
  STORED_READ_PAGE_MAX_ITEMS,
} from "./envoy-native-frames";
import { registrationStream } from "./envoy-native-records";

/**
 * Each body and record of the catch-up wire as a field table: the one declaration that
 * `src/envoy-catchup-codec.ts` decodes and encodes by and that `scripts/gen-go-envoy-catchup.ts`
 * writes into Go as the struct types and field tables of
 * `packages/envoy/listenerwire/catchup_generated.go`, which `listenerwire/catchup.go` decodes and
 * encodes by. A body or record is one JSON object whose fields are written in table order.
 *
 * Seven kinds of shape keep the compatibility rules of the native decoders and recovery reader:
 * - `body`, a request, an answer and the objects in them: a decoder ignores a field it does not
 *   know, as `decodeRoleReceiptAnswer` and `decodeCatchupGap` do, so a field a later service adds
 *   is optional and a client already deployed still reads the answer;
 * - `record`, a value stored in a stream or bucket: it carries `protocol`
 *   (CATCHUP_RECORD_PROTOCOL, or the shape's own `protocol`), and a decoder refuses a field it does
 *   not know and any other protocol, as the presence, position and transfer decoders do, so a
 *   record that gains a field takes a new protocol version;
 * - `context_value`, a value of a context's records (a head, a creation record, a sync record and
 *   an owner's retirement request): the record rule, with the version `v`
 *   (CATCHUP_CONTEXT_VALUE_VERSION) first in place of `protocol`;
 * - `budget_record`, a sender's budget record, whose own fields are bounded at
 *   CATCHUP_BUDGET_RECORD_FIELDS_MAX_BYTES, which leaves no room for `protocol`: the record rule,
 *   with the version `v` (CATCHUP_BUDGET_RECORD_VERSION) first in place of `protocol`;
 * - `record_part`, an object inside a record, a context value or a budget record: no protocol of
 *   its own, and the refusal of a field it does not know, which it keeps where a body carries it
 *   too (a head's activation member, CatchupHeadTransfer, in a registration's answer).
 * - `recovery_record`, the existing unversioned stream-metadata record: a decoder ignores unknown
 *   fields, except that epoch and sync_completed belong only to the context bucket's shape.
 * - `native`, a piece of the session protocol that the native contracts declare
 *   (`envoy-native-catchup.ts`), carried whole: that piece's own codec reads and writes it, with
 *   its own compatibility rule, so the shape declares no field of its own and repeats none of the
 *   piece's.
 */

/** The JSON type and rule of one field. */
export type CatchupFieldType =
  /** 128 random bits as 32 lowercase hexadecimal characters (`isRandomId`). */
  | { readonly of: "random_id" }
  /** A SHA-256 digest as 64 lowercase hexadecimal characters (`isDigestHex`). */
  | { readonly of: "digest" }
  /** A session id of the native path (`isNativeSessionId`). */
  | { readonly of: "session" }
  /** A context id (`isContextId`). */
  | { readonly of: "context" }
  /** A stream identity (`isStreamId`); allowEmpty also reads an omitted or null previous
   * identity as empty, matching the existing recovery reader. Encoders write the empty string. */
  | { readonly of: "stream_id"; readonly allowEmpty?: true }
  /** One word of graphic Unicode characters with no whitespace, bounded in UTF-8 bytes. */
  | { readonly of: "recovery_id"; readonly maxBytes: number }
  /** A whole number from min to max, digits alone. */
  | { readonly of: "count"; readonly min: number; readonly max: number }
  | { readonly of: "bool" }
  /** A time in its canonical RFC 3339 text in UTC (`parseCanonicalTime`), not Go's zero time. */
  | { readonly of: "time" }
  /** Non-empty well-formed text with no control character, of at most maxBytes UTF-8 bytes when
   *  maxBytes is given; without it the text states no bound of its own. */
  | { readonly of: "text"; readonly maxBytes?: number }
  /** One lowercase ASCII word (a letter, then letters, digits, `_` and `-`) of at most maxBytes. */
  | { readonly of: "word"; readonly maxBytes: number }
  /** One NATS subject segment, a whole token (`isSubjectToken`). */
  | { readonly of: "segment" }
  /** A project key (`PROJECT_KEY_PATTERN`). */
  | { readonly of: "project" }
  /** A GitHub repository's owner as Dispatch answers it, in lower case
   *  (CATCHUP_REPOSITORY_OWNER_PATTERN). */
  | { readonly of: "repository_owner" }
  /** A GitHub repository's name as Dispatch answers it, in lower case
   *  (CATCHUP_REPOSITORY_NAME_PATTERN), neither `.` nor `..`. */
  | { readonly of: "repository_name" }
  /** A subject with no wildcard: subject tokens joined by `.`, of at most SUBJECT_MAX_BYTES. */
  | { readonly of: "subject" }
  /** A followed subject: under `notifications.`, of at most SUBJECT_MAX_BYTES, its tokens
   *  non-empty with `*` and `>` only as whole tokens and `>` only last, and no white space or
   *  control character (the rule of a transfer's followed subjects). */
  | { readonly of: "topic" }
  /** One word of a closed list. */
  | { readonly of: "enum"; readonly list: CatchupClosedListName }
  /** An object of another shape of CATCHUP_SHAPES, by its name. */
  | { readonly of: "object"; readonly shape: string }
  /** A list of at least minItems items and, when maxItems is given, at most maxItems (without it
   *  the list states no count of its own), each its value once (or each `by` field once) when
   *  unique, and in ascending order of UTF-8 bytes when sorted. */
  | {
      readonly of: "list";
      readonly item: CatchupFieldType;
      readonly minItems: number;
      readonly maxItems?: number;
      readonly unique?: true;
      readonly sorted?: true;
      readonly by?: string;
    }
  /** The native catch-up gap (`CatchupGap`): always present, null for none. */
  | { readonly of: "gap" }
  /** The native stored-read page (`StoredReadPage`), as `encodeStoredReadPage` writes it. */
  | { readonly of: "page" }
  /** The native context commit answer (`EnvoyContextCommitAnswer`), as
   *  `encodeEnvoyContextCommitAnswer` writes it. */
  | { readonly of: "commit" }
  /** The native binding (`EnvoyContextBinding`), as `encodeEnvoyContextBinding` writes it and
   *  `decodeEnvoyContextBinding` reads it from the member's own text. */
  | { readonly of: "binding" }
  /** The native challenge answer (`EnvoyContextChallenge`), as `encodeEnvoyContextChallenge`
   *  writes it and `decodeEnvoyContextChallenge` reads it from the member's own text. */
  | { readonly of: "challenge" };

/** One field: its JSON name, its Go name, its type, whether it may be absent or, when nullable,
 *  always present and `null` for none, and what it holds. */
export interface CatchupField {
  readonly name: string;
  readonly go: string;
  readonly type: CatchupFieldType;
  readonly optional?: true;
  readonly nullable?: true;
  readonly doc: string;
}

export interface CatchupShape {
  readonly kind:
    | "body"
    | "record"
    | "context_value"
    | "budget_record"
    | "record_part"
    | "recovery_record"
    | "native";
  /** For a `native` shape alone: the piece of the native catch-up codec
   *  (`envoy-native-catchup.ts`) that the shape is, whole. */
  readonly native?: CatchupNativePiece;
  /** For a `record` alone: the protocol it carries, CATCHUP_RECORD_PROTOCOL where it names none.
   *  A record that gained a field carries the next. */
  readonly protocol?: number;
  /** An answer: `request_id`, then exactly one of `result` and `refusal`. */
  readonly answer?: true;
  /** The longest encoding a decoder takes, in bytes. */
  readonly maxBytes?: number;
  /** For an answer alone: the longest encoding a decoder takes of one that carries `refusal`, in
   *  bytes, where its refusals are shorter than its result. */
  readonly refusalMaxBytes?: number;
  readonly doc: string;
  readonly fields: readonly CatchupField[];
}

/** The pieces of the native catch-up codec a `native` shape can be: a progress report, the tail
 *  check's predecessor answer, and an inherited read's request and answer. */
export type CatchupNativePiece =
  | "progress_report"
  | "predecessor_mail"
  | "inherited_request"
  | "inherited_answer";

/** The closed lists a field may name, by the name the codecs and the generator read. */
export type CatchupClosedListName =
  | "verb"
  | "refusal_code"
  | "refusal_reason"
  | "context_record_kind"
  | "stored_read_kind"
  | "settle_outcome"
  | "pass_outcome"
  | "project_visibility"
  | "context_status"
  | "context_change_kind"
  | "context_loss_mark"
  | "resolution_outcome"
  | "dispatch_asker_kind";

const seq = (min: 0 | 1 = 0): CatchupFieldType => ({ of: "count", min, max: JSON_SEQUENCE_MAX });

const requestId: CatchupField = {
  name: "request_id",
  go: "RequestID",
  type: { of: "random_id" },
  doc: "The attempt's request id: 128 random bits the library draws for each attempt.",
};

const changeId: CatchupField = {
  name: "change",
  go: "Change",
  type: { of: "random_id" },
  doc: "The change id: 128 random bits the library draws for the change and keeps for every retry of it, by which the service finds a change it already stored.",
};

function answer(verb: string, result: CatchupFieldType, challenge = false): CatchupShape {
  const arms = challenge ? "its result, its challenge or one refusal" : "its result or one refusal";
  return {
    kind: "body",
    answer: true,
    doc: `The answer to a ${verb} request: the request id of the attempt it answers, then ${arms}.`,
    fields: [
      { ...requestId, doc: "The request id of the attempt this answers." },
      { name: "result", go: "Result", type: result, optional: true, doc: "The result." },
      ...(challenge
        ? [
            {
              name: "challenge",
              go: "Challenge",
              type: { of: "challenge" },
              optional: true,
              doc: "The native challenge answer, with its binding, in place of a result: the state the library's host reports before the context registers again.",
            } satisfies CatchupField,
          ]
        : []),
      {
        name: "refusal",
        go: "Refusal",
        type: { of: "object", shape: "CatchupRefusal" },
        optional: true,
        doc: "The refusal, in place of a result.",
      },
    ],
  };
}

const scopeFields: readonly CatchupField[] = [
  {
    name: "scope",
    go: "Scope",
    type: { of: "text" },
    doc: "The canonical scope of the token answer, which the context id hashes.",
  },
  {
    name: "read_only",
    go: "ReadOnly",
    type: { of: "bool" },
    doc: "Whether the token answer is read-only, which the context id hashes.",
  },
  {
    name: "projects",
    go: "Projects",
    type: {
      of: "list",
      item: { of: "project" },
      minItems: 0,
      unique: true,
      sorted: true,
    },
    doc: "The token answer's projects, each once and in ascending order, which the context id hashes.",
  },
];

const topics = (what: string, minItems: 0 | 1): CatchupField => ({
  name: "topics",
  go: "Topics",
  type: {
    of: "list",
    item: { of: "topic" },
    minItems,
    maxItems: CATCHUP_LIMITS.topics,
    unique: true,
  },
  doc: `${what}, each once, at most CatchupTopicsMax.`,
});

const tailFields: readonly CatchupField[] = [
  {
    name: "mailbox_stream_id",
    go: "MailboxStreamID",
    type: { of: "stream_id" },
    doc: "The identity of ENVOY_MAILBOXES, read from its stream metadata at the read.",
  },
  {
    name: "tail_seq",
    go: "TailSeq",
    type: seq(),
    doc: "The stream's last sequence, captured together with the identity.",
  },
  {
    name: "tail_at",
    go: "TailAt",
    type: { of: "time" },
    doc: "The service's clock, read just before it captured tail_seq.",
  },
];

const startFields: readonly CatchupField[] = [
  {
    name: "since",
    go: "Since",
    type: { of: "time" },
    optional: true,
    doc: "A start by time, compared with server-stored time; in place of stream_id and after_seq.",
  },
  {
    name: "stream_id",
    go: "StreamID",
    type: { of: "stream_id" },
    optional: true,
    doc: "The identity of the stream after_seq counts in; with after_seq, in place of since.",
  },
  {
    name: "after_seq",
    go: "AfterSeq",
    type: seq(),
    optional: true,
    doc: "The sequence after which the read starts; with stream_id, in place of since.",
  },
  {
    name: "wait_ms",
    go: "WaitMs",
    type: { of: "count", min: 0, max: STORED_READ_MAX_WAIT_MS },
    doc: "How long the read may wait for a first message, at most StoredReadMaxWaitMs.",
  },
  {
    name: "max",
    go: "Max",
    type: { of: "count", min: 1, max: STORED_READ_PAGE_MAX_ITEMS },
    doc: "The most messages the page holds, at most StoredReadPageMaxItems.",
  },
];

const recordResult: CatchupFieldType = { of: "object", shape: "CatchupRecordResult" };

/** The answer of a change once its record is stored: the native context commit answer. */
const commitAnswer: CatchupFieldType = { of: "commit" };

const recoveryFields: readonly CatchupField[] = [
  {
    name: "recovery_id",
    go: "RecoveryID",
    type: { of: "recovery_id", maxBytes: CATCHUP_RECOVERY_ID_MAX_BYTES },
    doc: "The restore's id: one word of graphic Unicode characters with no whitespace, at most CatchupRecoveryIDMaxBytes UTF-8 bytes.",
  },
  {
    name: "previous_stream_id",
    go: "PreviousStreamID",
    type: { of: "stream_id", allowEmpty: true },
    doc: "The identity the snapshot held, empty for a snapshot that held no identity.",
  },
  {
    name: "stream_id",
    go: "StreamID",
    type: { of: "stream_id" },
    doc: "The identity this restore gave the stream, equal to its metadata key's suffix.",
  },
  {
    name: "restored_through",
    go: "RestoredThrough",
    type: seq(),
    doc: "The restored stream's last sequence before writers resumed, required even when zero.",
  },
];

export const CATCHUP_SHAPES = {
  CatchupRecoveryRecord: {
    kind: "recovery_record",
    doc: "A restore of a stream other than KV_envoy_context_records, stored under CatchupRecoveryMetadataPrefix and its new identity. Its four fields have no protocol or v.",
    fields: recoveryFields,
  },
  CatchupBucketRecoveryRecord: {
    kind: "recovery_record",
    doc: "A restore of KV_envoy_context_records: the four stream-recovery fields plus the new source consumer's epoch and whether the replaced bucket's sync completed.",
    fields: [
      ...recoveryFields,
      {
        name: "epoch",
        go: "Epoch",
        type: seq(1),
        doc: "The positive decimal epoch of envoy_context_heads_<epoch>, at most the native JSON integer maximum.",
      },
      {
        name: "sync_completed",
        go: "SyncCompleted",
        type: { of: "bool" },
        doc: "Whether the replaced bucket's pre-restore sync completed, required even when false.",
      },
    ],
  },
  CatchupRefusal: {
    kind: "body",
    doc: "A refusal: its code, with retry_after_ms for each retry refusal and, for unavailable, the reason where one names its cause, retirement_seq for retired, and for a topic refusal the topic it refused.",
    fields: [
      {
        name: "code",
        go: "Code",
        type: { of: "enum", list: "refusal_code" },
        doc: "Why the request is refused.",
      },
      {
        name: "retry_after_ms",
        go: "RetryAfterMs",
        type: { of: "count", min: 1, max: JSON_SEQUENCE_MAX },
        optional: true,
        doc: "For unavailable and transfer_pending, and only for them: the interval after which the same request is sent again.",
      },
      {
        name: "reason",
        go: "Reason",
        type: { of: "enum", list: "refusal_reason" },
        optional: true,
        doc: "For unavailable, and only for it, where a word names its cause: sender_rate_limited for a reservation the sender's empty budget refuses, whose retry_after_ms is the wait until the budget holds one message again.",
      },
      {
        name: "retirement_seq",
        go: "RetirementSeq",
        type: seq(1),
        optional: true,
        doc: "For retired, and only for it: the sequence of the retirement record in force, from which the library reports its context_retired gap.",
      },
      {
        name: "subject",
        go: "Subject",
        type: { of: "topic" },
        optional: true,
        doc: "For restricted_lane only: the subject refused.",
      },
    ],
  },
  CatchupTailRequest: {
    kind: "body",
    doc: "A tail check, envoy.catchup.v1.tail.session.<sid>.<ctx>: the mailbox stream's identity, tail and time, the context's state, and whether a predecessor holds mail for the context, with no reader.",
    fields: [
      requestId,
      {
        name: PROGRESS_REPORT_FIELD,
        go: "Progress",
        type: { of: "object", shape: "CatchupProgressReport" },
        optional: true,
        doc: "A heartbeat's progress report, which the service stores before it answers.",
      },
    ],
  },
  CatchupTailResult: {
    kind: "body",
    doc: "What a tail check answers for a registered context: the identity, tail and time captured together, whether a predecessor holds a copy that can reach the context, the restored_through of the restore that made the identity, and the registration it answers for.",
    fields: [
      ...tailFields,
      {
        name: PREDECESSOR_MAIL_FIELD,
        go: "PredecessorMail",
        type: { of: "object", shape: "CatchupPredecessorMail" },
        doc: "Whether a predecessor in the session's chain holds a copy that can reach the context, after which the library sends an inherited read.",
      },
      {
        name: RESTORED_THROUGH_FIELD,
        go: "RestoredThrough",
        type: seq(),
        optional: true,
        doc: "For an identity that a restore of ENVOY_MAILBOXES made, and only then: that restore's restored_through from its recovery record, held to the native rule against tail_seq (decodeRestoredThrough).",
      },
      {
        name: "registration",
        go: "Registration",
        type: { of: "object", shape: "CatchupTailRegistration" },
        doc: "The registration in force, with its resolved pair, its captured triple and its first watermark.",
      },
    ],
  },
  CatchupTailAnswer: answer("tail", { of: "object", shape: "CatchupTailResult" }, true),
  CatchupTailRegistration: {
    kind: "body",
    doc: "The registration in force that a tail check answers registered with: its change id, its resolved pair, the watermark triple it captured, and the first watermark.",
    fields: [
      { ...changeId, doc: "The change id of the registration in force." },
      {
        name: "seq",
        go: "Seq",
        type: seq(1),
        doc: "The resolved pair's sequence, not the birth pair's.",
      },
      {
        name: "stream",
        go: "Stream",
        type: { of: "digest" },
        doc: "The resolved pair's stream: the SHA-256 of the ENVOY_NOTIFICATIONS identity that first stored seq.",
      },
      {
        name: "watermark",
        go: "Watermark",
        type: { of: "object", shape: "CatchupHeadWatermark" },
        doc: "The triple the registration captured: the mailbox stream's identity, its tail and the service's clock.",
      },
      {
        name: "accounted_seq",
        go: "AccountedSeq",
        type: seq(),
        doc: "The first watermark's sequence, 0 when one of the watermarks it covers has none.",
      },
      {
        name: "accounted_at",
        go: "AccountedAt",
        type: { of: "time" },
        optional: true,
        doc: "The first watermark's time; absent when one of the watermarks it covers has none.",
      },
    ],
  },
  CatchupProgressReport: {
    kind: "native",
    native: "progress_report",
    doc: "A progress report (ProgressReport of the native catch-up codec): for each predecessor, its session id and the last sequence of its copies the library handled since its last report.",
    fields: [],
  },
  CatchupPredecessorMail: {
    kind: "native",
    native: "predecessor_mail",
    doc: "The tail check's predecessor answer (PredecessorMail of the native catch-up codec): true where a predecessor holds a copy that can reach the context.",
    fields: [],
  },
  CatchupInheritedRequest: {
    kind: "native",
    native: "inherited_request",
    doc: "An inherited read, envoy.catchup.v1.inherited.session.<sid>.<ctx> (InheritedReadRequest of the native catch-up codec): its request id, its progress report and the predecessor it goes on from. Its frames go to the context's live subject and its answer comes after its last frame.",
    fields: [],
  },
  CatchupInheritedResult: {
    kind: "native",
    native: "inherited_answer",
    doc: "What an inherited read answers after its last frame (InheritedReadAnswer of the native catch-up codec): the predecessors it covered, each with the last sequence it sent, and the predecessor to go on from.",
    fields: [],
  },
  CatchupInheritedAnswer: answer("inherited", { of: "object", shape: "CatchupInheritedResult" }),
  CatchupCatchupRequest: {
    kind: "body",
    doc: "A catch-up read, envoy.catchup.v1.catchup.session.<sid>.<ctx>, in exactly one of two forms: an own-mailbox read from mailbox_seq, or a merged-view read from read_seq under mailbox_stream_id. Its frames go to the context's live subject and its answer comes after its last frame.",
    fields: [
      requestId,
      {
        name: "mailbox_seq",
        go: "MailboxSeq",
        type: seq(),
        optional: true,
        doc: "An own-mailbox read: the context's mailbox_seq, after which it reads.",
      },
      {
        name: "mailbox_stream_id",
        go: "MailboxStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "A merged-view read: the mailbox stream identity read_seq counts in.",
      },
      {
        name: "read_seq",
        go: "ReadSeq",
        type: seq(),
        optional: true,
        doc: "A merged-view read: the context's read_seq, after which it reads.",
      },
    ],
  },
  CatchupFramesResult: {
    kind: "body",
    doc: "What a read that sends frames answers after its last frame: the identity, tail and time it captured, its last frame's sequence (its start cursor when it sent none), its gap, and whether it ended at the read bound.",
    fields: [
      ...tailFields,
      {
        name: "last_frame_seq",
        go: "LastFrameSeq",
        type: seq(),
        doc: "The mailbox sequence of the read's last frame, or its start cursor when it sent none.",
      },
      {
        name: "gap",
        go: "Gap",
        type: { of: "gap" },
        doc: "The read's gap, retention with its first sequence or stream_replaced, or null.",
      },
      {
        name: "bound_ended",
        go: "BoundEnded",
        type: { of: "bool" },
        doc: "Whether the read ended at the read bound D before its tail, so the library asks again.",
      },
    ],
  },
  CatchupCatchupAnswer: answer("catch-up", { of: "object", shape: "CatchupFramesResult" }),
  CatchupRegisterRequest: {
    kind: "body",
    doc: "A context's registration, envoy.catchup.v1.register.session.<sid>.<ctx>: its change id, the scope the context id hashes and the topics the registration accepts.",
    fields: [
      requestId,
      changeId,
      ...scopeFields,
      topics("The topics the registration accepts", 0),
      {
        name: "start",
        go: "Start",
        type: seq(),
        optional: true,
        doc: "A start the client asks. The service takes none: an activation's start is its transfer key's, and every other registration's is its own cut.",
      },
      {
        name: "acknowledges",
        go: "Acknowledges",
        type: { of: "binding" },
        optional: true,
        doc: "For a registration sent again after a challenge's report: the binding as the challenge carried it, the native EnvoyContextBinding, which replaces the challenged state only while it still binds it.",
      },
    ],
  },
  CatchupRegisterResult: {
    kind: "body",
    doc: "What a registration answers, bare, with no catch-up envelope, single or by its manifest: its commit answer, whose watermark is the pair captured before its record and kept with it, the mailbox stream identity that pair was captured under, the first watermark, and for an activation the transfer it binds. A retry of the same change answers the same. A refusal is the native ContextRefusal and a challenge the native ContextChallenge, each answered bare in its own form.",
    fields: [
      {
        name: "commit",
        go: "Commit",
        type: commitAnswer,
        doc: "The registration's commit answer: the request's change id, or the registration in force's when it changed nothing; registration_seq and registration_stream, the resolved pair, and seq, that pair's sequence, so a decoder refuses a seq other than registration_seq (a found follow, unfollow or retirement answers its own record's sequence as seq in its own bare commit answer); and as watermark the pair captured before the record, the mailbox stream's tail and the service's clock read just before it.",
      },
      {
        name: "mailbox_stream_id",
        go: "MailboxStreamID",
        type: { of: "stream_id" },
        doc: "The identity of ENVOY_MAILBOXES the watermark's pair was captured under, which the commit answer does not hold.",
      },
      {
        name: "accounted_seq",
        go: "AccountedSeq",
        type: seq(),
        doc: "The first watermark's sequence: the lowest over the kept pair and every earlier watermark the view reads, 0 when one of them has none.",
      },
      {
        name: "accounted_at",
        go: "AccountedAt",
        type: { of: "time" },
        optional: true,
        doc: "The first watermark's time, the oldest of the same; absent when one of them has none.",
      },
      {
        name: "transfer",
        go: "Transfer",
        type: { of: "object", shape: "CatchupHeadTransfer" },
        optional: true,
        doc: "For an activation: the transfer id, start and floor_unknown the registration copied from the open transfer key, the head's activation member (CatchupHeadTransfer). The registration follows the subjects of the transfer's topic keys, never the request's.",
      },
    ],
  },
  CatchupRecordResult: {
    kind: "body",
    doc: "What a request that stores one record answers once the record is stored: its sequence.",
    fields: [
      {
        name: "record_seq",
        go: "RecordSeq",
        type: seq(1),
        doc: "The sequence of the record stored.",
      },
    ],
  },
  CatchupFollowRequest: {
    kind: "body",
    doc: "A follow, envoy.catchup.v1.follow.session.<sid>.<ctx>: its change id and the topics the context adds.",
    fields: [requestId, changeId, topics("The topics to add, at least one", 1)],
  },
  CatchupUnfollowRequest: {
    kind: "body",
    doc: "An unfollow, envoy.catchup.v1.unfollow.session.<sid>.<ctx>: its change id and the topics the context drops.",
    fields: [requestId, changeId, topics("The topics to drop, at least one", 1)],
  },
  CatchupRetireRequest: {
    kind: "body",
    doc: "A retirement of the request subject's context, envoy.catchup.v1.retire.session.<sid>.<ctx>: its change id.",
    fields: [requestId, changeId],
  },
  CatchupDeadLetterRequest: {
    kind: "body",
    doc: "A permanent refusal, envoy.catchup.v1.deadletter.session.<sid>.<ctx>: the refused copy by its mailbox sequence, which the service reads itself, and why.",
    fields: [
      requestId,
      {
        name: "mailbox_seq",
        go: "MailboxSeq",
        type: seq(1),
        doc: "The ENVOY_MAILBOXES sequence of the refused copy.",
      },
      {
        name: "reason",
        go: "Reason",
        type: { of: "word", maxBytes: CATCHUP_LIMITS.reason_bytes },
        doc: "Why the library refused it, such as agent_input_refused.",
      },
      {
        name: "detail",
        go: "Detail",
        type: { of: "text", maxBytes: CATCHUP_LIMITS.detail_bytes },
        optional: true,
        doc: "More of why, such as an agent-input refusal's case.",
      },
    ],
  },
  CatchupDeadLetterAnswer: answer("dead-letter", recordResult),
  CatchupReserveRequest: {
    kind: "body",
    doc: "A sender reservation, envoy.catchup.v1.reserve.session.<sid>.<ctx>, for the session of its subject: one logical publication and its source.",
    fields: [
      requestId,
      {
        name: "publication_id",
        go: "PublicationID",
        type: { of: "random_id" },
        doc: "The logical publication's id, which its retries keep.",
      },
      {
        name: "source",
        go: "Source",
        type: { of: "word", maxBytes: CATCHUP_LIMITS.source_bytes },
        doc: "The message's envelope source; only agent is counted.",
      },
    ],
  },
  CatchupReserveResult: {
    kind: "body",
    doc: "What a reservation answers: whether it is counted, and for a counted one the instance its settle names.",
    fields: [
      {
        name: "counted",
        go: "Counted",
        type: { of: "bool" },
        doc: "Whether the reservation charges the sender's budget: false for an uncounted message or no rate.",
      },
      {
        name: "instance",
        go: "Instance",
        type: { of: "random_id" },
        optional: true,
        doc: "For a counted reservation, and only for it: the reservation's instance, 128 random bits its writer drew, which the settle names. A duplicate reservation within one refill time of the reservation's making answers the same instance; one after it is charged again under a new instance.",
      },
    ],
  },
  CatchupReserveAnswer: answer("reserve", { of: "object", shape: "CatchupReserveResult" }),
  CatchupSettleRequest: {
    kind: "body",
    doc: "A settle of a reservation, envoy.catchup.v1.settle.session.<sid>.<ctx>, from the publish acknowledgement. A settle whose instance the sender's record does not hold open refunds nothing.",
    fields: [
      requestId,
      {
        name: "publication_id",
        go: "PublicationID",
        type: { of: "random_id" },
        doc: "The logical publication's id, as its reservation named it.",
      },
      {
        name: "instance",
        go: "Instance",
        type: { of: "random_id" },
        doc: "The reservation's instance, as the counted reservation answered it.",
      },
      {
        name: "outcome",
        go: "Outcome",
        type: { of: "enum", list: "settle_outcome" },
        doc: "What the publish's acknowledgement said.",
      },
    ],
  },
  CatchupSettleResult: {
    kind: "body",
    doc: "What a settle answers.",
    fields: [
      {
        name: "refunded",
        go: "Refunded",
        type: { of: "bool" },
        doc: "Whether the charge was given back.",
      },
    ],
  },
  CatchupSettleAnswer: answer("settle", { of: "object", shape: "CatchupSettleResult" }),
  CatchupStoredReadRequest: {
    kind: "body",
    doc: "An operation-scoped stored read, envoy.catchup.v1.read.<kind>.<caller>: one subject with no wildcard, exactly one start, a wait and a page size.",
    fields: [
      requestId,
      {
        name: "subject",
        go: "Subject",
        type: { of: "subject" },
        doc: "The subject read.",
      },
      ...startFields,
    ],
  },
  CatchupStoredReadAnswer: answer("stored read", { of: "page" }),
  CatchupDaemonReadRequest: {
    kind: "body",
    doc: "A Legion daemon's trusted read, envoy.catchup.v1.read.daemon.<token>: exactly one mailbox, a session's (session_id and context_id) or a role's (project and role), exactly one start, a wait and a page size.",
    fields: [
      requestId,
      {
        name: "session_id",
        go: "SessionID",
        type: { of: "session" },
        optional: true,
        doc: "A session mailbox's session; with context_id.",
      },
      {
        name: "context_id",
        go: "ContextID",
        type: { of: "context" },
        optional: true,
        doc: "A session mailbox's context; with session_id.",
      },
      {
        name: "project",
        go: "Project",
        type: { of: "project" },
        optional: true,
        doc: "A role mailbox's project; with role.",
      },
      {
        name: "role",
        go: "Role",
        type: { of: "segment" },
        optional: true,
        doc: "A role mailbox's role; with project.",
      },
      ...startFields,
    ],
  },
  CatchupDaemonReadResult: {
    kind: "body",
    doc: "What a daemon read answers: the page of the daemon's project's copies and how many it held back.",
    fields: [
      { name: "page", go: "Page", type: { of: "page" }, doc: "The page." },
      {
        name: "held_back",
        go: "HeldBack",
        type: seq(),
        doc: "The copies of the read stamped with another project or none, which the page holds back.",
      },
    ],
  },
  CatchupDaemonReadAnswer: answer("daemon read", {
    of: "object",
    shape: "CatchupDaemonReadResult",
  }),
  CatchupReplayRequest: {
    kind: "body",
    doc: "The operator's replay, envoy.catchup.v1.replay.operator.<identity>: a context's own mailbox from an explicit sequence, each frame marked CatchupReplayHeader, writing no position.",
    fields: [
      requestId,
      {
        name: "session_id",
        go: "SessionID",
        type: { of: "session" },
        doc: "The context's session.",
      },
      {
        name: "context_id",
        go: "ContextID",
        type: { of: "context" },
        doc: "The context.",
      },
      {
        name: "after_seq",
        go: "AfterSeq",
        type: seq(),
        doc: "The sequence after which the replay reads, the first frame's chain predecessor.",
      },
    ],
  },
  CatchupReplayAnswer: answer("replay", { of: "object", shape: "CatchupFramesResult" }),
  CatchupDispatchUnfollowRequest: {
    kind: "body",
    maxBytes: CATCHUP_DISPATCH_UNFOLLOW_REQUEST_MAX_BYTES,
    doc: "The request of Dispatch's removal of a session's follow, envoy.catchup.v1.unfollow.dispatch.<identity> (CatchupDispatchUnfollowSubject), one message and never parts: the session, one to CatchupDispatchUnfollowTopicsMax topics, Dispatch's change id and who asked. It names no context: the service finds the session's contexts from their heads. A session asker's id is sid, and its encoding is at most CatchupDispatchUnfollowRequestMaxBytes.",
    fields: [
      requestId,
      {
        name: "sid",
        go: "SessionID",
        type: { of: "session" },
        doc: "The session whose follow is removed, a session id of the native path.",
      },
      {
        name: "topics",
        go: "Topics",
        type: {
          of: "list",
          item: { of: "topic" },
          minItems: 1,
          maxItems: CATCHUP_DISPATCH_UNFOLLOW_TOPICS_MAX,
          unique: true,
        },
        doc: "The topics to remove, each once, one to CatchupDispatchUnfollowTopicsMax, each matched in each of its forms.",
      },
      {
        ...changeId,
        doc: "Dispatch's change id: 128 random bits Dispatch draws once and keeps for every retry, from which each context's change id is derived (CatchupDispatchUnfollowChangeID).",
      },
      {
        name: "asker",
        go: "Asker",
        type: { of: "object", shape: "CatchupDispatchAsker" },
        doc: "Who asked Dispatch for the removal.",
      },
    ],
  },
  CatchupDispatchAsker: {
    kind: "body",
    doc: "Who asked Dispatch for a removal: a person, by an id of at most CatchupDispatchPersonIDMaxBytes UTF-8 bytes, or the session itself, by its session id.",
    fields: [
      {
        name: "kind",
        go: "Kind",
        type: { of: "enum", list: "dispatch_asker_kind" },
        doc: "person or session.",
      },
      {
        name: "id",
        go: "ID",
        type: { of: "text" },
        doc: "The person's id, at most CatchupDispatchPersonIDMaxBytes UTF-8 bytes, or the session's id, which is the request's sid.",
      },
    ],
  },
  CatchupDispatchUnfollowResult: {
    kind: "body",
    doc: "What Dispatch's removal answers once every context of the session that followed a named topic holds its commit and each such commit has landed: Dispatch's change id, how many contexts hold the derived change, and the highest record seq of those commits that the stream still holds.",
    fields: [
      { ...changeId, doc: "Dispatch's change id, as the request named it." },
      {
        name: "contexts",
        go: "Contexts",
        type: seq(),
        doc: "The number of the session's contexts that hold the derived change, found or newly committed.",
      },
      {
        name: "seq",
        go: "Seq",
        type: seq(1),
        optional: true,
        doc: "The highest record seq among those commits whose records the stream still holds; absent when it holds none of them, as when contexts is 0.",
      },
    ],
  },
  CatchupDispatchUnfollowAnswer: {
    ...answer("Dispatch removal", { of: "object", shape: "CatchupDispatchUnfollowResult" }),
    maxBytes: CATCHUP_DISPATCH_UNFOLLOW_RESULT_ANSWER_MAX_BYTES,
    refusalMaxBytes: CATCHUP_DISPATCH_UNFOLLOW_REFUSAL_ANSWER_MAX_BYTES,
    doc: "The answer to Dispatch's removal: the request id of the attempt it answers, then its result or one refusal. Its encoding is at most CatchupDispatchUnfollowResultAnswerMaxBytes, the success answer's maximum, and at most CatchupDispatchUnfollowRefusalAnswerMaxBytes with a refusal, the longest refusal of the endpoint being unavailable with its retry interval.",
  },
  CatchupQueuedRequest: {
    kind: "record",
    protocol: 2,
    doc: "A catch-up or inherited read as the endpoint stores it on its context's subject of ENVOY_CATCHUP_REQUESTS: exactly one of the two requests, the caller's reply subject and the endpoint's receipt time. Protocol 2 added inherited, beside request.",
    fields: [
      {
        name: "session_id",
        go: "SessionID",
        type: { of: "session" },
        doc: "The request subject's session.",
      },
      {
        name: "context_id",
        go: "ContextID",
        type: { of: "context" },
        doc: "The request subject's context.",
      },
      {
        name: "request",
        go: "Request",
        type: { of: "object", shape: "CatchupCatchupRequest" },
        optional: true,
        doc: "A catch-up read, its request id within; in place of inherited.",
      },
      {
        name: "inherited",
        go: "Inherited",
        type: { of: "object", shape: "CatchupInheritedRequest" },
        optional: true,
        doc: "An inherited read, its request id within; in place of request.",
      },
      {
        name: "reply_subject",
        go: "ReplySubject",
        type: { of: "subject" },
        doc: "The caller's reply subject, which the replica that runs the request answers on.",
      },
      {
        name: "received_at",
        go: "ReceivedAt",
        type: { of: "time" },
        doc: "The endpoint's clock when it took the request.",
      },
    ],
  },
  CatchupContextRecord: {
    kind: "record",
    doc: "A context record on notifications.envoy.context.<sid>.<ctx>: the context's whole accepted current state, so the record in force is the context's state. It keeps no follow history and no eligibility interval.",
    fields: [
      {
        name: "session_id",
        go: "SessionID",
        type: { of: "session" },
        doc: "The context's session.",
      },
      {
        name: "context_id",
        go: "ContextID",
        type: { of: "context" },
        doc: "The context.",
      },
      {
        name: "kind",
        go: "Kind",
        type: { of: "enum", list: "context_record_kind" },
        doc: "The operation that stored the record.",
      },
      {
        name: "change",
        go: "Change",
        type: { of: "random_id" },
        optional: true,
        doc: "The change that stored a catch-up record: the change id its request named, by which a retry of the change finds it; absent on an owner's retirement.",
      },
      ...scopeFields,
      topics("The accepted topic set", 0),
      {
        name: "registration_seq",
        go: "RegistrationSeq",
        type: seq(1),
        optional: true,
        doc: "The sequence of the registration in force, whose own sequence is its cut; absent on a registration.",
      },
      {
        name: "registration_stream",
        go: "RegistrationStream",
        type: { of: "digest" },
        doc: "The registration in force's registration_stream: the SHA-256 of the ENVOY_NOTIFICATIONS identity under which its record landed, as 64 lowercase hexadecimal characters. A registration holds the identity its writer read at the stream's leader just before the write, and every later record repeats it, so a retry answers it from the record and never from the stream's identity now.",
      },
      {
        name: "mailbox_stream_id",
        go: "MailboxStreamID",
        type: { of: "stream_id" },
        doc: "The mailbox stream identity the registration's pair was captured under.",
      },
      {
        name: "tail_seq",
        go: "TailSeq",
        type: seq(),
        doc: "The registration's kept tail, captured before its record.",
      },
      {
        name: "tail_at",
        go: "TailAt",
        type: { of: "time" },
        doc: "The service time read just before tail_seq.",
      },
      {
        name: "transfer",
        go: "Transfer",
        type: { of: "object", shape: "CatchupHeadTransfer" },
        optional: true,
        doc: "For a registration that activated a transfer: the transfer id, start and floor_unknown it copied from the open transfer key, the head's activation member (CatchupHeadTransfer); every later record of the registration repeats it.",
      },
      {
        name: "term",
        go: "Term",
        type: seq(1),
        optional: true,
        doc: "For an owner's retirement, and only for it: the fan-out owner's term.",
      },
      {
        name: "named_seq",
        go: "NamedSeq",
        type: seq(1),
        optional: true,
        doc: "For an owner's retirement, and only for it: the sequence of the record it read, which must come just before it.",
      },
    ],
  },
  CatchupContextHead: {
    kind: "context_value",
    maxBytes: CATCHUP_CONTEXT_HEAD_MAX_BYTES,
    doc: "The head of a context, the value of its key h.<sid>.<ctx> in envoy_context_records, which only conditional writes change and which the bucket's source stores byte for byte on notifications.envoy.context.<sid>.<ctx> of ENVOY_NOTIFICATIONS, with the Nats-Stream-Source header that names its revision and the bucket's identity: the registration status after and just before its record, the registration in force, the digest of each topic the context follows, the newest change and the number of authority parts, with the members of an owner's retirement, a collection record and a loss mark. A confirmation, a collection record and a loss mark repeat the head in force and take no new effect. Its encoding is at most CatchupContextHeadMaxBytes.",
    fields: [
      {
        name: "status",
        go: "Status",
        type: { of: "enum", list: "context_status" },
        doc: "The context's registration status after this record: registered or retired, never unknown.",
      },
      {
        name: "status_before",
        go: "StatusBefore",
        type: { of: "enum", list: "context_status" },
        doc: "The context's registration status just before this record: unknown for a context that had no head.",
      },
      {
        name: "registration",
        go: "Registration",
        type: { of: "object", shape: "CatchupHeadRegistration" },
        doc: "The registration in force, which every later head repeats until another registration replaces it.",
      },
      {
        name: "follows",
        go: "Follows",
        type: {
          of: "list",
          item: { of: "digest" },
          minItems: 0,
          maxItems: CATCHUP_LIMITS.topics,
          unique: true,
        },
        doc: "The digest of each topic the context follows, each once, at most CatchupTopicsMax.",
      },
      {
        name: "change",
        go: "Change",
        type: { of: "object", shape: "CatchupHeadChange" },
        doc: "The newest change.",
      },
      {
        name: "parts",
        go: "Parts",
        type: seq(1),
        doc: "The number of the context's authority parts.",
      },
      {
        name: "retirement",
        go: "Retirement",
        type: { of: "object", shape: "CatchupHeadRetirement" },
        optional: true,
        doc: "For an owner's retirement, and only with a retirement change: the owner's term and the head key's revision the owner read.",
      },
      {
        name: "collect",
        go: "Collect",
        type: { of: "object", shape: "CatchupHeadCollect" },
        optional: true,
        doc: "For a collection record: the keys the catch-up service is about to delete.",
      },
      {
        name: "lost",
        go: "Lost",
        type: { of: "enum", list: "context_loss_mark" },
        optional: true,
        doc: "For a loss mark: kept or stale. Every later write keeps it, and only a registration's commit writes a head without it.",
      },
    ],
  },
  CatchupHeadRegistration: {
    kind: "record_part",
    doc: "The registration in force that a head names: its commit's position in ENVOY_NOTIFICATIONS, its change id, its identity, its witness, the digest of each topic of its accepted set, its watermark triple and the transfer it activated.",
    fields: [
      {
        name: "seq",
        go: "Seq",
        type: seq(1),
        nullable: true,
        doc: "The registration's registration_seq: the sequence at which its commit's sourced record landed in ENVOY_NOTIFICATIONS, its cut. Null in the commit, which its confirmation follows with the position, and null together with stream.",
      },
      {
        name: "stream",
        go: "Stream",
        type: { of: "digest" },
        nullable: true,
        doc: "The registration's registration_stream: the SHA-256 of the ENVOY_NOTIFICATIONS identity under which that record landed. Null together with seq, which Go holds as the empty string.",
      },
      {
        name: "id",
        go: "ID",
        type: { of: "random_id" },
        doc: "The registration's change id.",
      },
      {
        name: "identity",
        go: "Identity",
        type: { of: "object", shape: "CatchupHeadIdentity" },
        doc: "The registration's own accepted identity, which every later head repeats while the registration is in force.",
      },
      {
        name: "witness",
        go: "Witness",
        type: { of: "object", shape: "CatchupHeadWitness" },
        nullable: true,
        doc: "The registration's witness, null until a reader writes it, which Go holds as nil.",
      },
      {
        name: "accepted",
        go: "Accepted",
        type: {
          of: "list",
          item: { of: "digest" },
          minItems: 0,
          maxItems: CATCHUP_LIMITS.topics,
          unique: true,
        },
        doc: "The digest of each topic of the registration's accepted set, each once, at most CatchupTopicsMax.",
      },
      {
        name: "watermark",
        go: "Watermark",
        type: { of: "object", shape: "CatchupHeadWatermark" },
        doc: "The pair the service captured before it stored the registration's record and keeps with it.",
      },
      {
        name: "transfer",
        go: "Transfer",
        type: { of: "object", shape: "CatchupHeadTransfer" },
        optional: true,
        doc: "For a registration that activated a transfer: the transfer.",
      },
    ],
  },
  CatchupHeadWatermark: {
    kind: "record_part",
    doc: "A registration's watermark triple: the identity of the mailbox stream, its tail and the service's clock just before it.",
    fields: [
      {
        name: "mailbox_stream_id",
        go: "MailboxStreamID",
        type: { of: "stream_id" },
        doc: "The identity of ENVOY_MAILBOXES under which the service captured seq and at.",
      },
      {
        name: "seq",
        go: "Seq",
        type: seq(),
        doc: "The mailbox stream's last sequence, captured before the registration's record.",
      },
      {
        name: "at",
        go: "At",
        type: { of: "time" },
        doc: "The service's clock, read just before it captured seq.",
      },
    ],
  },
  CatchupHeadTransfer: {
    kind: "record_part",
    doc: "A head's activation member: the transfer a registration activated, by the transfer id, start and floor_unknown it copied from the open transfer key. A registration's answer and its context record carry the same member, which refuses a field it does not know there as in a head.",
    fields: [
      { name: "id", go: "ID", type: { of: "random_id" }, doc: "The transfer id." },
      { name: "start", go: "Start", type: seq(), doc: "The transfer's start." },
      {
        name: "floor_unknown",
        go: "FloorUnknown",
        type: { of: "bool" },
        doc: "Whether the transfer's floor is unknown.",
      },
    ],
  },
  CatchupHeadChange: {
    kind: "record_part",
    doc: "A context's change: its id, its identity, its kind and each topic it touched.",
    fields: [
      {
        name: "id",
        go: "ID",
        type: { of: "random_id" },
        doc: "The change id: 128 random bits the library draws and keeps for every retry of the change.",
      },
      {
        name: "identity",
        go: "Identity",
        type: { of: "object", shape: "CatchupHeadIdentity" },
        doc: "The identity of the newest logical commit, which on a registration names the registration as its own identity does.",
      },
      {
        name: "kind",
        go: "Kind",
        type: { of: "enum", list: "context_change_kind" },
        doc: "The change's kind.",
      },
      {
        name: "topics",
        go: "Topics",
        type: {
          of: "list",
          item: { of: "object", shape: "CatchupHeadTouch" },
          minItems: 0,
          maxItems: 2 * CATCHUP_LIMITS.topics,
          unique: true,
          by: "t",
        },
        doc: "Each topic the change touched, each once, at most twice CatchupTopicsMax: a registration touches each topic of its accepted set and each topic the context followed before that the set leaves out.",
      },
    ],
  },
  CatchupHeadIdentity: {
    kind: "record_part",
    doc: "The identity of an accepted logical commit: the logical generation of the context bucket that wrote it and the revision of its first record.",
    fields: [
      {
        name: "origin",
        go: "Origin",
        type: { of: "stream_id" },
        doc: "The context bucket's logical generation: the stream identity in the metadata of KV_envoy_context_records, which the commit's writer read at the bucket's leader.",
      },
      {
        name: "revision",
        go: "Revision",
        type: seq(1),
        nullable: true,
        doc: "Null in the first record of the logical commit, where it means that record's own revision, and that positive revision in every later rewrite of it.",
      },
    ],
  },
  CatchupHeadWitness: {
    kind: "record_part",
    doc: "A registration's witness: the registration identity it is for and one pair, the position at which the registration's commit applies in a selected history.",
    fields: [
      {
        name: "identity",
        go: "Identity",
        type: { of: "object", shape: "CatchupHeadIdentity" },
        doc: "The identity of the registration the witness is for.",
      },
      {
        name: "stream",
        go: "Stream",
        type: { of: "digest" },
        doc: "The SHA-256 of the ENVOY_NOTIFICATIONS identity that first stored seq.",
      },
      {
        name: "seq",
        go: "Seq",
        type: seq(1),
        doc: "The sequence of the registration's own record in ENVOY_NOTIFICATIONS.",
      },
    ],
  },
  CatchupHeadTouch: {
    kind: "record_part",
    doc: "One topic a change touched.",
    fields: [
      { name: "t", go: "T", type: { of: "digest" }, doc: "The topic's digest." },
      {
        name: "f",
        go: "F",
        type: { of: "bool" },
        doc: "Whether the context follows the topic after the change.",
      },
      {
        name: "b",
        go: "B",
        type: { of: "bool" },
        doc: "Whether the context followed the topic just before the change: the before-image a reader takes the follow state at an earlier position from.",
      },
    ],
  },
  CatchupHeadRetirement: {
    kind: "record_part",
    doc: "What a partition owner's retirement names.",
    fields: [
      { name: "term", go: "Term", type: seq(1), doc: "The owner's term." },
      {
        name: "revision",
        go: "Revision",
        type: seq(1),
        doc: "The revision of the head key the owner read, which the retirement was committed on.",
      },
    ],
  },
  CatchupHeadCollect: {
    kind: "record_part",
    doc: "What a collection record adds to the value it replaces.",
    fields: [
      {
        name: "keys",
        go: "Keys",
        type: seq(),
        doc: "The number of keys the catch-up service is about to delete.",
      },
    ],
  },
  CatchupContextCreation: {
    kind: "context_value",
    maxBytes: CATCHUP_CONTEXT_CREATION_MAX_BYTES,
    doc: 'The creation record, {"v":2,"create":true}, which step 2 of a change stores in a head key that holds no value before it starts again, so no commit is conditional on revision 0; with collect, the collection record of an abandoned creation. It never takes effect. Its encoding is at most CatchupContextCreationMaxBytes.',
    fields: [
      { name: "create", go: "Create", type: { of: "bool" }, doc: "Always true." },
      {
        name: "collect",
        go: "Collect",
        type: { of: "object", shape: "CatchupHeadCollect" },
        optional: true,
        doc: "For the collection record of an abandoned creation: the keys the catch-up service is about to delete.",
      },
    ],
  },
  CatchupContextSync: {
    kind: "context_value",
    maxBytes: CATCHUP_CONTEXT_SYNC_MAX_BYTES,
    doc: "A sync record, the value a reader puts to h.sync of envoy_context_records, which the source stores on notifications.envoy.context.sync, to learn that the source has passed it and so every head written before it. Its encoding is at most CatchupContextSyncMaxBytes.",
    fields: [{ name: "nonce", go: "Nonce", type: { of: "random_id" }, doc: "128 random bits." }],
  },
  CatchupOwnerRetirementRequest: {
    kind: "context_value",
    maxBytes: CATCHUP_OWNER_RETIREMENT_REQUEST_MAX_BYTES,
    doc: "A partition owner's request to retire a context, on notifications.envoy.retire.<partition> of ENVOY_NOTIFICATIONS under the owner's copy fence: the catch-up service commits the retirement only while the context's head key still holds the revision it names. Its encoding is at most CatchupOwnerRetirementRequestMaxBytes.",
    fields: [
      { name: "sid", go: "SessionID", type: { of: "session" }, doc: "The context's session." },
      { name: "ctx", go: "ContextID", type: { of: "context" }, doc: "The context." },
      { name: "term", go: "Term", type: seq(1), doc: "The owner's term." },
      {
        name: "revision",
        go: "Revision",
        type: seq(1),
        doc: "The revision of the context's head key the owner read.",
      },
    ],
  },
  CatchupAuthorityRepository: {
    kind: "record_part",
    doc: "One repository of an authority record's key, its owner and name as Dispatch answers them, with the projects whose last successful answer names it.",
    fields: [
      {
        name: "owner",
        go: "Owner",
        type: { of: "repository_owner" },
        doc: "The repository's owner, in lower case.",
      },
      {
        name: "repo",
        go: "Repo",
        type: { of: "repository_name" },
        doc: "The repository's name, in lower case, each dot kept.",
      },
      {
        name: "projects",
        go: "Projects",
        type: {
          of: "list",
          item: { of: "project" },
          minItems: 1,
          maxItems: CATCHUP_AUTHORITY_PROJECTS_MAX,
          unique: true,
          sorted: true,
        },
        doc: "The projects of the repository's set, each once and in ascending order. The record's repositories name at most CatchupAuthorityProjectsMax projects in all.",
      },
    ],
  },
  CatchupRepositoryAuthorityRecord: {
    kind: "record",
    protocol: 3,
    doc: "A change record of a repository key's authority on notifications.envoy.authority.repository.<owner>.<repo>, which fan-out's owner of partition 0 writes: each repository whose owner and name the key's tokens write, a dot as _, with the projects of its set. No repository is no set. Protocol 2 replaced protocol 1's one owner, repo and projects with repositories, since two repositories can share one key. Protocol 3 added predecessor_seq.",
    fields: [
      {
        name: "predecessor_seq",
        go: "PredecessorSeq",
        type: seq(0),
        doc: "The sequence in ENVOY_NOTIFICATIONS of the message stored just before this record on its subject, an authority record or a validation record (CatchupAuthorityValidationHeader), as the writer's acknowledgement of that message named it; 0 where the subject held none. A reader refuses one that is not below the record's own sequence (DecodeCatchupChained).",
      },
      {
        name: "repositories",
        go: "Repositories",
        type: {
          of: "list",
          item: { of: "object", shape: "CatchupAuthorityRepository" },
          minItems: 0,
          maxItems: CATCHUP_AUTHORITY_REPOSITORIES_MAX,
          unique: true,
          sorted: true,
          by: "repo",
        },
        doc: "The repositories of the key, each once and in ascending order of name.",
      },
    ],
  },
  CatchupPassProject: {
    kind: "record_part",
    doc: "One project's line of an authority pass.",
    fields: [
      { name: "project", go: "Project", type: { of: "project" }, doc: "The project." },
      {
        name: "outcome",
        go: "Outcome",
        type: { of: "enum", list: "pass_outcome" },
        doc: "How the project's read of this pass ended.",
      },
      {
        name: "last_succeeded_seq",
        go: "LastSucceededSeq",
        type: seq(1),
        optional: true,
        doc: "For a failed read: the sequence of the newest pass record in which the project's read succeeded, absent when none did. A succeeded read's newest is this record.",
      },
      {
        name: "visibility",
        go: "Visibility",
        type: { of: "enum", list: "project_visibility" },
        optional: true,
        doc: "The project's visibility, public or private, as Dispatch's project record gave it in this pass; absent where that read failed.",
      },
      {
        name: "visibility_revision",
        go: "VisibilityRevision",
        type: seq(0),
        optional: true,
        doc: "The revision of Dispatch's project record that gave visibility, which only rises; present exactly when visibility is.",
      },
      {
        name: "fanout_applied_revision",
        go: "FanoutAppliedRevision",
        type: seq(0),
        optional: true,
        doc: "The highest visibility revision of the project that every fan-out partition applies, never above visibility_revision; absent until every partition applies one, and on a line with no visibility_revision.",
      },
      {
        name: "refused_added",
        go: "RefusedAdded",
        type: { of: "count", min: 0, max: CATCHUP_AUTHORITY_INDEX_KEYS_MAX },
        optional: true,
        doc: "How many of the project's added repository keys the pass refused because the authority index would pass CatchupAuthorityIndexKeysMax keys; absent reads as 0.",
      },
    ],
  },
  CatchupPassRecord: {
    kind: "record",
    protocol: 5,
    doc: "An authority pass record on notifications.envoy.authority.pass, which fan-out's owner of partition 0 stores after each pass, and its leading copy on notifications.envoy.control.fanout.pass in ENVOY_CONTROL, stored first with the same fields but predecessor_seq, which there names the message before it on that subject of ENVOY_CONTROL. Protocol 2 added authority_index_seq; protocol 3 added predecessor_seq; protocol 4 added control_stream_id, notifications_stream_id, covered_seq and covered_at; protocol 5 added each project line's visibility_revision, fanout_applied_revision and refused_added.",
    fields: [
      {
        name: "predecessor_seq",
        go: "PredecessorSeq",
        type: seq(0),
        doc: "The sequence in ENVOY_NOTIFICATIONS of the message stored just before this record on the pass subject, a pass record or a validation record (CatchupAuthorityValidationHeader), as the writer's acknowledgement of that message named it; 0 where the subject held none. A reader refuses one that is not below the record's own sequence (DecodeCatchupChained).",
      },
      {
        name: "authority_index_seq",
        go: "AuthorityIndexSeq",
        type: seq(1),
        doc: "The sequence in ENVOY_NOTIFICATIONS of the authority index the pass stored before this record.",
      },
      {
        name: "projects",
        go: "Projects",
        type: {
          of: "list",
          item: { of: "object", shape: "CatchupPassProject" },
          minItems: 0,
          maxItems: CATCHUP_AUTHORITY_PROJECTS_MAX,
          unique: true,
          sorted: true,
          by: "project",
        },
        doc: "Each project of the pass once, in ascending order of project: at most CatchupAuthorityProjectsMax, the bound of an authority record's projects.",
      },
      {
        name: "control_stream_id",
        go: "ControlStreamID",
        type: { of: "stream_id" },
        doc: "The identity of ENVOY_CONTROL the pass was computed under, read from its stream metadata at its leader.",
      },
      {
        name: "notifications_stream_id",
        go: "NotificationsStreamID",
        type: { of: "stream_id" },
        doc: "The identity of ENVOY_NOTIFICATIONS the pass was computed under, read from its stream metadata at its leader.",
      },
      {
        name: "covered_seq",
        go: "CoveredSeq",
        type: seq(1),
        doc: "The sequence of ENVOY_NOTIFICATIONS' newest message, read at its leader before the pass's reads of Cipher started.",
      },
      {
        name: "covered_at",
        go: "CoveredAt",
        type: { of: "time" },
        doc: "The time ENVOY_NOTIFICATIONS stored the message at covered_seq.",
      },
    ],
  },
  CatchupAuthorityIndexKey: {
    kind: "record_part",
    doc: "One key of the authority index and the sequence of its newest authority record.",
    fields: [
      {
        name: "key",
        go: "Key",
        type: { of: "subject" },
        doc: "The key, <owner>.<repo> as its authority records' subject notifications.envoy.authority.repository.<owner>.<repo> ends: the owner and the name in lower case, a dot of the name written _.",
      },
      {
        name: "seq",
        go: "Seq",
        type: seq(1),
        doc: "The sequence in ENVOY_NOTIFICATIONS of the key's newest authority record.",
      },
    ],
  },
  CatchupAuthorityIndex: {
    kind: "record",
    doc: "The authority index on notifications.envoy.authority.index, which fan-out's owner of partition 0 stores whenever a key's authority record changes and at its 24-hour rewrite, before the pass record that names it.",
    fields: [
      {
        name: "keys",
        go: "Keys",
        type: {
          of: "list",
          item: { of: "object", shape: "CatchupAuthorityIndexKey" },
          minItems: 0,
          maxItems: CATCHUP_AUTHORITY_INDEX_KEYS_MAX,
          unique: true,
          sorted: true,
          by: "key",
        },
        doc: "Each key whose set is in force, once and in ascending order.",
      },
    ],
  },
  CatchupDeadLetterRecord: {
    kind: "record",
    doc: "A dead letter on notifications.envoy.deadletter.<sid>.<ctx>: the refused copy's identity, its recipient, why, and where its sender is told, with no copy of its payload.",
    fields: [
      {
        name: "recipient_session_id",
        go: "RecipientSessionID",
        type: { of: "session" },
        doc: "The session whose context refused the copy.",
      },
      {
        name: "recipient_context_id",
        go: "RecipientContextID",
        type: { of: "context" },
        doc: "The context that refused it.",
      },
      {
        name: "mailbox_stream_id",
        go: "MailboxStreamID",
        type: { of: "stream_id" },
        doc: "The mailbox stream identity mailbox_seq counts in.",
      },
      {
        name: "mailbox_subject",
        go: "MailboxSubject",
        type: { of: "subject" },
        doc: "The copy's mailbox subject: a session mailbox of the recipient's session, or of a predecessor in its chain whose copy an inherited read sent it.",
      },
      { name: "mailbox_seq", go: "MailboxSeq", type: seq(1), doc: "The copy's mailbox sequence." },
      {
        name: "publication_digest",
        go: "PublicationDigest",
        type: { of: "digest" },
        doc: "The copy's publication digest, which finds the record again on a retried refusal.",
      },
      {
        name: "origin_subject",
        go: "OriginSubject",
        type: { of: "subject" },
        doc: "The copy's original destination subject.",
      },
      {
        name: "origin_project",
        go: "OriginProject",
        type: { of: "project" },
        optional: true,
        doc: "The copy's origin project; absent for a copy of no project.",
      },
      {
        name: "reason",
        go: "Reason",
        type: { of: "word", maxBytes: CATCHUP_LIMITS.reason_bytes },
        doc: "Why the library refused it.",
      },
      {
        name: "detail",
        go: "Detail",
        type: { of: "text", maxBytes: CATCHUP_LIMITS.detail_bytes },
        optional: true,
        doc: "More of why.",
      },
      {
        name: "notice_subject",
        go: "NoticeSubject",
        type: { of: "subject" },
        optional: true,
        doc: "The sender's direct subject the notice goes to; with notice_nonce, absent for a copy that names no sender.",
      },
      {
        name: "notice_nonce",
        go: "NoticeNonce",
        type: { of: "random_id" },
        optional: true,
        doc: "The notice's Nats-Msg-Id, stored before its first publish and read from here for every later one; with notice_subject.",
      },
    ],
  },
  CatchupDeadLetterNotice: {
    kind: "record",
    doc: "The payload of a dead letter's notice to its sender: an envelope from source CatchupDeadLetterNoticeSource on the sender's direct subject, under CatchupDeadLetterDedupeKey, naming the refused message, its recipient and why, with no copy of its payload.",
    fields: [
      {
        name: "recipient_session_id",
        go: "RecipientSessionID",
        type: { of: "session" },
        doc: "The session whose context refused the message.",
      },
      {
        name: "recipient_context_id",
        go: "RecipientContextID",
        type: { of: "context" },
        doc: "The context that refused it.",
      },
      {
        name: "mailbox_subject",
        go: "MailboxSubject",
        type: { of: "subject" },
        doc: "The refused copy's mailbox subject: a session mailbox of the recipient's session, or of a predecessor in its chain.",
      },
      { name: "mailbox_seq", go: "MailboxSeq", type: seq(1), doc: "The copy's mailbox sequence." },
      {
        name: "publication_digest",
        go: "PublicationDigest",
        type: { of: "digest" },
        doc: "The refused publication's digest.",
      },
      {
        name: "origin_subject",
        go: "OriginSubject",
        type: { of: "subject" },
        doc: "The subject the sender published on.",
      },
      {
        name: "reason",
        go: "Reason",
        type: { of: "word", maxBytes: CATCHUP_LIMITS.reason_bytes },
        doc: "Why the recipient refused it.",
      },
      {
        name: "detail",
        go: "Detail",
        type: { of: "text", maxBytes: CATCHUP_LIMITS.detail_bytes },
        optional: true,
        doc: "More of why.",
      },
    ],
  },
  CatchupBudgetEntry: {
    kind: "record_part",
    doc: "One reservation that holds a charge of its sender's budget, open or charged, made within the last refill time: its key's digest, its instance and the time it was made, under o while it is open and under c once it is charged. Each time is microseconds since 1970 UTC on the balance's own clock.",
    fields: [
      {
        name: "k",
        go: "KeyDigest",
        type: { of: "digest" },
        doc: "The digest of its reservation key, the sending session and the logical publication's id (CatchupBudgetKeyDigest), so a long publication id cannot make the record larger.",
      },
      {
        name: "i",
        go: "Instance",
        type: { of: "random_id" },
        doc: "Its instance, 128 random bits the writer that made it drew, which a settle names.",
      },
      {
        name: "o",
        go: "OpenMadeMicros",
        type: seq(),
        optional: true,
        doc: "While it is open, and only then: the time it was made. Its charge counts toward the burst until it is settled or one refill time after this time.",
      },
      {
        name: "c",
        go: "ChargedMadeMicros",
        type: seq(),
        optional: true,
        doc: "Once it is charged, and only then: the time it was made. Its charge is used up.",
      },
    ],
  },
  CatchupBudgetRecord: {
    kind: "budget_record",
    maxBytes: CATCHUP_BUDGET_RECORD_MAX_BYTES,
    doc: "One sender's budget, the key <sid> of envoy_sender_budget: its balance, when it was last refilled, and one entry for each reservation that holds a charge taken within the last refill time. Restart reads it and never refills. Its encoding is at most CatchupBudgetRecordMaxBytes.",
    fields: [
      {
        name: "b",
        go: "Balance",
        type: { of: "count", min: 0, max: CATCHUP_SENDER_BURST_MAX },
        doc: "The messages the budget holds: with the open entries, at most its burst.",
      },
      {
        name: "t",
        go: "RefilledMicros",
        type: seq(),
        doc: "The time up to which the balance is refilled, in microseconds since 1970 UTC on the balance's own clock.",
      },
      {
        name: "e",
        go: "Entries",
        type: {
          of: "list",
          item: { of: "object", shape: "CatchupBudgetEntry" },
          minItems: 0,
          maxItems: CATCHUP_BUDGET_ENTRIES_MAX,
          unique: true,
          by: "k",
        },
        doc: "The entries, each reservation key once, at most CatchupBudgetEntriesMax.",
      },
    ],
  },
  CatchupPredecessorProgress: {
    kind: "record",
    maxBytes: CATCHUP_PREDECESSOR_PROGRESS_MAX_BYTES,
    doc: "N's progress through predecessor P, the value of p.<pred> in envoy_session_positions, which the catch-up service alone writes, only by an update on the key's revision or a create. Under another mailbox_stream_id, or with no key, both sequences read as 0. Its encoding is at most CatchupPredecessorProgressMaxBytes.",
    fields: [
      {
        name: "mailbox_stream_id",
        go: "MailboxStreamID",
        type: { of: "stream_id" },
        doc: "The identity of ENVOY_MAILBOXES that both sequences count in.",
      },
      {
        name: "progress",
        go: "Progress",
        type: seq(),
        doc: "The sequence of the last copy of P's that N handled, never above sent_through.",
      },
      {
        name: "sent_through",
        go: "SentThrough",
        type: seq(),
        doc: "The sequence of the last copy of P's that the service selected to send N, raised before the first frame that sends it, so no progress report or dead letter names a copy above it.",
      },
    ],
  },
  CatchupHeadPair: {
    kind: "record_part",
    doc: "A notification pair: a sequence and the SHA-256 of the ENVOY_NOTIFICATIONS identity that first stored it, as registration_seq and registration_stream are written.",
    fields: [
      { name: "seq", go: "Seq", type: seq(1), doc: "The sequence." },
      {
        name: "stream",
        go: "Stream",
        type: { of: "digest" },
        doc: "The SHA-256 of the identity that first stored seq.",
      },
    ],
  },
  CatchupResolutionHistory: {
    kind: "record_part",
    doc: "The selected history a resolution reads: ENVOY_NOTIFICATIONS's current identity and the recovery records in its metadata.",
    fields: [
      {
        name: "identity",
        go: "Identity",
        type: { of: "stream_id" },
        doc: "ENVOY_NOTIFICATIONS's current identity.",
      },
      {
        name: "restores",
        go: "Restores",
        type: {
          of: "list",
          item: { of: "object", shape: "CatchupRecoveryRecord" },
          minItems: 0,
        },
        doc: "Each recorded restore, in chain order: the newest first, as the walk back from identity meets them.",
      },
    ],
  },
  CatchupResolutionRecord: {
    kind: "record_part",
    doc: "One retained record of the context's head subject in the current ENVOY_NOTIFICATIONS.",
    fields: [
      { name: "seq", go: "Seq", type: seq(1), doc: "The record's sequence." },
      {
        name: "revision",
        go: "Revision",
        type: seq(1),
        doc: "The head key's revision that the record's Nats-Stream-Source names.",
      },
      {
        name: "head",
        go: "Head",
        type: { of: "object", shape: "CatchupContextHead" },
        nullable: true,
        doc: "The head the record holds; null for a creation record or a body that does not decode, which Go holds as nil.",
      },
      {
        name: "corrupt",
        go: "Corrupt",
        type: { of: "bool" },
        doc: "Whether the record's body, or a part it names, does not decode.",
      },
    ],
  },
  CatchupResolutionAgain: {
    kind: "record_part",
    doc: "What a resolution reads again after its evidence reads, each the same as before for a consistent read.",
    fields: [
      {
        name: "head_revision",
        go: "HeadRevision",
        type: seq(),
        doc: "The head key's revision read again.",
      },
      {
        name: "notifications",
        go: "Notifications",
        type: { of: "stream_id" },
        doc: "ENVOY_NOTIFICATIONS's identity read again.",
      },
      {
        name: "generation",
        go: "Generation",
        type: { of: "stream_id" },
        doc: "The identity of KV_envoy_context_records read again.",
      },
    ],
  },
  CatchupResolutionEvidence: {
    kind: "record_part",
    doc: "The evidence ResolveRegistration takes: the head key, the selected history, the retained records of the head subject, the stream's first sequence before and after the scan, and the reads again.",
    fields: [
      {
        name: "head",
        go: "Head",
        type: { of: "object", shape: "CatchupContextHead" },
        nullable: true,
        doc: "The head key's value, null for no value or a creation record, which Go holds as nil.",
      },
      {
        name: "head_revision",
        go: "HeadRevision",
        type: seq(),
        doc: "The head key's revision, its delete marker's, or 0.",
      },
      {
        name: "generation",
        go: "Generation",
        type: { of: "stream_id" },
        doc: "The identity of KV_envoy_context_records under which the head key was read.",
      },
      {
        name: "landed",
        go: "Landed",
        type: { of: "bool" },
        doc: "Whether the head key's value has landed in the current ENVOY_NOTIFICATIONS.",
      },
      {
        name: "history",
        go: "History",
        type: { of: "object", shape: "CatchupResolutionHistory" },
        doc: "The selected history.",
      },
      {
        name: "history_read",
        go: "HistoryRead",
        type: { of: "bool" },
        doc: "Whether the stream's metadata was read whole and each recovery record in it decoded.",
      },
      {
        name: "records",
        go: "Records",
        type: {
          of: "list",
          item: { of: "object", shape: "CatchupResolutionRecord" },
          minItems: 0,
        },
        doc: "The head subject's retained records, in sequence order.",
      },
      {
        name: "records_read",
        go: "RecordsRead",
        type: { of: "bool" },
        doc: "Whether the head subject was read whole.",
      },
      {
        name: "first_seq",
        go: "FirstSeq",
        type: seq(),
        doc: "ENVOY_NOTIFICATIONS's first sequence, read at its leader before the scan.",
      },
      {
        name: "first_seq_again",
        go: "FirstSeqAgain",
        type: seq(),
        doc: "ENVOY_NOTIFICATIONS's first sequence, read at its leader after the scan.",
      },
      {
        name: "again",
        go: "Again",
        type: { of: "object", shape: "CatchupResolutionAgain" },
        doc: "The reads again after the evidence reads.",
      },
    ],
  },
  CatchupResolutionResult: {
    kind: "record_part",
    doc: "What ResolveRegistration gives: its outcome, the row that decided it, and the pair for outcome pair alone.",
    fields: [
      {
        name: "outcome",
        go: "Outcome",
        type: { of: "enum", list: "resolution_outcome" },
        doc: "A pair, unknown or unavailable.",
      },
      {
        name: "row",
        go: "Row",
        type: { of: "count", min: 0, max: 7 },
        doc: "The resolver's row that decided: 0 for an input that gives unavailable before the rows, else 1 to 7.",
      },
      {
        name: "pair",
        go: "Pair",
        type: { of: "object", shape: "CatchupHeadPair" },
        optional: true,
        doc: "For outcome pair, and only for it: the registration's resolved pair.",
      },
    ],
  },
  CatchupResolutionVector: {
    kind: "record_part",
    doc: "One shared vector of ResolveRegistration, test-written: a descriptor, its registration identity, the evidence, and the result the resolver gives. Only tests read it.",
    fields: [
      { name: "name", go: "Name", type: { of: "text" }, doc: "The case the vector holds." },
      {
        name: "descriptor",
        go: "Descriptor",
        type: { of: "object", shape: "CatchupHeadRegistration" },
        doc: "The registration's descriptor.",
      },
      {
        name: "identity",
        go: "Identity",
        type: { of: "object", shape: "CatchupHeadIdentity" },
        doc: "The registration's accepted identity.",
      },
      {
        name: "evidence",
        go: "Evidence",
        type: { of: "object", shape: "CatchupResolutionEvidence" },
        doc: "The evidence the reader read.",
      },
      {
        name: "want",
        go: "Want",
        type: { of: "object", shape: "CatchupResolutionResult" },
        doc: "The result the resolver gives.",
      },
    ],
  },
} as const satisfies Record<string, CatchupShape>;

export type CatchupShapeName = keyof typeof CATCHUP_SHAPES;

/**
 * The request type of each session verb, then its answer type where catch-up declares one. A
 * context change's answer is bare: a registration's is CatchupRegisterResult, and a follow's, an
 * unfollow's and a retirement's is INFRA-8631's ContextCommitAnswer, with its own codec, as each
 * refusal of theirs is INFRA-8631's ContextRefusal.
 */
export const CATCHUP_VERB_TYPES = {
  tail: ["CatchupTailRequest", "CatchupTailAnswer"],
  catchup: ["CatchupCatchupRequest", "CatchupCatchupAnswer"],
  inherited: ["CatchupInheritedRequest", "CatchupInheritedAnswer"],
  register: ["CatchupRegisterRequest", "CatchupRegisterResult"],
  follow: ["CatchupFollowRequest"],
  unfollow: ["CatchupUnfollowRequest"],
  retire: ["CatchupRetireRequest"],
  deadletter: ["CatchupDeadLetterRequest", "CatchupDeadLetterAnswer"],
  reserve: ["CatchupReserveRequest", "CatchupReserveAnswer"],
  settle: ["CatchupSettleRequest", "CatchupSettleAnswer"],
  read: ["CatchupStoredReadRequest", "CatchupStoredReadAnswer"],
} as const satisfies Record<
  CatchupVerb,
  readonly [CatchupShapeName] | readonly [CatchupShapeName, CatchupShapeName]
>;

/**
 * Every catch-up wire type: each type sent or stored on its own and the resolver's shared test
 * form, each with its committed vector file
 * `packages/envoy/listenerwire/testdata/catchup/<type>.json`. Other shapes are nested inside these.
 */
export const CATCHUP_WIRE_TYPES = [
  ...Object.values(CATCHUP_VERB_TYPES).flat(),
  "CatchupDaemonReadRequest",
  "CatchupDaemonReadAnswer",
  "CatchupReplayRequest",
  "CatchupReplayAnswer",
  "CatchupQueuedRequest",
  "CatchupContextRecord",
  "CatchupRepositoryAuthorityRecord",
  "CatchupPassRecord",
  "CatchupAuthorityIndex",
  "CatchupDeadLetterRecord",
  "CatchupDeadLetterNotice",
  "CatchupBudgetRecord",
  "CatchupContextHead",
  "CatchupContextCreation",
  "CatchupContextSync",
  "CatchupOwnerRetirementRequest",
  "CatchupRecoveryRecord",
  "CatchupBucketRecoveryRecord",
  "CatchupPredecessorProgress",
  "CatchupResolutionVector",
  "CatchupDispatchUnfollowRequest",
  "CatchupDispatchUnfollowAnswer",
  "CatchupDispatchUnfollowResult",
] as const satisfies readonly CatchupShapeName[];
export type CatchupWireTypeName = (typeof CATCHUP_WIRE_TYPES)[number];

// The identities the resolver's vectors name: ENVOY_NOTIFICATIONS before and after one recorded
// restore that kept its sequences through 33, an archive no recorded restore reaches, and the
// context bucket's generation, which is the registration identity's origin.
const NOTIFICATIONS_BEFORE = "notifications-before";
const NOTIFICATIONS_NOW = "notifications-now";
const NOTIFICATIONS_ARCHIVE = "notifications-archive";
const CONTEXT_RECORDS = "context-records-1";
const REGISTRATION_CHANGE = "5f1d0c3a9b8e47d2a6c4e0f1b2d3c4a5";
const FOLLOW_CHANGE = "0a1b2c3d4e5f60718293a4b5c6d7e8f9";

function notificationPair(seq: number, identity: string): CatchupHeadPair {
  return { seq, stream: registrationStream(identity) };
}

const KEPT = notificationPair(30, NOTIFICATIONS_BEFORE);
const DROPPED = notificationPair(35, NOTIFICATIONS_BEFORE);
const ARCHIVED = notificationPair(35, NOTIFICATIONS_ARCHIVE);

/** One case of the resolver: the descriptor's identity revision, null while the head key still
 *  holds the registration's commit; its birth pair and witness, absent until a reader writes
 *  them; whether a follow committed over the registration; and the evidence beside the head. */
interface ResolutionCase {
  readonly revision?: number | null;
  readonly birth?: CatchupHeadPair;
  readonly witness?: CatchupHeadPair;
  readonly witnessRevision?: number;
  readonly followed?: true;
  readonly records?: (head: CatchupContextHead) => CatchupResolutionEvidence["records"];
  readonly evidence?: Partial<Omit<CatchupResolutionEvidence, "records" | "again">>;
  readonly again?: Partial<CatchupResolutionAgain>;
}

function resolutionVector(
  name: string,
  want: CatchupResolutionResult,
  c: ResolutionCase
): CatchupResolutionVector {
  const revision = c.revision === undefined ? 12 : c.revision;
  const identity = { origin: CONTEXT_RECORDS, revision };
  const headRevision = c.followed ? 20 : revision === null ? 12 : 14;
  const witness =
    c.witness === undefined
      ? null
      : { identity: { origin: CONTEXT_RECORDS, revision: c.witnessRevision ?? 12 }, ...c.witness };
  const head: CatchupContextHead = {
    status: "registered",
    status_before: "unknown",
    registration: {
      seq: c.birth?.seq ?? null,
      stream: c.birth?.stream ?? null,
      id: REGISTRATION_CHANGE,
      identity,
      witness,
      accepted: [],
      watermark: { mailbox_stream_id: "mailboxes-1", seq: 1186, at: "2026-12-19T09:30:00.5Z" },
    },
    follows: [],
    change: c.followed
      ? {
          id: FOLLOW_CHANGE,
          identity: { origin: CONTEXT_RECORDS, revision: null },
          kind: "follow",
          topics: [],
        }
      : { id: REGISTRATION_CHANGE, identity, kind: "registration", topics: [] },
    parts: 1,
  };
  return {
    name,
    descriptor: head.registration,
    identity,
    evidence: {
      head,
      head_revision: headRevision,
      generation: CONTEXT_RECORDS,
      landed: true,
      history: {
        identity: NOTIFICATIONS_NOW,
        restores: [
          {
            recovery_id: "restore-1",
            previous_stream_id: NOTIFICATIONS_BEFORE,
            stream_id: NOTIFICATIONS_NOW,
            restored_through: 33,
          },
        ],
      },
      history_read: true,
      records: c.records?.(head) ?? [],
      records_read: true,
      first_seq: 50,
      first_seq_again: 50,
      ...c.evidence,
      again: {
        head_revision: headRevision,
        notifications: NOTIFICATIONS_NOW,
        generation: CONTEXT_RECORDS,
        ...c.again,
      },
    },
    want,
  };
}

const UNAVAILABLE_BEFORE_ROWS: CatchupResolutionResult = { outcome: "unavailable", row: 0 };
const UNKNOWN: CatchupResolutionResult = { outcome: "unknown", row: 5 };
const UNAVAILABLE: CatchupResolutionResult = { outcome: "unavailable", row: 7 };

/**
 * The shared vectors of `ResolveRegistration`, test-written from its rows: each input that gives
 * `unavailable` before the rows and that a valid encoding holds, each of rows 1 to 7, and each of
 * the fifth row's three ways. The resolver reads only the records that the rows it reaches need,
 * so a corrupt or unread record gives `unavailable` only where a scan reaches it; a corrupt record
 * just past the end of each scan pins where that scan ends. In every vector one recorded restore
 * kept ENVOY_NOTIFICATIONS's sequences through 33, so a pair at 30 under the identity before it is
 * included, one at 35 excluded with B = 33, and a pair under the archive's identity unreached. An
 * accepted identity whose origin is missing or no stream identity has no valid encoding: those are
 * refused encodings (CATCHUP_RESOLUTION_REFUSALS), and the resolver's own test builds them
 * directly.
 */
export const CATCHUP_RESOLUTION_VECTORS: readonly CatchupResolutionVector[] = [
  resolutionVector("row 0: a witness for another registration identity", UNAVAILABLE_BEFORE_ROWS, {
    birth: KEPT,
    witness: KEPT,
    witnessRevision: 13,
  }),
  resolutionVector(
    "row 0: an included witness and an included birth pair that differ",
    UNAVAILABLE_BEFORE_ROWS,
    { birth: KEPT, witness: notificationPair(31, NOTIFICATIONS_BEFORE) }
  ),
  resolutionVector(
    "row 0: a null accepted revision under a later change",
    UNAVAILABLE_BEFORE_ROWS,
    { revision: null, followed: true }
  ),
  resolutionVector("row 0: a corrupt record that row 3's scan reads", UNAVAILABLE_BEFORE_ROWS, {
    revision: null,
    records: () => [{ seq: 51, revision: 12, head: null, corrupt: true }],
  }),
  resolutionVector("row 0: the recovery records not read whole", UNAVAILABLE_BEFORE_ROWS, {
    birth: KEPT,
    witness: KEPT,
    evidence: { history_read: false },
  }),
  resolutionVector("row 0: the head subject not read whole under row 3", UNAVAILABLE_BEFORE_ROWS, {
    revision: null,
    evidence: { records_read: false },
  }),
  resolutionVector(
    "row 1: an included witness, every record expired",
    { outcome: "pair", row: 1, pair: KEPT },
    { birth: KEPT, witness: KEPT }
  ),
  resolutionVector(
    "row 1: a confirmed registration reads no record, so a corrupt one decides nothing",
    { outcome: "pair", row: 1, pair: KEPT },
    {
      birth: KEPT,
      witness: KEPT,
      records: () => [{ seq: 51, revision: 14, head: null, corrupt: true }],
    }
  ),
  resolutionVector(
    "row 1: a witness under the current identity over an excluded birth pair",
    { outcome: "pair", row: 1, pair: notificationPair(40, NOTIFICATIONS_NOW) },
    { birth: DROPPED, witness: notificationPair(40, NOTIFICATIONS_NOW) }
  ),
  resolutionVector(
    "row 1: witness kept by rt36 (24e2)",
    { outcome: "pair", row: 1, pair: DROPPED },
    {
      birth: DROPPED,
      witness: DROPPED,
      evidence: {
        history: {
          identity: NOTIFICATIONS_NOW,
          restores: [
            {
              recovery_id: "restore-36",
              previous_stream_id: NOTIFICATIONS_BEFORE,
              stream_id: NOTIFICATIONS_NOW,
              restored_through: 36,
            },
          ],
        },
      },
    }
  ),
  resolutionVector(
    "row 2: an included birth pair with no witness",
    { outcome: "pair", row: 2, pair: KEPT },
    { birth: KEPT }
  ),
  resolutionVector(
    "row 3: the own record the restore kept, under the identity that first stored it",
    { outcome: "pair", row: 3, pair: KEPT },
    {
      revision: null,
      records: (head) => [{ seq: 30, revision: 12, head, corrupt: false }],
      evidence: { first_seq: 30, first_seq_again: 30 },
    }
  ),
  resolutionVector(
    "row 3: the scan ends at the own record, before a corrupt record",
    { outcome: "pair", row: 3, pair: notificationPair(51, NOTIFICATIONS_NOW) },
    {
      revision: null,
      records: (head) => [
        { seq: 51, revision: 12, head, corrupt: false },
        { seq: 52, revision: 13, head: null, corrupt: true },
      ],
    }
  ),
  resolutionVector(
    "row 3: the own record landed again under the current identity",
    { outcome: "pair", row: 3, pair: notificationPair(40, NOTIFICATIONS_NOW) },
    {
      revision: null,
      records: (head) => [{ seq: 40, revision: 12, head, corrupt: false }],
      evidence: { first_seq: 34, first_seq_again: 34 },
    }
  ),
  resolutionVector(
    "row 3: an excluded fallback does not hide a retained own record above B",
    { outcome: "pair", row: 3, pair: notificationPair(40, NOTIFICATIONS_NOW) },
    {
      birth: DROPPED,
      records: (head) => [
        {
          seq: 40,
          revision: 12,
          corrupt: false,
          head: {
            ...head,
            registration: {
              ...head.registration,
              seq: null,
              stream: null,
              identity: { origin: CONTEXT_RECORDS, revision: null },
            },
            change: { ...head.change, identity: { origin: CONTEXT_RECORDS, revision: null } },
          },
        },
      ],
      evidence: { first_seq: 35, first_seq_again: 35 },
    }
  ),
  resolutionVector(
    "row 4: the first record above B after a restore excluded the witness",
    { outcome: "pair", row: 4, pair: notificationPair(40, NOTIFICATIONS_NOW) },
    {
      birth: DROPPED,
      witness: DROPPED,
      records: (head) => [{ seq: 40, revision: 14, head, corrupt: false }],
      evidence: { first_seq: 34, first_seq_again: 34 },
    }
  ),
  resolutionVector(
    "row 4: an unreached witness with an excluded birth pair",
    { outcome: "pair", row: 4, pair: notificationPair(40, NOTIFICATIONS_NOW) },
    {
      birth: DROPPED,
      witness: ARCHIVED,
      records: (head) => [{ seq: 40, revision: 14, head, corrupt: false }],
      evidence: { first_seq: 34, first_seq_again: 34 },
    }
  ),
  resolutionVector(
    "row 4: the scan ends at the first carrying record above B, before a corrupt record",
    { outcome: "pair", row: 4, pair: notificationPair(40, NOTIFICATIONS_NOW) },
    {
      birth: DROPPED,
      witness: DROPPED,
      records: (head) => [
        { seq: 40, revision: 14, head, corrupt: false },
        { seq: 41, revision: 15, head: null, corrupt: true },
      ],
      evidence: { first_seq: 34, first_seq_again: 34 },
    }
  ),
  resolutionVector("row 5 way 1: the first sequence is past B + 1", UNKNOWN, {
    birth: DROPPED,
    witness: DROPPED,
    evidence: { first_seq: 35, first_seq_again: 35 },
  }),
  resolutionVector("row 5 way 1: the first sequence passed B + 1 during the scan", UNKNOWN, {
    birth: DROPPED,
    witness: DROPPED,
    records: (head) => [{ seq: 40, revision: 14, head, corrupt: false }],
    evidence: { first_seq: 34, first_seq_again: 35 },
  }),
  resolutionVector("row 5 way 2: an excluded birth pair, no witness and no own record", UNKNOWN, {
    birth: DROPPED,
    evidence: { first_seq: 34, first_seq_again: 34 },
  }),
  resolutionVector(
    "row 5 way 2: a later record ends row 3's scan, before a corrupt record",
    UNKNOWN,
    {
      birth: DROPPED,
      records: (head) => [
        { seq: 40, revision: 14, head, corrupt: false },
        { seq: 41, revision: 15, head: null, corrupt: true },
      ],
      evidence: { first_seq: 34, first_seq_again: 34 },
    }
  ),
  resolutionVector("row 5 way 2: an unreached birth pair, no witness and no own record", UNKNOWN, {
    birth: ARCHIVED,
  }),
  resolutionVector("row 5 way 3: a witness and a birth pair of an unreached archive", UNKNOWN, {
    birth: ARCHIVED,
    witness: ARCHIVED,
  }),
  resolutionVector(
    "row 6: the expiry fallback, at the first sequence read after the scan",
    { outcome: "pair", row: 6, pair: notificationPair(52, NOTIFICATIONS_NOW) },
    { revision: null, evidence: { first_seq: 50, first_seq_again: 52 } }
  ),
  resolutionVector("row 7: an excluded witness with no record above B yet", UNAVAILABLE, {
    birth: DROPPED,
    witness: DROPPED,
    evidence: { landed: false, first_seq: 34, first_seq_again: 34 },
  }),
  resolutionVector("row 7: the expiry fallback before the head's value landed", UNAVAILABLE, {
    revision: null,
    evidence: { landed: false },
  }),
  resolutionVector("row 7: the head key's revision read again differs", UNAVAILABLE, {
    revision: null,
    again: { head_revision: 13 },
  }),
  resolutionVector("row 7: ENVOY_NOTIFICATIONS's identity read again differs", UNAVAILABLE, {
    birth: DROPPED,
    witness: DROPPED,
    evidence: { first_seq: 35, first_seq_again: 35 },
    again: { notifications: "notifications-later" },
  }),
];

/** The JSON object of a vector's canonical encoding, which a refused encoding changes. */
export type CatchupResolutionJson = Record<string, unknown> & {
  identity: Record<string, unknown>;
  want: Record<string, unknown>;
};

/**
 * The refused encodings of the resolver's form: each changes the JSON of the first of
 * CATCHUP_RESOLUTION_VECTORS' canonical encodings. An accepted identity with an empty, missing or
 * malformed origin is refused by the wire decoder, as a production head is, so it is no shared
 * vector; and a result whose outcome is outside `resolution_outcome`, or whose pair is held by
 * another outcome or missing from a pair, is refused.
 */
export const CATCHUP_RESOLUTION_REFUSALS: readonly {
  readonly name: string;
  readonly change: (vector: CatchupResolutionJson) => void;
}[] = [
  {
    name: "an empty accepted origin",
    change: (vector) => {
      vector.identity.origin = "";
    },
  },
  {
    name: "an accepted origin that is no stream identity",
    change: (vector) => {
      vector.identity.origin = "context records";
    },
  },
  {
    name: "no accepted origin",
    change: (vector) => {
      Reflect.deleteProperty(vector.identity, "origin");
    },
  },
  {
    name: "no accepted identity",
    change: (vector) => {
      Reflect.deleteProperty(vector, "identity");
    },
  },
  {
    name: "an outcome outside resolution_outcome",
    change: (vector) => {
      vector.want = { outcome: "resolved", row: 1, pair: KEPT };
    },
  },
  {
    name: "a pair with outcome unknown",
    change: (vector) => {
      vector.want = { outcome: "unknown", row: 5, pair: KEPT };
    },
  },
  {
    name: "outcome pair with no pair",
    change: (vector) => {
      vector.want = { outcome: "pair", row: 1 };
    },
  },
  {
    name: "a row past 7",
    change: (vector) => {
      vector.want = { outcome: "unavailable", row: 8 };
    },
  },
  {
    name: "a field the vector does not know",
    change: (vector) => {
      vector.later = 1;
    },
  },
];
