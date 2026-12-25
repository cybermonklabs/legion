import { hasControlCharacter } from "./dispatch-href";
import { utf8Bytes } from "./dispatch-text-rules";
import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import { CATCHUP_LIMITS } from "./envoy-catchup";
import {
  isStreamId,
  JSON_SEQUENCE_MAX,
  MARKER_KINDS,
  type MarkerKind,
  parseCanonicalTime,
  SESSION_GAP_KINDS,
} from "./envoy-native-frames";
import {
  ENVOY_AUTHORITY_RECORD_PREFIX,
  isNativeSessionId,
  isSubjectToken,
} from "./envoy-native-subjects";
import {
  isDigestHex,
  isRandomId,
  isWellFormedText,
  isWholeNumber,
  readNativeJson,
} from "./envoy-native-text";
import { PROJECT_VISIBILITIES } from "./envoy-native-token";
import { SUBJECT_MAX_BYTES } from "./subject";

/**
 * The records Envoy's fan-out service writes that no other service declares, its marker kinds and
 * the wake report the listener and fan-out publish on `notifications.legion.wake`, each declared
 * once. `scripts/gen-go-envoy-fanout.ts` writes them into
 * `packages/envoy/listenerwire/fanout_generated.go`, whose field tables
 * `packages/envoy/listenerwire/fanout.go` decodes and encodes by, and both languages run the
 * vectors under `packages/envoy/listenerwire/testdata/fanout/`.
 *
 * Fan-out reads a context's head, its topic texts and its authority parts, and reads and writes the
 * repository authority change record and the pass record, through the catch-up wire's types
 * (`src/envoy-catchup-shapes.ts`, `src/envoy-catchup-codec.ts`) and declares no second copy of
 * them. Its copy and marker headers are the native frame contract's (`src/envoy-native-frames.ts`).
 *
 * Every record here keeps one compatibility rule: a reader keeps a field it does not know and
 * writes it back unchanged when it writes the record again, after its own fields, in ascending
 * order of their names' UTF-8 bytes, and refuses a record that lacks a required field. So a field a
 * later release adds is optional, and an owner of the earlier release that takes over a partition
 * and rewrites its state loses none of it. This is the first release of these records, so no
 * earlier release's record is read.
 */

/** The phase of a partition owner: `acquiring` from its owner-key write until both of its fences
 *  are installed, then `active`, the only phase in which it processes sources; `damaged` once the
 *  owner stopped at damage, which its owner key's damaged record names (FanoutDamage). A replica
 *  that takes a slot in phase `damaged` reads the phase from the key rather than stopping afresh:
 *  each of its owner-key writes, its fence installs included, keeps `damaged` and the same record,
 *  and it copies nothing until a read finds the damage ended; with its fences installed, it then
 *  writes `active` by compare-and-set on the key's revision. A reader whose list lacks `damaged`
 *  refuses such a record as a phase outside its closed list, so a replica of a release before it
 *  takes no damaged slot and writes nothing to its owner key. */
export const FANOUT_PHASES = ["acquiring", "active", "damaged"] as const;
export type FanoutPhase = (typeof FANOUT_PHASES)[number];

/** What an owner stopped at damage at: `skipped_sequence`, a sequence of ENVOY_NOTIFICATIONS its
 *  durable skipped that two message gets and two deleted-list reads at least 30 seconds apart found
 *  neither stored nor deleted. A broken lead is no kind of it: that stop is not kept in the owner
 *  key, and the contender that takes the partition checks the lead again itself. */
export const FANOUT_DAMAGE_KINDS = ["skipped_sequence"] as const;
export type FanoutDamageKind = (typeof FANOUT_DAMAGE_KINDS)[number];

/** The streams an owner stops at damage in: ENVOY_NOTIFICATIONS, for a skipped sequence. */
export const FANOUT_DAMAGE_STREAMS = ["ENVOY_NOTIFICATIONS"] as const;
export type FanoutDamageStream = (typeof FANOUT_DAMAGE_STREAMS)[number];

/** What the head in force says of a context: `registered`, so fan-out copies to its mailbox;
 *  `retired`, so it copies nothing more there; or `unknown`, a head in force that carries a loss
 *  mark (`lost`), so it copies nothing there until a registration ends the loss. A context with no
 *  head in force has no state at all. */
export const FANOUT_CONTEXT_STATUSES = ["registered", "retired", "unknown"] as const;
export type FanoutContextStatus = (typeof FANOUT_CONTEXT_STATUSES)[number];

/**
 * The kinds of marker fan-out writes into a session mailbox: the frame contract's
 * `registration`, `rebuild_complete` and `term` markers, and a `gap` marker of each session gap
 * kind, which a gap marker carries in `Envoy-Gap-Kind` (`MARKER_KINDS`, `SESSION_GAP_KINDS`).
 */
export const FANOUT_MARKER_KINDS = [
  ...MARKER_KINDS.filter((kind): kind is Exclude<MarkerKind, "gap"> => kind !== "gap"),
  ...SESSION_GAP_KINDS,
] as const;
export type FanoutMarkerKind = (typeof FANOUT_MARKER_KINDS)[number];

/**
 * The kinds of wake report on `notifications.legion.wake`, which the Legion daemon decodes
 * (`decodeListenerWake`, taking a kind it does not know as no fact):
 * - `role_message`: a message on a role topic with no live holder that no daemon took;
 * - `agent_message`: a message on the agent subject of a session with no record that no daemon took;
 * - `followed_topic`: a message on a topic a gone session follows;
 * - `listener_ready`: the listener's liveness report, at its start and every five minutes;
 * - `fanout_ready`: a fan-out replica's readiness report, every five minutes while every partition
 *   has an active owner whose liveness is fresh.
 */
export const WAKE_REPORT_KINDS = [
  "role_message",
  "agent_message",
  "followed_topic",
  "listener_ready",
  "fanout_ready",
] as const;
export type WakeReportKind = (typeof WAKE_REPORT_KINDS)[number];

/** The kinds of wake a wake key keeps owed (FanoutOwedWake): `followed_topic` for a copy of a topic
 *  a session follows, and `agent_message` for a copy of a message sent to the session. */
export const FANOUT_WAKE_KINDS = [
  "agent_message",
  "followed_topic",
] as const satisfies readonly WakeReportKind[];
export type FanoutWakeKind = (typeof FANOUT_WAKE_KINDS)[number];

/**
 * The bounds of fan-out's own fields. A text field holds no control character, so its JSON is at
 * most twice its UTF-8 bytes and two quotes.
 */
export const FANOUT_LIMITS = {
  /** A holder, the replica's pod name (`ENVOY_FANOUT_HOLDER`): a Kubernetes object name's limit. */
  holder_bytes: 253,
  /** A recovery id, in UTF-8 bytes. The recovery record states no length of its own; this is
   *  fan-out's, and a checkpoint naming a longer one is refused. */
  recovery_id_bytes: 256,
  /** The digests of a context state's accepted topics, and of its followed ones: each at most the
   *  catch-up wire's topic bound (`CATCHUP_LIMITS.topics`), which a person's decision may still
   *  change. */
  context_topics: CATCHUP_LIMITS.topics,
  /** The wakes one wake key holds, one for each project: the most projects ENVOY_FANOUT_PROJECTS
   *  lists, which the settings refuse past and envoy_fanout's wake-key capacity row is sized with.
   *  A wake for a project outside that list is counted, not kept. */
  wake_projects: 25,
} as const;

