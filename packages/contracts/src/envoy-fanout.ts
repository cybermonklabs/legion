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
import { ENVOY_AUTHORITY_RECORD_PREFIX, isSubjectToken } from "./envoy-native-subjects";
import {
  isDigestHex,
  isRandomId,
  isWellFormedText,
  isWholeNumber,
  readNativeJson,
} from "./envoy-native-text";
import { goBlankPattern } from "./go-blank";
import { SUBJECT_MAX_BYTES } from "./subject";

/**
 * The records Envoy's fan-out service writes that no other service declares, its marker kinds and
 * the wake report the listener and fan-out publish on `notifications.legion.wake`, each declared
 * once. `scripts/gen-go-envoy-fanout.ts` writes them into
 * `packages/envoy/listenerwire/fanout_generated.go`, whose field tables
 * `packages/envoy/listenerwire/fanout.go` decodes and encodes by, and both languages run the
 * vectors under `packages/envoy/listenerwire/testdata/fanout/`.
 *
 * Fan-out reads and writes the context record, the repository authority change record and the
 * pass record through the catch-up wire's types (`src/envoy-catchup-shapes.ts`) and declares no
 * second copy of them. Its copy and marker headers are the native frame contract's
 * (`src/envoy-native-frames.ts`).
 *
 * Every record here keeps one compatibility rule: a reader keeps a field it does not know and
 * writes it back unchanged when it writes the record again, after its own fields, in ascending
 * order of their names' UTF-8 bytes, and refuses a record that lacks a required field. So a field a
 * later release adds is optional, and an owner of the earlier release that takes over a partition
 * and rewrites its state loses none of it. This is the first release of these records, so no
 * earlier release's record is read.
 */

/** The phase of a partition owner: `acquiring` from its owner-key write until both of its fences
 *  are installed, then `active`, the only phase in which it processes sources. */
export const FANOUT_PHASES = ["acquiring", "active"] as const;
export type FanoutPhase = (typeof FANOUT_PHASES)[number];

/** What the context record in force says of a context: `registered`, so fan-out copies to its
 *  mailbox, or `retired`, so it copies nothing more there. A context with no record in force has
 *  no state at all. */
export const FANOUT_CONTEXT_STATUSES = ["registered", "retired"] as const;
export type FanoutContextStatus = (typeof FANOUT_CONTEXT_STATUSES)[number];

/**
 * The kinds of marker fan-out writes into a session mailbox: the frame contract's `registration`
 * and `rebuild_complete` markers, and a `gap` marker of each session gap kind, which a gap marker
 * carries in `Envoy-Gap-Kind` (`MARKER_KINDS`, `SESSION_GAP_KINDS`).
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
  /** The re-stores a checkpoint records at once, each a copy or marker id with its nonce. */
  checkpoint_nonces: 256,
  /** The followed subjects of a context state: those of the context record in force, at most the
   *  catch-up wire's topic bound (`CATCHUP_LIMITS.topics`, `CATCHUP_LIMITS.topic_bytes`), which a
   *  person's decision may still change. */
  context_topics: CATCHUP_LIMITS.topics,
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
 * quotes; a holder is FANOUT_LIMITS.holder_bytes bytes; a phase is `acquiring`.
 *
 * - FanoutOwner: a term, a holder, a phase and two fence sequences, every one at its longest.
 * - FanoutFence: a term, a holder, a phase and a fence sequence, every one at its longest.
 * - FanoutLiveness: a holder and a term, each at its longest.
 * - FanoutCheckpoint: two stream identities and a cut identity of STREAM_ID_MAX_BYTES each, three
 *   sequences, a recovery id of FANOUT_LIMITS.recovery_id_bytes bytes each one JSON writes as two,
 *   and FANOUT_LIMITS.checkpoint_nonces nonces, each a 64-character id and a 32-character nonce.
 * - FanoutContextState: a record sequence, the status `registered`, a presence time, an absence
 *   clock, and FANOUT_LIMITS.context_topics followed subjects of CATCHUP_LIMITS.topic_bytes each,
 *   every byte past `notifications.` one JSON writes as two. It waits on the catch-up topic bound
 *   (CATCHUP_TOPIC_BOUND_PENDING), and it is past NATS's 1 MiB max payload.
 */
