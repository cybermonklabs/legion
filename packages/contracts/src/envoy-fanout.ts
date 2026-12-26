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

/** The writer a context's writer record names: a `drain`, the held session's writes again from its
 *  hold position, or a `backfill`, a registration's copies of the sources before it. */
export const FANOUT_WRITER_KINDS = ["drain", "backfill"] as const;
export type FanoutWriterKind = (typeof FANOUT_WRITER_KINDS)[number];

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

/** The kinds of gap marker a rebuild owes before any later copy (FanoutRebuildGap): `stream_replaced`,
 *  naming an identity of ENVOY_MAILBOXES a restore gave or one of ENVOY_NOTIFICATIONS a restore
 *  replaced, and `retention`, at the first source after the checkpoint that the stream no longer
 *  holds. */
export const FANOUT_REBUILD_GAP_KINDS = [
  "stream_replaced",
  "retention",
] as const satisfies readonly (typeof SESSION_GAP_KINDS)[number][];
export type FanoutRebuildGapKind = (typeof FANOUT_REBUILD_GAP_KINDS)[number];

/** The phases of a source's mailbox writes that the checkpoint's cursor names (FanoutCheckpoint's
 *  cursor_phase): `copy`, the source's copies and the withheld markers in their place, then each
 *  kind of marker the source owes, `registration`, `rebuild_complete` and `term`, and each gap
 *  marker by its gap kind. Each phase's writes go in ascending order of the SHA-256 of their
 *  mailbox subjects. */
export const FANOUT_CURSOR_PHASES = [
  "copy",
  "registration",
  "rebuild_complete",
  "term",
  "retention",
  "stream_replaced",
  "context_unknown",
] as const satisfies readonly (
  | "copy"
  | Exclude<(typeof MARKER_KINDS)[number], "gap">
  | (typeof SESSION_GAP_KINDS)[number]
)[];
export type FanoutCursorPhase = (typeof FANOUT_CURSOR_PHASES)[number];

/** The writers whose recorded point settles a nonce key (FanoutNonce's writer): `head`, the head's
 *  own writes, settled by the head cursor; `backfill`, a backfill's, settled by that backfill's
 *  progress; `rebuild`, the open rebuild's, settled by its progress; and `drain`, a held session's
 *  release drain, settled by that drain's progress. */
export const FANOUT_NONCE_WRITERS = ["head", "backfill", "rebuild", "drain"] as const;
export type FanoutNonceWriter = (typeof FANOUT_NONCE_WRITERS)[number];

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
  /** The restores whose rebuild_complete one rebuild owes (FanoutOpenRebuild), and a held session's
   *  owed end phase (FanoutContextState): the newest restore of each of ENVOY_NOTIFICATIONS,
   *  ENVOY_MAILBOXES and envoy_fanout's stream. An earlier restore on a stream's path owes none:
   *  the later one's rebuild takes its place. */
  rebuild_restores: 3,
  /** The gap markers one rebuild owes before any later copy (FanoutOpenRebuild): at most a
   *  stream_replaced marker for each of ENVOY_MAILBOXES and ENVOY_NOTIFICATIONS and a retention
   *  marker, whatever the number of restores, since a recovery walks every restore from the
   *  checkpoint's identities, which no commit moves until the rebuild ends. */
  rebuild_gaps: 3,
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
 *   ENVOY_NOTIFICATIONS, a stream identity of STREAM_ID_MAX_BYTES and a sequence.
 * - FanoutFence: a term, a holder, a phase and a fence sequence, every one at its longest.
 * - FanoutLiveness: a holder and a term, each at its longest.
 * - FanoutCheckpoint: eleven stream identities of STREAM_ID_MAX_BYTES each (the source, the
 *   mailboxes, the cut, the applied pass's two, the lowest held source, the first unlinked
 *   position, the first withheld source, both readers' buckets and the cursor's head source),
 *   fourteen sequences, a last pass time, a start wait time, the cursor's longest phase
 *   `rebuild_complete`, a mailbox hash of 64 characters and a recovery id of
 *   FANOUT_LIMITS.recovery_id_bytes bytes each one JSON writes as two; and an open rebuild at its
 *   longest: a stream identity, three sequences, its cursor's phase `rebuild_complete` and mailbox
 *   hash of 64 characters, a wait time, FANOUT_LIMITS.rebuild_restores recovery ids of that length
 *   and FANOUT_LIMITS.rebuild_gaps gaps, each the kind `stream_replaced`, a stream identity of
 *   STREAM_ID_MAX_BYTES and a sequence.
 * - FanoutNonce: a 32-character nonce, a settling sequence, its owning source's stream identity of
 *   STREAM_ID_MAX_BYTES and sequence, the phase `rebuild_complete`, a mailbox hash of 64
 *   characters, and its longest writer, `backfill` with its registration's stream identity of
 *   STREAM_ID_MAX_BYTES and sequence, each at its longest (a `drain` with its session hash of 64
 *   characters is shorter).
 * - FanoutContextState: the status `unknown` with the change whose record ends a start's unknown
 *   state (`unknown_until`), a change id, a cut, its registration marker's stream identity and
 *   registration origin of STREAM_ID_MAX_BYTES each and registration revision, a retirement
 *   sequence, a revision, an epoch and a count of authority parts, FANOUT_LIMITS.context_topics
 *   accepted and as many followed topic digests of 64 characters each, a presence time, an absence
 *   clock, a hold position of a stream identity of STREAM_ID_MAX_BYTES and a sequence with its
 *   hold time, an owed end phase of a stream identity of STREAM_ID_MAX_BYTES, a sequence and
 *   FANOUT_LIMITS.rebuild_restores recovery ids of FANOUT_LIMITS.recovery_id_bytes bytes each one
 *   JSON writes as two, and a writer record of the kind `backfill`, two stream identities of
 *   STREAM_ID_MAX_BYTES, three sequences and a settled time. It holds digests, never a topic's
 *   text or the authority's bytes, which an owner reads again from `envoy_context_records`.
 * - FanoutWake: a session id of ENVOY_NATIVE_SESSION_ID_MAX_BYTES, a stream identity of
 *   STREAM_ID_MAX_BYTES and FANOUT_LIMITS.wake_projects owed wakes, each a project key of
 *   PROJECT_KEY_MAX_BYTES, the kind `followed_topic` and a sequence. It stays within the 4,099 value
 *   bytes that envoy_fanout's wake-key capacity row counts for a key.
 */
