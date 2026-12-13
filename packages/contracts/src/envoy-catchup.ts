import { utf8Bytes } from "./dispatch-text-rules";
import { JSON_SEQUENCE_MAX, STREAM_ID_MAX_BYTES } from "./envoy-native-frames";
import {
  ENVOY_CATCHUP_PREFIX,
  isContextId,
  isNativeSessionId,
  isSubjectToken,
} from "./envoy-native-subjects";
import { isDigestHex, isWellFormedText, textBytes } from "./envoy-native-text";
import { sha256Hex } from "./sha256";
import { SUBJECT_MAX_BYTES } from "./subject";

/**
 * The words, closed lists, bounds, subjects and export list of Envoy's catch-up service: the one
 * source every party of the catch-up wire reads. `src/envoy-catchup-shapes.ts` declares each body
 * and record as a field table, `src/envoy-catchup-codec.ts` decodes and encodes them, and
 * `scripts/gen-go-envoy-catchup.ts` writes all of it into Go as
 * `packages/envoy/listenerwire/catchup_generated.go`. The committed vectors under
 * `packages/envoy/listenerwire/testdata/catchup/` hold both languages to the same bytes.
 *
 * A session reaches the service on `envoy.catchup.v1.<verb>.session.<sid>.<ctx>`
 * (`sessionServiceSubject`), through the one service export the session account imports
 * (`CATCHUP_SESSION_EXPORTS`). A Legion daemon reads on `envoy.catchup.v1.read.daemon.<token>`
 * (`daemonReadSubject`) and the operator replays on `envoy.catchup.v1.replay.operator.<identity>`
 * (`catchupReplaySubject`); the export covers neither.
 */

/** The verbs of `envoy.catchup.v1.<verb>.session.<sid>.<ctx>`, each a session operation. */
export const CATCHUP_VERBS = [
  "tail",
  "catchup",
  "register",
  "follow",
  "unfollow",
  "retire",
  "deadletter",
  "reserve",
  "settle",
  "read",
] as const;
export type CatchupVerb = (typeof CATCHUP_VERBS)[number];

/**
 * Why the service refuses a request, each cause once:
 * - `unavailable`: the service cannot answer now (a full queue, a context that already has a
 *   request queued, a duplicate or unconfirmed store, a request queued longer than its bound, a
 *   history read that failed or could not be verified, a reservation the sender's empty budget
 *   refuses); it carries `retry_after_ms`, and `reason` where CATCHUP_REFUSAL_REASONS names its
 *   cause.
 * - `transfer_pending`: a registration of a moved session whose transfer key does not admit it yet,
 *   or of a session whose verified current profile is `legacy`; it carries `retry_after_ms`.
 * - `retired`: the context's record in force is a retirement; it carries `retirement_seq`.
 * - `unknown`: the context's subject holds no record.
 * - `too_many_topics`: an operation that would leave the context more than CATCHUP_TOPICS_MAX
 *   topics.
 * - `too_many_contexts`: a registration past the session's context cap.
 * - `scope_mismatch`: a registration whose scope, read_only and projects do not hash to the
 *   request subject's context.
 * - `private_subject`: a topic that is another session's private subject, or a wildcard that
 *   reaches one; it may name the topic in `subject`.
 * - `restricted_lane`: a topic or a stored read of the CI lane, of `notifications.envoy.>` or of
 *   the daemon's agent-input family; it may name the topic in `subject`.
 * - `subject_not_visible`: a stored read of a subject the caller's scope does not see, a
 *   repository with no authority in force among them, refused without saying whether a message
 *   exists.
 * - `other_project`: a daemon read of a role mailbox of another project.
 * - `copy_not_found`: a dead letter whose mailbox sequence holds no data copy of the session.
 * - `bad_request`: a body that does not decode as the endpoint's request type, an unlisted read
 *   kind among them.
 *
 * No request names another context than its subject's, so a cross-context registration or
 * retirement cannot be written and has no code.
 */
