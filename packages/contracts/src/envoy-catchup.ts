import { hasControlCharacter } from "./dispatch-href";
import { utf8Bytes } from "./dispatch-text-rules";
import {
  ENVOY_CONTEXT_CHALLENGE_MAX_BYTES,
  ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES,
} from "./envoy-native-context-records";
import { textDigest } from "./envoy-native-digest";
import { isStreamId, JSON_SEQUENCE_MAX, STREAM_ID_MAX_BYTES } from "./envoy-native-frames";
import {
  ENVOY_CATCHUP_PREFIX,
  ENVOY_CONTEXT_RECORDS_BUCKET,
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  ENVOY_SESSION_LIVE_PREFIX,
  ENVOY_SESSION_MAILBOX_PREFIX,
  isContextId,
  isNativeSessionId,
  isSubjectToken,
} from "./envoy-native-subjects";
import {
  DIGEST_HEX_LENGTH,
  isDigestHex,
  isRandomId,
  isWellFormedText,
  RANDOM_ID_HEX_LENGTH,
} from "./envoy-native-text";
import { SUBJECT_MAX_BYTES } from "./subject";

/**
 * The words, closed lists, bounds, subjects and export lists of Envoy's catch-up service: the one
 * source every party of the catch-up wire reads. `src/envoy-catchup-shapes.ts` declares each body
 * and record as a field table, `src/envoy-catchup-codec.ts` decodes and encodes them, and
 * `scripts/gen-go-envoy-catchup.ts` writes all of it into Go as
 * `packages/envoy/listenerwire/catchup_generated.go`. The committed vectors under
 * `packages/envoy/listenerwire/testdata/catchup/` hold both languages to the same bytes.
 *
 * A session reaches the service on `envoy.catchup.v1.<verb>.session.<sid>.<ctx>`
 * (`sessionServiceSubject`), through the one service export the session account imports
 * (`CATCHUP_SESSION_EXPORTS`), and takes its frames on the live subjects through the one stream
 * export it imports (`CATCHUP_SESSION_STREAM_EXPORTS`). A Legion daemon reads on
 * `envoy.catchup.v1.read.daemon.<token>` (`daemonReadSubject`), the operator replays on
 * `envoy.catchup.v1.replay.operator.<identity>` (`catchupReplaySubject`), and Dispatch removes a
 * session's follow on `envoy.catchup.v1.unfollow.dispatch.<identity>`
 * (`catchupDispatchUnfollowSubject`) and reads a topic's native followers on
 * `envoy.catchup.v1.follows.dispatch.<identity>` (`catchupDispatchFollowsSubject`); the service
 * export covers none of them.
 */

/** The verbs of `envoy.catchup.v1.<verb>.session.<sid>.<ctx>`, each a session operation. */
export const CATCHUP_VERBS = [
  "tail",
  "catchup",
  "inherited",
  "register",
  "follow",
  "unfollow",
  "retire",
  "deadletter",
  "reserve",
  "settle",
  "read",
  "texts",
] as const;
export type CatchupVerb = (typeof CATCHUP_VERBS)[number];

/**
 * Why the service refuses a request, each cause once:
 * - `unavailable`: the service cannot answer now (a full queue, a context that already has a
 *   request queued, a duplicate or unconfirmed store, a request queued longer than its bound, a
 *   history read that failed or could not be verified, a read of the session's chain of
 *   predecessors that failed or that no reader serves, a reservation the sender's empty budget
 *   refuses, a texts read of a context that has one in flight on the replica or has spent its
 *   rate bucket there); it carries `retry_after_ms`, and `reason` where CATCHUP_REFUSAL_REASONS
 *   names its cause.
 * - `transfer_pending`: a sender reservation whose verified current profile is `legacy`; it carries
 *   `retry_after_ms`.
 * - `retired`: the context's record in force is a retirement; it carries `retirement_seq`.
 * - `unknown`: the context's subject holds no record.
 * - `restricted_lane`: a stored read of the CI lane, of `notifications.envoy.>` or of the daemon's
 *   agent-input family; it may name the subject in `subject`.
 * - `subject_not_visible`: a stored read of a subject the caller's scope does not see, a
 *   repository with no authority in force among them, refused without saying whether a message
 *   exists.
 * - `other_project`: a daemon read of a role mailbox of another project.
 * - `copy_not_found`: a dead letter whose mailbox sequence holds no data copy of the session and
 *   no predecessor copy the context could inherit. An inheritable copy above the recorded sent
 *   bound answers `unavailable` until the bound is stored or a later read sends the copy again.
 * - `bad_request`: a body that does not decode as the endpoint's request type, an unlisted read
 *   kind among them, and an inherited read that goes on from a session not in the chain.
 * - `not_native`: Dispatch's removal of a session whose `sid` fails the native session-id rule
 *   (`isNativeSessionId`), refused before any read; no other endpoint answers it.
 *
 * No request names another context than its subject's, so a cross-context registration or
 * retirement cannot be written and has no code.
 */