/** A holder: the pod name of the replica that holds a partition, which no JSON string escapes. */
export const FANOUT_HOLDER_PATTERN = new RegExp(
  `^[A-Za-z0-9._-]{1,${FANOUT_LIMITS.holder_bytes}}$`
);

/**
 * The encoded maximum of each record, measured by the `TestTheLargest…` tests of
 * packages/envoy/listenerwire/fanout_live_test.go, which fail when an encoding grows. Each counts
 * the record's own fields; a field a later release adds is its release's to count. A whole number
 * is at most JSON_SEQUENCE_MAX, 16 digits; a time has nine fraction digits, 32 bytes with its
 * quotes; a holder is FANOUT_LIMITS.holder_bytes bytes; a phase is `acquiring`, apart from
 * FanoutOwner's below.
 *
 * - FanoutOwner: a term, a holder and three fence sequences, every one at its longest, in the phase
 *   `damaged` with its damaged record at its longest: the kind `skipped_sequence`, the stream
 *   ENVOY_NOTIFICATIONS, a stream identity of STREAM_ID_MAX_BYTES and a sequence; and its gate at
 *   its longest: two stream identities of STREAM_ID_MAX_BYTES and three sequences.
 * - FanoutFence: a term, a holder, a phase and a fence sequence, every one at its longest.
 * - FanoutLiveness: a holder and a term, each at its longest.
 * - FanoutCheckpoint: ten stream identities of STREAM_ID_MAX_BYTES each (the source, the
 *   mailboxes, the cut, the applied pass's two, the lowest held source, the first unlinked
 *   position, the first withheld source and both readers' buckets), ten sequences, a last pass
 *   time, an ends frontier time and a recovery id of FANOUT_LIMITS.recovery_id_bytes bytes each one
 *   JSON writes as two.
 * - FanoutNonce: a 32-character nonce and a settling sequence at its longest.
 * - FanoutContextState: the status `registered`, a change id, a cut, a retirement sequence, a
 *   revision, an epoch and a count of authority parts, FANOUT_LIMITS.context_topics accepted and
 *   as many followed topic digests of 64 characters each, a presence time, an absence clock, and a
 *   hold position of a stream identity of STREAM_ID_MAX_BYTES and a sequence with its hold time. It
 *   holds digests, never a topic's text or the authority's bytes, which an owner reads again from
 *   `envoy_context_records`.
 * - FanoutWake: a session id of ENVOY_NATIVE_SESSION_ID_MAX_BYTES, a stream identity of
 *   STREAM_ID_MAX_BYTES and FANOUT_LIMITS.wake_projects owed wakes, each a project key of
 *   PROJECT_KEY_MAX_BYTES, the kind `followed_topic` and a sequence. It stays within the 4,099 value
 *   bytes that envoy_fanout's wake-key capacity row counts for a key.
 */
export const FANOUT_OWNER_MAX_BYTES = 857;
export const FANOUT_FENCE_MAX_BYTES = 339;
export const FANOUT_LIVENESS_MAX_BYTES = 290;
export const FANOUT_CHECKPOINT_MAX_BYTES = 1832;
export const FANOUT_NONCE_MAX_BYTES = 74;
export const FANOUT_CONTEXT_STATE_MAX_BYTES = 34760;
export const FANOUT_WAKE_MAX_BYTES = 3990;

/**
 * The version of FanoutCheckpoint's codec, which fanoutread.CopiedThrough reads beside fan-out:
 * version 1, the first that ships, declares every pair the checkpoint holds, the lowest held
 * source's among them, and each later change of the codec raises it by one. Version 2 adds
 * pass_control_stream_id. Version 3 adds ends_frontier_at.
 */
export const FANOUT_CHECKPOINT_CODEC_VERSION = 3;

/**
 * The standing-mark series each fan-out replica exports from its standing-mark reader: the count of
 * standing marks, and now less the oldest marked_at, 0 with none. Each carries no label beyond the
 * scrape's and reads the same on every replica, and a scrape whose reader fails exports neither.
 */
export const FANOUT_STANDING_MARKS_SERIES = "envoy_fanout_standing_marks";
export const FANOUT_STANDING_MARK_OLDEST_AGE_SERIES =
  "envoy_fanout_standing_mark_oldest_age_seconds";

/**
 * The largest encoded authority state, one project's state on one partition. The state is one KV
 * value of `envoy_fanout`, under NATS's 1 MiB max payload less the room a compare-and-set write's
 * headers take (1 KiB), the derivation of ENVOY_TRANSFER_VALUE_MAX_BYTES; its keys are bounded by
 * that value rather than by a count, and the encoder and the decoder refuse a longer encoding by
 * the record's name and this bound.
 */
export const FANOUT_AUTHORITY_STATE_MAX_BYTES = (1 << 20) - (1 << 10);

/** The JSON type and rule of one field. */
export type FanoutFieldType =
  /** A whole number from min to JSON_SEQUENCE_MAX, digits alone. */
  | { readonly of: "seq"; readonly min: 0 | 1 }
  /** A holder (FANOUT_HOLDER_PATTERN). */
  | { readonly of: "holder" }
  /** A stream identity (`isStreamId`). */
  | { readonly of: "stream_id" }
  /** A session id of the native path (`isNativeSessionId`), which no JSON string escapes. */
  | { readonly of: "session" }
  /** Non-empty well-formed text with no control character, of at most maxBytes UTF-8 bytes. */
  | { readonly of: "text"; readonly maxBytes: number }
  /** A time in its canonical RFC 3339 text in UTC (`parseCanonicalTime`), not Go's zero time. */
  | { readonly of: "time" }
  /** A SHA-256 digest as 64 lowercase hexadecimal characters (`isDigestHex`): a topic's digest,
   *  which names its text's key in `envoy_context_records`. */
  | { readonly of: "digest" }
  /** A project key (`PROJECT_KEY_PATTERN`). */
  | { readonly of: "project" }
  /** A repository's authority key, `<owner token>.<repo token>`: the two subject tokens its
   *  authority subject (`repositoryAuthoritySubject`) ends in, which keeps SUBJECT_MAX_BYTES. */
  | { readonly of: "authority_key" }
  /** 128 random bits as 32 lowercase hexadecimal characters: a retry nonce. */
  | { readonly of: "random_id" }
  /** One word of a closed list. */
  | { readonly of: "enum"; readonly list: FanoutClosedListName }
  /** An object of another shape of FANOUT_SHAPES, by its name. */
  | { readonly of: "object"; readonly shape: string }
  /** A list of minItems to maxItems items (no count of its own without maxItems), each its value
   *  once, or each `by` field once, and in ascending order of their UTF-8 bytes when sorted. */
  | {
      readonly of: "list";
      readonly item: FanoutFieldType;
      readonly minItems: number;
      readonly maxItems?: number;
      readonly sorted?: true;
      readonly by?: string;
    };

/** One field: its JSON name, its Go name, its type, whether it may be absent, and what it holds. */
export interface FanoutField {
  readonly name: string;
  readonly go: string;
  readonly type: FanoutFieldType;
  readonly optional?: true;
  readonly doc: string;
}