export const FANOUT_OWNER_MAX_BYTES = 381;
export const FANOUT_FENCE_MAX_BYTES = 339;
export const FANOUT_LIVENESS_MAX_BYTES = 290;
export const FANOUT_CHECKPOINT_MAX_BYTES = 32122;
export const FANOUT_CONTEXT_STATE_MAX_BYTES = 2061709;

/**
 * The largest encoded authority state. The state is one KV value of `envoy_fanout`, under NATS's
 * 1 MiB max payload less the room a compare-and-set write's headers take (1 KiB), the derivation of
 * ENVOY_TRANSFER_VALUE_MAX_BYTES; its keys and passes are bounded by that value rather than by a
 * count, and a decoder refuses a longer encoding.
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
  /** Non-empty well-formed text with no control character, of at most maxBytes UTF-8 bytes. */
  | { readonly of: "text"; readonly maxBytes: number }
  /** A time in its canonical RFC 3339 text in UTC (`parseCanonicalTime`), not Go's zero time. */
  | { readonly of: "time" }
  /** A followed subject: under `notifications.`, of at most CATCHUP_LIMITS.topic_bytes, its tokens
   *  non-empty with `*` and `>` only as whole tokens and `>` only last, and no white space or
   *  control character (the rule of the context record's topics). */
  | { readonly of: "topic" }
  /** A project key (`PROJECT_KEY_PATTERN`). */
  | { readonly of: "project" }
  /** A repository's authority key, `<owner token>.<repo token>`: the two subject tokens its
   *  authority subject (`repositoryAuthoritySubject`) ends in, which keeps SUBJECT_MAX_BYTES. */
  | { readonly of: "authority_key" }
  /** A SHA-256 digest as 64 lowercase hexadecimal characters: a copy or marker id. */
  | { readonly of: "digest" }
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
  readonly doc: string;
  readonly fields: readonly FanoutField[];
}

/** The closed lists a field may name, by the name the codecs and the generator read. */
export type FanoutClosedListName = "phase" | "context_status";

