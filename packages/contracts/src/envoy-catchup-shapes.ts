import {
  CATCHUP_AUTHORITY_INDEX_KEYS_MAX,
  CATCHUP_AUTHORITY_PROJECTS_MAX,
  CATCHUP_AUTHORITY_REPOSITORIES_MAX,
  CATCHUP_BUDGET_RECORD_MAX_BYTES,
  CATCHUP_CLOSING_RECORD_MAX_BYTES,
  CATCHUP_CONTEXT_CREATION_MAX_BYTES,
  CATCHUP_CONTEXT_HEAD_MAX_BYTES,
  CATCHUP_CONTEXT_SYNC_MAX_BYTES,
  CATCHUP_DEAD_LETTER_NOTICE_MAX_BYTES,
  CATCHUP_DEAD_LETTER_RECORD_MAX_BYTES,
  CATCHUP_DISPATCH_FOLLOWS_ANSWER_MAX_BYTES,
  CATCHUP_DISPATCH_FOLLOWS_FORMS_MAX,
  CATCHUP_DISPATCH_FOLLOWS_TOPICS_MAX,
  CATCHUP_DISPATCH_UNFOLLOW_REFUSAL_ANSWER_MAX_BYTES,
  CATCHUP_DISPATCH_UNFOLLOW_REQUEST_MAX_BYTES,
  CATCHUP_DISPATCH_UNFOLLOW_RESULT_ANSWER_MAX_BYTES,
  CATCHUP_DISPATCH_UNFOLLOW_TOPICS_MAX,
  CATCHUP_LIMITS,
  CATCHUP_OWNER_RETIREMENT_REQUEST_MAX_BYTES,
  CATCHUP_PREDECESSOR_PROGRESS_MAX_BYTES,
  CATCHUP_PREDECESSOR_PROGRESS_PROTOCOL,
  CATCHUP_PREDECESSOR_PROGRESS_UNSENT_MAX,
  CATCHUP_RECOVERY_ID_MAX_BYTES,
  CATCHUP_SERVED_MARKER_MAX_BYTES,
  CATCHUP_SLOT_RECORD_MAX_BYTES,
  CATCHUP_SLOTS_MAX,
  CATCHUP_TAIL_CHALLENGE_MAX_BYTES,
  CATCHUP_TEXTS_DIGESTS_MAX,
  type CatchupVerb,
} from "./envoy-catchup";
import { PREDECESSOR_MAIL_FIELD, PROGRESS_REPORT_FIELD } from "./envoy-native-catchup";
import {
  JSON_SEQUENCE_MAX,
  RESTORED_THROUGH_FIELD,
  STORED_READ_MAX_WAIT_MS,
  STORED_READ_PAGE_MAX_ITEMS,
} from "./envoy-native-frames";