export interface FanoutShape {
  /** A `record` is stored on its own; a `record_part` is an object inside a record. */
  readonly kind: "record" | "record_part";
  /** The longest encoding a decoder takes and an encoder writes, in bytes, for a record bounded by
   *  its encoding rather than by its fields. */
  readonly maxBytes?: number;
  /** Groups of optional fields a value holds all of or none of. */
  readonly together?: readonly (readonly string[])[];
  /** Groups of optional fields a value holds all of where its field `field`, an enum, holds
   *  `word`, and none of otherwise. */
  readonly heldWhen?: readonly FanoutHeldWhen[];
  readonly doc: string;
  readonly fields: readonly FanoutField[];
}

/** A group of optional fields held exactly where one enum field holds one word (FanoutShape). */
export interface FanoutHeldWhen {
  readonly field: string;
  readonly word: string;
  readonly fields: readonly string[];
}

/** The closed lists a field may name, by the name the codecs and the generator read. */
export type FanoutClosedListName =
  | "phase"
  | "context_status"
  | "damage_kind"
  | "damage_stream"
  | "wake_kind"
  | "project_visibility";

/** The words of each closed list a field names. */
export const FANOUT_CLOSED_LISTS: Record<FanoutClosedListName, readonly string[]> = {
  phase: FANOUT_PHASES,
  context_status: FANOUT_CONTEXT_STATUSES,
  damage_kind: FANOUT_DAMAGE_KINDS,
  damage_stream: FANOUT_DAMAGE_STREAMS,
  wake_kind: FANOUT_WAKE_KINDS,
  project_visibility: PROJECT_VISIBILITIES,
};

const seq = (min: 0 | 1): FanoutFieldType => ({ of: "seq", min });

const term: FanoutField = {
  name: "term",
  go: "Term",
  type: seq(1),
  doc: "The owner's term: one more than the term it took the partition from.",
};

const holder: FanoutField = {
  name: "holder",
  go: "Holder",
  type: { of: "holder" },
  doc: "The replica that holds the term, by its pod name.",
};

const phase: FanoutField = {
  name: "phase",
  go: "Phase",
  type: { of: "enum", list: "phase" },
  doc: "The owner's phase.",
};