/** The words of each closed list a field names. */
export const FANOUT_CLOSED_LISTS: Record<FanoutClosedListName, readonly string[]> = {
  phase: FANOUT_PHASES,
  context_status: FANOUT_CONTEXT_STATUSES,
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
    doc: "The value of envoy_fanout's owner key owner.<partition>: the partition's owner, its phase, and the sequences of the two fences it installed, which each of its copies, markers and control records names in its publish condition. An owner writes it by compare-and-set on the key's revision, and its state batches carry that revision as their condition.",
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
    ],
    doc: "The value of envoy_fanout's key checkpoint.<partition>: the last source of the partition every copy of which is stored, the identities it was read and copied under, the restore it last passed, the agent-input cut mapped to the current source identity, and the nonces recorded before a re-store. The role service reads it, with FanoutPartition, to release a sender notice only once its partition's checkpoint passed it.",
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
        name: "nonces",
        go: "Nonces",
        type: {
          of: "list",
          item: { of: "object", shape: "FanoutNonce" },
          minItems: 0,
          maxItems: FANOUT_LIMITS.checkpoint_nonces,
          sorted: true,
          by: "copy_id",
        },
        doc: "The re-stores recorded before their publish, each id once and in ascending order, at most FanoutCheckpointNoncesMax.",
      },
    ],
  },
  FanoutNonce: {
    kind: "record_part",
    doc: "A re-store recorded before its publish: a copy or marker whose duplicate answer named a message that was not its own, stored again under its id and this nonce.",
    fields: [
      {
        name: "copy_id",
        go: "CopyID",
        type: { of: "digest" },
        doc: "The copy or marker id the re-store's Nats-Msg-Id carries.",
      },
      {
        name: "nonce",
        go: "Nonce",
        type: { of: "random_id" },
        doc: "The nonce after the id in the re-store's Nats-Msg-Id.",
      },
    ],
  },
  FanoutContextState: {
    kind: "record",
    doc: "The value of envoy_fanout's key context.<sid>.<ctx>: the context record in force, by its sequence, the status and followed subjects it holds, and the context's absence clock. It holds no follow history: fan-out reads the follow state at an earlier source position from the context records.",
    fields: [
      {
        name: "record_seq",
        go: "RecordSeq",
        type: seq(1),
        doc: "The sequence in ENVOY_NOTIFICATIONS of the context record in force, through which fan-out reads the context's scope.",
      },
      {
        name: "status",
        go: "Status",
        type: { of: "enum", list: "context_status" },
        doc: "What the record in force says of the context.",
      },
      {
        name: "topics",
        go: "Topics",
        type: {
          of: "list",
          item: { of: "topic" },
          minItems: 0,
          maxItems: FANOUT_LIMITS.context_topics,
        },
        doc: "The subjects the record in force follows, each once, in its order, at most FanoutContextTopicsMax.",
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
        doc: "The absence clock: milliseconds of stream time the session has been absent while an owner was active, paused across owner outages; the context retires at 72 hours.",
      },
    ],
  },
  FanoutAuthorityState: {
    kind: "record",
    maxBytes: FANOUT_AUTHORITY_STATE_MAX_BYTES,
    doc: "The value of envoy_fanout's key authority.<partition>: each repository key's set of projects in force and each project's last successful pass, as the partition's owner read them from the authority change and pass records at its source position. Its encoding is at most FanoutAuthorityStateMaxBytes, which bounds its keys and passes.",
    fields: [
      {
        name: "keys",
        go: "Keys",
        type: {
          of: "list",
          item: { of: "object", shape: "FanoutAuthorityKey" },
          minItems: 0,
          sorted: true,
          by: "key",
        },
        doc: "Each repository key with a set in force, each once and in ascending order.",
      },
      {
        name: "passes",
        go: "Passes",
        type: {
          of: "list",
          item: { of: "object", shape: "FanoutProjectPass" },
          minItems: 0,
          sorted: true,
          by: "project",
        },
        doc: "Each project a pass has read successfully, each once and in ascending order.",
      },
    ],
  },
  FanoutAuthorityKey: {
    kind: "record_part",
    doc: "A repository key's set in force: the projects whose last successful answer names the repository. An empty set is no set, so a key with none is left out.",
    fields: [
      {
        name: "key",
        go: "Key",
        type: { of: "authority_key" },
        doc: "The repository's authority key, <owner token>.<repo token>.",
      },
      {
        name: "projects",
        go: "Projects",
        type: { of: "list", item: { of: "project" }, minItems: 1, sorted: true },
        doc: "The projects of the set, each once and in ascending order.",
      },
    ],
  },
  FanoutProjectPass: {
    kind: "record_part",
    doc: "A project's last successful pass: the last pass record that names the project read.",
    fields: [
      { name: "project", go: "Project", type: { of: "project" }, doc: "The project." },
      {
        name: "pass_seq",
        go: "PassSeq",
        type: seq(1),
        doc: "The pass record's sequence in ENVOY_NOTIFICATIONS.",
      },
      {
        name: "pass_at",
        go: "PassAt",
        type: { of: "time" },
        doc: "The pass record's stored time, which the authority rule's freshness reads.",
      },
    ],
  },
  FanoutLiveness: {
    kind: "record",
    doc: "The value of the liveness bucket's key <partition>: the owner that renews it every five seconds, under the bucket's ten-second age, so a readiness report knows each partition's owner is alive.",
    fields: [holder, term],
  },
} as const satisfies Record<string, FanoutShape>;