export const CATCHUP_REFUSAL_CODES = [
  "unavailable",
  "transfer_pending",
  "retired",
  "unknown",
  "too_many_topics",
  "too_many_contexts",
  "scope_mismatch",
  "private_subject",
  "restricted_lane",
  "subject_not_visible",
  "other_project",
  "copy_not_found",
  "bad_request",
] as const;
export type CatchupRefusalCode = (typeof CATCHUP_REFUSAL_CODES)[number];

/** The refusals that carry `retry_after_ms`, the interval after which the same request is sent
 *  again. */
export const CATCHUP_RETRY_REFUSALS = [
  "unavailable",
  "transfer_pending",
] as const satisfies readonly CatchupRefusalCode[];

/**
 * Why an `unavailable` refusal is answered, where its cause has a word of its own: the refusal's
 * `reason`, which only `unavailable` carries.
 * - `sender_rate_limited`: a reservation the sender's empty budget refuses. Its `retry_after_ms` is
 *   the wait until the budget holds one message again, and the service records nothing for the
 *   publication, so a send again after the wait is decided again.
 */
export const CATCHUP_REFUSAL_REASONS = ["sender_rate_limited"] as const;
export type CatchupRefusalReason = (typeof CATCHUP_REFUSAL_REASONS)[number];

/** The refusals that may name the refused topic in `subject`. */
export const CATCHUP_TOPIC_REFUSALS = [
  "private_subject",
  "restricted_lane",
] as const satisfies readonly CatchupRefusalCode[];

/**
 * The kind of a context record: the catch-up service's `registration`, `follow`, `unfollow` and
 * `retirement`, and fan-out's `owner_retirement`, which names its owner's term and the record it
 * read and takes effect only when that record comes just before it.
 */
export const CATCHUP_CONTEXT_RECORD_KINDS = [
  "registration",
  "follow",
  "unfollow",
  "retirement",
  "owner_retirement",
] as const;
export type CatchupContextRecordKind = (typeof CATCHUP_CONTEXT_RECORD_KINDS)[number];

/** The caller kinds of the operation-scoped stored read, `envoy.catchup.v1.read.<kind>.<caller>`:
 *  `session` alone, until another kind's identity and scope source is agreed. A Legion daemon's
 *  trusted read is the exception, under CATCHUP_DAEMON_READ_KIND. */
export const CATCHUP_STORED_READ_KINDS = ["session"] as const;
export type CatchupStoredReadKind = (typeof CATCHUP_STORED_READ_KINDS)[number];

/** The caller kind of a Legion daemon's trusted read, `envoy.catchup.v1.read.daemon.<token>`. */
export const CATCHUP_DAEMON_READ_KIND = "daemon" as const;
/** The verb and caller kind of the operator's replay,
 *  `envoy.catchup.v1.replay.operator.<identity>`. */
export const CATCHUP_REPLAY_VERB = "replay" as const;
export const CATCHUP_OPERATOR_KIND = "operator" as const;

/**
 * What a settle reports of the publish its reservation covered:
 * - `stored`: the stream stored the message; the charge stays.
 * - `uncertain`: the publish may have stored it (no acknowledgement, or a duplicate answer to the
 *   sender's own resend); the charge stays.
 * - `refused`: a refusal before or at the server; the charge is given back.
 * - `not_captured`: no stream subject captures the subject; the charge is given back.
 * - `duplicate`: a duplicate answer that does not answer the sender's own resend; the charge is
 *   given back.
 */
export const CATCHUP_SETTLE_OUTCOMES = [
  "stored",
  "uncertain",
  "refused",
  "not_captured",
  "duplicate",
] as const;
export type CatchupSettleOutcome = (typeof CATCHUP_SETTLE_OUTCOMES)[number];

/** How a project's read of one authority pass ended. */
export const CATCHUP_PASS_OUTCOMES = ["succeeded", "failed"] as const;
export type CatchupPassOutcome = (typeof CATCHUP_PASS_OUTCOMES)[number];

/**
 * A context's registration status, which a head of `envoy_context_records` holds as `status`, the
 * status after its record, and `status_before`, the status just before it: `registered` after a
 * registration, a follow or an unfollow, `retired` after a retirement, and `unknown`, the status of
 * a context with no head, only as the status before a registration. A retirement that takes effect
 * restores, through its status before, the registration it ended.
 */