/** Each record and record part fan-out writes, as a field table. */
export const FANOUT_SHAPES = {
  FanoutOwner: {
    kind: "record",
    heldWhen: [{ field: "phase", word: "damaged", fields: ["damaged"] }],
    doc: "The value of envoy_fanout's owner key owner.<partition>: the partition's owner, its phase, and the sequences of the fences it installed, which each of its copies, markers, control records and pass copies names in its publish condition: the copy fence, the mailbox fence and, for partition 0, the control fence. An owner writes it by compare-and-set on the key's revision, and its state batches carry that revision as their condition. An owner that stops at damage writes it so in the phase damaged, with its damaged record, before it stops; a replica that takes the slot then writes its own term and holder and keeps the phase damaged and the record in each write until a read finds the damage ended. Once the owner has settled its partition's sessions, it records the gate in it.",
    fields: [
      term,
      holder,
      phase,
      {
        name: "copy_fence_seq",
        go: "CopyFenceSeq",
        type: seq(0),
        doc: "The sequence of the owner's copy fence in ENVOY_NOTIFICATIONS, notifications.envoy.fanout.owner.<partition>; 0 before it is installed.",
      },
      {
        name: "mailbox_fence_seq",
        go: "MailboxFenceSeq",
        type: seq(0),
        doc: "The sequence of the owner's mailbox fence in ENVOY_MAILBOXES, notifications.envoy.mailbox.fence.<partition>; 0 before it is installed.",
      },
      {
        name: "control_fence_seq",
        go: "ControlFenceSeq",
        type: seq(1),
        optional: true,
        doc: "The sequence of partition 0's owner's control fence in ENVOY_CONTROL, notifications.envoy.control.fanout.fence.0, which guards its leading pass copies; absent before it is installed, and for every other partition and the router slot, which hold none.",
      },
      {
        name: "damaged",
        go: "Damaged",
        type: { of: "object", shape: "FanoutDamage" },
        optional: true,
        doc: "The damage the owner stopped at, in the phase damaged and only then.",
      },
      {
        name: "gate",
        go: "Gate",
        type: { of: "object", shape: "FanoutGate" },
        optional: true,
        doc: "The gate the owner recorded once it settled its partition's sessions; absent before it records one. A takeover does not carry it: the new owner reconciles its partition again and records the gate again.",
      },
    ],
  },
  FanoutDamage: {
    kind: "record_part",
    doc: "The damage an owner in the phase damaged stopped at, which its holder reads again at least every five minutes: the slot copies nothing until the skipped sequence reads whole, the stream's deleted list names it, it is below the stream's first sequence, or the stream is under another identity than stream_id after a restore.",
    fields: [
      {
        name: "kind",
        go: "Kind",
        type: { of: "enum", list: "damage_kind" },
        doc: "What the owner stopped at.",
      },
      {
        name: "stream",
        go: "Stream",
        type: { of: "enum", list: "damage_stream" },
        doc: "The stream the damage is in: ENVOY_NOTIFICATIONS, of which seq is a sequence.",
      },
      {
        name: "stream_id",
        go: "StreamID",
        type: { of: "stream_id" },
        doc: "The stream's identity at the stop: the identity of ENVOY_NOTIFICATIONS in the reading of its deleted list that decided the damage.",
      },
      {
        name: "seq",
        go: "Seq",
        type: seq(1),
        doc: "The sequence of ENVOY_NOTIFICATIONS that the owner's durable skipped.",
      },
    ],
  },
  FanoutGate: {
    kind: "record_part",
    doc: "The gate an owner records in its owner key once it has settled its partition's sessions: the identities of envoy_session_marks and envoy_fanout it settled them under, the reconcile generation that marks-reconciled names, its count of held sessions and its term. It is this bounded record, never a list of held sessions. Partition 0 counts it only where both identities and the generation are current and its term is the owner key's, and once every owner key records such a gate it writes marks-identity, then fanout-identity, then marks-reconciled. An owner whose gate differs reconciles its partition again and records the gate again; a replica that holds its partition for damage records it too, under its term.",
    fields: [
      {
        name: "marks_stream_id",
        go: "MarksStreamID",
        type: { of: "stream_id" },
        doc: "The identity of envoy_session_marks' stream that the owner settled its sessions under.",
      },
      {
        name: "fanout_stream_id",
        go: "FanoutStreamID",
        type: { of: "stream_id" },
        doc: "The identity of envoy_fanout's stream that the owner settled its sessions under.",
      },
      {
        name: "reconcile_gen",
        go: "ReconcileGen",
        type: seq(0),
        doc: "The reconcile generation that marks-reconciled names, under which the owner settled its sessions.",
      },
      {
        name: "held_sessions",
        go: "HeldSessions",
        type: seq(0),
        doc: "The count of the partition's markheld keys when the owner recorded the gate, so a session found again is not counted twice.",
      },
      {
        name: "term",
        go: "Term",
        type: seq(1),
        doc: "The owner term the gate was recorded under; a gate whose term is not the owner key's term counts for nothing.",
      },
    ],
  },
  FanoutFence: {
    kind: "record",
    doc: "The body of a fence record: the copy fence on notifications.envoy.fanout.owner.<partition> in ENVOY_NOTIFICATIONS and the mailbox fence on notifications.envoy.mailbox.fence.<partition> in ENVOY_MAILBOXES. Its owner stores it under the condition that fence_seq is still the subject's last sequence, and each write the fence guards expects the sequence it was stored at.",
    fields: [
      term,
      holder,
      phase,
      {
        name: "fence_seq",
        go: "FenceSeq",
        type: seq(0),
        doc: "The sequence of the version of the fence this one replaces, which its publish expected as the subject's last; 0 for a fence's first version.",
      },
    ],
  },
  FanoutCheckpoint: {
    kind: "record",
    together: [
      ["recovery_id", "restored_through"],
      ["cut_stream_id", "cut_seq"],
      ["pass_stream_id", "last_pass_seq", "last_pass_at"],
      ["lowest_held_stream_id", "lowest_held_seq"],
      ["unlinked_stream_id", "unlinked_seq"],
      ["withheld_stream_id", "withheld_seq"],
      ["presence_stream_id", "presence_seq"],
      ["positions_stream_id", "positions_seq"],
    ],
    doc: "The value of envoy_fanout's key checkpoint.<partition>: the last source of the partition every copy of which is stored, the identities it was read and copied under, the coverage position of its copies, the restore it last passed, the agent-input cut mapped to the current source identity, the newest authority pass record the partition applied, the ends frontier of its holds, its lowest held source, its first unlinked position and first withheld source, and the position of each of its readers of envoy_presence and envoy_session_positions. Each position is a stream identity with a sequence, written in the same batch as the state it covers and compared only under its own identity. fanoutread.CopiedThrough reads it, with its lowest held source, to answer whether fan-out has copied every source at or below a sequence.",
    fields: [
      {
        name: "source_stream_id",
        go: "SourceStreamID",
        type: { of: "stream_id" },
        doc: "The identity of ENVOY_NOTIFICATIONS that source_seq is a sequence of.",
      },
      {
        name: "source_seq",
        go: "SourceSeq",
        type: seq(0),
        doc: "The last source of the partition whose every copy is stored; 0 before the first.",
      },
      {
        name: "mailbox_stream_id",
        go: "MailboxStreamID",
        type: { of: "stream_id" },
        doc: "The identity of ENVOY_MAILBOXES the copies up to source_seq were written under.",
      },
      {
        name: "covered_copy_seq",
        go: "CoveredCopySeq",
        type: seq(1),
        optional: true,
        doc: "The coverage position of the partition's copy pieces: the highest acknowledged copy sequence in ENVOY_MAILBOXES under mailbox_stream_id; absent before any.",
      },
      {
        name: "recovery_id",
        go: "RecoveryID",
        type: { of: "text", maxBytes: FANOUT_LIMITS.recovery_id_bytes },
        optional: true,
        doc: "The recovery id of the last restore whose boundary the partition's rebuild passed; absent before any.",
      },
      {
        name: "restored_through",
        go: "RestoredThrough",
        type: seq(0),
        optional: true,
        doc: "That restore's boundary, its stream's last sequence before writers resumed.",
      },
      {
        name: "cut_stream_id",
        go: "CutStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The source identity the agent-input cut maps to, through the chain of recovery records; absent with no cut, or with no chain from the cut's identity.",
      },
      {
        name: "cut_seq",
        go: "CutSeq",
        type: seq(0),
        optional: true,
        doc: "The cut's sequence under cut_stream_id: a family source above it is routed.",
      },
      {
        name: "pass_stream_id",
        go: "PassStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The identity of ENVOY_NOTIFICATIONS under which the partition read the pass record at last_pass_seq.",
      },
      {
        name: "pass_control_stream_id",
        go: "PassControlStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The identity of ENVOY_CONTROL that the pass record at last_pass_seq names, written with each checkpoint that records a pass; absent from a checkpoint written before it was declared, whose recovered pass then decides nothing until the partition applies a pass that decides.",
      },
      {
        name: "last_pass_seq",
        go: "LastPassSeq",
        type: seq(1),
        optional: true,
        doc: "The sequence in ENVOY_NOTIFICATIONS of the newest authority pass record that decides at or before source_seq, one that names both stores' identities the partition's sources were read under, whatever projects it names read or failed; absent before any. The authority rule holds a GitHub source for the first pass after it that decides there whenever no deciding pass covered a position stored in the 60 seconds before it, so a restart reads this to decide as the owner before it did.",
      },
      {
        name: "last_pass_at",
        go: "LastPassAt",
        type: { of: "time" },
        optional: true,
        doc: "That pass record's covered time (covered_at), which the authority rule's freshness reads.",
      },
      {
        name: "ends_frontier_at",
        go: "EndsFrontierAt",
        type: { of: "time" },
        optional: true,
        doc: "The ends frontier: a stored time at or before every source whose end checks the partition's holds defer, which every checkpoint commit writes from the mark core's state, in the same batch and under the same owner-key condition, and leaves out while the partition holds nothing. When the partition's first hold begins, it takes the stored time of the partition's oldest owed source, or the hold's start where the partition owes none; where that read fails, the time the partition's last answered read since its acquisition gave, and with no such read the earliest time the field holds, 0001-01-01T00:00:00.000000001Z, one nanosecond after Go's zero time, which the codec refuses. It is not moved while any hold of the partition remains, but for one move from the earliest time once a read answers, and it is cleared only once the partition holds nothing.",
      },
      {
        name: "lowest_held_stream_id",
        go: "LowestHeldStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The identity of ENVOY_NOTIFICATIONS of the partition's lowest held source: the lowest hold position among the partition's held sessions, by sequence under the partition's current identity of the stream. Absent, with lowest_held_seq, when no source is held. fanoutread.CopiedThrough answers not yet while the pair names a source at or below the sequence it is asked about, or an identity of the stream other than its current one.",
      },
      {
        name: "lowest_held_seq",
        go: "LowestHeldSeq",
        type: seq(1),
        optional: true,
        doc: "The lowest held source's sequence under lowest_held_stream_id.",
      },
      {
        name: "unlinked_stream_id",
        go: "UnlinkedStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The identity of ENVOY_NOTIFICATIONS of the first record of the source-evidence families that the source-evidence rule found unlinked, which the partition records, counts and alerts on; absent, with unlinked_seq, before any.",
      },
      {
        name: "unlinked_seq",
        go: "UnlinkedSeq",
        type: seq(1),
        optional: true,
        doc: "That record's sequence under unlinked_stream_id.",
      },
      {
        name: "withheld_stream_id",
        go: "WithheldStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The identity of ENVOY_NOTIFICATIONS of the first GitHub source the partition withholds with repository_withheld while no source-evidence cut entry is valid; absent, with withheld_seq, before any.",
      },
      {
        name: "withheld_seq",
        go: "WithheldSeq",
        type: seq(1),
        optional: true,
        doc: "That source's sequence under withheld_stream_id.",
      },
      {
        name: "presence_stream_id",
        go: "PresenceStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The identity of KV_envoy_presence, its envoy_stream_id, that presence_seq is a sequence of; absent, with presence_seq, before the partition's presence reader read the bucket.",
      },
      {
        name: "presence_seq",
        go: "PresenceSeq",
        type: seq(0),
        optional: true,
        doc: "The last sequence of KV_envoy_presence the partition's presence reader took whose presence the state of this batch applies; 0 before the first. A successor resets the reader to the sequence after it, and resets it as with no checkpoint where the bucket's identity is no longer presence_stream_id.",
      },
      {
        name: "positions_stream_id",
        go: "PositionsStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The identity of KV_envoy_session_positions, its envoy_stream_id, that positions_seq is a sequence of; absent, with positions_seq, before the partition's positions reader read the bucket.",
      },
      {
        name: "positions_seq",
        go: "PositionsSeq",
        type: seq(0),
        optional: true,
        doc: "The last sequence of KV_envoy_session_positions the partition's positions reader took and weighed into the receipt series by the time of this batch. A successor resets the reader to the sequence after it, and resets it as with no checkpoint where the bucket's identity is no longer positions_stream_id.",
      },
    ],
  },
  FanoutNonce: {
    kind: "record",
    doc: "The value of envoy_fanout's key nonce.<partition>.<copy id>: a re-store of the copy or marker whose id the key names, whose store was answered as a duplicate of a message that was not its own, so the partition's owner stores it again under its id and this nonce. The owner creates the key before that store again, an owner that recovers the partition reads it and stores the copy or marker again under the same nonce, and the owner deletes it once a checkpoint it committed reaches settle_seq. Each nonce has a key of its own, so no count of them stalls a partition.",
    fields: [
      {
        name: "nonce",
        go: "Nonce",
        type: { of: "random_id" },
        doc: "The nonce after the id in the re-store's Nats-Msg-Id.",
      },
      {
        name: "settle_seq",
        go: "SettleSeq",
        type: seq(1),
        doc: "The source sequence the partition's checkpoint reaches once the source whose processing owed the re-store has settled: that source's own sequence where the write names it, and never below one above the checkpoint in force when the nonce was recorded. The owner deletes the key once a checkpoint it committed reaches it.",
      },
    ],
  },
  FanoutContextState: {
    kind: "record",
    together: [["hold_stream_id", "hold_seq"]],
    doc: "The value of envoy_fanout's key context.<partition>.<sid>.<ctx>, or the router's private key routing.router.<sid>.<ctx>: the head in force of the context's head key in envoy_context_records at the writer's checkpoint (the change in force, the registration's cut, the retirement in force, the digests of the accepted and followed topics and the number of authority parts), the revision and epoch of the newest head read, the context's absence clock, and the hold position of a session hold that this context began. It holds digests and a count, never a topic's text or the authority's bytes, which the reader loads from envoy_context_records, no follow history and no hold cause, which an owner derives again at each activation.",
    fields: [
      {
        name: "status",
        go: "Status",
        type: { of: "enum", list: "context_status" },
        doc: "What the head in force says of the context.",
      },
      {
        name: "change",
        go: "Change",
        type: { of: "random_id" },
        doc: "The id of the change in force: a later head whose newest change is this one (a confirmation, a collection record, or the same head a restore stores again) takes no effect.",
      },
      {
        name: "cut",
        go: "Cut",
        type: seq(1),
        optional: true,
        doc: "The registration in force's cut, its registration_seq: the sequence in ENVOY_NOTIFICATIONS at which its commit's sourced head landed. Absent from a held value whose head the owner has not put in force: the head at the hold position, which it could not resolve, whose status, change, revision, epoch, parts and topics the value then holds.",
      },
      {
        name: "retired_seq",
        go: "RetiredSeq",
        type: seq(1),
        optional: true,
        doc: "The sequence in ENVOY_NOTIFICATIONS of the retirement in force, at which it took effect; absent while no retirement is in force.",
      },
      {
        name: "revision",
        go: "Revision",
        type: seq(1),
        doc: "The head key's revision that the newest head the owner read holds, which a retirement request names.",
      },
      {
        name: "epoch",
        go: "Epoch",
        type: seq(1),
        doc: "The epoch of the bucket's source that stored that head: a head of an earlier epoch is a record from before that restore.",
      },
      {
        name: "parts",
        go: "Parts",
        type: seq(1),
        doc: "The number of the context's authority parts, <ckey>.authority.<n> for each n below it, whose concatenation hashes to ctx and holds the context's scope, read_only and projects.",
      },
      {
        name: "accepted",
        go: "Accepted",
        type: {
          of: "list",
          item: { of: "digest" },
          minItems: 0,
          maxItems: FANOUT_LIMITS.context_topics,
          sorted: true,
        },
        doc: "The digest of each topic of the registration in force's accepted set, each once and in ascending order, at most FanoutContextTopicsMax.",
      },
      {
        name: "follows",
        go: "Follows",
        type: {
          of: "list",
          item: { of: "digest" },
          minItems: 0,
          maxItems: FANOUT_LIMITS.context_topics,
          sorted: true,
        },
        doc: "The digest of each topic the head in force follows, each once and in ascending order, at most FanoutContextTopicsMax; the owner reads each one's text from its key <ckey>.topic.<digest>.",
      },
      {
        name: "presence_at",
        go: "PresenceAt",
        type: { of: "time" },
        optional: true,
        doc: "The stored time of the session's last presence record the owner read; absent before any.",
      },
      {
        name: "absence_ms",
        go: "AbsenceMs",
        type: seq(0),
        doc: "The absence clock: milliseconds of stream time the session has been absent while an owner was active, paused across owner outages; at 72 hours the owner requests the context's retirement.",
      },
      {
        name: "hold_stream_id",
        go: "HoldStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The identity of ENVOY_NOTIFICATIONS that hold_seq is a sequence of; absent, with hold_seq, while this context began no hold of its session that is still stored.",
      },
      {
        name: "hold_seq",
        go: "HoldSeq",
        type: seq(1),
        optional: true,
        doc: "The context's hold position: the earliest source of its session that the hold this context began holds back, or the stream's first retained source once retention passed it and its retention gap is written. The session's copies and markers are written again from the lowest such position of its contexts, in order, when the hold ends; the owner writes it in the checkpoint batch that first passes it and removes it only in the checkpoint batch stored after the hold's drain has caught up and every source the drain read has settled.",
      },
      {
        name: "hold_at",
        go: "HoldAt",
        type: { of: "time" },
        optional: true,
        doc: "When the hold this context began started: the earliest start of its causes on this context, kept across restarts and takeovers until the hold position is removed.",
      },
    ],
  },
  FanoutAuthorityState: {
    kind: "record",
    maxBytes: FANOUT_AUTHORITY_STATE_MAX_BYTES,
    together: [
      ["pass_seq", "pass_at"],
      ["floor_visibility", "floor_revision"],
    ],
    doc: "The value of envoy_fanout's key authority.<partition>.<project>: one project's repository keys in force and its last successful pass, as the partition's owner read them from the authority change and pass records at its own source position, so each partition's state matches its own checkpoint, and, on partition 0, the project's visibility floor, which its authority writer stores before the pass record that carries the line and which no restore of ENVOY_NOTIFICATIONS rolls back. It holds no other project's set. Its encoding is at most FanoutAuthorityStateMaxBytes, which bounds its keys, and the encoder refuses a longer one.",
    fields: [
      {
        name: "project",
        go: "Project",
        type: { of: "project" },
        doc: "The project, which the key names too.",
      },
      {
        name: "keys",
        go: "Keys",
        type: { of: "list", item: { of: "authority_key" }, minItems: 0, sorted: true },
        doc: "Each repository key whose set in force names the project, each once and in ascending order.",
      },
      {
        name: "pass_seq",
        go: "PassSeq",
        type: seq(1),
        optional: true,
        doc: "The sequence in ENVOY_NOTIFICATIONS of the last pass record that names the project read; absent before any.",
      },
      {
        name: "pass_at",
        go: "PassAt",
        type: { of: "time" },
        optional: true,
        doc: "That pass record's covered time (covered_at), which the authority rule's freshness reads.",
      },
      {
        name: "floor_visibility",
        go: "FloorVisibility",
        type: { of: "enum", list: "project_visibility" },
        optional: true,
        doc: "On partition 0, the visibility of the highest line of the project the authority writer wrote in a pass record, with floor_revision; absent before any.",
      },
      {
        name: "floor_revision",
        go: "FloorRevision",
        type: seq(0),
        optional: true,
        doc: "That line's visibility_revision: no line the writer writes later is below it.",
      },
      {
        name: "emptied_revision",
        go: "EmptiedRevision",
        type: seq(0),
        optional: true,
        doc: "The revision of the public line the writer empties while Dispatch answers the project private or closing below it: the writer's lines name no visibility until Dispatch answers at or above it. Absent while no line is emptied.",
      },
    ],
  },
  FanoutLiveness: {
    kind: "record",
    doc: "The value of the liveness bucket's key <partition>: the owner that renews it every two seconds, under the bucket's seven-second age, so a readiness report knows each partition's owner is alive.",
    fields: [holder, term],
  },
  FanoutWake: {
    kind: "record",
    doc: "The value of envoy_fanout's key wake.<partition>.<h>, h the lowercase hexadecimal SHA-256 of the session id: the wakes the partition's owner owes the session and could not send while ENVOY_NOTIFICATIONS refused them, one for each project, each on that project's own wake lane. The owner writes it in the batch that acknowledges the source that owed the wake, sends each wake once the stream takes it, takes its entry out once the wake is stored, and deletes the key once it holds none. No other component reads it.",
    fields: [
      {
        name: "session",
        go: "Session",
        type: { of: "session" },
        doc: "The session the wakes are owed to.",
      },
      {
        name: "source_stream_id",
        go: "SourceStreamID",
        type: { of: "stream_id" },
        doc: "The identity of ENVOY_NOTIFICATIONS that each wake's source_seq is a sequence of.",
      },
      {
        name: "wakes",
        go: "Wakes",
        type: {
          of: "list",
          item: { of: "object", shape: "FanoutOwedWake" },
          minItems: 1,
          maxItems: FANOUT_LIMITS.wake_projects,
          sorted: true,
          by: "project",
        },
        doc: "Each wake owed, one for each project, in ascending order of the projects, at most FanoutWakeProjectsMax.",
      },
    ],
  },
  FanoutOwedWake: {
    kind: "record_part",
    doc: "One wake a wake key keeps owed: the project whose own lane it goes to, its kind and the source whose copy owed it.",
    fields: [
      {
        name: "project",
        go: "Project",
        type: { of: "project" },
        doc: "The project whose own wake lane the wake goes to.",
      },
      {
        name: "kind",
        go: "Kind",
        type: { of: "enum", list: "wake_kind" },
        doc: "The wake's kind: followed_topic for a copy of a topic, which names the copy's subject, and agent_message for a copy of a message sent to the session, which names none.",
      },
      {
        name: "source_seq",
        go: "SourceSeq",
        type: seq(1),
        doc: "The sequence in ENVOY_NOTIFICATIONS of the source whose copy owed the wake, from which the owner reads the copy's subject when it sends the wake.",
      },
    ],
  },
} as const satisfies Record<string, FanoutShape>;