/**
 * Each body and record of the catch-up wire as a field table: the one declaration that
 * `src/envoy-catchup-codec.ts` decodes and encodes by and that `scripts/gen-go-envoy-catchup.ts`
 * writes into Go as the struct types and field tables of
 * `packages/envoy/listenerwire/catchup_generated.go`, which `listenerwire/catchup.go` decodes and
 * encodes by. A body or record is one JSON object whose fields are written in table order.
 *
 * Nine kinds of shape keep the compatibility rules of the native decoders and recovery reader:
 * - `body`, a request, an answer and the objects in them: a decoder ignores a field it does not
 *   know, as `decodeRoleReceiptAnswer` and `decodeCatchupGap` do, so a field a later service adds
 *   is optional and a client already deployed still reads the answer. A field added before any
 *   sender of the body has deployed may be required, which the shape's doc names, since no
 *   deployed client meets it;
 * - `record`, a value stored in a stream or bucket: it carries `protocol`
 *   (CATCHUP_RECORD_PROTOCOL, or the shape's own `protocol`), and a decoder refuses a field it does
 *   not know and any other protocol, as the presence, position and transfer decoders do, so a
 *   record that gains a field takes a new protocol version;
 * - `context_value`, a value of a context's records (a head, a creation record, a sync record and
 *   an owner's retirement request): the record rule, with the version `v`
 *   (CATCHUP_CONTEXT_VALUE_VERSION) first in place of `protocol`. A field added before the first
 *   context value is stored in production stays in version 2, whose readers merge before or with
 *   its writers, so no deployed reader meets it; after that first value, a value that gains a
 *   field takes a new version;
 * - `budget_record`, a sender's budget record, whose own fields are bounded at
 *   CATCHUP_BUDGET_RECORD_MAX_BYTES, which leaves no room for `protocol`: the record rule, with the
 *   version `v` (CATCHUP_BUDGET_RECORD_VERSION) first in place of `protocol`. A field added
 *   before the first budget record is stored in production stays in version 1, whose readers merge
 *   before or with its writers, so no deployed reader meets it; after that first record, a record
 *   that gains a field takes a new version;
 * - `slot_record`, a session's slot record, the value of its slot key `s.<sid>`: the record rule,
 *   with the version `v` (CATCHUP_SLOT_RECORD_VERSION) first in place of `protocol`;
 * - `confirmation_record`, catch-up's confirmation record: the record rule, with its form
 *   (CATCHUP_CONFIRMATION_RECORD_FORM) first in place of `protocol`. A decoder reads the form
 *   before any other check, its byte bound included, and refuses any other form as an unknown form
 *   (`CatchupUnknownFormError`) apart from every other refusal, so that a replica tells a record of
 *   a later form, which may be longer, from one of its own form that does not decode;
 * - `record_part`, an object inside a record, a context value or a slot record: no protocol of its
 *   own, and the refusal of a field it does not know, which it keeps where a body
 *   carries it too (a head's activation member, CatchupHeadTransfer, in a registration's answer).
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
  | { readonly of: "random_id"; readonly allowEmpty?: true }
  /** 64 random bits as 16 lowercase hexadecimal characters: a nonce that tells one writer's
   *  record from another's, short enough to keep a maintenance record within 64 bytes. */
  | { readonly of: "nonce64" }
  /** A SHA-256 digest as 64 lowercase hexadecimal characters (`isDigestHex`). */
  | { readonly of: "digest" }
  /** A session id of the native path (`isNativeSessionId`). */
  | { readonly of: "session" }
  /** A session id Dispatch's removal may name (`isCatchupDispatchSessionId`): non-empty text of at
   *  most ENVOY_NATIVE_SESSION_ID_MAX_BYTES UTF-8 bytes with no control character, which may fail
   *  the native session-id rule. */
  | { readonly of: "dispatch_session" }
  /** A context id (`isContextId`). */
  | { readonly of: "context" }
  /** A stream identity (`isStreamId`); allowEmpty also reads an omitted or null previous
   * identity as empty, matching the existing recovery reader. Encoders write the empty string. */
  | { readonly of: "stream_id"; readonly allowEmpty?: true }
  /** One word of graphic Unicode characters with no whitespace, bounded in UTF-8 bytes. */
  | { readonly of: "recovery_id"; readonly maxBytes: number }
  /** A whole number from min to max, digits alone. */
  | { readonly of: "count"; readonly min: number; readonly max: number }
  /** A whole number from min to max that min may put below 0, digits alone after one minus sign. */
  | { readonly of: "integer"; readonly min: number; readonly max: number }
  | { readonly of: "bool" }
  /** A time in its canonical RFC 3339 text in UTC (`parseCanonicalTime`), not Go's zero time.
   *  natsTimeStamp also requires the native stored-time range (`parseNatsTimeStamp`): 0 through
   *  9,223,372,036,854,775,807 nanoseconds after the Unix epoch, both included. */
  | { readonly of: "time"; readonly natsTimeStamp?: true }
  /** Non-empty well-formed text with no control character, of at most maxBytes UTF-8 bytes when
   *  maxBytes is given; without it the text states no bound of its own. */
  | { readonly of: "text"; readonly maxBytes?: number }
  /** One lowercase ASCII word (a letter, then letters, digits, `_` and `-`) of at most maxBytes. */
  | { readonly of: "word"; readonly maxBytes: number }
  /** One NATS subject segment, a whole token (`isSubjectToken`). */
  | { readonly of: "segment" }
  /** A session's owner, 1 to ENVOY_CONTEXT_OWNER_MAX_BYTES bytes of `[a-z0-9-]`
   *  (`isContextOwner`). */
  | { readonly of: "context_owner" }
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
  | { readonly of: "challenge" }
  /** The native retirement pair (`EnvoyContextRetirementPair`), as
   *  `encodeEnvoyContextRetirementPair` writes it and `decodeEnvoyContextRetirementPair` reads it
   *  from the member's own text. A landed pair is a landed record's position, which also takes the
   *  rule of the commit answer's registration_seq and registration_stream
   *  (`decodeEnvoyContextCommitAnswer`): seq at least 1, and stream 64 lowercase hexadecimal
   *  characters, where the piece's own rule takes seq 0 and any stream identity. */
  | { readonly of: "pair"; readonly landed?: true };

/** A native piece whose fields a shape holds flat among its own: the generated Go struct embeds
 *  the piece's type, a pointer where the piece's fields are nullable, and the TypeScript interface
 *  of the shape is built from the piece's. The table's fields keep their place on the wire and
 *  their rules, which may be narrower than the piece's own. */
export type CatchupFlatPiece = "retirement_pair" | "watermark" | "manifest_topic";

/** One field: its JSON name, its Go name, its type, whether it may be absent or, when nullable,
 *  always present and `null` for none, the native piece that holds it flat, and what it holds. */
export interface CatchupField {
  readonly name: string;
  readonly go: string;
  readonly type: CatchupFieldType;
  readonly optional?: true;
  readonly nullable?: true;
  /** For an optional count whose least value is above 0: Go holds it as a plain number, which
   *  reads 0 where the field is absent and which an encoder leaves out at 0, so 0 is no value. */
  readonly zeroWhenAbsent?: true;
  readonly piece?: CatchupFlatPiece;
  readonly doc: string;
}