export const CATCHUP_CONTEXT_STATUSES = ["registered", "retired", "unknown"] as const;
export type CatchupContextStatus = (typeof CATCHUP_CONTEXT_STATUSES)[number];

/** The kind of a context's change, the newest of which its head holds: each change is a
 *  registration, a follow, an unfollow or a retirement, a partition owner's included. */
export const CATCHUP_CONTEXT_CHANGE_KINDS = [
  "registration",
  "follow",
  "unfollow",
  "retirement",
] as const;
export type CatchupContextChangeKind = (typeof CATCHUP_CONTEXT_CHANGE_KINDS)[number];

/**
 * The `lost` member of a head, a loss mark, which a restore of `envoy_context_records` writes into
 * each head it does not prove unchanged: `kept` when the mark is the replaced bucket's head, which
 * keeps the state in force just before the restore, and `stale` when it is the restored head, since
 * nothing records the state the replaced bucket held. A head that carries one answers `unknown`.
 */
export const CATCHUP_CONTEXT_LOSS_MARKS = ["kept", "stale"] as const;
export type CatchupContextLossMark = (typeof CATCHUP_CONTEXT_LOSS_MARKS)[number];

/** The stream metadata key of one restore: this prefix and the new stream identity.
 * A snapshot keeps earlier keys, so the restored stream holds its chain beside its current id. */
export const CATCHUP_RECOVERY_METADATA_PREFIX = "envoy_recovery.";

/** A recovery id is one word of graphic Unicode characters with no Unicode whitespace,
 * bounded in UTF-8 bytes, as fan-out's existing recovery reader requires. */
export const CATCHUP_RECOVERY_ID_MAX_BYTES = 256;

/** The largest canonical four-field recovery record: JSON punctuation and names, a recovery id
 * whose every byte is a quote or backslash (two encoded bytes), two native stream identities,
 * and the native JSON integer maximum. Unknown fields and whitespace remain compatible on
 * decode, so this bounds the encoder's declared fields, not input JSON's total bytes. */
export const CATCHUP_RECOVERY_RECORD_MAX_BYTES =
  '{"recovery_id":"","previous_stream_id":"","stream_id":"","restored_through":}'.length +
  2 * CATCHUP_RECOVERY_ID_MAX_BYTES +
  2 * STREAM_ID_MAX_BYTES +
  String(JSON_SEQUENCE_MAX).length;

/** The bucket adds a positive decimal epoch and sync_completed; false is the longer boolean.
 * Epochs use native JSON integers, matching envoy_context_heads_<epoch>'s decimal suffix. */
export const CATCHUP_BUCKET_RECOVERY_RECORD_MAX_BYTES =
  CATCHUP_RECOVERY_RECORD_MAX_BYTES +
  ',"epoch":'.length +
  String(JSON_SEQUENCE_MAX).length +
  ',"sync_completed":false'.length;

/** The protocol version every versioned catch-up record carries; a decoder refuses any other. */
export const CATCHUP_RECORD_PROTOCOL = 1;

/** The version `v` every value of a context's records carries first: a head, a creation record, a
 *  sync record and an owner's retirement request. A decoder refuses any other. */
export const CATCHUP_CONTEXT_VALUE_VERSION = 1;

/** The largest predecessor progress, the value of `p.<pred>`: its protocol, a native stream
 *  identity and two sequences at the native JSON integer maximum. */
export const CATCHUP_PREDECESSOR_PROGRESS_MAX_BYTES =
  `{"protocol":${CATCHUP_RECORD_PROTOCOL},"mailbox_stream_id":"","progress":,"sent_through":}`
    .length +
  STREAM_ID_MAX_BYTES +
  2 * String(JSON_SEQUENCE_MAX).length;