export type FanoutShapeName = keyof typeof FANOUT_SHAPES;

/** Every fan-out record stored on its own, each with its committed vector
 *  testdata/fanout/<type>.json. */
export const FANOUT_WIRE_TYPES = [
  "FanoutOwner",
  "FanoutFence",
  "FanoutCheckpoint",
  "FanoutNonce",
  "FanoutContextState",
  "FanoutAuthorityState",
  "FanoutLiveness",
  "FanoutWake",
] as const satisfies readonly FanoutShapeName[];
export type FanoutWireTypeName = (typeof FANOUT_WIRE_TYPES)[number];

/** The fields a reader kept and does not know, by name, each as its JSON text with no white space
 *  outside its strings. */
export type FanoutUnknown = Readonly<Record<string, string>>;

interface Kept {
  readonly unknown?: FanoutUnknown;
}

export interface FanoutOwner extends Kept {
  readonly term: number;
  readonly holder: string;
  readonly phase: FanoutPhase;
  readonly copy_fence_seq: number;
  readonly mailbox_fence_seq: number;
  readonly control_fence_seq?: number;
  readonly damaged?: FanoutDamage;
  readonly gate?: FanoutGate;
}

export interface FanoutDamage extends Kept {
  readonly kind: FanoutDamageKind;
  readonly stream: FanoutDamageStream;
  readonly stream_id: string;
  readonly seq: number;
}