export interface CatchupShape {
  readonly kind:
    | "body"
    | "record"
    | "context_value"
    | "budget_record"
    | "slot_record"
    | "confirmation_record"
    | "record_part"
    | "recovery_record"
    | "native";
  /** For a `native` shape alone: the piece of the native catch-up codec
   *  (`envoy-native-catchup.ts`) that the shape is, whole. */
  readonly native?: CatchupNativePiece;
  /** A native form whose fields precede this body's additive fields. */
  readonly base?: "context_challenge";
  /** For a `body` alone: its decoders refuse a field it does not know, as a record's do, in it and
   *  in every object it holds, where the check that reads it requires that refusal (Dispatch's
   *  followers read), so a decoder already deployed refuses a field a later build adds. */
  readonly strict?: true;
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
              type: { of: "object", shape: "CatchupTailChallenge" },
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

/** The authority a context id hashes beside its session, as a registration and a context record
 *  carry it: the token answer's scope, read_only, projects, owner and binding generation. The
 *  hashed text writes an absent owner as `""`. */
const authorityFields: readonly CatchupField[] = [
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
  {
    name: "owner",
    go: "Owner",
    type: { of: "context_owner" },
    optional: true,
    doc: "The session's owner as the token answer names it, which the context id hashes; absent where the session has none, never empty. It is not the fan-out partition owner whose term an owner's retirement names.",
  },
  {
    name: "binding_generation",
    go: "BindingGeneration",
    type: seq(),
    doc: "The session's Cipher binding generation as the token answer names it, which the context id hashes; 0 where the session has no binding, and never absent. It is not the generation of the context's history binding that acknowledges carries.",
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

const activationFields: readonly CatchupField[] = [
  {
    name: "transfer",
    go: "Transfer",
    type: { of: "object", shape: "CatchupHeadTransfer" },
    optional: true,
    doc: "The transfer the registration activated, present exactly with place and accepted, including a no-op answer of that registration.",
  },
  {
    name: "place",
    go: "Place",
    type: seq(),
    optional: true,
    doc: "The transfer's place in the session's transition chain, which the latch its activation wrote holds: beside transfer, never inside it, and present exactly with it.",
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
      sorted: true,
    },
    optional: true,
    doc: "The registration descriptor's accepted digests, never its current follows, each once in ascending order; present exactly with transfer and place.",
  },
];

const tailFields = (tailSeqDoc: string): readonly CatchupField[] => [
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
    doc: tailSeqDoc,
  },
  {
    name: "tail_at",
    go: "TailAt",
    type: { of: "time" },
    doc: "The service's clock, read just before it captured the stream's identity and tail.",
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
    doc: "A restore of KV_envoy_context_records: the four stream-recovery fields plus the new source consumer's epoch, whether the replaced bucket's sync completed and the four optional fields that date a retirement.",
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
      {
        name: "replaced_stream_id",
        go: "ReplacedStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The identity of the stream this restore deleted, absent where that stream did not answer the restore's one read of it.",
      },
      {
        name: "landed_through",
        go: "LandedThrough",
        type: seq(),
        optional: true,
        doc: "The highest revision of the replaced stream that its source's progress proves landed in ENVOY_NOTIFICATIONS, absent where the restore holds no such proof.",
      },
      {
        name: "started_at",
        go: "StartedAt",
        type: { of: "time" },
        optional: true,
        doc: "ENVOY_NOTIFICATIONS's server time, read after the replaced stream's source was removed and before writers resumed.",
      },
      {
        name: "chain_cut",
        go: "ChainCut",
        type: { of: "bool" },
        optional: true,
        doc: "True where the replaced stream did not answer, so records below this one may be missing; false reads as absent.",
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
        doc: "For unavailable, and only for it, where a word names its cause: sender_rate_limited for a charge the sender's empty budget refuses, whose retry_after_ms is the wait until the budget holds one message again.",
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
      {
        name: "registration_set",
        go: "RegistrationSet",
        type: { of: "bool" },
        optional: true,
        doc: "When true, asks for the registration in force's activation and accepted set.",
      },
    ],
  },
  CatchupTailResult: {
    kind: "body",
    doc: "What a tail check answers for a registered context: the identity it captured with the stream's tail and the time before that, the newest item of the mailboxes the context reads, whether a predecessor holds a copy that can reach the context or a retention gap item the context is owed, the restored_through of the restore that made the identity, and the registration it answers for.",
    fields: [
      ...tailFields(
        "The newest item of the mailboxes that the context's next read would read, never above the tail that the service captured, and 0 where they hold none: all the session's mailboxes until the context's position says activated, and its own from then on."
      ),
      {
        name: PREDECESSOR_MAIL_FIELD,
        go: "PredecessorMail",
        type: { of: "object", shape: "CatchupPredecessorMail" },
        doc: "Whether a predecessor in the session's chain holds a copy that can reach the context, or, above the context's progress through it, a copy not for the context before which a retention gap was told, whose gap item the inherited read sends; after either the library sends an inherited read.",
      },
      {
        name: RESTORED_THROUGH_FIELD,
        go: "RestoredThrough",
        type: seq(),
        optional: true,
        doc: "For an identity that a restore of ENVOY_MAILBOXES made, and only then: that restore's restored_through from its recovery record. The service holds it to the native rule against the tail that it captured (decodeRestoredThrough); it stands above tail_seq where the context's mailboxes hold nothing newer.",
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
  CatchupTailChallenge: {
    kind: "body",
    base: "context_challenge",
    maxBytes: CATCHUP_TAIL_CHALLENGE_MAX_BYTES,
    doc: "The native tail challenge with optional flagged transfer metadata, its places and its restored mark; its binding and native fields keep the native challenge codec's rules.",
    fields: [
      {
        name: "registration_set",
        go: "RegistrationSet",
        type: { of: "bool" },
        optional: true,
        doc: "True exactly when the tail request asked for the registration set.",
      },
      {
        name: "session_transfer",
        go: "SessionTransfer",
        type: { of: "random_id" },
        optional: true,
        doc: "The session slot record's activation-latch transfer id, or on a restored answer the activated transfer key's, under the echo.",
      },
      {
        name: "session_place",
        go: "SessionPlace",
        type: seq(),
        optional: true,
        doc: "The place that latch holds, or on a restored answer the place in that key's transition, present exactly with session_transfer.",
      },
      ...activationFields,
      {
        name: "transfer_topics",
        go: "TransferTopics",
        type: {
          of: "list",
          item: { of: "digest" },
          minItems: 0,
          maxItems: CATCHUP_LIMITS.topics,
          unique: true,
          sorted: true,
        },
        optional: true,
        doc: "The matching latched transfer key's committed topic digests when no activating descriptor is answered; never accepted or a promise that texts remain.",
      },
      {
        name: "restored",
        go: "Restored",
        type: { of: "bool" },
        optional: true,
        doc: "True where session_transfer and session_place come from the session's activated transfer key in place of a latch that a restore removed or put back below that key's place.",
      },
    ],
  },
  CatchupTailRegistration: {
    kind: "body",
    doc: "The registration in force that a tail check answers registered with: its change id, its resolved pair, the watermark triple it captured, and the first watermark.",
    fields: [
      { ...changeId, doc: "The change id of the registration in force." },
      {
        name: "seq",
        go: "Seq",
        type: seq(1),
        piece: "retirement_pair",
        doc: "The resolved pair's sequence, not the birth pair's.",
      },
      {
        name: "stream",
        go: "Stream",
        type: { of: "digest" },
        piece: "retirement_pair",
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
      {
        name: "registration_set",
        go: "RegistrationSet",
        type: { of: "bool" },
        optional: true,
        doc: "True exactly when the request asked for the registration set; false is never sent.",
      },
      {
        name: "newest_change",
        go: "NewestChange",
        type: { of: "random_id" },
        optional: true,
        doc: "The newest head change of any kind, present exactly with registration_set:true; the caller fences its next registration with this id.",
      },
      ...activationFields,
      {
        name: "session_transfer",
        go: "SessionTransfer",
        type: { of: "random_id" },
        optional: true,
        doc: "The session slot record's activation-latch transfer id, only with registration_set:true, whether this context activated it or not.",
      },
      {
        name: "session_place",
        go: "SessionPlace",
        type: seq(),
        optional: true,
        doc: "The place that latch holds, present exactly with session_transfer.",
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
          sorted: true,
        },
        optional: true,
        doc: "The current head's follows, each once in ascending order, present exactly when transfer or session_transfer is present.",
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
    doc: "The tail check's predecessor answer (PredecessorMail of the native catch-up codec): true where a predecessor holds a copy that can reach the context, or a copy not for the context, above its progress, before which a retention gap was told, whose gap item the inherited read sends.",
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
    doc: "What a read that sends frames answers after its last frame: the identity it captured with the stream's tail and the time before that, the newest item it found, its last frame's sequence (its start cursor when it sent none), its gap, and whether it ended before its tail, so the library asks again.",
    fields: [
      ...tailFields(
        "The newest item that the read found in the mailboxes that it read, never below the read's start and never above the tail that the service captured."
      ),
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
        doc: "Whether the read ended before its tail, so the library asks again.",
      },
    ],
  },
  CatchupCatchupAnswer: answer("catch-up", { of: "object", shape: "CatchupFramesResult" }),
  CatchupRegisterRequest: {
    kind: "body",
    doc: "A context's registration, envoy.catchup.v1.register.session.<sid>.<ctx>: its change id, the authority the context id hashes and the topics the registration accepts. binding_generation is required, apart from the body rule, since it was added before any sender of the body deployed: no deployed client meets it, and a session with no binding has one text, 0.",
    fields: [
      requestId,
      changeId,
      ...authorityFields,
      {
        name: "expects_change",
        go: "ExpectsChange",
        type: { of: "random_id", allowEmpty: true },
        optional: true,
        doc: "The newest head change read by the caller, or empty when the head holds no change. Where step 2 does not find the registration committed and the context classifies registered, a mismatch refuses registration_moved without a commit.",
      },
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
      ...activationFields,
    ],
  },
  CatchupTextsRequest: {
    kind: "body",
    doc: "A context's topic-text read, envoy.catchup.v1.texts.session.<sid>.<ctx>, restricted to its registration's accepted set, its follows and registrations touched by commits of the last 72 hours.",
    fields: [
      requestId,
      {
        name: "digests",
        go: "Digests",
        type: {
          of: "list",
          item: { of: "digest" },
          minItems: 1,
          maxItems: CATCHUP_TEXTS_DIGESTS_MAX,
          unique: true,
        },
        doc: "The digests to resolve, each once, in the order their texts are wanted.",
      },
    ],
  },
  CatchupTextsResult: {
    kind: "body",
    doc: "A texts read's answer to each requested digest, exactly once: the texts the store still holds and the digests whose texts it no longer holds, each list in request order and absent when it would be empty, so a result holds at least one of them and one text that is gone never refuses the others.",
    fields: [
      {
        name: "texts",
        go: "Texts",
        type: {
          of: "list",
          item: { of: "topic" },
          minItems: 1,
          maxItems: CATCHUP_TEXTS_DIGESTS_MAX,
          unique: true,
        },
        optional: true,
        doc: "The text of each requested digest the store still holds, in request order, each text's digest the requested digest it answers; absent when the store holds none of them.",
      },
      {
        name: "missing",
        go: "Missing",
        type: {
          of: "list",
          item: { of: "digest" },
          minItems: 1,
          maxItems: CATCHUP_TEXTS_DIGESTS_MAX,
          unique: true,
        },
        optional: true,
        doc: "Each requested digest whose text the store no longer holds, in request order; absent when none is gone.",
      },
    ],
  },
  CatchupTextsAnswer: answer("texts", { of: "object", shape: "CatchupTextsResult" }),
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
    doc: "A permanent refusal, envoy.catchup.v1.deadletter.session.<sid>.<ctx>: the refused copy by its mailbox sequence, the stream identity that sequence counts in and its stored time, which the service reads itself, and why.",
    fields: [
      requestId,
      {
        name: "mailbox_stream_id",
        go: "MailboxStreamID",
        type: { of: "stream_id" },
        doc: "The ENVOY_MAILBOXES identity that the refused frame carried. A restore gives its sequences to another stream: an earlier identity in the stream's recovery records answers copy_not_found, and one that they do not hold answers unavailable.",
      },
      {
        name: "mailbox_seq",
        go: "MailboxSeq",
        type: seq(1),
        doc: "The ENVOY_MAILBOXES sequence of the refused copy.",
      },
      {
        name: "stored_at",
        go: "StoredAt",
        type: { of: "time", natsTimeStamp: true },
        doc: "The refused frame's Nats-Time-Stamp, the copy's stored time to the nanosecond. It must be canonical RFC 3339 in UTC, from 1970-01-01T00:00:00Z through 2262-04-11T23:47:16.854775807Z, both included: 0 through the signed 64-bit maximum nanoseconds after the Unix epoch. Any other value is bad_request. A message at the sequence with another stored time is another copy and answers unavailable; a sequence with no message answers copy_not_found once this time is past the age at which a session copy leaves.",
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
  CatchupChargeRequest: {
    kind: "body",
    doc: "A charge of the sender budget, envoy.catchup.v1.charge.session.<sid>.<ctx>, for the session of its subject: the source of the one message it charges.",
    fields: [
      requestId,
      {
        name: "source",
        go: "Source",
        type: { of: "word", maxBytes: CATCHUP_LIMITS.source_bytes },
        doc: "The message's envelope source; only agent is counted.",
      },
    ],
  },
  CatchupChargeResult: {
    kind: "body",
    doc: "What a charge answers: whether it is counted.",
    fields: [
      {
        name: "counted",
        go: "Counted",
        type: { of: "bool" },
        doc: "Whether the charge took one message from the sender's budget: false for an uncounted message or no rate.",
      },
    ],
  },
  CatchupChargeAnswer: answer("charge", { of: "object", shape: "CatchupChargeResult" }),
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
    doc: "The request of Dispatch's removal of a session's follow, envoy.catchup.v1.unfollow.dispatch.<identity> (CatchupDispatchUnfollowSubject), one message and never parts: the session, one to CatchupDispatchUnfollowTopicsMax topics, Dispatch's change id and who asked. It names no context: the service finds the session's contexts from their heads. A session asker's id is sid, a sid that fails the native session-id rule decodes, which the endpoint refuses not_native, and its encoding is at most CatchupDispatchUnfollowRequestMaxBytes.",
    fields: [
      requestId,
      {
        name: "sid",
        go: "SessionID",
        type: { of: "dispatch_session" },
        doc: "The session whose follow is removed: a session id that ValidCatchupDispatchSessionID takes, of the native path or not.",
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
  CatchupDispatchFollowsRequest: {
    kind: "body",
    strict: true,
    doc: "The request of Dispatch's read of a topic's native followers, envoy.catchup.v1.follows.dispatch.<identity>: the forms of one topic as contracts.TopicForms gives them, the first and, where it names two, the first's other form, and, after the first page, the cursor of the page before.",
    fields: [
      requestId,
      {
        name: "forms",
        go: "Forms",
        type: {
          of: "list",
          item: { of: "topic" },
          minItems: 1,
          maxItems: CATCHUP_DISPATCH_FOLLOWS_FORMS_MAX,
          unique: true,
        },
        doc: "The forms of the topic whose followers the read lists, each once, one to CatchupDispatchFollowsFormsMax: the first, and each other a form contracts.TopicForms gives the first.",
      },
      {
        name: "cursor",
        go: "Cursor",
        type: { of: "session" },
        optional: true,
        doc: "The cursor of the page before, the last sid it listed; absent for the first page.",
      },
    ],
  },
  CatchupDispatchFollowsPage: {
    kind: "body",
    strict: true,
    doc: "One page of Dispatch's followers read: each following session once, in sid order, as many as fit its answer's maximum and at least one where it names a cursor, and, until the last page, the cursor that names its last sid.",
    fields: [
      {
        name: "followers",
        go: "Followers",
        type: {
          of: "list",
          item: { of: "object", shape: "CatchupDispatchFollower" },
          minItems: 0,
          unique: true,
          sorted: true,
          by: "sid",
        },
        doc: "The following sessions of the page, each once, in ascending order of sid.",
      },
      {
        name: "cursor",
        go: "Cursor",
        type: { of: "session" },
        optional: true,
        doc: "The last sid of the page, which the next page's request names; absent on the last page.",
      },
    ],
  },
  CatchupDispatchFollower: {
    kind: "body",
    strict: true,
    doc: "One session that follows the topic: its sid, whether it is removable, the topics through which it follows and the count of the rest.",
    fields: [
      {
        name: "sid",
        go: "SessionID",
        type: { of: "session" },
        doc: "The following session, a session id of the native path.",
      },
      {
        name: "removable",
        go: "Removable",
        type: { of: "bool" },
        doc: "Whether one of its contexts follows <form>.> of one of the topic's forms; false where it follows only through broader topics, which a removal of the topic leaves in place.",
      },
      {
        name: "topics",
        go: "Topics",
        type: {
          of: "list",
          item: { of: "topic" },
          minItems: 1,
          maxItems: CATCHUP_DISPATCH_FOLLOWS_TOPICS_MAX,
          unique: true,
        },
        doc: "The topics through which it follows, the topic's own forms first and then the broader ones in byte order, one to CatchupDispatchFollowsTopicsMax.",
      },
      {
        name: "more",
        go: "More",
        type: seq(),
        doc: "How many more topics it follows the topic through than topics lists, above 0 only when topics holds CatchupDispatchFollowsTopicsMax.",
      },
    ],
  },
  CatchupDispatchFollowsAnswer: {
    ...answer("Dispatch followers read", {
      of: "object",
      shape: "CatchupDispatchFollowsPage",
    }),
    maxBytes: CATCHUP_DISPATCH_FOLLOWS_ANSWER_MAX_BYTES,
    strict: true,
    doc: "The answer to Dispatch's followers read: the request id of the attempt it answers, then one page of followers or one refusal. Its encoding is at most CatchupDispatchFollowsAnswerMaxBytes.",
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
    protocol: 2,
    doc: "A context record on notifications.envoy.context.<sid>.<ctx>: the context's whole accepted current state, so the record in force is the context's state. It keeps no follow history and no eligibility interval. Protocol 2 added owner and binding_generation.",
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
      ...authorityFields,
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
    doc: "The head of a context, the value of its key h.<sid>.<ctx> in envoy_context_records, which only conditional writes change and which the bucket's source stores byte for byte on notifications.envoy.context.<sid>.<ctx> of ENVOY_NOTIFICATIONS, with the Nats-Stream-Source header that names its revision and the bucket's identity: the registration status after and just before its record, the registration in force, the digest of each topic the context follows, the newest change and the number of authority parts, with the members of an owner's retirement, a collection record and a loss mark, and the head key revision that its write expected. A confirmation, a collection record and a loss mark repeat the head in force and take no new effect. Its encoding is at most CatchupContextHeadMaxBytes.",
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
      {
        name: "expected_revision",
        go: "ExpectedRevision",
        type: seq(1),
        optional: true,
        zeroWhenAbsent: true,
        doc: "The head key revision that the write's expectation named, which a scan compares with the revision of the head before it: a registration's commit names the creation record's revision or that of the head it replaces, and every other head write the revision it read and writes conditional on. A head with none reads as 0, which names no revision, except in the loss mark that a restore writes over a key the restored bucket does not hold, whose write expects 0.",
      },
    ],
  },
  CatchupHeadRegistration: {
    kind: "record_part",
    doc: "The registration in force that a head names: its commit's position in ENVOY_NOTIFICATIONS, its change id, its identity, its witness, the digest of each topic of its accepted set, its watermark triple and the transfer it activated with that transfer's place.",
    fields: [
      {
        name: "seq",
        go: "Seq",
        type: seq(1),
        nullable: true,
        piece: "retirement_pair",
        doc: "The registration's registration_seq: the sequence at which its commit's sourced record landed in ENVOY_NOTIFICATIONS, its cut. Null in the commit, which its confirmation follows with the position, and null together with stream.",
      },
      {
        name: "stream",
        go: "Stream",
        type: { of: "digest" },
        nullable: true,
        piece: "retirement_pair",
        doc: "The registration's registration_stream: the SHA-256 of the ENVOY_NOTIFICATIONS identity under which that record landed. Null together with seq, which Go holds as a nil pair.",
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
      {
        name: "place",
        go: "Place",
        type: seq(),
        optional: true,
        doc: "The transfer's place in the session's transition chain, the place of the latch the same batch wrote; present exactly with transfer.",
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
        piece: "watermark",
        doc: "The mailbox stream's last sequence, captured before the registration's record.",
      },
      {
        name: "at",
        go: "At",
        type: { of: "time" },
        piece: "watermark",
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
        piece: "retirement_pair",
        doc: "The SHA-256 of the ENVOY_NOTIFICATIONS identity that first stored seq.",
      },
      {
        name: "seq",
        go: "Seq",
        type: seq(1),
        piece: "retirement_pair",
        doc: "The sequence of the registration's own record in ENVOY_NOTIFICATIONS.",
      },
    ],
  },
  CatchupHeadTouch: {
    kind: "record_part",
    doc: "One topic a change touched.",
    fields: [
      {
        name: "t",
        go: "Digest",
        type: { of: "digest" },
        piece: "manifest_topic",
        doc: "The topic's digest.",
      },
      {
        name: "f",
        go: "Follows",
        type: { of: "bool" },
        piece: "manifest_topic",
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
  CatchupServedMarker: {
    kind: "record_part",
    maxBytes: CATCHUP_SERVED_MARKER_MAX_BYTES,
    doc: "Catch-up's marker, the value of the key served of envoy_context_records (CatchupServedKey), which each replica stores, expecting the key empty, once its start check passes and before it answers any request, and Dispatch reads (CatchupServedDirectGetSubject). It is a JSON object of its one field, with no protocol, and a decoder refuses any other field. Its encoding is at most CatchupServedMarkerMaxBytes.",
    fields: [
      {
        name: "served_at",
        go: "ServedAt",
        type: { of: "time" },
        doc: "The store's time, in canonical RFC 3339 UTC.",
      },
    ],
  },
  CatchupVisibilityConfirmation: {
    kind: "confirmation_record",
    maxBytes: CATCHUP_CLOSING_RECORD_MAX_BYTES,
    doc: "Catch-up's confirmation record, on notifications.envoy.control.catchup.visibility of ENVOY_CONTROL (CatchupVisibilitySubject), which a replica stores on its pinned connection only after it read the copy of the pass record it confirms, on ENVOY_CONTROL's pass subject (ControlPassSubject), under the identity of ENVOY_CONTROL it names, and then waited the L and the margin M it names on its own monotonic clock: no frame or stored-read answer that catch-up decided under an older copy of that identity is handed to NATS after the record exists. Dispatch's switch reads only confirmed. Form 3 keeps form 2's fields, and form 2 named a pass record of ENVOY_NOTIFICATIONS, so a reader of either form cannot take one for the other. Its encoding is at most CatchupClosingRecordMaxBytes.",
    fields: [
      {
        name: "stream_id",
        go: "StreamID",
        type: { of: "stream_id" },
        doc: "The identity of ENVOY_CONTROL under which the writer read the copy it confirms.",
      },
      {
        name: "confirmed",
        go: "Confirmed",
        type: seq(1),
        doc: "The sequence in ENVOY_CONTROL of the copy of the pass record it confirms.",
      },
      {
        name: "confirmed_at",
        go: "ConfirmedAt",
        type: { of: "time" },
        doc: "That copy's stored time, by ENVOY_CONTROL's leader's clock, for people to read: nothing decides on it.",
      },
      {
        name: "sending_life_ms",
        go: "SendingLifeMs",
        type: { of: "count", min: 1, max: JSON_SEQUENCE_MAX },
        doc: "The L its writer used, in milliseconds.",
      },
      {
        name: "margin_ms",
        go: "MarginMs",
        type: { of: "count", min: 0, max: JSON_SEQUENCE_MAX },
        doc: "The margin M its writer used, in milliseconds.",
      },
      {
        name: "wait_began",
        go: "WaitBegan",
        type: { of: "time" },
        doc: "When the writer's wait of L and M began, by the writer's clock.",
      },
      {
        name: "wait_ended",
        go: "WaitEnded",
        type: { of: "time" },
        doc: "When that wait ended, by the writer's clock.",
      },
    ],
  },
  CatchupWitness: {
    kind: "record_part",
    maxBytes: CATCHUP_CLOSING_RECORD_MAX_BYTES,
    doc: "Catch-up's witness of a new sending connection, on notifications.envoy.control.catchup.witness of ENVOY_CONTROL (CatchupWitnessSubject), which a replica stores on its pinned connection, expecting the last sequence of ENVOY_CONTROL's pass subject (ControlPassSubject) it read, before that connection sends. It is a JSON object of its fields, with no protocol, and a decoder refuses any other field. Its encoding is at most CatchupClosingRecordMaxBytes.",
    fields: [
      {
        name: "stream_id",
        go: "StreamID",
        type: { of: "stream_id" },
        doc: "The identity of ENVOY_CONTROL the replica read before the witness.",
      },
      {
        name: "pass_seq",
        go: "PassSeq",
        type: seq(),
        doc: "The last sequence of ENVOY_CONTROL's pass subject the witness expects, 0 where that subject holds no record.",
      },
      {
        name: "connection",
        go: "Connection",
        type: { of: "random_id" },
        doc: "The new sending connection's id, 128 random bits.",
      },
      {
        name: "attempt",
        go: "Attempt",
        type: seq(1),
        doc: "The attempt's number for that connection, from 1.",
      },
    ],
  },
  CatchupContextHold: {
    kind: "record_part",
    maxBytes: 64,
    doc: "The collector's conditional, TTL-bound hold of one context.",
    fields: [
      { name: "r", go: "Replica", type: { of: "nonce64" }, doc: "The replica's 64-bit nonce." },
      {
        name: "a",
        go: "Attempt",
        type: { of: "nonce64" },
        doc: "The held attempt's 64-bit nonce.",
      },
    ],
  },
  CatchupContextByteBudget: {
    kind: "record_part",
    maxBytes: 64,
    doc: "The byte budget shared by every writer of one context.",
    fields: [
      {
        name: "b",
        go: "Balance",
        type: { of: "integer", min: -264448, max: 20157440 },
        doc: "The available bytes after this write.",
      },
      { name: "t", go: "AtMs", type: seq(), doc: "The last refill's Unix milliseconds." },
      { name: "n", go: "Nonce", type: { of: "nonce64" }, doc: "The last write's 64-bit nonce." },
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
    maxBytes: CATCHUP_DEAD_LETTER_RECORD_MAX_BYTES,
    doc: "A dead letter on notifications.envoy.deadletter.<sid>.<ctx>: the refused copy's identity, its recipient, why, and where its sender is told, with no copy of its payload. Its encoding is at most CatchupDeadLetterRecordMaxBytes.",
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
        doc: "The sender's notice lane the notice goes to, notifications.envoy.notice.<project>.<sid>; with notice_nonce, absent for a copy that names no sender.",
      },
      {
        name: "notice_nonce",
        go: "NoticeNonce",
        type: { of: "random_id" },
        optional: true,
        doc: "The nonce of the notice's Nats-Msg-Id, notice.catchup.<nonce>, and its event_id, stored before its first publish and read from here for every later one; with notice_subject.",
      },
    ],
  },
  CatchupDeadLetterNotice: {
    kind: "record",
    maxBytes: CATCHUP_DEAD_LETTER_NOTICE_MAX_BYTES,
    doc: "The payload of a dead letter's notice to its sender: an envelope from source CatchupDeadLetterNoticeSource on the sender's notice lane, under CatchupDeadLetterDedupeKey, naming the refused message, its recipient and why, with no copy of its payload. Its encoding is at most CatchupDeadLetterNoticeMaxBytes.",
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
  CatchupBudgetRecord: {
    kind: "budget_record",
    maxBytes: CATCHUP_BUDGET_RECORD_MAX_BYTES,
    doc: "One sender's budget, the key <sid> of envoy_sender_budget: its balance and when it was last refilled, and nothing else. Restart reads it and never refills. Its encoding is at most CatchupBudgetRecordMaxBytes.",
    fields: [
      {
        name: "b",
        go: "Balance",
        type: seq(),
        doc: "The messages the budget holds: at most its burst, and at most JSON_SEQUENCE_MAX.",
      },
      {
        name: "t",
        go: "RefilledMicros",
        type: seq(),
        doc: "The time up to which the balance is refilled, in microseconds since 1970 UTC on the balance's own clock.",
      },
    ],
  },
  CatchupSlot: {
    kind: "record_part",
    doc: "One context of the session that may hold a slot, with the change id of the registration whose commit wrote this entry: one that took the slot and one that replaced the registration of a context already listed alike.",
    fields: [
      { name: "ctx", go: "Context", type: { of: "context" }, doc: "The context." },
      {
        name: "change",
        go: "Change",
        type: { of: "random_id" },
        doc: "The change id of the registration whose commit wrote this entry.",
      },
    ],
  },
  CatchupSlotLatch: {
    kind: "record_part",
    doc: "The session's activation latch: the newest transfer the session activated, by its transfer id and the Cipher transition's place (TransitionIdentity.Place). Only a later activation replaces it.",
    fields: [
      { name: "transfer", go: "Transfer", type: { of: "random_id" }, doc: "The transfer id." },
      {
        name: "place",
        go: "Place",
        type: seq(),
        doc: "The transfer's transition place: a transfer at or below it is ordinary for the session's registrations, and one above it a later move.",
      },
    ],
  },
  CatchupSlotRecord: {
    kind: "slot_record",
    maxBytes: CATCHUP_SLOT_RECORD_MAX_BYTES,
    doc: "A session's slot record, the value of its slot key s.<sid> of envoy_context_records, which admission's count of the session's contexts rests on: each context of the session that may hold a slot, and, apart from those entries, the session's activation latch. Every registration's commit and every activation writes it in one atomic batch with the head. Its encoding is at most CatchupSlotRecordMaxBytes.",
    fields: [
      {
        name: "slots",
        go: "Slots",
        type: {
          of: "list",
          item: { of: "object", shape: "CatchupSlot" },
          minItems: 0,
          maxItems: CATCHUP_SLOTS_MAX,
          unique: true,
          by: "ctx",
        },
        doc: "The entries, each context once, at most CatchupSlotsMax.",
      },
      {
        name: "latch",
        go: "Latch",
        type: { of: "object", shape: "CatchupSlotLatch" },
        optional: true,
        doc: "The session's activation latch, absent until the session first activates a transfer.",
      },
    ],
  },
  CatchupUnsentRange: {
    kind: "record_part",
    doc: "One range of a predecessor progress's unsent sequences: first through last, both in it.",
    fields: [
      { name: "first", go: "First", type: seq(1), doc: "The range's first sequence." },
      {
        name: "last",
        go: "Last",
        type: seq(1),
        doc: "The range's last sequence, at or above first.",
      },
    ],
  },
  CatchupPredecessorProgress: {
    kind: "record",
    protocol: CATCHUP_PREDECESSOR_PROGRESS_PROTOCOL,
    maxBytes: CATCHUP_PREDECESSOR_PROGRESS_MAX_BYTES,
    doc: "N's progress through predecessor P, the value of p.<pred> in envoy_session_positions, which the catch-up service alone writes, only by an update on the key's revision or a create. Under another mailbox_stream_id, or with no key, both sequences read as 0 and unsent as empty. Its encoding is at most CatchupPredecessorProgressMaxBytes. Protocol 2 added unsent.",
    fields: [
      {
        name: "mailbox_stream_id",
        go: "MailboxStreamID",
        type: { of: "stream_id" },
        doc: "The identity of ENVOY_MAILBOXES that every sequence counts in.",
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
        doc: "The sequence of the last frame of P's mailboxes that the service sent N, a copy or a gap item in a copy's place, raised once the read that sends it has sent its frames, so no progress report it stores or refusal it accepts names a copy above it.",
      },
      {
        name: "unsent",
        go: "Unsent",
        type: {
          of: "list",
          item: { of: "object", shape: "CatchupUnsentRange" },
          minItems: 0,
          maxItems: CATCHUP_PREDECESSOR_PROGRESS_UNSENT_MAX,
        },
        doc: "The sequences above progress and at or below sent_through whose copy of P's the service did not send N in a frame: a copy passed over at selection, one withheld at its send, and one in whose place a gap item went. A sequence that holds no copy of P's N can inherit may sit in a range too. To make room, a read may merge stored neighbouring ranges across copies an earlier read sent N, but never across a copy that the current page sends. A refusal of a copy covered by such a merge answers copy_not_found. At most CatchupPredecessorProgressUnsentMax ranges in ascending order, the first above progress, the last at or below sent_through, and a sequence or more between each and the next, so one set of sequences has one encoding; always written, empty for none.",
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
    doc: "The evidence ResolveRegistration takes: the head key, the selected history, the retained records of the head subject, the stream's first sequence and the stored time of the record there, the source's first current record, the service's clock and S, and the reads again.",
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
        name: "first_record_time",
        go: "FirstRecordTime",
        type: { of: "time" },
        nullable: true,
        doc: "The server-stored time of the record that a message get of first_seq at ENVOY_NOTIFICATIONS's leader found, null for none, which Go holds as nil.",
      },
      {
        name: "clock",
        go: "Clock",
        type: { of: "time" },
        doc: "The service's clock, read after the head subject's scan ends.",
      },
      {
        name: "skew_ms",
        go: "SkewMs",
        type: seq(),
        doc: "S, the bound on the skew between the service's clock and each NATS server's, in milliseconds.",
      },
      {
        name: "source_first_revision",
        go: "SourceFirstRevision",
        type: seq(),
        doc: "The source revision of the first record of a current epoch of the bucket's source in ENVOY_NOTIFICATIONS at or after first_seq, on a head subject or the sync subject; 0 for none.",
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
        type: { of: "count", min: 0, max: 6 },
        doc: "The resolver's row that decided: 0 for an input that gives unavailable before the rows, else 1 to 6.",
      },
      {
        name: "pair",
        go: "Pair",
        type: { of: "pair", landed: true },
        optional: true,
        doc: "For outcome pair, and only for it: the registration's resolved pair, the position of a landed record as the commit answer names it.",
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
 * unfollow's and a retirement's is native's EnvoyContextCommitAnswer, with its own codec, as each
 * refusal of theirs is native's EnvoyContextRefusal.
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
  charge: ["CatchupChargeRequest", "CatchupChargeAnswer"],
  read: ["CatchupStoredReadRequest", "CatchupStoredReadAnswer"],
  texts: ["CatchupTextsRequest", "CatchupTextsAnswer"],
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
  "CatchupServedMarker",
  "CatchupDispatchFollowsRequest",
  "CatchupDispatchFollowsAnswer",
  "CatchupVisibilityConfirmation",
  "CatchupWitness",
  "CatchupSlotRecord",
  "CatchupContextHold",
  "CatchupContextByteBudget",
] as const satisfies readonly CatchupShapeName[];
export type CatchupWireTypeName = (typeof CATCHUP_WIRE_TYPES)[number];