/**
 * The encoded maxima of the values of a context's records, each the encoding with every field
 * present at its longest, digests of 64 lowercase hexadecimal characters, ids of 32, sequences,
 * revisions and counts of 20 decimal digits and times in RFC 3339 with nanoseconds. A decoder
 * refuses a longer encoding; the codecs write numbers of at most JSON_SEQUENCE_MAX, 16 digits, so
 * the largest legal value encodes below each but the sync record, whose fields are all fixed.
 * `TestTheLargestCatchupContextValuesEncodeWithinTheirStatedBytes` in
 * packages/envoy/listenerwire/catchup_live_test.go builds each largest one.
 *
 * - A head: 256 accepted digests, 256 followed digests and 512 touched topics, `status` and
 *   `status_before` of `registered`, a change kind of `registration` and a loss mark of `stale`.
 * - A creation record: 21 bytes, `{"v":1,"create":true}`, and 61 as the collection record of an
 *   abandoned creation, with `collect`.
 * - A sync record: `{"v":1,"nonce":…}` with a 32-character nonce.
 * - An owner's retirement request: a session id of 3,931 bytes, each written as JSON's longest
 *   escape of 6 bytes, which the session ids of the native path, at most
 *   ENVOY_NATIVE_SESSION_ID_MAX_BYTES of an alphabet JSON writes as it is, never reach.
 */
export const CATCHUP_CONTEXT_HEAD_MAX_BYTES = 82589;
export const CATCHUP_CONTEXT_CREATION_MAX_BYTES = 61;
export const CATCHUP_CONTEXT_SYNC_MAX_BYTES = 50;
export const CATCHUP_OWNER_RETIREMENT_REQUEST_MAX_BYTES = 23735;

/**
 * The bytes of one authority part, the value of `<ckey>.authority.<n>` and of a staged part,
 * `<ckey>.staged.<change>.<n>`: part n holds bytes n × 262,144 up to (n + 1) × 262,144 of the UTF-8
 * JSON text a context id hashes, so every part but the last holds exactly this many.
 */
export const CATCHUP_AUTHORITY_PART_MAX_BYTES = 262144;

/** The `retry_after_ms` the endpoint answers `unavailable` with: one second. */
export const CATCHUP_UNAVAILABLE_RETRY_AFTER_MS = 1000;

/**
 * What CATCHUP_LIMITS.topics, CATCHUP_LIMITS.topic_bytes and CATCHUP_REQUEST_MAX_BYTES wait on,
 * which `scripts/gen-go-envoy-catchup.ts` writes beside each in Go.
 */
export const CATCHUP_TOPIC_BOUND_PENDING =
  "PENDING: a person's decision on a byte bound for a context's topics (dispatch://INFRA-8632/comment/3a4973de-a2ae-48bb-af32-1dd162f80cfa) may change it; no final request or record maximum is stated.";

/**
 * The bound of each catch-up field. A text field holds no control character, so its JSON is at
 * most twice its bytes and two quotes. The token answer's scope and projects state no bound of
 * their own.
 */
export const CATCHUP_LIMITS = {
  /** The topics one context follows: the parent design's topic limit. PENDING: a person's decision
   *  on a byte bound for a context's topics (dispatch://INFRA-8632/comment/3a4973de-a2ae-48bb-af32-1dd162f80cfa)
   *  may change it; no final request or record maximum is stated. */
  topics: 256,
  /** One topic, in UTF-8 bytes: SUBJECT_MAX_BYTES, the longest subject the bus publishes on.
   *  PENDING on the same decision as `topics`. */
  topic_bytes: SUBJECT_MAX_BYTES,
  /** A dead letter's reason, one lowercase word such as `agent_input_refused`, in bytes. */
  reason_bytes: 64,
  /** A dead letter's detail, text a person reads, in UTF-8 bytes. */
  detail_bytes: 1024,
  /** A reservation's message source, one lowercase word such as `agent`, in bytes. */
  source_bytes: 32,
} as const;

/**
 * The largest effective burst of the sender budget, in messages at once. An unset burst is the rate
 * per minute, so a rate above 2,000 a minute with no burst set is past it too. Catch-up, the role
 * service and the listener refuse such a setting at start, naming `ENVOY_SENDER_MESSAGES_PER_MINUTE`
 * and `ENVOY_SENDER_MESSAGE_BURST`, and clamp no value. A budget record's balance is at most it.
 */
export const CATCHUP_SENDER_BURST_MAX = 2000;