export const FANOUT_OWNER_MAX_BYTES = 587;
export const FANOUT_FENCE_MAX_BYTES = 339;
export const FANOUT_LIVENESS_MAX_BYTES = 290;
export const FANOUT_CHECKPOINT_MAX_BYTES = 4510;
export const FANOUT_NONCE_MAX_BYTES = 439;
export const FANOUT_CONTEXT_STATE_MAX_BYTES = 37086;
export const FANOUT_WAKE_MAX_BYTES = 3990;

/**
 * The version of FanoutCheckpoint's codec, which fanoutread.CopiedThrough reads beside fan-out:
 * version 1, the first that ships, declares every pair the checkpoint holds, the lowest held
 * source's among them, and each later change of the codec raises it by one. Version 2 adds
 * pass_control_stream_id.
 */
export const FANOUT_CHECKPOINT_CODEC_VERSION = 2;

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
   *  once, or each object item's values of the `by` fields once together, and in ascending order of
   *  their UTF-8 bytes, field by field in `by`'s order, when sorted. */
  | {
      readonly of: "list";
      readonly item: FanoutFieldType;
      readonly minItems: number;
      readonly maxItems?: number;
      readonly sorted?: true;
      readonly by?: readonly string[];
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
  /** Groups of optional fields a value holds only where it holds the rule's field, which may
   *  stand alone (FanoutOnlyWith). */
  readonly onlyWith?: readonly FanoutOnlyWith[];
  /** Groups of optional fields a value may hold only where its field `field`, an enum, holds
   *  `word` (FanoutOnlyWhen). */
  readonly onlyWhen?: readonly FanoutOnlyWhen[];
  /** Pairs of sequence fields, the first required, a value holds with the first at most the second
   *  where it holds the second. */
  readonly ordered?: readonly (readonly [string, string])[];
  /** Groups of optional fields a value holds all of, or none of only where it holds the field
   *  `held` and lacks the field `lacks`. */
  readonly requiredUnless?: readonly FanoutRequiredUnless[];
  readonly doc: string;
  readonly fields: readonly FanoutField[];
}

/** A group of optional fields held exactly where one enum field holds one word (FanoutShape). */
export interface FanoutHeldWhen {
  readonly field: string;
  readonly word: string;
  readonly fields: readonly string[];
}

/** A group of optional fields held only where `field` is held, which may stand alone (FanoutShape). */
export interface FanoutOnlyWith {
  readonly field: string;
  readonly fields: readonly string[];
}

/** A group of optional fields held only where one enum field holds one word, which need not hold
 *  them there (FanoutShape). */
export interface FanoutOnlyWhen {
  readonly field: string;
  readonly word: string;
  readonly fields: readonly string[];
}

/** A group of optional fields a value holds all of, or none of where it holds one field and lacks
 *  another (FanoutShape). */
export interface FanoutRequiredUnless {
  readonly held: string;
  readonly lacks: string;
  readonly fields: readonly string[];
}

/** The closed lists a field may name, by the name the codecs and the generator read. */
export type FanoutClosedListName =
  | "phase"
  | "context_status"
  | "damage_kind"
  | "damage_stream"
  | "wake_kind"
  | "rebuild_gap_kind"
  | "cursor_phase"
  | "project_visibility"
  | "nonce_writer"
  | "writer_kind";