export const CATCHUP_REFUSAL_CODES = [
  "unavailable",
  "transfer_pending",
  "retired",
  "unknown",
  "restricted_lane",
  "subject_not_visible",
  "other_project",
  "copy_not_found",
  "bad_request",
  "not_native",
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

/** Who asks Dispatch to remove a session's follow: a person, or the session itself, whose request's
 *  credential proves it. */
export const CATCHUP_DISPATCH_ASKER_KINDS = ["person", "session"] as const;
export type CatchupDispatchAskerKind = (typeof CATCHUP_DISPATCH_ASKER_KINDS)[number];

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
 * The bounds of a repository authority record and of the authority index, which fan-out's owner of
 * partition 0 stores in ENVOY_NOTIFICATIONS. A subject writes a dot in a name as `_`, so the
 * repositories of one key differ only where one name writes `.` and another `_`: a record lists at
 * most 16 repositories, every spelling of a name with four such places. Its repositories name at
 * most 256 projects in all, ten times the 25 projects Dispatch listed on 2026-12-20. The index
 * lists at most 400 keys, the count fan-out's authority writer is bounded at. The largest legal
 * record, a predecessor_seq of 16 digits and 16 repositories with owner and name at their longest
 * and 256 projects of ten characters among them, encodes in 6,194 bytes, and the largest legal
 * index, 400 keys of 140 bytes with sequences of 16 digits, in 69,623: each below
 * ENVOY_NOTIFICATIONS' floor of 87,791 bytes (`NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES`), which the
 * tests of both codecs assert. A pass's fixed framing, predecessor_seq, authority_index_seq and
 * covered_seq at JSON_SEQUENCE_MAX, both identities at STREAM_ID_MAX_BYTES and covered_at with
 * nine fraction digits, is 359 bytes. Its longest project line is 206 bytes: a ten-character key, a
 * failed outcome, last_succeeded_seq, visibility_revision and fanout_applied_revision at
 * JSON_SEQUENCE_MAX, private visibility and refused_added at CATCHUP_AUTHORITY_INDEX_KEYS_MAX. A
 * pass with N lines therefore encodes in at most 359 + 206N + max(N - 1, 0) bytes, and a pass lists
 * at most CATCHUP_AUTHORITY_PROJECTS_MAX projects, the bound of an authority record's projects, so
 * the largest legal pass, 256 such lines, encodes in 53,350 bytes, below the same floor.
 */
export const CATCHUP_AUTHORITY_REPOSITORIES_MAX = 16;
export const CATCHUP_AUTHORITY_PROJECTS_MAX = 256;
export const CATCHUP_AUTHORITY_INDEX_KEYS_MAX = 400;

/** A GitHub repository's owner as Dispatch answers it, in lower case: a letter or digit, then up to
 *  38 letters, digits, `-` and `_` (`github-repository-names.ts`). It holds no dot, so the token a
 *  subject writes for it is the owner itself. */
export const CATCHUP_REPOSITORY_OWNER_PATTERN = /^[a-z0-9][a-z0-9_-]{0,38}$/;

/** A GitHub repository's name as Dispatch answers it, in lower case: 1 to 100 letters, digits, `.`,
 *  `-` and `_`. A name is also neither `.` nor `..`, which the pattern does not refuse. */
export const CATCHUP_REPOSITORY_NAME_PATTERN = /^[a-z0-9._-]{1,100}$/;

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

/**
 * What `ResolveRegistration` gives for a registration: a `pair`, the registration's position;
 * `unknown`, which a complete and consistent read proves no position can ever decide; or
 * `unavailable`, where a read failed, was partial or inconsistent, or waits for a record that may
 * still land.
 */
export const CATCHUP_RESOLUTION_OUTCOMES = ["pair", "unknown", "unavailable"] as const;
export type CatchupResolutionOutcome = (typeof CATCHUP_RESOLUTION_OUTCOMES)[number];

/** The first token of a generation key, `g.<generation>` of `envoy_context_records`, which holds an
 *  empty body once for each logical generation of the bucket. */
export const CATCHUP_GENERATION_KEY_TOKEN = "g" as const;

/** The key of catch-up's marker (CatchupServedMarker) in `envoy_context_records`, which each replica
 *  stores, expecting it empty, before it serves. */
export const CATCHUP_SERVED_KEY = "served" as const;

/** The longest encoding of catch-up's marker on the key `served` of `envoy_context_records`
 *  (CatchupServedMarker): its one field, served_at, at a canonical RFC 3339 UTC time with nine
 *  fraction digits. */
export const CATCHUP_SERVED_MARKER_MAX_BYTES =
  '{"served_at":""}'.length + "2999-12-31T23:59:59.999999999Z".length;

/**
 * The index keys of a topic text in `envoy_context_records`, each 131 bytes and 157 as a subject:
 * its follower index key, `f.<topic>.<ckey>` (`catchupFollowerIndexKey`), and, for a topic that
 * holds a `*`, its pattern index key, `w.<ckey>.<topic>` (`catchupPatternIndexKey`), `<topic>` the
 * topic's digest (`envoyTopicDigest`) and `<ckey>` its context's (`envoyContextCkey`). These are
 * their first tokens; every other key of the bucket's first token is `h`, `g`, `s`, `r`, `served` or
 * a ckey of 64 characters.
 */
export const CATCHUP_FOLLOWER_INDEX_KEY_TOKEN = "f" as const;
export const CATCHUP_PATTERN_INDEX_KEY_TOKEN = "w" as const;

/**
 * An index key's value: a follower value is the `sid`, this separator and the `ctx`, and a pattern
 * value the `sid`, the separator, the `ctx`, the separator and the topic's text. No session id,
 * context id or topic holds the byte 0x0A. Each value encodes in at most its maximum: a follower
 * value in ENVOY_NATIVE_SESSION_ID_MAX_BYTES, 1,905, one byte and a context id's 64, 1,970 bytes,
 * and a pattern value in 1,970, one byte and CATCHUP_LIMITS.topic_bytes, 4,032, 6,003 bytes.
 * `TestTheLargestIndexValuesEncodeAtTheirStatedBytes` in
 * packages/envoy/listenerwire/catchup_live_test.go builds the largest of each.
 */
export const CATCHUP_INDEX_VALUE_SEPARATOR = "\n" as const;
export const CATCHUP_FOLLOWER_INDEX_MAX_BYTES = 1970;
export const CATCHUP_PATTERN_INDEX_MAX_BYTES = 6003;

/** The most bytes catch-up's confirmation record (CatchupVisibilityConfirmation) and its witness
 *  (CatchupWitness) each encode in, past which each decoder refuses: ENVOY_NOTIFICATIONS' bytes
 *  are stated for each at this size, and the longest legal value of each is shorter. */
export const CATCHUP_CLOSING_RECORD_MAX_BYTES = 512;

/** The version `v` a session's slot record (CatchupSlotRecord) carries first; a decoder refuses any
 *  other. */
export const CATCHUP_SLOT_RECORD_VERSION = 1;

/**
 * The bounds of a session's slot record, the value of its slot key `s.<sid>`
 * (`envoyContextSlotKey`). It holds at most CATCHUP_SLOTS_MAX entries, the largest context cap
 * catch-up takes, since its largest legal case is asserted at that cap. Each entry, a context id and
 * a change id, encodes in at most CATCHUP_SLOT_ENTRY_MAX_BYTES, and the latch, a transfer id and a
 * transition place, in at most CATCHUP_SLOT_LATCH_MAX_BYTES. So the largest record is
 * CATCHUP_SLOT_RECORD_MAX_BYTES, past which a decoder refuses: the opening `{"v":1,"slots":[`, the
 * entries with the commas between them, the closing `]`, `,"latch":`, the latch and the closing
 * `}`, 10,426 bytes. The encodings these codecs write are shorter: an entry of a 64-character
 * context id and a 32-character change id is 118 bytes, and a latch of a 32-character transfer id
 * and a place of 16 digits 72. `TestTheSlotRecordsLargestCaseIsAtMost10426Bytes` in
 * packages/envoy/listenerwire/catchup_live_test.go builds the largest record.
 */
export const CATCHUP_SLOTS_MAX = 64;
export const CATCHUP_SLOT_ENTRY_MAX_BYTES = 160;
export const CATCHUP_SLOT_LATCH_MAX_BYTES = 96;
export const CATCHUP_SLOT_RECORD_MAX_BYTES =
  `{"v":${CATCHUP_SLOT_RECORD_VERSION},"slots":[`.length +
  CATCHUP_SLOTS_MAX * CATCHUP_SLOT_ENTRY_MAX_BYTES +
  (CATCHUP_SLOTS_MAX - 1) +
  "]".length +
  ',"latch":'.length +
  CATCHUP_SLOT_LATCH_MAX_BYTES +
  "}".length;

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
export const CATCHUP_CONTEXT_VALUE_VERSION = 2;

/** The form catch-up's confirmation record carries first. A decoder reads it before any other
 *  check and refuses any other as an unknown form (`CatchupUnknownFormError`). */
export const CATCHUP_CONFIRMATION_RECORD_FORM = 3;

/** The protocol the predecessor progress, the value of `p.<pred>`, carries: protocol 2 added
 *  `unsent`. A decoder refuses any other. */
export const CATCHUP_PREDECESSOR_PROGRESS_PROTOCOL = 2;

/** The most ranges of unsent sequences a predecessor progress holds. */
export const CATCHUP_PREDECESSOR_PROGRESS_UNSENT_MAX = 8;

/** The largest predecessor progress, the value of `p.<pred>`: its protocol, a native stream
 *  identity, two sequences and CATCHUP_PREDECESSOR_PROGRESS_UNSENT_MAX ranges of two sequences
 *  each, every sequence at 16 digits, as the native JSON integer maximum is. The record rule lets
 *  all 18 sequences take 16 digits at once: progress below the first range, a sequence or more
 *  between each range and the next, and the last at or below sent_through. */
export const CATCHUP_PREDECESSOR_PROGRESS_MAX_BYTES =
  `{"protocol":${CATCHUP_PREDECESSOR_PROGRESS_PROTOCOL},"mailbox_stream_id":"","progress":,"sent_through":,"unsent":[]}`
    .length +
  STREAM_ID_MAX_BYTES +
  2 * String(JSON_SEQUENCE_MAX).length +
  CATCHUP_PREDECESSOR_PROGRESS_UNSENT_MAX *
    ('{"first":,"last":}'.length + 2 * String(JSON_SEQUENCE_MAX).length) +
  (CATCHUP_PREDECESSOR_PROGRESS_UNSENT_MAX - 1);

/**
 * The encoded maxima of the values of a context's records, each an upper bound summing fields at
 * their individual maximum (64-character digests, 32-character ids, STREAM_ID_MAX_BYTES stream
 * identities, 20-digit numbers and RFC 3339 nanosecond times), as each item below counts them. A
 * decoder refuses a longer encoding; the codecs write numbers up to JSON_SEQUENCE_MAX (16 digits),
 * so the largest legal value encodes below each bound except the sync record, whose fields are
 * fixed.
 *
 * - A head (83,183), the bound ENVOY_NOTIFICATIONS' source limit is sized on
 *   (NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES): 256 accepted digests, 256 followed digests, 512
 *   touched topics, `status` and `status_before` of `registered`, `lost` of `stale`, both
 *   identities with a revision, `witness`, `watermark.mailbox_stream_id`, `transfer` with its
 *   `place`, `retirement`, `collect`, and `change.kind` of `registration` counted independently,
 *   `expected_revision` aside. The largest legal head pairs `retirement` with `change.kind` of
 *   `retirement` (-2 bytes), holds its 12 other numeric fields at 16 digits (-48 bytes) and
 *   `expected_revision` at JSON_SEQUENCE_MAX (+37 bytes), and encodes to 83,170 bytes.
 * - A creation record (61): 21 bytes for `{"v":2,"create":true}`, and up to 61 with `collect`.
 * - A sync record (50): `{"v":2,"nonce":…}` with a 32-character nonce.
 * - An owner's retirement request (23,735): bounded for a 3,931-byte session id at 6 bytes per
 *   JSON escape, which native session ids (at most ENVOY_NATIVE_SESSION_ID_MAX_BYTES, unescaped)
 *   never reach.
 */
export const CATCHUP_CONTEXT_HEAD_MAX_BYTES = 83183;
export const CATCHUP_CONTEXT_CREATION_MAX_BYTES = 61;
export const CATCHUP_CONTEXT_SYNC_MAX_BYTES = 50;
export const CATCHUP_OWNER_RETIREMENT_REQUEST_MAX_BYTES = 23735;

/**
 * The most bytes the tail result's `registration` member adds to it, its key included. A
 * 32-character change id, a 64-character digest, a STREAM_ID_MAX_BYTES identity, two RFC 3339
 * nanosecond times and three 20-digit numbers add 415 bytes. At JSON_SEQUENCE_MAX (16 digits) the
 * real encoder adds 403 bytes: 12 bytes of numeric slack and 2 bytes below this bound.
 */
export const CATCHUP_TAIL_REGISTRATION_MAX_BYTES = 417;

/**
 * The requested registration set adds its echo (24 bytes), newest change id (51), a transfer
 * (104 with a 20-digit start), its place (29 at 20 digits), accepted digests (17,165), the session
 * latch's id (54) and place (37 at 20 digits), and follows (17,164) to the ordinary member's bound.
 * The largest legal encoding adds 35,019 bytes.
 */
export const CATCHUP_TAIL_REGISTRATION_SET_MAX_BYTES =
  CATCHUP_TAIL_REGISTRATION_MAX_BYTES + 24 + 51 + 104 + 29 + 17165 + 54 + 37 + 17164;

/**
 * A flagged challenge has two forms, each of which adds its echo (24 bytes), the session latch's id
 * (54) and place (37 at 20 digits) and the restored mark (16) to the native bound. An activating
 * retired head's also adds the transfer (104 with a 20-digit start), its place (29 at 20 digits)
 * and accepted digests (17,165), 18,061 bytes in all, which is this bound. A latched transfer's adds
 * transfer_topics (17,172) in place of those three, 17,935 bytes in all. Their largest legal
 * encodings are 18,041 and 17,923 bytes.
 */
export const CATCHUP_TAIL_CHALLENGE_MAX_BYTES =
  ENVOY_CONTEXT_CHALLENGE_MAX_BYTES + 24 + 54 + 37 + 104 + 29 + 17165 + 16;

/** A texts read resolves at most 64 topics, keeping even JSON-escaped maximum-length texts below
 * one NATS message. */
export const CATCHUP_TEXTS_DIGESTS_MAX = 64;

/**
 * The bytes of one authority part, the value of `<ckey>.authority.<n>` and of a staged part,
 * `<ckey>.staged.<change>.<n>`: part n holds bytes n × 262,144 up to (n + 1) × 262,144 of the UTF-8
 * JSON text a context id hashes, so every part but the last holds exactly this many.
 */
export const CATCHUP_AUTHORITY_PART_MAX_BYTES = 262144;

/** The `retry_after_ms` the endpoint answers `unavailable` with: one second. */
export const CATCHUP_UNAVAILABLE_RETRY_AFTER_MS = 1000;

/**
 * The bound of each catch-up field. A text field holds no control character, so its JSON is at
 * most twice its bytes and two quotes. The token answer's scope and projects state no bound of
 * their own.
 */
export const CATCHUP_LIMITS = {
  /** The topics one context follows: the parent design's topic limit. */
  topics: 256,
  /** One topic, in UTF-8 bytes: SUBJECT_MAX_BYTES, the longest subject the bus publishes on. */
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

/** The domain tag of `catchupDispatchUnfollowChangeId`. */
export const CATCHUP_DISPATCH_UNFOLLOW_CHANGE_TAG = "envoy.catchup.dispatch-unfollow.v1" as const;

/** The caller kind of Dispatch's requests, which serves `unfollow` and `follows` alone: its removal
 *  of a session's follow, `envoy.catchup.v1.unfollow.dispatch.<identity>`
 *  (`catchupDispatchUnfollowSubject`), and its read of a topic's native followers,
 *  `envoy.catchup.v1.follows.dispatch.<identity>` (`catchupDispatchFollowsSubject`), whose verb
 *  is CATCHUP_DISPATCH_FOLLOWS_VERB and no session verb. */
export const CATCHUP_DISPATCH_KIND = "dispatch" as const;
export const CATCHUP_DISPATCH_FOLLOWS_VERB = "follows" as const;

/** The start of Dispatch's reply family under the reply root: Dispatch's inbox prefix is this and
 *  its identity (`catchupDispatchReplyPrefix`), and the service acts on a request of Dispatch's only
 *  when its reply subject starts with that prefix and a `.`. */
export const CATCHUP_DISPATCH_INBOX_PREFIX = "_INBOX_envoy.dispatch." as const;

/** The reply family of the session account's import, through which a session reaches the service:
 *  the service acts on a session's request only when its reply subject starts with it. */
export const CATCHUP_IMPORT_REPLY_PREFIX = "_R_." as const;

/**
 * The encoding of a registration whose topics are at their bounds, CATCHUP_LIMITS.topics topics of
 * CATCHUP_LIMITS.topic_bytes each, every byte one JSON writes as two, with its request id and
 * change id, its token answer's fields (scope, read_only, projects) at the size its committed
 * vector uses, since no bound of their own is stated, `expects_change` at 32 bytes, and
 * `acknowledges` at the largest native binding, 509 bytes.
 * `TestTheLargestCatchupRequestEncodesWithinItsStatedBytes` measures it and fails when it grows.
 * It is past NATS's 1 MiB max payload.
 */
export const CATCHUP_REQUEST_MAX_BYTES = 2062341;

/**
 * The largest encoded queued request, measured with the real encoders: an inherited read with no
 * progress report (its endpoint stores the report before queueing), a `from` and session id at
 * ENVOY_NATIVE_SESSION_ID_MAX_BYTES, a reply subject of SUBJECT_MAX_BYTES with every byte written
 * as two JSON bytes, and a receipt time with nine fractional digits. The catch-up form is smaller.
 */
export const CATCHUP_QUEUED_REQUEST_MAX_BYTES = 12139;

/** The most topics Dispatch's removal names, and the most UTF-8 bytes of a `person` asker's id, text
 *  with no control character. */
export const CATCHUP_DISPATCH_UNFOLLOW_TOPICS_MAX = 16;
export const CATCHUP_DISPATCH_PERSON_ID_MAX_BYTES = 256;

/**
 * The encoded maxima of Dispatch's removal, each the encoding with every field at its longest, past
 * which a decoder refuses: ids of 32 characters and numbers of 20 digits. The request is its
 * punctuation and names, 85 bytes with a `session` asker; its request id and change id, 64; the
 * session id at ENVOY_NATIVE_SESSION_ID_MAX_BYTES, 1,905 bytes, each counted as two JSON bytes,
 * 3,810, since a `sid` that fails the native session-id rule may hold characters JSON escapes;
 * CATCHUP_DISPATCH_UNFOLLOW_TOPICS_MAX topics of CATCHUP_LIMITS.topic_bytes, every byte counted as
 * two JSON bytes, with their quotes and commas, 129,071; and a `session` asker's id, which is the
 * session id, 3,810: 136,840 bytes. A `person` asker's id of CATCHUP_DISPATCH_PERSON_ID_MAX_BYTES,
 * each byte counted as two, gives 133,541, so a `session` asker's request is the longest. The
 * success answer is its punctuation and names, 59 bytes, its request id and change id, 64, and
 * `contexts` and `seq`, 40: 163 bytes. The longest refusal the endpoint answers, `unavailable` with
 * its `retry_after_ms`, is 68 bytes of punctuation, names and code, its request id, 32, and the
 * interval, 20: 120 bytes. The answer's decoder refuses an answer past 163 bytes, and one that
 * carries a refusal past 120.
 * `TestTheLargestDispatchUnfollowRequestAndAnswersEncodeWithinTheirStatedBytes` in
 * packages/envoy/listenerwire/catchup_live_test.go builds the largest legal value of each.
 */
export const CATCHUP_DISPATCH_UNFOLLOW_REQUEST_MAX_BYTES = 136840;
export const CATCHUP_DISPATCH_UNFOLLOW_RESULT_ANSWER_MAX_BYTES = 163;
export const CATCHUP_DISPATCH_UNFOLLOW_REFUSAL_ANSWER_MAX_BYTES = 120;

/**
 * The bounds of Dispatch's read of a topic's native followers: the most forms its request names, the
 * forms of one topic (`topicForms`), and the most topics one follower lists before the count of the
 * rest. Its answer, one page, encodes in at most ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES, the bound of
 * a part request body, so each page fits one message below NATS's 1 MiB max_payload; the answer's
 * decoder refuses a longer one. `TestTheLargestDispatchFollowsPageEncodesAtItsStatedBytes` in
 * packages/envoy/listenerwire/catchup_live_test.go builds the largest page.
 */
export const CATCHUP_DISPATCH_FOLLOWS_FORMS_MAX = 2;
export const CATCHUP_DISPATCH_FOLLOWS_TOPICS_MAX = 8;
export const CATCHUP_DISPATCH_FOLLOWS_ANSWER_MAX_BYTES = ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES;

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

/**
 * The stream exports the session account imports from the store account, each as a same-name
 * stream import: the live subjects, which carry catch-up's frames. The test rig and the export
 * rendering read this one list.
 */
export const CATCHUP_SESSION_STREAM_EXPORTS: readonly string[] = [`${ENVOY_SESSION_LIVE_PREFIX}>`];

/** The header each replay frame carries beside the frame headers: its value is the operator
 *  identity the replay subject names. */
export const CATCHUP_REPLAY_HEADER = "Envoy-Replay" as const;

/**
 * The header of a validation record: a message with an empty body on a repository key's authority
 * subject, `notifications.envoy.authority.repository.<owner>.<repo>`, or on the pass subject,
 * `notifications.envoy.authority.pass`, which fan-out's owner of partition 0 stores in each owner
 * term before its first record on that subject, expecting the subject's last sequence Q that it
 * read. The header's one value is Q as `formatSequence` writes it, with no sign and no leading
 * zero, and 0 where the subject held no message. A validation record holds no set and no
 * visibility and decides nothing: its store carries the subject's own condition, not the copy
 * fence. The next record on the subject names it as its `predecessor_seq`. A validation record at
 * X that expects Q claims that the subject's last message before X is the one at Q, none where Q is
 * 0. One that expects a Q above 0 stands as stored only where a STREAM.INFO reading shows the stream
 * denying deletes and per-message TTLs: NATS then stores a write that expects a last sequence above
 * 0 only where the subject's last message is the one at Q, and refuses it where that message cannot
 * be read. On any other stream, where NATS can take an older sequence as a subject's last one once
 * the subject's last message leaves while others stay, it is checked as one that expects 0 is. A
 * write that expects 0 can pass through a read fault, so the claim of a record checked this way
 * holds only where one scan of the subject at the stream's leader finds no message of the subject
 * between Q and X and is complete. After the scan, a STREAM.INFO reading gives the subject's count
 * and the stream's last sequence L; the scan goes on through L, and it is complete where the
 * subject's count equals the scanned messages at or below L that are still stored. A reader counts
 * those in one of two ways: from the oldest scanned message that a read by sequence at the leader
 * still finds, only where that reading shows the stream denying deletes and per-message TTLs, so
 * that a message leaves the subject only from its front; or by a second read by sequence of each
 * scanned message. Any shortfall reads again, whatever L does, since a message stored between the
 * reading's sample of L and its count of the subject counts without lying at or below L; three
 * shortfalls in a row, and a read that cannot be made, answer unavailable. A claim's result stands
 * for the stream's identity and X. A reader or a walk that reaches a validation record whose claim
 * holds reads the message at Q in its place, none where Q is 0 (`decodeCatchupChained`); one whose
 * complete scan finds a message between Q and X is a race write, which proves nothing, and the
 * reader or walk goes on from the subject's last message before X that the complete scan read, so
 * that branch too reads again on a shortfall and answers unavailable after three in a row.
 * At the largest Q, one below the largest sequence, its header line is 50 bytes.
 */
export const CATCHUP_AUTHORITY_VALIDATION_HEADER = "Envoy-Authority-Validation" as const;

/** The source of a dead letter's notice to its sender, and the prefix of its envelope's dedupe
 *  key. */
export const CATCHUP_DEAD_LETTER_NOTICE_SOURCE = "envoy" as const;
export const CATCHUP_DEAD_LETTER_DEDUPE_PREFIX = "envoy.dead-letter." as const;

/** A dead letter's notice payload with each value empty, which the payload's maximum and the
 *  envelope's maximum both count. */
const DEAD_LETTER_NOTICE_FIELDS = `{"protocol":${CATCHUP_RECORD_PROTOCOL},"recipient_session_id":"","recipient_context_id":"","mailbox_subject":"","mailbox_seq":,"publication_digest":"","origin_subject":"","reason":"","detail":""}`;

/** The longest session mailbox subject (`sessionMailboxSubject`), which a dead letter's
 *  mailbox_subject must be and which JSON writes unescaped. */
const SESSION_MAILBOX_SUBJECT_MAX_BYTES =
  `${ENVOY_SESSION_MAILBOX_PREFIX}.`.length + ENVOY_NATIVE_SESSION_ID_MAX_BYTES + DIGEST_HEX_LENGTH;

/**
 * The encoded maxima of a dead letter's record and of its notice's payload, past which a decoder
 * refuses, so catch-up refuses either before it is sent. Each is the encoding of its largest legal
 * value: a session id of ENVOY_NATIVE_SESSION_ID_MAX_BYTES, which JSON writes unescaped; a context
 * id and a digest of DIGEST_HEX_LENGTH and a stream identity of STREAM_ID_MAX_BYTES; a mailbox
 * subject, a session mailbox, of SESSION_MAILBOX_SUBJECT_MAX_BYTES; each other subject of
 * SUBJECT_MAX_BYTES with a quote or a backslash at every byte, which JSON writes as two; a
 * sequence at JSON_SEQUENCE_MAX; a project of 10 characters, PROJECT_KEY_PATTERN's longest; a
 * reason of CATCHUP_LIMITS.reason_bytes; a detail of CATCHUP_LIMITS.detail_bytes, every byte
 * written as two; and a nonce of RANDOM_ID_HEX_LENGTH. The record holds two other subjects, its
 * origin and its notice's, and the payload one, its origin.
 */
export const CATCHUP_DEAD_LETTER_RECORD_MAX_BYTES =
  `{"protocol":${CATCHUP_RECORD_PROTOCOL},"recipient_session_id":"","recipient_context_id":"","mailbox_stream_id":"","mailbox_subject":"","mailbox_seq":,"publication_digest":"","origin_subject":"","origin_project":"","reason":"","detail":"","notice_subject":"","notice_nonce":""}`
    .length +
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES +
  2 * DIGEST_HEX_LENGTH +
  STREAM_ID_MAX_BYTES +
  SESSION_MAILBOX_SUBJECT_MAX_BYTES +
  2 * 2 * SUBJECT_MAX_BYTES +
  String(JSON_SEQUENCE_MAX).length +
  10 +
  CATCHUP_LIMITS.reason_bytes +
  2 * CATCHUP_LIMITS.detail_bytes +
  RANDOM_ID_HEX_LENGTH;
export const CATCHUP_DEAD_LETTER_NOTICE_MAX_BYTES =
  DEAD_LETTER_NOTICE_FIELDS.length +
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES +
  2 * DIGEST_HEX_LENGTH +
  SESSION_MAILBOX_SUBJECT_MAX_BYTES +
  2 * SUBJECT_MAX_BYTES +
  String(JSON_SEQUENCE_MAX).length +
  CATCHUP_LIMITS.reason_bytes +
  2 * CATCHUP_LIMITS.detail_bytes;

/**
 * The most UTF-8 bytes of a refused copy's event_id that its notice's source_event_id names; a
 * longer one gives way to the copy's publication digest, so every legal notice fits its
 * envelope's maximum. The ids senders mint are 32-byte listener ids, 36-byte delivery UUIDs and
 * channel URIs such as WhatsApp's of 57 bytes, and nothing bounds a channel's URI at 64, so a
 * sender that matches a notice on its own id keeps that match.
 */
export const CATCHUP_DEAD_LETTER_SOURCE_EVENT_ID_MAX_BYTES = 256;

/** The bytes Go's json.Marshal writes for each of `<`, `>`, `&`, U+2028, U+2029 and a control
 *  character other than `\b`, `\t`, `\n`, `\f` and `\r`: a `\u` escape of six. JSON.stringify
 *  writes such a control character as six too, and the other five characters as themselves. */
const GO_JSON_ESCAPE_BYTES = 6;

/**
 * The encoded maximum of a dead letter's notice envelope, which catch-up refuses to send past:
 * the envelope as Go's json.Marshal writes it, the one encoder of every envelope. A byte that it
 * writes as an escape of GO_JSON_ESCAPE_BYTES takes the most any byte takes: a quote or a
 * backslash takes two, and four inside the payload, which is JSON written as a string. A subject
 * or the detail can hold a `<` at every byte, and an event id a control character too, so the
 * largest envelope counts GO_JSON_ESCAPE_BYTES for every byte of its topic, of the payload's
 * origin subject and detail, and of a source_event_id of
 * CATCHUP_DEAD_LETTER_SOURCE_EVENT_ID_MAX_BYTES, 1,536 bytes for that field, each at its bound as
 * CATCHUP_DEAD_LETTER_NOTICE_MAX_BYTES counts it; the payload's mailbox subject, which json.Marshal
 * writes unescaped, is at SESSION_MAILBOX_SUBJECT_MAX_BYTES, and the payload's own quotes take two
 * bytes each. Its other fields are a 32-character event id and trace id, the source, the dedupe
 * key (`catchupDeadLetterDedupeKey`) and the payload summary of a session id of
 * ENVOY_NATIVE_SESSION_ID_MAX_BYTES and a reason of CATCHUP_LIMITS.reason_bytes, and issued_at at
 * JSON_SEQUENCE_MAX. The record, the payload and the envelope each encode below
 * NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES;
 * `TestTheLargestDeadLetterRecordAndNoticeEncodeAtTheirStatedBytes` in
 * packages/envoy/listenerwire/catchup_live_test.go builds the largest of each.
 */
export const CATCHUP_DEAD_LETTER_NOTICE_ENVELOPE_MAX_BYTES =
  `{"event_id":"","source":"","source_event_id":"","topic":"","dedupe_key":"","issued_at":,"payload_summary":"","payload":"","trace_id":""}`
    .length +
  2 * RANDOM_ID_HEX_LENGTH +
  CATCHUP_DEAD_LETTER_NOTICE_SOURCE.length +
  GO_JSON_ESCAPE_BYTES * CATCHUP_DEAD_LETTER_SOURCE_EVENT_ID_MAX_BYTES +
  GO_JSON_ESCAPE_BYTES * SUBJECT_MAX_BYTES +
  `${CATCHUP_DEAD_LETTER_DEDUPE_PREFIX}..`.length +
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES +
  2 * DIGEST_HEX_LENGTH +
  String(JSON_SEQUENCE_MAX).length +
  "Session  refused your message for good: .".length +
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES +
  CATCHUP_LIMITS.reason_bytes +
  DEAD_LETTER_NOTICE_FIELDS.length +
  (DEAD_LETTER_NOTICE_FIELDS.split('"').length - 1) +
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES +
  2 * DIGEST_HEX_LENGTH +
  SESSION_MAILBOX_SUBJECT_MAX_BYTES +
  GO_JSON_ESCAPE_BYTES * SUBJECT_MAX_BYTES +
  String(JSON_SEQUENCE_MAX).length +
  CATCHUP_LIMITS.reason_bytes +
  GO_JSON_ESCAPE_BYTES * CATCHUP_LIMITS.detail_bytes;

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

/** The subject-form direct get of the served key's last message,
 *  `$JS.API.DIRECT.GET.KV_envoy_context_records.$KV.envoy_context_records.served`: Dispatch's one
 *  read of the bucket, the twin of CatchupServedDirectGetSubject in listenerwire/catchup.go. */
export function catchupServedDirectGetSubject(): string {
  return `$JS.API.DIRECT.GET.KV_${ENVOY_CONTEXT_RECORDS_BUCKET}.$KV.${ENVOY_CONTEXT_RECORDS_BUCKET}.${CATCHUP_SERVED_KEY}`;
}

/** Dispatch's removal of a session's follow, `envoy.catchup.v1.unfollow.dispatch.<identity>`, for
 *  Dispatch's identity: its machine id in the listener's spelling, one subject token, so an identity
 *  that holds `*` never widens the subject. */
export function catchupDispatchUnfollowSubject(identity: string): string {
  if (!isSubjectToken(identity)) refuse("not a Dispatch identity of one subject token", identity);
  const verb: CatchupVerb = "unfollow";
  const subject = `${ENVOY_CATCHUP_PREFIX}${verb}.${CATCHUP_DISPATCH_KIND}.${identity}`;
  if (utf8Bytes(subject) > SUBJECT_MAX_BYTES)
    refuse("a removal subject past the longest", identity);
  return subject;
}

/** Dispatch's read of a topic's native followers, `envoy.catchup.v1.follows.dispatch.<identity>`,
 *  for Dispatch's identity: its machine id in the listener's spelling, one subject token, so an
 *  identity that holds `*` never widens the subject. */
export function catchupDispatchFollowsSubject(identity: string): string {
  if (!isSubjectToken(identity)) refuse("not a Dispatch identity of one subject token", identity);
  const subject = `${ENVOY_CATCHUP_PREFIX}${CATCHUP_DISPATCH_FOLLOWS_VERB}.${CATCHUP_DISPATCH_KIND}.${identity}`;
  if (utf8Bytes(subject) > SUBJECT_MAX_BYTES)
    refuse("a followers read subject past the longest", identity);
  return subject;
}

/** The prefix of Dispatch's reply family for its identity, `_INBOX_envoy.dispatch.<identity>`, one
 *  subject token after CATCHUP_DISPATCH_INBOX_PREFIX: Dispatch's connection takes it as its inbox
 *  prefix. */
export function catchupDispatchReplyPrefix(identity: string): string {
  if (!isSubjectToken(identity)) refuse("not a Dispatch identity of one subject token", identity);
  const prefix = `${CATCHUP_DISPATCH_INBOX_PREFIX}${identity}`;
  if (utf8Bytes(prefix) > SUBJECT_MAX_BYTES) refuse("a reply prefix past the longest", identity);
  return prefix;
}

/** Whether `generation` can stand in a generation key: a stream identity whose every `.`-separated
 *  token is non-empty, since a key token may be neither empty nor start or end the key. */
function isGenerationKeyIdentity(generation: string): boolean {
  return (
    isStreamId(generation) &&
    !generation.startsWith(".") &&
    !generation.endsWith(".") &&
    !generation.includes("..")
  );
}

/** The generation key of the bucket's logical generation `generation`, its stream identity:
 *  `g.<generation>`. */
export function catchupGenerationKey(generation: string): string {
  if (!isGenerationKeyIdentity(generation)) refuse("not a generation key's identity", generation);
  return `${CATCHUP_GENERATION_KEY_TOKEN}.${generation}`;
}

/** The generation a generation key names, or undefined for any other key of the bucket: a head
 *  key, `h.sync`, and every `<ckey>` key, whose 64 hexadecimal characters never start with `g`. */
export function parseCatchupGenerationKey(key: string): string | undefined {
  const prefix = `${CATCHUP_GENERATION_KEY_TOKEN}.`;
  if (!key.startsWith(prefix)) return undefined;
  const generation = key.slice(prefix.length);
  return isGenerationKeyIdentity(generation) ? generation : undefined;
}

/** The follower index key of a topic text, `f.<topic>.<ckey>`, `topicDigest` the topic's digest
 *  and `ckey` its context's: a reader lists every context that follows the topic by the digest
 *  alone, `f.<topic>.*`. It refuses either that is not 64 lowercase hexadecimal characters. */
export function catchupFollowerIndexKey(topicDigest: string, ckey: string): string {
  if (!isDigestHex(topicDigest) || !isDigestHex(ckey)) {
    refuse("not a topic digest and a ckey", [topicDigest, ckey]);
  }
  return `${CATCHUP_FOLLOWER_INDEX_KEY_TOKEN}.${topicDigest}.${ckey}`;
}

/** The pattern index key of a topic text, `w.<ckey>.<topic>`, which a reader lists whole, `w.>`,
 *  and a context's reads by its ckey, `w.<ckey>.>`. It refuses a ckey or a topic digest that is not
 *  64 lowercase hexadecimal characters. */
export function catchupPatternIndexKey(ckey: string, topicDigest: string): string {
  if (!isDigestHex(ckey) || !isDigestHex(topicDigest)) {
    refuse("not a ckey and a topic digest", [ckey, topicDigest]);
  }
  return `${CATCHUP_PATTERN_INDEX_KEY_TOKEN}.${ckey}.${topicDigest}`;
}

/** The ckey and the topic digest an index key of a topic text names, with `pattern` true for a
 *  pattern index key, or undefined for every other key of the bucket. */
export function parseCatchupIndexKey(
  key: string
): { readonly ckey: string; readonly topicDigest: string; readonly pattern: boolean } | undefined {
  const [token, first = "", second = "", ...rest] = key.split(".");
  if (rest.length > 0 || !isDigestHex(first) || !isDigestHex(second)) return undefined;
  if (token === CATCHUP_FOLLOWER_INDEX_KEY_TOKEN) {
    return { ckey: second, topicDigest: first, pattern: false };
  }
  if (token === CATCHUP_PATTERN_INDEX_KEY_TOKEN) {
    return { ckey: first, topicDigest: second, pattern: true };
  }
  return undefined;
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
 * the logical publication's id, so a long publication id cannot make the record larger: native's
 * `textDigest` of CATCHUP_BUDGET_KEY_DIGEST_TAG over `sid` and `publicationId`. It refuses a session
 * id that is not one of the native path and an empty publication id.
 */
export function catchupBudgetKeyDigest(sid: string, publicationId: string): string {
  if (!isNativeSessionId(sid)) refuse("not a session id of the native path", sid);
  if (publicationId === "" || !isWellFormedText(publicationId)) {
    refuse("not a publication id", publicationId);
  }
  return textDigest(CATCHUP_BUDGET_KEY_DIGEST_TAG, [sid, publicationId]);
}

/**
 * The change id a context's commit of Dispatch's removal takes, derived from Dispatch's change id
 * `change` and the context id `ctx`, so that a retry takes effect once in each context: the first
 * 16 bytes of native's `textDigest` of CATCHUP_DISPATCH_UNFOLLOW_CHANGE_TAG over `change` and
 * `ctx`, as 32 lowercase hexadecimal characters, the form of every change id. It refuses a `change`
 * that is not a change id and a `ctx` that is not a context id.
 */
export function catchupDispatchUnfollowChangeId(change: string, ctx: string): string {
  if (!isRandomId(change)) refuse("not a change id", change);
  if (!isContextId(ctx)) refuse("not a context id", ctx);
  return textDigest(CATCHUP_DISPATCH_UNFOLLOW_CHANGE_TAG, [change, ctx]).slice(
    0,
    RANDOM_ID_HEX_LENGTH
  );
}

/**
 * Whether `sid` is a session id Dispatch's removal may name: non-empty text of at most
 * ENVOY_NATIVE_SESSION_ID_MAX_BYTES UTF-8 bytes that has a UTF-8 encoding and holds no control
 * character. It takes one that fails the native session-id rule, which the endpoint refuses
 * `not_native`. The twin of `ValidCatchupDispatchSessionID` in packages/envoy/listenerwire, which
 * Dispatch's removal of a subscriber also applies.
 */
export function isCatchupDispatchSessionId(sid: string): boolean {
  return (
    sid !== "" &&
    isWellFormedText(sid) &&
    utf8Bytes(sid) <= ENVOY_NATIVE_SESSION_ID_MAX_BYTES &&
    !hasControlCharacter(sid)
  );
}