/** The version `v` the budget record carries first; a decoder refuses any other. */
export const CATCHUP_BUDGET_RECORD_VERSION = 1;

/**
 * The most entries a budget record holds. A record holds one entry for each reservation that holds
 * a charge taken within the last refill time T = max(1, ⌈B/r⌉) seconds, for a burst B and a rate
 * of r messages a second: at most B open ones, since the balance never falls below 0, and at most
 * B + ⌈r·T⌉ charged ones, the charges used up in one refill time. So at most 2B + ⌈r·T⌉, which is
 * less than 3B + ⌈r⌉: 7,000 at the largest burst, CATCHUP_SENDER_BURST_MAX, and the rate's
 * largest, 60,000 a minute.
 */
export const CATCHUP_BUDGET_ENTRIES_MAX = 7000;

/**
 * The bytes the sender budget's sizes are stated in: one entry encodes in at most
 * CATCHUP_BUDGET_ENTRY_MAX_BYTES and a separating comma, and the record's own fields, its entry
 * list empty, in at most CATCHUP_BUDGET_RECORD_FIELDS_MAX_BYTES. So the largest record is
 * CATCHUP_BUDGET_RECORD_MAX_BYTES, 7,000 entries in 966,050 bytes, inside NATS's 1 MiB max
 * payload, and a decoder refuses a longer encoding. The encodings these codecs write are shorter:
 * an entry of a 64-character digest, a 32-character instance and a time of 16 digits is 132
 * bytes, and the record's own fields are 44.
 * `TestTheLargestBudgetRecordEncodesWithinItsStatedBytes` in
 * packages/envoy/listenerwire/catchup_live_test.go builds the largest record.
 */
export const CATCHUP_BUDGET_ENTRY_MAX_BYTES = 137;
export const CATCHUP_BUDGET_RECORD_FIELDS_MAX_BYTES = 50;
export const CATCHUP_BUDGET_RECORD_MAX_BYTES =
  CATCHUP_BUDGET_ENTRIES_MAX * (CATCHUP_BUDGET_ENTRY_MAX_BYTES + 1) +
  CATCHUP_BUDGET_RECORD_FIELDS_MAX_BYTES;

/** The domain tag of `catchupBudgetKeyDigest`. */
export const CATCHUP_BUDGET_KEY_DIGEST_TAG = "envoy-budget-key-v1" as const;

/**
 * PENDING, not a final maximum: a person's decision on a byte bound for a context's topics
 * (dispatch://INFRA-8632/comment/3a4973de-a2ae-48bb-af32-1dd162f80cfa) is open, and no final
 * request or record maximum is stated. This is the encoding of a registration whose topics are at
 * their pending bounds, CATCHUP_LIMITS.topics topics of CATCHUP_LIMITS.topic_bytes each, every byte
 * one JSON writes as two, with its request id and change id and its token answer's fields (scope,
 * read_only, projects) at the size its committed vector uses, since no bound of their own is
 * stated. Measured by `TestTheLargestCatchupRequestEncodesWithinItsStatedBytes` in
 * packages/envoy/listenerwire/catchup_live_test.go, which fails when the encoding grows. It is
 * past NATS's 1 MiB max payload.
 */
export const CATCHUP_REQUEST_MAX_BYTES = 2061764;

/**
 * The largest encoded queued request, the record of ENVOY_CATCHUP_REQUESTS, measured by the same
 * test: a merged-view catch-up request of a session id at ENVOY_NATIVE_SESSION_ID_MAX_BYTES, whose
 * alphabet JSON writes as it is, a reply subject of SUBJECT_MAX_BYTES, every byte of it one JSON
 * writes as two, and a receipt time with nine fractional digits.
 */
export const CATCHUP_QUEUED_REQUEST_MAX_BYTES = 10320;

/** The response threshold of the session export: the program's setting R, never a fixed number. */
export const CATCHUP_RESPONSE_THRESHOLD_SETTING = "ENVOY_CATCHUP_RESPONSE_THRESHOLD" as const;
/** R's default: 30 minutes. */
export const CATCHUP_RESPONSE_THRESHOLD_DEFAULT_MS = 30 * 60 * 1000;