export interface FanoutGate extends Kept {
  readonly marks_stream_id: string;
  readonly fanout_stream_id: string;
  readonly reconcile_gen: number;
  readonly held_sessions: number;
  readonly term: number;
}

export interface FanoutFence extends Kept {
  readonly term: number;
  readonly holder: string;
  readonly phase: FanoutPhase;
  readonly fence_seq: number;
}

export interface FanoutCheckpoint extends Kept {
  readonly source_stream_id: string;
  readonly source_seq: number;
  readonly mailbox_stream_id: string;
  readonly covered_copy_seq?: number;
  readonly recovery_id?: string;
  readonly restored_through?: number;
  readonly cut_stream_id?: string;
  readonly cut_seq?: number;
  readonly pass_stream_id?: string;
  readonly pass_control_stream_id?: string;
  readonly last_pass_seq?: number;
  readonly last_pass_at?: string;
  readonly ends_frontier_at?: string;
  readonly lowest_held_stream_id?: string;
  readonly lowest_held_seq?: number;
  readonly unlinked_stream_id?: string;
  readonly unlinked_seq?: number;
  readonly withheld_stream_id?: string;
  readonly withheld_seq?: number;
  readonly presence_stream_id?: string;
  readonly presence_seq?: number;
  readonly positions_stream_id?: string;
  readonly positions_seq?: number;
}

export interface FanoutNonce extends Kept {
  readonly nonce: string;
  readonly settle_seq: number;
}

export interface FanoutContextState extends Kept {
  readonly status: FanoutContextStatus;
  readonly change: string;
  readonly cut?: number;
  readonly retired_seq?: number;
  readonly revision: number;
  readonly epoch: number;
  readonly parts: number;
  readonly accepted: readonly string[];
  readonly follows: readonly string[];
  readonly presence_at?: string;
  readonly absence_ms: number;
  readonly hold_stream_id?: string;
  readonly hold_seq?: number;
  readonly hold_at?: string;
}