export type FanoutShapeName = keyof typeof FANOUT_SHAPES;

/** Every fan-out record stored on its own, each with its committed vector
 *  testdata/fanout/<type>.json. */
export const FANOUT_WIRE_TYPES = [
  "FanoutOwner",
  "FanoutFence",
  "FanoutCheckpoint",
  "FanoutContextState",
  "FanoutAuthorityState",
  "FanoutLiveness",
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
}

export interface FanoutFence extends Kept {
  readonly term: number;
  readonly holder: string;
  readonly phase: FanoutPhase;
  readonly fence_seq: number;
}

export interface FanoutNonce extends Kept {
  readonly copy_id: string;
  readonly nonce: string;
}

export interface FanoutCheckpoint extends Kept {
  readonly source_stream_id: string;
  readonly source_seq: number;
  readonly mailbox_stream_id: string;
  readonly recovery_id?: string;
  readonly restored_through?: number;
  readonly cut_stream_id?: string;
  readonly cut_seq?: number;
  readonly nonces: readonly FanoutNonce[];
}

export interface FanoutContextState extends Kept {
  readonly record_seq: number;
  readonly status: FanoutContextStatus;
  readonly topics: readonly string[];
  readonly presence_at?: string;
  readonly absence_ms: number;
}

export interface FanoutAuthorityKey extends Kept {
  readonly key: string;
  readonly projects: readonly string[];
}

export interface FanoutProjectPass extends Kept {
  readonly project: string;
  readonly pass_seq: number;
  readonly pass_at: string;
}

export interface FanoutAuthorityState extends Kept {
  readonly keys: readonly FanoutAuthorityKey[];
  readonly passes: readonly FanoutProjectPass[];
}

export interface FanoutLiveness extends Kept {
  readonly holder: string;
  readonly term: number;
}

/** Each fan-out record by its name, which `decodeFanout` and `encodeFanout` take. */
export interface FanoutWireTypes {
  FanoutOwner: FanoutOwner;
  FanoutFence: FanoutFence;
  FanoutCheckpoint: FanoutCheckpoint;
  FanoutContextState: FanoutContextState;
  FanoutAuthorityState: FanoutAuthorityState;
  FanoutLiveness: FanoutLiveness;
}

/** One field of the wake report: its JSON name, its Go name, a text or a time in epoch
 *  milliseconds, whether a report may leave it out, and what it holds. */
export interface WakeReportField {
  readonly name: string;
  readonly go: string;
  readonly type: "text" | "millis";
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
  readonly service?: string;
}

/** Go's zero time, which a Go value writes for no time at all. */
const GO_ZERO_TIME = "0001-01-01T00:00:00Z";

type Fields = Record<string, unknown>;

class FanoutRefused extends Error {}

function fail(what: string, reason: string): never {
  throw new FanoutRefused(`${what}: ${reason}`);
}

/**
 * Whether `subject` is a followed subject: under `notifications.`, of at most
 * CATCHUP_LIMITS.topic_bytes, its tokens non-empty with `*` and `>` only as whole tokens and `>`
 * only last, with no white space as Go's `unicode.IsSpace` reads it or control character. The rule
 * of the context record's topics (`isTopic` of `src/envoy-catchup-codec.ts`), restated here
 * because its module does not export it.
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
    case "topic":
      return text(isTopic, "a followed subject under notifications.");
    case "project":
      return text((t) => PROJECT_KEY_PATTERN.test(t), "a project key");
    case "authority_key":
      return text(isAuthorityKey, "a repository's authority key");
    case "digest":
      return text(isDigestHex, "a digest of 64 lowercase hexadecimal characters");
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
 * field, a value past its bound, some but not all of a group of fields that come together, and an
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
        throw new RangeError(`${String(value)} is not a whole number from 0 to ${JSON_SEQUENCE_MAX}`);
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