/** The subject of the one service export the session account imports: every session verb. */
export const CATCHUP_SESSION_EXPORT_SUBJECT = `${ENVOY_CATCHUP_PREFIX}*.${CATCHUP_STORED_READ_KINDS[0]}.>`;

/** One service export of the store account: its subject and the setting that gives its response
 *  threshold. */
export interface CatchupExport {
  readonly subject: string;
  readonly response_threshold_setting: string;
}

/**
 * The service exports the session account imports from the store account, each as a same-name
 * wildcard import: the session verbs alone, never the daemon's read or the operator's replay.
 * The test rig and the export rendering read this one list.
 */
export const CATCHUP_SESSION_EXPORTS: readonly CatchupExport[] = [
  {
    subject: CATCHUP_SESSION_EXPORT_SUBJECT,
    response_threshold_setting: CATCHUP_RESPONSE_THRESHOLD_SETTING,
  },
];

/** The header each replay frame carries beside the frame headers: its value is the operator
 *  identity the replay subject names. */
export const CATCHUP_REPLAY_HEADER = "Envoy-Replay" as const;

/** The source of a dead letter's notice to its sender, and the prefix of its envelope's dedupe
 *  key. */
export const CATCHUP_DEAD_LETTER_NOTICE_SOURCE = "envoy" as const;
export const CATCHUP_DEAD_LETTER_DEDUPE_PREFIX = "envoy.dead-letter." as const;

function refuse(what: string, value: unknown): never {
  throw new Error(`${what}: ${JSON.stringify(value)}`);
}

/** The operator's replay, under its identity: one subject token. */
export function catchupReplaySubject(identity: string): string {
  if (!isSubjectToken(identity)) refuse("not an operator identity of one subject token", identity);
  const subject = `${ENVOY_CATCHUP_PREFIX}${CATCHUP_REPLAY_VERB}.${CATCHUP_OPERATOR_KIND}.${identity}`;
  if (utf8Bytes(subject) > SUBJECT_MAX_BYTES) refuse("a replay subject past the longest", identity);
  return subject;
}

/** The dedupe key of a dead letter's notice to its sender, `envoy.dead-letter.<sid>.<ctx>.<the
 *  publication digest>`: one notice for each refused publication of each context, however many
 *  times its intake runs. */
export function catchupDeadLetterDedupeKey(sid: string, ctx: string, digest: string): string {
  if (!isNativeSessionId(sid)) refuse("not a session id of the native path", sid);
  if (!isContextId(ctx)) refuse("not a context id", ctx);
  if (!isDigestHex(digest)) refuse("not a publication digest", digest);
  return `${CATCHUP_DEAD_LETTER_DEDUPE_PREFIX}${sid}.${ctx}.${digest}`;
}

/**
 * The digest a budget record's entry holds for its reservation key, the sending session `sid` and
 * the logical publication's id, so a long publication id cannot make the record larger: SHA-256,
 * in lowercase hexadecimal, over CATCHUP_BUDGET_KEY_DIGEST_TAG, `sid` and `publicationId`, each as
 * its UTF-8 byte length (an unsigned 64-bit big-endian integer) followed by its UTF-8 bytes, as
 * the native digests are written (`envoy-native-digest.ts`). It refuses a session id that is not
 * one of the native path and an empty publication id.
 */
export function catchupBudgetKeyDigest(sid: string, publicationId: string): string {
  if (!isNativeSessionId(sid)) refuse("not a session id of the native path", sid);
  if (publicationId === "" || !isWellFormedText(publicationId)) {
    refuse("not a publication id", publicationId);
  }
  const parts = [CATCHUP_BUDGET_KEY_DIGEST_TAG, sid, publicationId].flatMap((text) => {
    const bytes = textBytes(text);
    const length = new Uint8Array(8);
    new DataView(length.buffer).setBigUint64(0, BigInt(bytes.length));
    return [length, bytes];
  });
  const all = new Uint8Array(parts.reduce((sum, part) => sum + part.length, 0));
  let at = 0;
  for (const part of parts) {
    all.set(part, at);
    at += part.length;
  }
  return sha256Hex(all);
}