export interface FanoutAuthorityState extends Kept {
  readonly project: string;
  readonly keys: readonly string[];
  readonly pass_seq?: number;
  readonly pass_at?: string;
  readonly floor_visibility?: (typeof PROJECT_VISIBILITIES)[number];
  readonly floor_revision?: number;
  readonly emptied_revision?: number;
}

export interface FanoutLiveness extends Kept {
  readonly holder: string;
  readonly term: number;
}

export interface FanoutWake extends Kept {
  readonly session: string;
  readonly source_stream_id: string;
  readonly wakes: readonly FanoutOwedWake[];
}

export interface FanoutOwedWake extends Kept {
  readonly project: string;
  readonly kind: FanoutWakeKind;
  readonly source_seq: number;
}

/** Each fan-out record by its name, which `decodeFanout` and `encodeFanout` take. */
export interface FanoutWireTypes {
  FanoutOwner: FanoutOwner;
  FanoutFence: FanoutFence;
  FanoutCheckpoint: FanoutCheckpoint;
  FanoutNonce: FanoutNonce;
  FanoutContextState: FanoutContextState;
  FanoutAuthorityState: FanoutAuthorityState;
  FanoutLiveness: FanoutLiveness;
  FanoutWake: FanoutWake;
}

/** One field of the wake report: its JSON name, its Go name, a text, a time in epoch milliseconds
 *  or a flag, whether a report may leave it out, and what it holds. */
export interface WakeReportField {
  readonly name: string;
  readonly go: string;
  readonly type: "text" | "millis" | "flag";
  readonly optional?: true;
  readonly doc: string;
}

/** The wake report's fields, in the order a report is written. A report leaves out each optional
 *  field it does not hold. */
export const WAKE_REPORT_FIELDS: readonly WakeReportField[] = [
  { name: "kind", go: "Kind", type: "text", doc: "The report's kind (WakeReportKinds)." },
  {
    name: "role",
    go: "Role",
    type: "text",
    optional: true,
    doc: "A role_message report's role token, the claim token a Legion role topic is named by.",
  },
  {
    name: "session",
    go: "Session",
    type: "text",
    optional: true,
    doc: "An agent_message or followed_topic report's session.",
  },
  {
    name: "topic",
    go: "Topic",
    type: "text",
    optional: true,
    doc: "A followed_topic report's followed subject.",
  },
  {
    name: "at",
    go: "At",
    type: "millis",
    doc: "The reporter's own clock in epoch milliseconds, which the daemon measures a wake against, since the stream's store time is the NATS server's clock.",
  },
  {
    name: "kept",
    go: "Kept",
    type: "flag",
    optional: true,
    doc: "A role_message report's mark that the listener stored the role message's copy before it reported, as its sweep's report of a kept lane does; fan-out's reports carry none.",
  },
  {
    name: "service",
    go: "Service",
    type: "text",
    optional: true,
    doc: "The logical identity of the service that reports, such as envoy-fanout, on a report of a service other than the listener; the listener's reports carry none.",
  },
];

/** A wake report on `notifications.legion.wake`. */
export interface WakeReport {
  readonly kind: string;
  readonly role?: string;
  readonly session?: string;
  readonly topic?: string;
  readonly at: number;
  readonly kept?: boolean;
  readonly service?: string;
}

/** Go's zero time, which a Go value writes for no time at all. */
const GO_ZERO_TIME = "0001-01-01T00:00:00Z";

type Fields = Record<string, unknown>;

class FanoutRefused extends Error {}

function fail(what: string, reason: string): never {
  throw new FanoutRefused(`${what}: ${reason}`);
}

/** Whether `key` is a repository's authority key: two subject tokens joined by `.`, whose
 *  authority subject keeps SUBJECT_MAX_BYTES. */