/** The words of each closed list a field names. */
export const FANOUT_CLOSED_LISTS: Record<FanoutClosedListName, readonly string[]> = {
  phase: FANOUT_PHASES,
  context_status: FANOUT_CONTEXT_STATUSES,
  damage_kind: FANOUT_DAMAGE_KINDS,
  damage_stream: FANOUT_DAMAGE_STREAMS,
  wake_kind: FANOUT_WAKE_KINDS,
  rebuild_gap_kind: FANOUT_REBUILD_GAP_KINDS,
  cursor_phase: FANOUT_CURSOR_PHASES,
  project_visibility: PROJECT_VISIBILITIES,
  nonce_writer: FANOUT_NONCE_WRITERS,
  writer_kind: FANOUT_WRITER_KINDS,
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
    doc: "The value of envoy_fanout's owner key owner.<partition>: the partition's owner, its phase, and the sequences of the fences it installed, which each of its copies, markers, control records and pass copies names in its publish condition: the copy fence, the mailbox fence and, for partition 0, the control fence. An owner writes it by compare-and-set on the key's revision, and its state batches carry that revision as their condition. An owner that stops at damage writes it so in the phase damaged, with its damaged record, before it stops; a replica that takes the slot then writes its own term and holder and keeps the phase damaged and the record in each write until a read finds the damage ended.",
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
      ["cursor_stream_id", "cursor_seq", "cursor_phase", "cursor_mailbox_hash"],
    ],
    doc: "The value of envoy_fanout's key checkpoint.<partition>: the last source of the partition every copy of which is stored, the identities it was read and copied under, the coverage position of its copies, the restore it last passed, the agent-input cut mapped to the current source identity, the newest authority pass record the partition applied, its lowest held source, its first unlinked position and first withheld source, the position of each of its readers of envoy_presence and envoy_session_positions, the rebuild its owner decided at a recovery from a restore until the rebuild has passed its boundary, the start of the owner's start wait, and the cursor of the head source's writes. Each position is a stream identity with a sequence, written in the same batch as the state it covers and compared only under its own identity. fanoutread.CopiedThrough reads it, with its lowest held source, to answer whether fan-out has copied every source at or below a sequence.",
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
        name: "open_copy_floor_seq",
        go: "OpenCopyFloorSeq",
        type: seq(1),
        optional: true,
        doc: "The lowest sequence in ENVOY_MAILBOXES under mailbox_stream_id of a copy that a writer still open has stored, a held session's drain, a backfill or a rebuild: set in the first batch after such a writer stores its first copy, kept by the next owner, and absent once the batch that settles the last such writer commits.",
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
      {
        name: "open_rebuild",
        go: "OpenRebuild",
        type: { of: "object", shape: "FanoutOpenRebuild" },
        optional: true,
        doc: "The rebuild the partition's owner decided at its last recovery from a restore (FanoutOpenRebuild), stored before the rebuild's first marker, in a batch whose checkpoint names the position before the restore, and kept by every commit until the rebuild has passed its through; then dropped, and recovery_id and restored_through name the restore passed. Absent outside a rebuild.",
      },
      {
        name: "start_wait_since",
        go: "StartWaitSince",
        type: { of: "time" },
        optional: true,
        doc: "When the owner's start wait began, on the clock of the owner that began it: the wait before any copy, at a start after a restore of envoy_context_records or below ENVOY_NOTIFICATIONS' first sequence, until each head value the start read has landed. An owner that recovers the partition before then keeps it, so no change of owner restarts the wait; envoy_fanout_landing_wait_seconds{wait=\"start\"} counts from it. Absent outside a start wait.",
      },
      {
        name: "cursor_stream_id",
        go: "CursorStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The identity of ENVOY_NOTIFICATIONS the head source is a sequence of: the source whose mailbox writes are under way, past every settled source, which cursor_seq names.",
      },
      {
        name: "cursor_seq",
        go: "CursorSeq",
        type: seq(1),
        optional: true,
        doc: "The head source: the sequence, under cursor_stream_id, of the source whose mailbox writes are under way.",
      },
      {
        name: "cursor_phase",
        go: "CursorPhase",
        type: { of: "enum", list: "cursor_phase" },
        optional: true,
        doc: "The phase of the head source's writes that holds its last confirmed write: copy for its copies and withheld markers, or the kind of a marker phase (FanoutCursorPhase). A source's phases go in the order the source owes them, and each phase's writes in ascending order of the SHA-256 of their mailbox subjects.",
      },
      {
        name: "cursor_mailbox_hash",
        go: "CursorMailboxHash",
        type: { of: "digest" },
        optional: true,
        doc: "The SHA-256 of the mailbox subject of the head source's last confirmed write in cursor_phase, as 64 lowercase hexadecimal characters. A successor skips every recipient of the head source at or below it in that phase, and every phase before it, and keeps the predecessor's decision there; a nonce key at or below the committed cursor is never needed again.",
      },
      {
        name: "backfill_through",
        go: "BackfillThrough",
        type: seq(1),
        optional: true,
        doc: "The cursor of the head source's backfill: the last retained source, under cursor_stream_id, that the backfill of the registration the head source is has copied. A successor resumes the backfill after it. Absent outside a backfill.",
      },
      {
        name: "retention_first_seq",
        go: "RetentionFirstSeq",
        type: seq(1),
        optional: true,
        doc: "The first sequence of the live retention gap the head source's writes name, under cursor_stream_id, as the owner read it live, so a successor names the same gap. Absent where the head source owes no retention gap.",
      },
    ],
  },
  FanoutOpenRebuild: {
    kind: "record_part",
    ordered: [
      ["after", "through"],
      ["after", "progress"],
    ],
    onlyWith: [
      { field: "progress", fields: ["progress_phase", "progress_mailbox_hash"] },
      { field: "progress_phase", fields: ["progress_mailbox_hash"] },
    ],
    doc: "The rebuild a partition's owner decided at a recovery from a restore, which the partition's checkpoint holds from before the rebuild's first marker until the rebuild has passed through: the identity of ENVOY_NOTIFICATIONS its bounds are sequences of, the source it starts after, the restore boundary, the restores whose rebuild_complete it owes, the gap markers it owes before any later copy and the start of the boundary's wait. An owner that recovers the partition before then, on any replica, keeps all of it and decides none of it again. A later restore replaces it with the later recovery's own decision, which keeps the replaced rebuild's wait_since while that rebuild's boundary was not read yet, and the restores it named write no rebuild_complete: a restore that gave a stream its identity under a recovery id it does not name, or another identity of ENVOY_NOTIFICATIONS than stream_id.",
    fields: [
      {
        name: "stream_id",
        go: "StreamID",
        type: { of: "stream_id" },
        doc: "The identity of ENVOY_NOTIFICATIONS when the recovery was read, which after and through are sequences of.",
      },
      {
        name: "after",
        go: "After",
        type: seq(0),
        doc: "The source the rebuild starts after.",
      },
      {
        name: "through",
        go: "Through",
        type: seq(0),
        optional: true,
        doc: "The restore boundary, absent until the owner has read it: ENVOY_NOTIFICATIONS' last sequence, read once every value envoy_context_records held when the rebuild started has landed in the stream, never below after. The owner copies every source in source order, rebuilt or new, while it waits, and stores rebuild_complete in each mailbox registered at through only once it has passed through. An owner that recovers the partition before through is stored reads it again.",
      },
      {
        name: "progress",
        go: "Progress",
        type: seq(0),
        optional: true,
        doc: "The source of the rebuild's last confirmed write under stream_id, as the owner's last commit during the rebuild names it; absent before any. Alone it says the whole source is settled, every copy and marker of it and of each source before it stored. With progress_phase, and with progress_mailbox_hash beside it, it is the rebuild's cursor: its last confirmed write is that source's write in that phase, to the mailbox of that hash where the hash is held, its writes going in hash order within a source. A commit during a rebuild in place names the source the owner had reached, which may lie above the rebuild's own reach, so an owner that recovers the partition resumes the rebuild after its cursor, never after the checkpoint's position, and owes no gap marker once progress is above after; the rebuild's nonce keys settle at the cursor.",
      },
      {
        name: "progress_phase",
        go: "ProgressPhase",
        type: { of: "enum", list: "cursor_phase" },
        optional: true,
        doc: "The phase of progress's writes that holds the rebuild's last confirmed write (FanoutCursorPhase); held only with progress.",
      },
      {
        name: "progress_mailbox_hash",
        go: "ProgressMailboxHash",
        type: { of: "digest" },
        optional: true,
        doc: "The SHA-256 of the mailbox subject of the rebuild's last confirmed write, as 64 lowercase hexadecimal characters; held only with progress_phase.",
      },
      {
        name: "wait_since",
        go: "WaitSince",
        type: { of: "time" },
        optional: true,
        doc: "When the restore boundary's wait began, on the clock of the owner that read the recovery: the time of the recovery read that decided this rebuild, or, where this rebuild replaced an open rebuild whose boundary was not read yet, that rebuild's wait_since. An owner that recovers the partition keeps it, so no change of owner restarts the wait; envoy_fanout_landing_wait_seconds{wait=\"boundary\"} counts from it until through is read. Absent in a rebuild decided before this field, whose wait counts from the recovering owner's own read.",
      },
      {
        name: "recovery_ids",
        go: "RecoveryIDs",
        type: {
          of: "list",
          item: { of: "text", maxBytes: FANOUT_LIMITS.recovery_id_bytes },
          minItems: 0,
          maxItems: FANOUT_LIMITS.rebuild_restores,
        },
        doc: "The recovery id of each restore whose rebuild_complete the rebuild owes, the newest of each stream's chain the recovery recovers from, each once, at most FanoutRebuildRestoresMax.",
      },
      {
        name: "gaps",
        go: "Gaps",
        type: {
          of: "list",
          item: { of: "object", shape: "FanoutRebuildGap" },
          minItems: 0,
          maxItems: FANOUT_LIMITS.rebuild_gaps,
          by: ["kind", "stream_id"],
        },
        doc: "Each gap marker the rebuild owes before any later copy, in the order it stores them, each kind of gap once for each stream identity, at most FanoutRebuildGapsMax.",
      },
    ],
  },
  FanoutRebuildGap: {
    kind: "record_part",
    doc: "One gap marker a rebuild owes before any later copy (FanoutOpenRebuild): its kind, the stream identity it names and the first sequence the gap may have lost. A stream_replaced marker that names another identity than ENVOY_MAILBOXES' goes also into the mailbox of each context of the partition whose head key holds a head.",
    fields: [
      {
        name: "kind",
        go: "Kind",
        type: { of: "enum", list: "rebuild_gap_kind" },
        doc: "The gap's kind.",
      },
      {
        name: "stream_id",
        go: "StreamID",
        type: { of: "stream_id" },
        doc: "The stream identity the marker names: the identity of ENVOY_MAILBOXES a restore gave or one of ENVOY_NOTIFICATIONS a restore replaced, and for a retention marker ENVOY_NOTIFICATIONS' identity at the recovery.",
      },
      {
        name: "first_seq",
        go: "FirstSeq",
        type: seq(1),
        doc: "The first sequence under stream_id that the gap may have lost.",
      },
    ],
  },
  FanoutNonce: {
    kind: "record",
    together: [["source_stream_id", "source_seq", "phase", "mailbox_hash"]],
    heldWhen: [
      { field: "writer", word: "drain", fields: ["writer_session_hash"] },
      { field: "writer", word: "backfill", fields: ["backfill_stream_id", "backfill_seq"] },
    ],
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
      {
        name: "source_stream_id",
        go: "SourceStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The identity of ENVOY_NOTIFICATIONS of the source that owns the re-store: the source whose write it is, which source_seq names.",
      },
      {
        name: "source_seq",
        go: "SourceSeq",
        type: seq(1),
        optional: true,
        doc: "The owning source's sequence under source_stream_id. The key is purgeable once the committed checkpoint's cursor is past the owning source, phase and mailbox_hash.",
      },
      {
        name: "phase",
        go: "Phase",
        type: { of: "enum", list: "cursor_phase" },
        optional: true,
        doc: "The phase of the owning source's writes the re-store is a write of (FanoutCursorPhase).",
      },
      {
        name: "mailbox_hash",
        go: "MailboxHash",
        type: { of: "digest" },
        optional: true,
        doc: "The SHA-256 of the re-store's mailbox subject, as 64 lowercase hexadecimal characters: its place in its phase's order.",
      },
      {
        name: "writer",
        go: "Writer",
        type: { of: "enum", list: "nonce_writer" },
        optional: true,
        doc: "The writer of the re-store, whose recorded point settles the key (FanoutNonceWriter): the head cursor for head, that backfill's progress for backfill, the open rebuild's progress for rebuild, and that session's drain progress for drain. A replay's or a rebuild in place's source can lie below the head cursor, so the owning source, phase and hash alone do not tell which point settles it.",
      },
      {
        name: "writer_session_hash",
        go: "WriterSessionHash",
        type: { of: "digest" },
        optional: true,
        doc: "The SHA-256 of the session id of the drain that writes the re-store, as 64 lowercase hexadecimal characters: a session has one drain, and mailbox_hash names the context; held exactly where writer is drain.",
      },
      {
        name: "backfill_stream_id",
        go: "BackfillStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The identity of ENVOY_NOTIFICATIONS of the registration whose backfill writes the re-store, which backfill_seq names: the head's backfill and each held session's drain can each hold a backfill open at once; held exactly where writer is backfill.",
      },
      {
        name: "backfill_seq",
        go: "BackfillSeq",
        type: seq(1),
        optional: true,
        doc: "The sequence of the registration whose backfill writes the re-store; held exactly where writer is backfill.",
      },
    ],
  },
  FanoutContextState: {
    kind: "record",
    onlyWhen: [{ field: "status", word: "unknown", fields: ["unknown_until"] }],
    together: [
      ["cut_stream_id", "registration_origin", "registration_revision"],
      ["hold_stream_id", "hold_seq"],
      ["rebuild_end_stream_id", "rebuild_end_seq", "rebuild_end_recovery_ids"],
      [
        "writer_kind",
        "writer_stream_id",
        "writer_start_seq",
        "writer_mailbox_stream_id",
        "writer_first_seq",
        "writer_last_seq",
      ],
    ],
    requiredUnless: [
      {
        held: "hold_seq",
        lacks: "cut",
        fields: ["status", "change", "revision", "epoch", "parts"],
      },
    ],
    doc: "The value of envoy_fanout's key context.<partition>.<sid>.<ctx>, or the router's private key routing.router.<sid>.<ctx>: the head in force of the context's head key in envoy_context_records at the writer's checkpoint (the change in force, the registration's cut, the retirement in force, the digests of the accepted and followed topics and the number of authority parts), the position and identity the registration's marker names, the revision and epoch of the newest head read, the context's absence clock, the hold position of a session hold that this context began, the end phase of a rebuild that its held session still owes, and the range the context's last drain or backfill wrote into its mailbox. A held, unread value, of a context whose head at its hold position the owner could not read, holds its hold position and none of status, change, cut, revision, epoch and parts. It holds digests and a count, never a topic's text or the authority's bytes, which the reader loads from envoy_context_records, no follow history and no hold cause, which an owner derives again at each activation.",
    fields: [
      {
        name: "status",
        go: "Status",
        type: { of: "enum", list: "context_status" },
        optional: true,
        doc: "What the head in force says of the context; absent only from a held, unread value.",
      },
      {
        name: "change",
        go: "Change",
        type: { of: "random_id" },
        optional: true,
        doc: "The id of the change in force: a later head whose newest change is this one (a confirmation, a collection record, or the same head a restore stores again) takes no effect. Absent only from a held, unread value.",
      },
      {
        name: "unknown_until",
        go: "UnknownUntil",
        type: { of: "random_id" },
        optional: true,
        doc: "The change whose record ends a start's unknown state: a start below ENVOY_NOTIFICATIONS' first sequence found the head changed within the stream's age, so the context's state is unknown from the first retained source until the record of this change, which puts the head key's value in force. Absent outside such a state, and held only where status is unknown.",
      },
      {
        name: "cut",
        go: "Cut",
        type: seq(1),
        optional: true,
        doc: "The registration in force's cut, its registration_seq: the sequence in ENVOY_NOTIFICATIONS at which its commit's sourced head landed. Absent from a held value whose head the owner has not put in force: the head at the hold position, which it could not resolve, whose status, change, revision, epoch, parts and topics the value then holds, or none of them where the owner could not read that head (a held, unread value).",
      },
      {
        name: "cut_stream_id",
        go: "CutStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The identity of ENVOY_NOTIFICATIONS that cut is a sequence of, in the partition's chain of recovery records: the identity whose registration stream the resolved pair names, or the registration record's own where the resolver gave no pair. With cut it is the position the registration's marker names: the cut always equals that marker's sequence, since a head that moves the cut of a registered context owes a marker at the new pair. Present, with registration_origin and registration_revision, only while the context is registered and its owner knows that marker exactly: from the marker the registration owed, or from a later head that carries the registration's identity revision and resolved pair. A value written before these fields lacks all three, as does a registered context whose first head an owner read lacked either, and a held value with no cut.",
      },
      {
        name: "registration_origin",
        go: "RegistrationOrigin",
        type: { of: "stream_id" },
        optional: true,
        doc: "The origin of the registration in force's identity (listenerwire.CatchupHeadIdentity), which the registration's marker id derives from.",
      },
      {
        name: "registration_revision",
        go: "RegistrationRevision",
        type: seq(1),
        optional: true,
        doc: "The revision of the registration in force's identity, its commit's first record's head-key revision where the head names none: with registration_origin, cut_stream_id and cut, what a rebuild needs to store the registration's marker again without the registration's record.",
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
        optional: true,
        doc: "The head key's revision that the newest head the owner read holds, which a retirement request names; absent only from a held, unread value.",
      },
      {
        name: "epoch",
        go: "Epoch",
        type: seq(1),
        optional: true,
        doc: "The epoch of the bucket's source that stored that head: a head of an earlier epoch is a record from before that restore. Absent only from a held, unread value.",
      },
      {
        name: "parts",
        go: "Parts",
        type: seq(1),
        optional: true,
        doc: "The number of the context's authority parts, <ckey>.authority.<n> for each n below it, whose concatenation hashes to ctx and holds the context's scope, read_only and projects; absent only from a held, unread value.",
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
      {
        name: "rebuild_end_stream_id",
        go: "RebuildEndStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The identity of ENVOY_NOTIFICATIONS that rebuild_end_seq is a sequence of.",
      },
      {
        name: "rebuild_end_seq",
        go: "RebuildEndSeq",
        type: seq(1),
        optional: true,
        doc: "The restore boundary of a rebuild whose end phase this context's held session still owes. Its release writes, in source order, the held copies up to the boundary, the registration marker that cut_stream_id, cut, registration_origin and registration_revision name, which the core does not change while the session is held, a rebuild_complete marker of each of rebuild_end_recovery_ids in their order, then the later copies. Present, with rebuild_end_stream_id and rebuild_end_recovery_ids, only while the end phase is owed: the batch that records the stored rebuild_complete markers removes it, a later restore's rebuild moves it to its own boundary, and its absence owes nothing.",
      },
      {
        name: "rebuild_end_recovery_ids",
        go: "RebuildEndRecoveryIDs",
        type: {
          of: "list",
          item: { of: "text", maxBytes: FANOUT_LIMITS.recovery_id_bytes },
          minItems: 1,
          maxItems: FANOUT_LIMITS.rebuild_restores,
        },
        optional: true,
        doc: "The recovery id of each restore whose rebuild_complete marker the owed end phase writes, the newest of each restored stream's chain, as a mailbox not held gets them: each once, in the order the rebuild stores them, at most FanoutRebuildRestoresMax. A later restore of a stream replaces its chain's id, and a restore of another stream adds its own.",
      },
      {
        name: "writer_kind",
        go: "WriterKind",
        type: { of: "enum", list: "writer_kind" },
        optional: true,
        doc: "The writer whose range the record names: drain, the session's writes again from its hold position, or backfill, the registration's copies of the sources before it. Absent, with the rest of the record, before such a writer stored a write into this context's mailbox, and once a key written 96 hours after the writer settled drops it.",
      },
      {
        name: "writer_stream_id",
        go: "WriterStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The identity of ENVOY_NOTIFICATIONS that writer_start_seq is a sequence of.",
      },
      {
        name: "writer_start_seq",
        go: "WriterStartSeq",
        type: seq(1),
        optional: true,
        doc: "The source the writer started from: a drain's hold position, or the backfill's registration. A recovery decides this context alone again from it.",
      },
      {
        name: "writer_mailbox_stream_id",
        go: "WriterMailboxStreamID",
        type: { of: "stream_id" },
        optional: true,
        doc: "The identity of ENVOY_MAILBOXES that writer_first_seq and writer_last_seq are sequences of.",
      },
      {
        name: "writer_first_seq",
        go: "WriterFirstSeq",
        type: seq(1),
        optional: true,
        doc: "The first acknowledged sequence in ENVOY_MAILBOXES of a write of the writer into this context's mailbox: a recovery reads this context's kept copies from it.",
      },
      {
        name: "writer_last_seq",
        go: "WriterLastSeq",
        type: seq(1),
        optional: true,
        doc: "The last acknowledged sequence in ENVOY_MAILBOXES of a write of the writer into this context's mailbox: a restore whose restored_through is below it lost a write of the writer.",
      },
      {
        name: "writer_settled_at",
        go: "WriterSettledAt",
        type: { of: "time" },
        optional: true,
        doc: "When the batch that settled the writer committed, by the owner's clock; absent while the writer is open. A key the owner writes 96 hours after it drops the record.",
      },
    ],
  },
  FanoutAuthorityState: {
    kind: "record",
    maxBytes: FANOUT_AUTHORITY_STATE_MAX_BYTES,
    together: [
      ["pass_seq", "pass_at"],
      ["pass_visibility", "pass_visibility_revision", "pass_visibility_at"],
      ["floor_visibility", "floor_revision"],
    ],
    doc: "The value of envoy_fanout's key authority.<partition>.<project>: one project's repository keys in force, its last successful pass and its visibility in force, as the partition's owner read them from the authority change and pass records at its own source position, so each partition's state matches its own checkpoint, and, on partition 0, the project's visibility floor, which its authority writer stores before the pass record that carries the line and which no restore of ENVOY_NOTIFICATIONS rolls back. It holds no other project's set. Its encoding is at most FanoutAuthorityStateMaxBytes, which bounds its keys, and the encoder refuses a longer one.",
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
        name: "pass_visibility",
        go: "PassVisibility",
        type: { of: "enum", list: "project_visibility" },
        optional: true,
        doc: "The project's visibility in force for this partition: the visibility of the newest trusted pass line for the project that the partition read, whatever that line's read of the project's repositories; absent where that line carries none, and after a pass under new identities of ENVOY_NOTIFICATIONS or ENVOY_CONTROL. Not partition 0's floor.",
      },
      {
        name: "pass_visibility_revision",
        go: "PassVisibilityRevision",
        type: seq(0),
        optional: true,
        doc: "The visibility_revision of that pass line, which only rises; present exactly where pass_visibility is.",
      },
      {
        name: "pass_visibility_at",
        go: "PassVisibilityAt",
        type: { of: "time" },
        optional: true,
        doc: "The covered time (covered_at) of that pass line's record, from which the visibility holds for the freshness window; present exactly where pass_visibility is. pass_at serves only a line that read the project's repositories.",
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
          by: ["project"],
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
}

export interface FanoutDamage extends Kept {
  readonly kind: FanoutDamageKind;
  readonly stream: FanoutDamageStream;
  readonly stream_id: string;
  readonly seq: number;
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
  readonly open_copy_floor_seq?: number;
  readonly recovery_id?: string;
  readonly restored_through?: number;
  readonly cut_stream_id?: string;
  readonly cut_seq?: number;
  readonly pass_stream_id?: string;
  readonly pass_control_stream_id?: string;
  readonly last_pass_seq?: number;
  readonly last_pass_at?: string;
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
  readonly open_rebuild?: FanoutOpenRebuild;
  readonly start_wait_since?: string;
  readonly cursor_stream_id?: string;
  readonly cursor_seq?: number;
  readonly cursor_phase?: FanoutCursorPhase;
  readonly cursor_mailbox_hash?: string;
  readonly backfill_through?: number;
  readonly retention_first_seq?: number;
}

export interface FanoutOpenRebuild extends Kept {
  readonly stream_id: string;
  readonly after: number;
  readonly through?: number;
  readonly progress?: number;
  readonly progress_phase?: FanoutCursorPhase;
  readonly progress_mailbox_hash?: string;
  readonly wait_since?: string;
  readonly recovery_ids: readonly string[];
  readonly gaps: readonly FanoutRebuildGap[];
}

export interface FanoutRebuildGap extends Kept {
  readonly kind: FanoutRebuildGapKind;
  readonly stream_id: string;
  readonly first_seq: number;
}

export interface FanoutNonce extends Kept {
  readonly nonce: string;
  readonly settle_seq: number;
  readonly source_stream_id?: string;
  readonly source_seq?: number;
  readonly phase?: FanoutCursorPhase;
  readonly mailbox_hash?: string;
  readonly writer?: FanoutNonceWriter;
  readonly writer_session_hash?: string;
  readonly backfill_stream_id?: string;
  readonly backfill_seq?: number;
}

export interface FanoutContextState extends Kept {
  readonly status?: FanoutContextStatus;
  readonly change?: string;
  readonly unknown_until?: string;
  readonly cut?: number;
  readonly cut_stream_id?: string;
  readonly registration_origin?: string;
  readonly registration_revision?: number;
  readonly retired_seq?: number;
  readonly revision?: number;
  readonly epoch?: number;
  readonly parts?: number;
  readonly accepted: readonly string[];
  readonly follows: readonly string[];
  readonly presence_at?: string;
  readonly absence_ms: number;
  readonly hold_stream_id?: string;
  readonly hold_seq?: number;
  readonly hold_at?: string;
  readonly rebuild_end_stream_id?: string;
  readonly rebuild_end_seq?: number;
  readonly rebuild_end_recovery_ids?: readonly string[];
  readonly writer_kind?: FanoutWriterKind;
  readonly writer_stream_id?: string;
  readonly writer_start_seq?: number;
  readonly writer_mailbox_stream_id?: string;
  readonly writer_first_seq?: number;
  readonly writer_last_seq?: number;
  readonly writer_settled_at?: string;
}

export interface FanoutAuthorityState extends Kept {
  readonly project: string;
  readonly keys: readonly string[];
  readonly pass_seq?: number;
  readonly pass_at?: string;
  readonly pass_visibility?: (typeof PROJECT_VISIBILITIES)[number];
  readonly pass_visibility_revision?: number;
  readonly pass_visibility_at?: string;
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
    const by = type.by;
    const keys = values.map((value) =>
      by === undefined
        ? (value as string)
        : by.map((name) => (value as Fields)[name] as string).join("\u0000")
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
  for (const rule of shape.onlyWith ?? []) {
    if (rule.field in out) continue;
    const held = rule.fields.find((name) => name in out);
    if (held !== undefined) fail(what, `holds ${held} without ${rule.field}`);
  }
  for (const rule of shape.onlyWhen ?? []) {
    if (out[rule.field] === rule.word) continue;
    const held = rule.fields.find((name) => name in out);
    if (held !== undefined) fail(what, `holds ${held} where ${rule.field} is not ${rule.word}`);
  }
  for (const [low, high] of shape.ordered ?? []) {
    if (high in out && (out[low] as number) > (out[high] as number)) {
      fail(what, `holds ${low} above ${high}`);
    }
  }
  for (const rule of shape.requiredUnless ?? []) {
    const held = rule.fields.filter((name) => name in out).length;
    const mayLack = rule.held in out && !(rule.lacks in out);
    if (held !== rule.fields.length && (held !== 0 || !mayLack)) {
      fail(
        what,
        `holds some of ${rule.fields.join(", ")}, or none where it lacks ${rule.held} or holds ${rule.lacks}`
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
 * of fields held where its enum field does not hold its word or lacking where it does, a field held
 * without the field it is held only with, a field held where its enum field does not hold the word
 * it is held only with, a group of fields lacking in part, or lacking whole where the value does
 * not hold the one field and lack the other that allow it, a pair of sequences out of order, and
 * an encoding past its type's bound.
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