function isAuthorityKey(key: string): boolean {
  const tokens = key.split(".");
  return (
    tokens.length === 2 &&
    tokens.every(isSubjectToken) &&
    utf8Bytes(ENVOY_AUTHORITY_RECORD_PREFIX + key) <= SUBJECT_MAX_BYTES
  );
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

const BLANK = " \t\n\r";

/** The end of the JSON string that opens at `at` in `text`, past its closing quote. */
function stringEnd(text: string, at: number): number {
  let i = at + 1;
  while (text[i] !== '"') i += text[i] === "\\" ? 2 : 1;
  return i + 1;
}

/** The end of the JSON value that opens at `at` in `text`, which readNativeJson took. */
function valueEnd(text: string, at: number): number {
  const opener = text[at];
  if (opener === '"') return stringEnd(text, at);
  if (opener !== "{" && opener !== "[") {
    let i = at;
    while (i < text.length && !`,]}${BLANK}`.includes(text[i] as string)) i++;
    return i;
  }
  let depth = 0;
  let i = at;
  for (;;) {
    const character = text[i];
    if (character === '"') {
      i = stringEnd(text, i);
      continue;
    }
    if (character === "{" || character === "[") depth++;
    if (character === "}" || character === "]") depth--;
    i++;
    if (depth === 0) return i;
  }
}

function skipBlank(text: string, at: number): number {
  let i = at;
  while (i < text.length && BLANK.includes(text[i] as string)) i++;
  return i;
}

/** Each member of the JSON object `text`, which readNativeJson took, as its name and its value's
 *  text; the last of a repeated name, as JSON.parse and encoding/json keep it. */
function rawMembers(what: string, text: string): Map<string, string> {
  let at = skipBlank(text, 0);
  if (text[at] !== "{") fail(what, "not a JSON object");
  const members = new Map<string, string>();
  at = skipBlank(text, at + 1);
  if (text[at] === "}") return members;
  for (;;) {
    at = skipBlank(text, at);
    const nameEnd = stringEnd(text, at);
    const name = JSON.parse(text.slice(at, nameEnd)) as string;
    at = skipBlank(text, nameEnd) + 1;
    const start = skipBlank(text, at);
    at = valueEnd(text, start);
    members.delete(name);
    members.set(name, text.slice(start, at));
    at = skipBlank(text, at);
    if (text[at++] === "}") return members;
  }
}

/** Each item of the JSON array `text`, which readNativeJson took, as its text. */
function rawItems(what: string, text: string): string[] {
  let at = skipBlank(text, 0);
  if (text[at] !== "[") fail(what, "not a list");
  const items: string[] = [];
  at = skipBlank(text, at + 1);
  if (text[at] === "]") return items;
  for (;;) {
    const start = skipBlank(text, at);
    at = valueEnd(text, start);
    items.push(text.slice(start, at));
    at = skipBlank(text, at);
    if (text[at++] === "]") return items;
  }
}

/** `text`, valid JSON, with the white space outside its strings removed, as encoding/json's
 *  Compact writes it. */
function compactJson(text: string): string {
  let out = "";
  let at = 0;
  while (at < text.length) {
    const character = text[at] as string;
    if (character === '"') {
      const end = stringEnd(text, at);
      out += text.slice(at, end);
      at = end;
    } else {
      if (!BLANK.includes(character)) out += character;
      at++;
    }
  }
  return out;
}

/** The value of one field, read from its JSON text by its type. */
function decodeValue(what: string, type: FanoutFieldType, raw: string): unknown {
  if (type.of === "object") return decodeShape(what, type.shape, raw);
  if (type.of === "list") {
    const items = rawItems(what, raw);
    const max = type.maxItems ?? Number.POSITIVE_INFINITY;
    if (items.length < type.minItems || items.length > max) {
      fail(what, `not a list of ${type.minItems} to ${max} items`);
    }
    const values = items.map((item, i) => decodeValue(`${what}[${i}]`, type.item, item));
    const keys = values.map((value) =>
      type.by === undefined ? (value as string) : ((value as Fields)[type.by] as string)
    );
    for (let i = 1; i < keys.length; i++) {
      if (type.sorted && compareUTF8(keys[i - 1] as string, keys[i] as string) >= 0) {
        fail(what, "not each once in ascending order");
      }
    }
    if (new Set(keys).size !== keys.length) fail(what, "names an item twice");
    return values;
  }
  const value = readNativeJson(raw);
  const text = (valid: (text: string) => boolean, rule: string): string => {
    if (typeof value !== "string" || !valid(value)) fail(what, `not ${rule}`);
    return value;
  };
  switch (type.of) {
    case "seq":
      if (!isWholeNumber(value, JSON_SEQUENCE_MAX) || value < type.min) {
        fail(what, `not a whole number from ${type.min} to ${JSON_SEQUENCE_MAX}`);
      }
      return value;
    case "holder":
      return text((t) => FANOUT_HOLDER_PATTERN.test(t), "a holder");
    case "stream_id":
      return text(isStreamId, "a stream identity");
    case "session":
      return text(isNativeSessionId, "a session id of the native path");
    case "text":
      return text(
        (t) =>
          t !== "" &&
          isWellFormedText(t) &&
          !hasControlCharacter(t) &&
          utf8Bytes(t) <= type.maxBytes,
        `non-empty text of at most ${type.maxBytes} bytes with no control character`
      );
    case "time":
      return text(
        (t) => t !== GO_ZERO_TIME && parseCanonicalTime(t) !== undefined,
        "a canonical RFC 3339 time in UTC"
      );
    case "digest":
      return text(isDigestHex, "a digest of 64 lowercase hexadecimal characters");
    case "project":
      return text((t) => PROJECT_KEY_PATTERN.test(t), "a project key");
    case "authority_key":
      return text(isAuthorityKey, "a repository's authority key");
    case "random_id":
      return text(isRandomId, "128 random bits as 32 lowercase hexadecimal characters");
    case "enum": {
      const list = FANOUT_CLOSED_LISTS[type.list];
      return text((t) => list.includes(t), `one of ${list.join(", ")}`);
    }
  }
}

/** The fields of the object `raw` that `shapeName` declares, each read by its type, and the fields
 *  it does not know, kept; then its shape's rule. */
function decodeShape(what: string, shapeName: string, raw: string): Fields {
  const shape = (FANOUT_SHAPES as Record<string, FanoutShape>)[shapeName];
  if (shape === undefined) throw new Error(`no fan-out shape ${shapeName}`);
  const members = rawMembers(what, raw);
  const out: Fields = {};
  for (const field of shape.fields) {
    const value = members.get(field.name);
    if (value === undefined) {
      if (field.optional) continue;
      fail(what, `missing field ${field.name}`);
    }
    out[field.name] = decodeValue(`${what} ${field.name}`, field.type, value);
  }
  for (const group of shape.together ?? []) {
    const held = group.filter((name) => name in out).length;
    if (held !== 0 && held !== group.length) fail(what, `holds some of ${group.join(", ")}`);
  }
  for (const rule of shape.heldWhen ?? []) {
    const want = out[rule.field] === rule.word;
    if (rule.fields.some((name) => name in out !== want)) {
      fail(
        what,
        `holds ${rule.fields.join(" and ")} where ${rule.field} is not ${rule.word}, or lacks one where it is`
      );
    }
  }
  const known = new Set(shape.fields.map((field) => field.name));
  const unknown: Record<string, string> = {};
  for (const [name, value] of members) {
    if (!known.has(name)) unknown[name] = compactJson(value);
  }
  if (Object.keys(unknown).length > 0) out.unknown = unknown;
  return out;
}

/**
 * The fan-out record of type `type` that JSON `text` holds, with each field it does not know kept
 * in `unknown`. Throws for text its type refuses: not one JSON object, a missing or malformed
 * field, a value past its bound, some but not all of a group of fields that come together, a group
 * of fields held where its enum field does not hold its word or lacking where it does, and an
 * encoding past its type's bound.
 */
export function decodeFanout<K extends FanoutWireTypeName>(
  type: K,
  text: string
): FanoutWireTypes[K] {
  const shape: FanoutShape = FANOUT_SHAPES[type];
  if (shape.maxBytes !== undefined && utf8Bytes(text) > shape.maxBytes) {
    fail(type, `an encoding longer than ${shape.maxBytes} bytes`);
  }
  try {
    readNativeJson(text);
  } catch (error) {
    fail(type, `not JSON: ${(error as Error).message}`);
  }
  return decodeShape(type, type, text) as unknown as FanoutWireTypes[K];
}

function jsonText(text: string): string {
  if (!isWellFormedText(text)) throw new TypeError("a JSON string holds a lone surrogate");
  return JSON.stringify(text);
}

function encodeValue(type: FanoutFieldType, value: unknown): string {
  switch (type.of) {
    case "seq":
      if (!isWholeNumber(value, JSON_SEQUENCE_MAX)) {
        throw new RangeError(
          `${String(value)} is not a whole number from 0 to ${JSON_SEQUENCE_MAX}`
        );
      }
      return String(value);
    case "object":
      return encodeShape(type.shape, value);
    case "list":
      if (!Array.isArray(value)) throw new TypeError("not a list");
      return `[${value.map((item) => encodeValue(type.item, item)).join(",")}]`;
    default:
      if (typeof value !== "string") throw new TypeError("not a string");
      return jsonText(value);
  }
}

function encodeShape(shapeName: string, value: unknown): string {
  const shape = (FANOUT_SHAPES as Record<string, FanoutShape>)[shapeName] as FanoutShape;
  const fields = value as Fields;
  const parts: string[] = [];
  for (const field of shape.fields) {
    const item = fields[field.name];
    if (item === undefined) {
      if (field.optional) continue;
      throw new TypeError(`${shapeName}: missing field ${field.name}`);
    }
    parts.push(`${jsonText(field.name)}:${encodeValue(field.type, item)}`);
  }
  const unknown = (fields.unknown ?? {}) as FanoutUnknown;
  for (const name of Object.keys(unknown).sort(compareUTF8)) {
    if (shape.fields.some((field) => field.name === name)) {
      throw new TypeError(`${shapeName}: a kept field ${name} that the record declares`);
    }
    parts.push(`${jsonText(name)}:${unknown[name]}`);
  }
  return `{${parts.join(",")}}`;
}

/**
 * The JSON text of `value`, a fan-out record of type `type`: its fields in table order, each as
 * `JSON.stringify` writes it, then each field it kept and does not know, in ascending order of the
 * UTF-8 bytes of their names. It refuses what `decodeFanout` refuses, so `decodeFanout` takes back
 * what it writes.
 */
export function encodeFanout<K extends FanoutWireTypeName>(
  type: K,
  value: FanoutWireTypes[K]
): string {
  const text = encodeShape(type, value);
  decodeFanout(type, text);
  return text;
}
