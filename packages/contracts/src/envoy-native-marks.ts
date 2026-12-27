import { utf8Bytes } from "./dispatch-text-rules";
import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import {
  FANOUT_MSG_ID_PREFIX,
  isStreamId,
  JSON_SEQUENCE_MAX,
  PROJECT_KEY_MAX_BYTES,
  SESSION_CONTEXTS_MAX_IDS,
  STREAM_ID_MAX_BYTES,
} from "./envoy-native-frames";
import { bodyText, RecordReader } from "./envoy-native-record-reader";
import {
  ENVOY_MARK_OWNER_PREFIX,
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  ENVOY_OWNER_WAKE_PREFIX,
  isContextId,
  isNativeSessionId,
} from "./envoy-native-subjects";
import {
  isDigestHex,
  isRandomId,
  isWellFormedText,
  isWholeNumber,
  textBytes,
} from "./envoy-native-text";
import { sha256Hex } from "./sha256";

/** The version of every record here that carries `v`. */
export const MARK_WIRE_VERSION = 1;

/**
 * Every record of a session's mark, by its Go name: the mark an owner publishes, the record and
 * fan-out's copy of it, the end keys and their answered keys, the owner lane's messages, the keys
 * of the copy design and the repair report, and the move back's request and reply.
 * `scripts/gen-go-envoy-native-marks.ts` writes their words and bounds into
 * `packages/envoy/listenerwire/native/marks_generated.go`, `marks.go` there holds the Go codec, and
 * `fixtures/envoy-native/marks.json` holds one table of vectors for each.
 *
 * Every decoder refuses a field it does not know, each state or kind is a sub-object of its own,
 * and every number is a whole number in its range. Every encoder writes what its decoder takes and
 * nothing else, in one canonical order, each text as `JSON.stringify` writes it.
 */
export const MARK_WIRE_TYPES = [
  "MarkSource",
  "MarkRecord",
  "MarkEnd",
  "EndAnswered",
  "LaneMessage",
  "MarkCopy",
  "MarkHeld",
  "Held",
  "IdentityRecord",
  "FanoutIdentityRecord",
  "MarksReconciled",
  "ReconcileGen",
  "FanoutFence",
  "WakeKeyValue",
  "MarksRepairPartition",
  "MarksRepair",
  "MoveBackRequest",
  "MoveBackReply",
] as const;
export type MarkWireType = (typeof MARK_WIRE_TYPES)[number];

/** The cases of an end: (a) and (b), an owner's or an operator's end key; (c), the session's own
 *  retirement of the mark's contexts; (m), the move back's `retire`. */
export const MARK_END_CASES = ["a", "b", "c", "m"] as const;
export type MarkEndCase = (typeof MARK_END_CASES)[number];
/** The cases an end key holds. */
export const MARK_KEYED_END_CASES = ["a", "b"] as const;
/** The cases of an end that has no key. */
export const MARK_UNKEYED_END_CASES = ["c", "m"] as const;

/** Why fan-out refuses a mark. */
export const MARK_REFUSAL_REASONS = ["off", "not_owner", "full", "bad_publication_id"] as const;
export type MarkRefusalReason = (typeof MARK_REFUSAL_REASONS)[number];

/** The kinds of message on an owner lane. */
export const LANE_MESSAGE_KINDS = [
  "mark_answer",
  "end_answer",
  "marked_mail",
  "marks_restored",
  "nonewaits",
  "wake",
] as const;
export type LaneMessageKind = (typeof LANE_MESSAGE_KINDS)[number];

/** The words that begin the `Nats-Msg-Id` of a message fan-out stores on an owner lane: its kind,
 *  except for a re-store. A re-store is stored as a `marked_mail` message, and its id takes the
 *  word `marked_mail_rewake`, since its inputs have the form of a copy wake's and an equal
 *  index would otherwise give the same id. */
export const LANE_MSG_ID_KINDS = [
  "mark_answer",
  "end_answer",
  "marked_mail",
  "marks_restored",
  "marked_mail_rewake",
] as const;
export type LaneMsgIdKind = (typeof LANE_MSG_ID_KINDS)[number];

/** The role service's owner-lane message-id kinds. */
export const ROLE_LANE_MSG_ID_KINDS = ["nonewaits", "wake"] as const;
export type RoleLaneMsgIdKind = (typeof ROLE_LANE_MSG_ID_KINDS)[number];
/** The role service's owner-lane message-id namespace. */
export const ROLE_LANE_MSG_ID_PREFIX = "envoy-roles:";

/** What a reconcile after a new identity of `envoy_fanout` alone found of the session's record. */
export const MARK_FANOUT_RECORDS = ["found", "absent", "unread"] as const;
export type MarkFanoutRecord = (typeof MARK_FANOUT_RECORDS)[number];

/** Which store's identity changed for a held session: `envoy_session_marks`, `envoy_fanout` or
 *  both, or none, where the session is held under unchanged identities. */
export const MARK_HELD_CHANGES = ["marks", "fanout", "both", "none"] as const;

/** The buckets of the mark: the records, the end keys and fan-out's own. */
export const MARKS_BUCKET = "envoy_session_marks";
export const MARK_ENDS_BUCKET = "envoy_session_ends";
export const FANOUT_BUCKET = "envoy_fanout";
/** The buckets a restore wake names. */
export const MARK_RESTORED_BUCKETS = [MARKS_BUCKET, MARK_ENDS_BUCKET, FANOUT_BUCKET] as const;

/** The move back's operations, and the results of `retire`. */
export const MOVE_BACK_OPS = ["retire"] as const;
export const MOVE_BACK_RETIRE_RESULTS = ["done", "not_done"] as const;

/** The keys of the mark's buckets: a prefix with a session, an owner or a partition after it, or a
 *  literal key. An operator's end key is an owner's end key with MARK_END_OPERATOR_SUFFIX. */
export const MARK_RECORD_KEY_PREFIX = "mark.";
export const MARK_COPY_KEY_PREFIX = "markcopy.";
export const MARK_HELD_KEY_PREFIX = "markheld.";
export const HELD_KEY_PREFIX = "held.";
export const MARK_END_KEY_PREFIX = "end.";
export const MARK_END_OPERATOR_SUFFIX = ".op";
export const ANSWERED_KEY_PREFIX = "answered.";
export const MARKS_REPAIR_KEY_PREFIX = "marks-repair.";
export const MARKS_REPAIR_KEY = "marks-repair";
export const MARKS_IDENTITY_KEY = "marks-identity";
export const FANOUT_IDENTITY_KEY = "fanout-identity";
export const ENDS_IDENTITY_KEY = "ends-identity";
export const RECONCILE_GEN_KEY = "reconcile-gen";
export const FANOUT_FENCE_KEY = "fanout-fence";
export const WAKE_KEY_KEY = "wake-key";
export const MARKS_RECONCILED_KEY = "marks-reconciled";

/** An owner token: the owner's part of its mark subject and its lane, 1 to MARK_OWNER_MAX_BYTES
 *  bytes of `[a-z0-9-]`. */
export const MARK_OWNER_MAX_BYTES = 64;
export const MARK_OWNER_PATTERN = new RegExp(`^[a-z0-9-]{1,${MARK_OWNER_MAX_BYTES}}$`);
/** An actor UID, 1 to MARK_ACTOR_MAX_BYTES bytes of `[A-Za-z0-9._:-]`, until the owner names the
 *  actor UID's form. */
export const MARK_ACTOR_MAX_BYTES = 128;
export const MARK_ACTOR_PATTERN = new RegExp(`^[A-Za-z0-9._:-]{1,${MARK_ACTOR_MAX_BYTES}}$`);
/** The display fields: each non-empty well-formed text of at most these UTF-8 bytes. */
export const MARK_HOST_MAX_BYTES = 64;
export const MARK_TITLE_MAX_BYTES = 256;
/** The most project keys a visibility lists, and the most earlier ends a record keeps. */
export const MARK_PROJECTS_MAX = 64;
export const MARK_PRIOR_ENDS_MAX = 8;
/** A move back's run id, 1 to MOVE_BACK_RUN_ID_MAX_BYTES bytes of `[A-Za-z0-9._:-]`. */
export const MOVE_BACK_RUN_ID_MAX_BYTES = 128;
export const MOVE_BACK_RUN_ID_PATTERN = new RegExp(
  `^[A-Za-z0-9._:-]{1,${MOVE_BACK_RUN_ID_MAX_BYTES}}$`
);
/** A move back's error: non-empty well-formed text. */
export const MOVE_BACK_ERROR_MAX_BYTES = 256;
/** The random bytes of `wake-key`. */
export const WAKE_KEY_BYTES = 32;

const CANONICAL_TIME_MAX_BYTES = "9999-12-31T23:59:59.999999999Z".length;
const NUMBER = String(JSON_SEQUENCE_MAX).length;
const quoted = (bytes: number) => bytes + 2;
const textJson = (bytes: number) => 6 * bytes + 2;
const member = (name: string, valueBytes: number) => quoted(name.length) + 1 + valueBytes;
const object = (...members: number[]) =>
  2 + members.reduce((sum, bytes) => sum + bytes, 0) + members.length - 1;
const list = (items: number, itemBytes: number) => 2 + items * itemBytes + Math.max(items - 1, 0);

const TIME = quoted(CANONICAL_TIME_MAX_BYTES);
const STREAM = quoted(STREAM_ID_MAX_BYTES);
const OWNER = quoted(MARK_OWNER_MAX_BYTES);
const ACTOR = quoted(MARK_ACTOR_MAX_BYTES);
const PUBLICATION_ID = quoted(32);
const LANE = quoted(ENVOY_OWNER_WAKE_PREFIX.length + MARK_OWNER_MAX_BYTES);
const SESSION = quoted(ENVOY_NATIVE_SESSION_ID_MAX_BYTES);
const CASE = quoted(1);
const POSITION = object(member("stream_id", STREAM), member("seq", NUMBER));
const TERM = object(member("counter", NUMBER), member("stream_id", STREAM));
const VISIBILITY = object(
  member("projects", list(MARK_PROJECTS_MAX, quoted(PROJECT_KEY_MAX_BYTES)))
);
const ENDED = object(
  member(
    "ended",
    object(
      member("case", CASE),
      member("n", NUMBER),
      member("applied", POSITION),
      member("at", TIME),
      member("snapshot", POSITION)
    )
  )
);
const PRIOR_END = object(
  member("owner", OWNER),
  member("binding_generation", NUMBER),
  member("case", CASE),
  member("n", NUMBER),
  member("snapshot", POSITION),
  member("at", TIME)
);
const TOMBSTONE = object(
  member("owner", OWNER),
  member("actor", ACTOR),
  member("binding_generation", NUMBER),
  member("case", CASE),
  member("n", NUMBER),
  member("deleted_at", TIME),
  member("version", NUMBER),
  member("term", TERM)
);
const PENDING = object(
  member("owner", OWNER),
  member("actor", ACTOR),
  member("binding_generation", NUMBER),
  member("n", NUMBER),
  member("publication_id", PUBLICATION_ID),
  member("lane", LANE),
  member("source", POSITION),
  member("marked_at", TIME)
);
const APPLIED_CONTEXT = object(
  member("context", quoted(64)),
  member("last_below_p", NUMBER),
  member("handled", NUMBER)
);
const IDENTITIES = object(member("marks_stream_id", STREAM), member("fanout_stream_id", STREAM));

/**
 * The encoded size of the largest committed vector of each type, which the vectors assert. Each
 * text is at its longest encoding, a host, a title or an error a control character in each byte;
 * each whole number is JSON_SEQUENCE_MAX, each time has nine fraction digits, each stream identity
 * is STREAM_ID_MAX_BYTES, an owner MARK_OWNER_MAX_BYTES, an actor MARK_ACTOR_MAX_BYTES, a run id
 * MOVE_BACK_RUN_ID_MAX_BYTES and a session ENVOY_NATIVE_SESSION_ID_MAX_BYTES.
 *
 * - MarkRecord: state ended, a host, a title, MARK_PROJECTS_MAX project keys of
 *   PROJECT_KEY_MAX_BYTES, and MARK_PRIOR_ENDS_MAX earlier ends, each with its snapshot. No field
 *   grows with the session's contexts, since a snapshot is a stream identity and a sequence.
 * - MarkCopy, V: MARK_RECORD_MAX_BYTES, 96 bytes of the copy's own (`{"record":`, `restored` with
 *   its identity and the closing brace), a prior at a tombstone's size and pending at its bound.
 * - LaneMessage: a mark answered applied for SESSION_CONTEXTS_MAX_IDS contexts.
 * - MarkHeld: a change of envoy_fanout alone, every identity named.
 * - WakeKeyValue: WAKE_KEY_BYTES and the flag's byte.
 */
export const MARK_SOURCE_MAX_BYTES = object(
  member("v", 1),
  member("kind", quoted("mark".length)),
  member("publication_id", PUBLICATION_ID),
  member("actor", ACTOR),
  member("n", NUMBER),
  member("binding_generation", NUMBER),
  member("host", textJson(MARK_HOST_MAX_BYTES)),
  member("title", textJson(MARK_TITLE_MAX_BYTES))
);
export const MARK_RECORD_MAX_BYTES = object(
  member("owner", OWNER),
  member("actor", ACTOR),
  member("binding_generation", NUMBER),
  member("n", NUMBER),
  member("publication_id", PUBLICATION_ID),
  member("lane", LANE),
  member("source", POSITION),
  member("marked_at", TIME),
  member("host", textJson(MARK_HOST_MAX_BYTES)),
  member("title", textJson(MARK_TITLE_MAX_BYTES)),
  member("visibility", VISIBILITY),
  member("state", ENDED),
  member("prior_ends", list(MARK_PRIOR_ENDS_MAX, PRIOR_END)),
  member("version", NUMBER),
  member("term", TERM)
);
export const MARK_COPY_MAX_BYTES =
  MARK_RECORD_MAX_BYTES +
  '{"record":,"restored":{"id":}}'.length +
  STREAM +
  ',"prior":'.length +
  TOMBSTONE +
  ',"pending":'.length +
  PENDING;
export const MARK_END_MAX_BYTES = object(
  member("v", 1),
  member("kind", CASE),
  member("n", NUMBER),
  member("actor", ACTOR),
  member("binding_generation", NUMBER)
);
export const END_ANSWERED_MAX_BYTES = object(
  member("v", 1),
  member("answered_at", TIME),
  member("end_seq", NUMBER),
  member("ends_stream_id", STREAM)
);
export const LANE_MESSAGE_MAX_BYTES = object(
  member("v", 1),
  member(
    "mark_answer",
    object(
      member("session", SESSION),
      member(
        "echo",
        object(
          member(
            "key",
            quoted(
              ENVOY_MARK_OWNER_PREFIX.length +
                MARK_OWNER_MAX_BYTES +
                1 +
                ENVOY_NATIVE_SESSION_ID_MAX_BYTES
            )
          ),
          member("binding_generation", NUMBER),
          member("n", NUMBER),
          member("publication_id", PUBLICATION_ID)
        )
      ),
      member(
        "applied",
        object(
          member("p", NUMBER),
          member("contexts", list(SESSION_CONTEXTS_MAX_IDS, APPLIED_CONTEXT))
        )
      )
    )
  )
);
export const MARK_HELD_MAX_BYTES = object(
  member("changed", object(member("fanout", object(member("fanout_record", quoted(6)))))),
  member("before", IDENTITIES),
  member("after", IDENTITIES)
);
export const HELD_MAX_BYTES = 0;
export const IDENTITY_RECORD_MAX_BYTES = object(member("stream_id", STREAM));
export const FANOUT_IDENTITY_RECORD_MAX_BYTES = object(
  member("stream_id", STREAM),
  member("marks_stream_id", STREAM)
);
export const MARKS_RECONCILED_MAX_BYTES = object(
  member("marks_stream_id", STREAM),
  member("fanout_stream_id", STREAM),
  member("generation", NUMBER)
);
export const RECONCILE_GEN_MAX_BYTES = object(
  member("generation", NUMBER),
  member("ended", "false".length)
);
export const MARKS_FANOUT_FENCE_MAX_BYTES = object(
  member("partition", NUMBER),
  member("put_at", TIME)
);
export const WAKE_KEY_VALUE_MAX_BYTES = WAKE_KEY_BYTES + 1;
export const MARKS_REPAIR_PARTITION_MAX_BYTES = object(
  member("marks_stream_id", STREAM),
  member("window_start", TIME),
  member("restored", NUMBER),
  member("untouched", NUMBER)
);
export const MARKS_REPAIR_MAX_BYTES = object(
  member("marks_stream_id", STREAM),
  member("restored", NUMBER),
  member("untouched", NUMBER),
  member("closed_at", TIME)
);
export const MOVE_BACK_REQUEST_MAX_BYTES = object(
  member("op", quoted("retire".length)),
  member("sid", SESSION),
  member("run_id", quoted(MOVE_BACK_RUN_ID_MAX_BYTES))
);
export const MOVE_BACK_REPLY_MAX_BYTES = object(
  member("error", textJson(MOVE_BACK_ERROR_MAX_BYTES))
);

type Empty = Record<string, never>;

/** A position in a stream: its identity and a sequence, at least 1. */
export interface MarkPosition {
  readonly stream_id: string;
  readonly seq: number;
}

/** A writer's term: the owner key's counter, with `envoy_fanout`'s stream identity, so a counter
 *  repeated after a restore of `envoy_fanout` is told apart. */
export interface MarkTerm {
  readonly counter: number;
  readonly stream_id: string;
}

/** Who may see a mark: a list of project keys, each once and in bytewise order, or unknown. */
export type Visibility = { readonly projects: readonly string[] } | { readonly unknown: Empty };

/** A mark as its owner publishes it: the owner and session from its subject, the rest its body. */
export interface MarkSource {
  readonly owner: string;
  readonly sid: string;
  readonly publication_id: string;
  readonly actor: string;
  readonly n: number;
  readonly binding_generation: number;
  readonly host?: string;
  readonly title?: string;
}

export interface MarkEnded {
  readonly case: MarkEndCase;
  readonly n: number;
  readonly applied: MarkPosition;
  readonly at: string;
  readonly snapshot: MarkPosition;
}

export type MarkState = { readonly standing: Empty } | { readonly ended: MarkEnded };

/** An earlier end a record keeps beside a newer mark, at `at` the time it first applied. */
export interface MarkPriorEnd {
  readonly owner: string;
  readonly binding_generation: number;
  readonly case: MarkEndCase;
  readonly n: number;
  readonly snapshot: MarkPosition;
  readonly at: string;
}

/** The value of `mark.<sid>`. */
export interface MarkRecord {
  readonly owner: string;
  readonly actor: string;
  readonly binding_generation: number;
  readonly n: number;
  readonly publication_id: string;
  readonly lane: string;
  readonly source: MarkPosition;
  readonly marked_at: string;
  readonly host?: string;
  readonly title?: string;
  readonly visibility?: Visibility;
  readonly state: MarkState;
  readonly prior_ends?: readonly MarkPriorEnd[];
  readonly version: number;
  readonly term: MarkTerm;
}

/** A deleted record's copy, and a create's `prior`, with `case` the end case of the record it
 *  replaces, which a late mark of its binding at or below its N is answered ended by. */
export interface MarkTombstone {
  readonly owner: string;
  readonly actor: string;
  readonly binding_generation: number;
  readonly case: MarkEndCase;
  readonly n: number;
  readonly deleted_at: string;
  readonly version: number;
  readonly term: MarkTerm;
}

/** A written-back mark: every field a record written ended from it at revision 0 needs. */
export interface MarkPending {
  readonly owner: string;
  readonly actor: string;
  readonly binding_generation: number;
  readonly n: number;
  readonly publication_id: string;
  readonly lane: string;
  readonly source: MarkPosition;
  readonly marked_at: string;
}

/** The value of `markcopy.<sid>`: a record's copy, a tombstone, or `pending` alone. */
export type MarkCopy =
  | {
      readonly record: MarkRecord;
      readonly restored?: { readonly id: string };
      readonly prior?: MarkTombstone;
      readonly pending?: MarkPending;
    }
  | { readonly tombstone: MarkTombstone; readonly pending?: MarkPending }
  | { readonly pending: MarkPending; readonly version: number; readonly term: MarkTerm };

/** The value of `end.<owner>.<sid>` and `end.<owner>.<sid>.op`. */
export interface MarkEnd {
  readonly kind: "a" | "b";
  readonly n: number;
  readonly actor: string;
  readonly binding_generation: number;
}

/** The value of `answered.<owner>.<sid>` and `answered.<owner>.<sid>.op`. */
export interface EndAnswered {
  readonly answered_at: string;
  readonly end_seq: number;
  readonly ends_stream_id: string;
}

export interface MarkAppliedContext {
  readonly context: string;
  readonly last_below_p: number;
  readonly handled: number;
}

export interface MarkAnswer {
  readonly session: string;
  readonly echo: {
    readonly key: string;
    readonly binding_generation: number;
    readonly n: number;
    readonly publication_id?: string;
  };
}

export type MarkAnswerOutcome =
  | { readonly applied: { readonly p: number; readonly contexts: readonly MarkAppliedContext[] } }
  | { readonly refused: { readonly reason: MarkRefusalReason } }
  | { readonly stale: { readonly standing_n: number } }
  | { readonly ended: { readonly case: MarkEndCase; readonly n: number } };

export interface EndAnswer {
  readonly session: string;
  readonly echo: {
    readonly key?: string;
    readonly binding_generation: number;
    readonly n: number;
    readonly case: MarkEndCase;
  };
}

export type EndAnswerReport =
  | { readonly standing: { readonly n: number } }
  | { readonly ended: { readonly case: MarkEndCase; readonly n: number } }
  | { readonly removed: { readonly binding_generation: number; readonly n: number } }
  | { readonly absent: Empty }
  | { readonly stale: { readonly standing_n: number } };

/** A message on an owner lane, `notifications.envoy.ownerwake.<owner>`. */
export type LaneMessage =
  | { readonly mark_answer: MarkAnswer & MarkAnswerOutcome }
  | { readonly end_answer: EndAnswer & EndAnswerReport }
  | { readonly marked_mail: { readonly session: string; readonly oldest_waiting_at: string } }
  | { readonly marks_restored: { readonly bucket: string; readonly stream_id: string } }
  | { readonly nonewaits: RoleNoneWaits }
  | { readonly wake: RoleWake };

/** A role-service answer naming the current mark and its lease-bucket fence order. */
export interface RoleNoneWaits {
  readonly session: string;
  readonly n: number;
  readonly order: number;
}

/** A role-service wake that discloses only its session and oldest waiting time. */
export interface RoleWake {
  readonly session: string;
  readonly oldest_waiting_at: string;
}

/** Both stores' identities on one side of a change; an identity whose record was missing is
 *  absent. */
export interface MarkIdentities {
  readonly marks_stream_id?: string;
  readonly fanout_stream_id?: string;
}

/** The value of `markheld.<sid>`. */
export interface MarkHeld {
  readonly changed:
    | { readonly marks: Empty }
    | { readonly fanout: { readonly fanout_record: MarkFanoutRecord } }
    | { readonly both: { readonly fanout_record?: MarkFanoutRecord } }
    | { readonly none: Empty };
  readonly before: MarkIdentities;
  readonly after: MarkIdentities;
}

/** The value of `held.<sid>`: the empty marker, zero bytes. A session is held while a message
 *  stands on its `held.<sid>` subject, whatever that message's body or `KV-Operation` header: a
 *  key-value delete marker there counts as held until the settle or the minute sweep deletes it
 *  by sequence. */
export type Held = Empty;

/** The value of `marks-identity` and each `ends-identity`. */
export interface IdentityRecord {
  readonly stream_id: string;
}

/** The value of `fanout-identity`: `envoy_fanout`'s identity, and `marks_stream_id`, the identity of
 *  `envoy_session_marks` under which partition 0 wrote it, where it names one. A present
 *  `marks_stream_id` that names the current identity of `envoy_session_marks` counts that store as
 *  unchanged while `marks-identity` is present, whatever that key says; a missing `marks-identity`
 *  still counts as a change of both stores. */
export interface FanoutIdentityRecord {
  readonly stream_id: string;
  readonly marks_stream_id?: string;
}

/** The value of `marks-reconciled`. */
export interface MarksReconciled {
  readonly marks_stream_id?: string;
  readonly fanout_stream_id: string;
  readonly generation: number;
}

/** The value of `reconcile-gen`. */
export interface ReconcileGen {
  readonly generation: number;
  readonly ended: boolean;
}

/** The value of `fanout-fence`, which no reader takes. */
export interface FanoutFence {
  readonly partition: number;
  readonly put_at: string;
}

/** The value of `wake-key`, its WAKE_KEY_BYTES random bytes and then one byte, 1 where the first
 *  wake is owed and 0 where not: a JSON object naming `first_wake_owed` would not fit the key's
 *  64-byte bound. */
export interface WakeKeyValue {
  readonly key: Uint8Array;
  readonly first_wake_owed: boolean;
}

/** The value of `marks-repair.<partition>`, `untouched` absent until the window closes. */
export interface MarksRepairPartition {
  readonly marks_stream_id: string;
  readonly window_start: string;
  readonly restored: number;
  readonly untouched?: number;
}

/** The value of `marks-repair`. */
export interface MarksRepair {
  readonly marks_stream_id: string;
  readonly restored: number;
  readonly untouched: number;
  readonly closed_at: string;
}

/** A move back's `retire`: `{"op":"retire","sid":...,"run_id":...}`. */
export interface MoveBackRequest {
  readonly sid: string;
  readonly run_id: string;
}

export type MoveBackReply =
  | { readonly retire: (typeof MOVE_BACK_RETIRE_RESULTS)[number] }
  | { readonly error: string };

/** A mark whose `publication_id` is not 32 lowercase hexadecimal characters, which fan-out answers
 *  `refused: bad_publication_id`: its subject's owner and session and its body's other fields. */
export class BadPublicationIdError extends Error {
  constructor(
    readonly owner: string,
    readonly sid: string,
    readonly mark: Omit<MarkSource, "owner" | "sid" | "publication_id">,
    message: string
  ) {
    super(message);
    this.name = "BadPublicationIdError";
  }
}

const SOURCE = "mark";
const RECORD = "mark record";
const COPY = "mark copy";
const END = "end key";
const ANSWERED = "answered key";
const LANE_MESSAGE = "lane message";
const HELD = "markheld key";

const MARK_ANSWER_OUTCOMES = ["applied", "refused", "stale", "ended"] as const;
const END_ANSWER_REPORTS = ["standing", "ended", "removed", "absent", "stale"] as const;

function parse(what: string, body: string | Uint8Array, maxBytes: number): RecordReader {
  const text = bodyText(what, body);
  try {
    JSON.parse(text);
  } catch {
    throw new Error(`${what}: not one JSON value`);
  }
  return RecordReader.parse(what, text, maxBytes);
}

function oneForm<T extends string>(r: RecordReader, forms: readonly T[], what: string): T {
  const present = forms.filter((form) => r.has(form));
  if (present.length !== 1) {
    r.fail(`${what} of ${present.length === 0 ? "no form" : "more than one form"}`);
  }
  return present[0] as T;
}

function owner(r: RecordReader): string {
  return r.matching("owner", (value) => MARK_OWNER_PATTERN.test(value), "an owner token");
}

function actor(r: RecordReader): string {
  return r.matching("actor", (value) => MARK_ACTOR_PATTERN.test(value), "an actor UID");
}

function n(r: RecordReader, key = "n"): number {
  return r.integer(key, JSON_SEQUENCE_MAX, 1);
}

function publicationId(r: RecordReader): string {
  return r.matching("publication_id", isRandomId, "32 lowercase hexadecimal characters");
}

function display(r: RecordReader, key: string, max: number): string {
  const value = r.string(key);
  if (!isWellFormedText(value)) r.fail(`${key} has no UTF-8 encoding`);
  if (utf8Bytes(value) > max) r.fail(`${key} is longer than ${max} bytes`);
  return value;
}

function moveBackError(r: RecordReader): string {
  const value = display(r, "error", MOVE_BACK_ERROR_MAX_BYTES);
  if (value === "") r.fail("error is empty");
  return value;
}

function lane(r: RecordReader, laneOwner: string): string {
  const value = r.string("lane");
  if (value !== `${ENVOY_OWNER_WAKE_PREFIX}${laneOwner}`) r.fail("lane is not the owner's lane");
  return value;
}

function position(r: RecordReader, key: string): MarkPosition {
  const p = r.object(key).keys(["stream_id", "seq"]);
  return { stream_id: p.streamIdentity("stream_id"), seq: n(p, "seq") };
}

function term(r: RecordReader): MarkTerm {
  const t = r.object("term").keys(["counter", "stream_id"]);
  return { counter: n(t, "counter"), stream_id: t.streamIdentity("stream_id") };
}

function visibility(r: RecordReader): Visibility {
  const v: RecordReader = r.object("visibility");
  const form = oneForm(v, ["projects", "unknown"] as const, "a visibility");
  v.keys([form]);
  if (form === "unknown") {
    v.object("unknown").keys([]);
    return { unknown: {} };
  }
  const projects = v.array("projects");
  if (projects.length > MARK_PROJECTS_MAX)
    v.fail(`projects holds more than ${MARK_PROJECTS_MAX} keys`);
  let last = "";
  for (const key of projects) {
    if (typeof key !== "string" || !PROJECT_KEY_PATTERN.test(key)) {
      v.fail(`projects holds ${JSON.stringify(key)}, which fails PROJECT_KEY_PATTERN`);
    }
    if (key <= last) {
      v.fail(
        key === last ? `projects holds ${key} twice` : `projects holds ${key} out of bytewise order`
      );
    }
    last = key;
  }
  return { projects: projects as string[] };
}

function state(r: RecordReader): MarkState {
  const s = r.object("state");
  const form = oneForm(s, ["standing", "ended"] as const, "a state");
  s.keys([form]);
  if (form === "standing") {
    s.object("standing").keys([]);
    return { standing: {} };
  }
  const e = s.object("ended").keys(["case", "n", "applied", "at", "snapshot"]);
  return {
    ended: {
      case: e.oneOf("case", MARK_END_CASES),
      n: n(e),
      applied: position(e, "applied"),
      at: e.time("at"),
      snapshot: position(e, "snapshot"),
    },
  };
}

function priorEnds(r: RecordReader): readonly MarkPriorEnd[] {
  const entries = r.array("prior_ends");
  if (entries.length === 0) r.fail("prior_ends is empty, which a record with no earlier end omits");
  if (entries.length > MARK_PRIOR_ENDS_MAX) {
    r.fail(`prior_ends holds more than ${MARK_PRIOR_ENDS_MAX} earlier ends`);
  }
  return entries.map((entry, i) => {
    const p = RecordReader.of(`${r.what} earlier end ${i}`, entry).keys([
      "owner",
      "binding_generation",
      "case",
      "n",
      "snapshot",
      "at",
    ]);
    return {
      owner: owner(p),
      binding_generation: p.integer("binding_generation"),
      case: p.oneOf("case", MARK_END_CASES),
      n: n(p),
      snapshot: position(p, "snapshot"),
      at: p.time("at"),
    };
  });
}

function readRecord(r: RecordReader): MarkRecord {
  r.keys(
    [
      "owner",
      "actor",
      "binding_generation",
      "n",
      "publication_id",
      "lane",
      "source",
      "marked_at",
      "state",
      "version",
      "term",
    ],
    ["host", "title", "visibility", "prior_ends"]
  );
  const recordOwner = owner(r);
  const record: MarkRecord = {
    owner: recordOwner,
    actor: actor(r),
    binding_generation: r.integer("binding_generation"),
    n: n(r),
    publication_id: publicationId(r),
    lane: lane(r, recordOwner),
    source: position(r, "source"),
    marked_at: r.time("marked_at"),
    ...(r.has("host") ? { host: display(r, "host", MARK_HOST_MAX_BYTES) } : {}),
    ...(r.has("title") ? { title: display(r, "title", MARK_TITLE_MAX_BYTES) } : {}),
    ...(r.has("visibility") ? { visibility: visibility(r) } : {}),
    state: state(r),
    ...(r.has("prior_ends") ? { prior_ends: priorEnds(r) } : {}),
    version: n(r, "version"),
    term: term(r),
  };
  if ("ended" in record.state && record.state.ended.n !== record.n) {
    r.fail("state.ended.n is not the record's n");
  }
  return record;
}

function readTombstone(r: RecordReader): MarkTombstone {
  r.keys(["owner", "actor", "binding_generation", "case", "n", "deleted_at", "version", "term"]);
  return {
    owner: owner(r),
    actor: actor(r),
    binding_generation: r.integer("binding_generation"),
    case: r.oneOf("case", MARK_END_CASES),
    n: n(r),
    deleted_at: r.time("deleted_at"),
    version: n(r, "version"),
    term: term(r),
  };
}

function readPending(r: RecordReader): MarkPending {
  r.keys([
    "owner",
    "actor",
    "binding_generation",
    "n",
    "publication_id",
    "lane",
    "source",
    "marked_at",
  ]);
  const pendingOwner = owner(r);
  return {
    owner: pendingOwner,
    actor: actor(r),
    binding_generation: r.integer("binding_generation"),
    n: n(r),
    publication_id: publicationId(r),
    lane: lane(r, pendingOwner),
    source: position(r, "source"),
    marked_at: r.time("marked_at"),
  };
}

/** The record's visibility, unknown where it holds none. */
export function markRecordVisibility(record: MarkRecord): Visibility {
  return record.visibility ?? { unknown: {} };
}

/** The owner and session of a mark's subject, `notifications.envoy.mark.owner.<owner>.<sid>`;
 *  undefined for the project form and every other shape. */
export function parseMarkSubject(
  subject: string
): { readonly owner: string; readonly sid: string } | undefined {
  if (!subject.startsWith(ENVOY_MARK_OWNER_PREFIX)) return undefined;
  const [subjectOwner = "", sid = "", ...rest] = subject
    .slice(ENVOY_MARK_OWNER_PREFIX.length)
    .split(".");
  if (rest.length > 0 || !MARK_OWNER_PATTERN.test(subjectOwner) || !isNativeSessionId(sid)) {
    return undefined;
  }
  return { owner: subjectOwner, sid };
}

export function markSubject(markOwner: string, sid: string): string {
  const subject = `${ENVOY_MARK_OWNER_PREFIX}${markOwner}.${sid}`;
  const parsed = parseMarkSubject(subject);
  if (parsed?.owner !== markOwner || parsed.sid !== sid) {
    throw new TypeError(`${SOURCE}: ${JSON.stringify(subject)} is no owner-form mark subject`);
  }
  return subject;
}

/** An end key's owner and session, and whether it is the operator's `.op` key; undefined for
 *  every other shape. */
export function parseEndKey(
  key: string
): { readonly owner: string; readonly sid: string; readonly operator: boolean } | undefined {
  if (!key.startsWith(MARK_END_KEY_PREFIX)) return undefined;
  const [keyOwner = "", sid = "", ...rest] = key.slice(MARK_END_KEY_PREFIX.length).split(".");
  const operator = rest.length === 1 && `.${rest[0]}` === MARK_END_OPERATOR_SUFFIX;
  if ((rest.length > 0 && !operator) || !MARK_OWNER_PATTERN.test(keyOwner)) return undefined;
  if (!isNativeSessionId(sid)) return undefined;
  return { owner: keyOwner, sid, operator };
}

export function endKey(keyOwner: string, sid: string, operator: boolean): string {
  const key = `${MARK_END_KEY_PREFIX}${keyOwner}.${sid}${operator ? MARK_END_OPERATOR_SUFFIX : ""}`;
  const parsed = parseEndKey(key);
  if (parsed?.owner !== keyOwner || parsed.sid !== sid) {
    throw new TypeError(`no end key names owner ${keyOwner} and session ${sid}`);
  }
  return key;
}

function hexBytes(hex: string): Uint8Array {
  const bytes = new Uint8Array(hex.length / 2);
  for (let i = 0; i < bytes.length; i++)
    bytes[i] = Number.parseInt(hex.slice(2 * i, 2 * i + 2), 16);
  return bytes;
}

function hmacSha256Hex(key: Uint8Array, message: Uint8Array): string {
  const block = new Uint8Array(64);
  block.set(key.length > 64 ? hexBytes(sha256Hex(key)) : key);
  const inner = new Uint8Array(64 + message.length);
  const outer = new Uint8Array(64 + 32);
  for (let i = 0; i < 64; i++) {
    inner[i] = (block[i] as number) ^ 0x36;
    outer[i] = (block[i] as number) ^ 0x5c;
  }
  inner.set(message, 64);
  outer.set(hexBytes(sha256Hex(inner)), 64);
  return sha256Hex(outer);
}

/**
 * The `Nats-Msg-Id` of a message that fan-out stores on an owner lane, under `kind`, a word of
 * `LANE_MSG_ID_KINDS`: `envoy-fanout:<kind>:<part>`, where `part` is the lowercase hexadecimal
 * HMAC-SHA256, keyed by `wake-key`, of the JSON array of the kind and the inputs, each number in
 * its decimal text. A wake's inputs are the session, the lane, P and the lowest unhandled record,
 * and for a presence-lapse wake the presence key's last revision, under `marked_mail`; a
 * re-store's the session, the lane, P and the re-wake interval's index, under
 * `marked_mail_rewake`; a restore wake's the owner lane, the bucket and its new identity; a mark's
 * answer's the session, the lane, N and the publication id; and an end's answer's the session, the
 * lane, N and the case, then, where the end has a key, that key's subject and sequence and
 * `envoy_session_ends`' stream identity, and where it has none (an end (c) or (m)), the ended
 * mark's binding generation, since N need not rise across bindings.
 */
export function laneMsgId(key: Uint8Array, kind: LaneMsgIdKind, inputs: readonly string[]): string {
  return ownerLaneMsgId(key, FANOUT_MSG_ID_PREFIX, kind, kind, inputs);
}

function ownerLaneMsgId(
  key: Uint8Array,
  prefix: string,
  idKind: string,
  inputKind: string,
  inputs: readonly string[]
): string {
  const digest = hmacSha256Hex(key, textBytes(JSON.stringify([inputKind, ...inputs])));
  return `${prefix}${idKind}:${digest}`;
}

function roleLaneInputs(key: Uint8Array, session: string, lane: string, markN: number): void {
  if (key.length !== WAKE_KEY_BYTES) throw new Error("role lane id: invalid wake-key length");
  if (!isNativeSessionId(session)) throw new Error("role lane id: invalid session");
  if (
    !lane.startsWith(ENVOY_OWNER_WAKE_PREFIX) ||
    !MARK_OWNER_PATTERN.test(lane.slice(ENVOY_OWNER_WAKE_PREFIX.length))
  ) {
    throw new Error("role lane id: invalid owner lane");
  }
  if (!isWholeNumber(markN, JSON_SEQUENCE_MAX) || markN < 1) {
    throw new Error("role lane id: invalid n");
  }
}

/** The identity of a role-service nonewaits answer under its acknowledged lease-stream fence. */
export function roleNoneWaitsMsgId(
  key: Uint8Array,
  session: string,
  lane: string,
  markN: number,
  order: number,
  leaseStreamId: string
): string {
  roleLaneInputs(key, session, lane, markN);
  if (!isWholeNumber(order, JSON_SEQUENCE_MAX) || order < 1) {
    throw new Error("role lane id: invalid order");
  }
  if (!isStreamId(leaseStreamId)) throw new Error("role lane id: invalid lease stream identity");
  return ownerLaneMsgId(key, ROLE_LANE_MSG_ID_PREFIX, "nonewaits", "nonewaits", [
    session,
    lane,
    String(markN),
    String(order),
    leaseStreamId,
  ]);
}

/** The identity of a first role wake, bound to its oldest waiting publication's digest. */
export function roleWakeMsgId(
  key: Uint8Array,
  session: string,
  lane: string,
  markN: number,
  oldestPublicationDigest: string
): string {
  roleLaneInputs(key, session, lane, markN);
  if (!isDigestHex(oldestPublicationDigest)) {
    throw new Error("role lane id: invalid publication digest");
  }
  return ownerLaneMsgId(key, ROLE_LANE_MSG_ID_PREFIX, "wake", "wake", [
    session,
    lane,
    String(markN),
    oldestPublicationDigest,
  ]);
}

/** The identity of the first wake of a suspended session whose mark and record do not match. */
export function roleUnmatchedWakeMsgId(
  key: Uint8Array,
  session: string,
  lane: string,
  markN: number
): string {
  roleLaneInputs(key, session, lane, markN);
  return ownerLaneMsgId(key, ROLE_LANE_MSG_ID_PREFIX, "wake", "unmatched", [
    session,
    lane,
    String(markN),
  ]);
}

/** The identity of a re-stored role wake, with floor(Unix seconds / interval) as intervalIndex. */
export function roleRestoreWakeMsgId(
  key: Uint8Array,
  session: string,
  lane: string,
  markN: number,
  intervalIndex: number
): string {
  roleLaneInputs(key, session, lane, markN);
  if (!isWholeNumber(intervalIndex, JSON_SEQUENCE_MAX)) {
    throw new Error("role lane id: invalid interval index");
  }
  return ownerLaneMsgId(key, ROLE_LANE_MSG_ID_PREFIX, "wake", "restore", [
    session,
    lane,
    String(markN),
    String(intervalIndex),
  ]);
}

/** Parses a fan-out (`envoy-fanout:`) or role-service (`envoy-roles:`) owner-lane message id. */
export function parseLaneMsgId(
  id: string
): { readonly kind: LaneMsgIdKind | RoleLaneMsgIdKind; readonly part: string } | undefined {
  let rest: string;
  let kinds: readonly string[];
  if (id.startsWith(FANOUT_MSG_ID_PREFIX)) {
    rest = id.slice(FANOUT_MSG_ID_PREFIX.length);
    kinds = LANE_MSG_ID_KINDS;
  } else if (id.startsWith(ROLE_LANE_MSG_ID_PREFIX)) {
    rest = id.slice(ROLE_LANE_MSG_ID_PREFIX.length);
    kinds = ROLE_LANE_MSG_ID_KINDS;
  } else {
    return undefined;
  }
  const [kind = "", part = "", ...extra] = rest.split(":");
  if (extra.length > 0 || !kinds.includes(kind)) return undefined;
  return isDigestHex(part) ? { kind: kind as LaneMsgIdKind | RoleLaneMsgIdKind, part } : undefined;
}

export function decodeMarkSource(subject: string, body: string | Uint8Array): MarkSource {
  const route = parseMarkSubject(subject);
  if (route === undefined) {
    throw new Error(`${SOURCE}: ${JSON.stringify(subject)} is no owner-form mark subject`);
  }
  const r = parse(SOURCE, body, MARK_SOURCE_MAX_BYTES);
  r.keys(["v", "kind", "publication_id", "actor", "n", "binding_generation"], ["host", "title"]);
  r.version(MARK_WIRE_VERSION);
  r.oneOf("kind", ["mark"]);
  const mark = {
    actor: actor(r),
    n: n(r),
    binding_generation: r.integer("binding_generation"),
    ...(r.has("host") ? { host: display(r, "host", MARK_HOST_MAX_BYTES) } : {}),
    ...(r.has("title") ? { title: display(r, "title", MARK_TITLE_MAX_BYTES) } : {}),
  };
  let publication_id: string;
  try {
    publication_id = publicationId(r);
  } catch (error) {
    throw new BadPublicationIdError(route.owner, route.sid, mark, (error as Error).message);
  }
  return { owner: route.owner, sid: route.sid, publication_id, ...mark };
}

/** The body of the mark, whose subject `markSubject` builds from its owner and session. */
export function encodeMarkSource(source: MarkSource): string {
  const { owner: sourceOwner, sid, ...rest } = source;
  const decoded = decodeMarkSource(
    markSubject(sourceOwner, sid),
    JSON.stringify({ v: MARK_WIRE_VERSION, kind: "mark", ...rest })
  );
  const { owner: _owner, sid: _sid, ...body } = decoded;
  return JSON.stringify({ v: MARK_WIRE_VERSION, kind: "mark", ...body });
}

export function decodeMarkRecord(body: string | Uint8Array): MarkRecord {
  return readRecord(parse(RECORD, body, MARK_RECORD_MAX_BYTES));
}

export function encodeMarkRecord(record: MarkRecord): string {
  return JSON.stringify(decodeMarkRecord(JSON.stringify(record)));
}

export function decodeMarkCopy(body: string | Uint8Array): MarkCopy {
  const r = parse(COPY, body, MARK_COPY_MAX_BYTES);
  if (r.has("record") && r.has("tombstone")) r.fail("a copy of more than one form");
  const pending = () => (r.has("pending") ? { pending: readPending(r.object("pending")) } : {});
  if (r.has("record")) {
    r.keys(["record"], ["restored", "prior", "pending"]);
    const record = readRecord(r.object("record"));
    const restored = r.has("restored")
      ? { restored: { id: r.object("restored").keys(["id"]).streamIdentity("id") } }
      : {};
    const prior = r.has("prior") ? { prior: readTombstone(r.object("prior")) } : {};
    if (prior.prior !== undefined && record.version <= prior.prior.version) {
      r.fail("version is not above its prior's");
    }
    return { record, ...restored, ...prior, ...pending() };
  }
  if (r.has("tombstone")) {
    r.keys(["tombstone"], ["pending"]);
    return { tombstone: readTombstone(r.object("tombstone")), ...pending() };
  }
  if (!r.has("pending")) r.fail("a copy of no form");
  r.keys(["pending", "version", "term"]);
  return { pending: readPending(r.object("pending")), version: n(r, "version"), term: term(r) };
}

export function encodeMarkCopy(copy: MarkCopy): string {
  return JSON.stringify(decodeMarkCopy(JSON.stringify(copy)));
}

export function decodeMarkEnd(body: string | Uint8Array): MarkEnd {
  const r = parse(END, body, MARK_END_MAX_BYTES);
  r.keys(["v", "kind", "n", "actor", "binding_generation"]);
  r.version(MARK_WIRE_VERSION);
  return {
    kind: r.oneOf("kind", MARK_KEYED_END_CASES),
    n: n(r),
    actor: actor(r),
    binding_generation: r.integer("binding_generation"),
  };
}

export function encodeMarkEnd(end: MarkEnd): string {
  const decoded = decodeMarkEnd(JSON.stringify({ v: MARK_WIRE_VERSION, ...end }));
  return JSON.stringify({ v: MARK_WIRE_VERSION, ...decoded });
}

export function decodeEndAnswered(body: string | Uint8Array): EndAnswered {
  const r = parse(ANSWERED, body, END_ANSWERED_MAX_BYTES);
  r.keys(["v", "answered_at", "end_seq", "ends_stream_id"]);
  r.version(MARK_WIRE_VERSION);
  return {
    answered_at: r.time("answered_at"),
    end_seq: n(r, "end_seq"),
    ends_stream_id: r.streamIdentity("ends_stream_id"),
  };
}

export function encodeEndAnswered(answered: EndAnswered): string {
  const decoded = decodeEndAnswered(JSON.stringify({ v: MARK_WIRE_VERSION, ...answered }));
  return JSON.stringify({ v: MARK_WIRE_VERSION, ...decoded });
}

function markAnswer(r: RecordReader): MarkAnswer & MarkAnswerOutcome {
  const outcome = oneForm(r, MARK_ANSWER_OUTCOMES, "a mark answer's outcome");
  r.keys(["session", "echo", outcome]);
  const session = r.session("session");
  const o = r.object(outcome);
  let result: MarkAnswerOutcome;
  switch (outcome) {
    case "applied": {
      o.keys(["p", "contexts"]);
      const p = n(o, "p");
      const entries = o.array("contexts");
      if (entries.length > SESSION_CONTEXTS_MAX_IDS) {
        o.fail(`contexts holds more than ${SESSION_CONTEXTS_MAX_IDS} contexts`);
      }
      let last = "";
      const contexts = entries.map((entry, i) => {
        const c = RecordReader.of(`${o.what} context ${i}`, entry).keys([
          "context",
          "last_below_p",
          "handled",
        ]);
        const context = c.matching("context", isContextId, "a context id");
        if (context <= last) {
          c.fail(
            `contexts holds ${context} ${context === last ? "twice" : "out of bytewise order"}`
          );
        }
        last = context;
        return { context, last_below_p: c.integer("last_below_p"), handled: c.integer("handled") };
      });
      result = { applied: { p, contexts } };
      break;
    }
    case "refused":
      result = { refused: { reason: o.keys(["reason"]).oneOf("reason", MARK_REFUSAL_REASONS) } };
      break;
    case "stale":
      result = { stale: { standing_n: n(o.keys(["standing_n"]), "standing_n") } };
      break;
    case "ended":
      o.keys(["case", "n"]);
      result = { ended: { case: o.oneOf("case", MARK_END_CASES), n: n(o) } };
      break;
  }
  const badPublicationId = "refused" in result && result.refused.reason === "bad_publication_id";
  const e: RecordReader = r.object("echo");
  e.keys(["key", "binding_generation", "n", ...(badPublicationId ? [] : ["publication_id"])]);
  const key = e.string("key");
  const route = parseMarkSubject(key);
  if (route === undefined) e.fail(`key ${JSON.stringify(key)} is no owner-form mark subject`);
  if (route.sid !== session) e.fail("key names another session");
  return {
    session,
    echo: {
      key,
      binding_generation: e.integer("binding_generation"),
      n: n(e),
      ...(badPublicationId ? {} : { publication_id: publicationId(e) }),
    },
    ...result,
  };
}

function endAnswer(r: RecordReader): EndAnswer & EndAnswerReport {
  const report = oneForm(r, END_ANSWER_REPORTS, "an end answer's report");
  r.keys(["session", "echo", report]);
  const session = r.session("session");
  const e: RecordReader = r.object("echo");
  e.keys(["binding_generation", "n", "case"], ["key"]);
  let key: string | undefined;
  if (e.has("key")) {
    key = e.string("key");
    const parsed = parseEndKey(key);
    if (parsed === undefined) e.fail(`key ${JSON.stringify(key)} is not an end key`);
    if (parsed.sid !== session) e.fail("key names another session");
  }
  const echo = {
    ...(key === undefined ? {} : { key }),
    binding_generation: e.integer("binding_generation"),
    n: n(e),
    case: e.oneOf("case", key === undefined ? MARK_UNKEYED_END_CASES : MARK_KEYED_END_CASES),
  };
  const o = r.object(report);
  let result: EndAnswerReport;
  switch (report) {
    case "standing":
      result = { standing: { n: n(o.keys(["n"])) } };
      break;
    case "ended":
      o.keys(["case", "n"]);
      result = { ended: { case: o.oneOf("case", MARK_END_CASES), n: n(o) } };
      break;
    case "removed":
      o.keys(["binding_generation", "n"]);
      result = { removed: { binding_generation: o.integer("binding_generation"), n: n(o) } };
      break;
    case "absent":
      o.keys([]);
      result = { absent: {} };
      break;
    case "stale":
      result = { stale: { standing_n: n(o.keys(["standing_n"]), "standing_n") } };
      break;
  }
  if (
    key === undefined &&
    !("ended" in result && result.ended.case === echo.case && result.ended.n === echo.n)
  ) {
    r.fail("an end with no key is answered ended by its own case and N");
  }
  return { session, echo, ...result };
}

export function decodeLaneMessage(body: string | Uint8Array): LaneMessage {
  const r = parse(LANE_MESSAGE, body, LANE_MESSAGE_MAX_BYTES);
  const kind = oneForm(r, LANE_MESSAGE_KINDS, "a lane message");
  r.keys(["v", kind]);
  r.version(MARK_WIRE_VERSION);
  const b = r.object(kind);
  switch (kind) {
    case "mark_answer":
      return { mark_answer: markAnswer(b) };
    case "end_answer":
      return { end_answer: endAnswer(b) };
    case "nonewaits":
      b.keys(["session", "n", "order"]);
      return { nonewaits: { session: b.session("session"), n: n(b), order: n(b, "order") } };
    case "wake":
      b.keys(["session", "oldest_waiting_at"]);
      return {
        wake: {
          session: b.session("session"),
          oldest_waiting_at: b.time("oldest_waiting_at"),
        },
      };
    case "marked_mail":
      b.keys(["session", "oldest_waiting_at"]);
      return {
        marked_mail: {
          session: b.session("session"),
          oldest_waiting_at: b.time("oldest_waiting_at"),
        },
      };
    case "marks_restored":
      b.keys(["bucket", "stream_id"]);
      return {
        marks_restored: {
          bucket: b.oneOf("bucket", MARK_RESTORED_BUCKETS),
          stream_id: b.streamIdentity("stream_id"),
        },
      };
  }
}

export function encodeLaneMessage(message: LaneMessage): string {
  const decoded = decodeLaneMessage(JSON.stringify({ v: MARK_WIRE_VERSION, ...message }));
  return JSON.stringify({ v: MARK_WIRE_VERSION, ...decoded });
}

function identities(r: RecordReader, key: string, required: boolean): MarkIdentities {
  const names = ["marks_stream_id", "fanout_stream_id"];
  const i = r.object(key).keys(required ? names : [], required ? [] : names);
  return {
    ...(i.has("marks_stream_id") ? { marks_stream_id: i.streamIdentity("marks_stream_id") } : {}),
    ...(i.has("fanout_stream_id")
      ? { fanout_stream_id: i.streamIdentity("fanout_stream_id") }
      : {}),
  };
}

export function decodeMarkHeld(body: string | Uint8Array): MarkHeld {
  const r = parse(HELD, body, MARK_HELD_MAX_BYTES);
  r.keys(["changed", "before", "after"]);
  const c = r.object("changed");
  const change = oneForm(c, MARK_HELD_CHANGES, "a change");
  c.keys([change]);
  const b = c.object(change);
  let changed: MarkHeld["changed"];
  switch (change) {
    case "marks":
      b.keys([]);
      changed = { marks: {} };
      break;
    case "fanout":
      changed = {
        fanout: {
          fanout_record: b.keys(["fanout_record"]).oneOf("fanout_record", MARK_FANOUT_RECORDS),
        },
      };
      break;
    case "both":
      b.keys([], ["fanout_record"]);
      changed = {
        both: b.has("fanout_record")
          ? { fanout_record: b.oneOf("fanout_record", MARK_FANOUT_RECORDS) }
          : {},
      };
      break;
    case "none":
      b.keys([]);
      changed = { none: {} };
      break;
  }
  const before = identities(r, "before", false);
  const after = identities(r, "after", true);
  const marks = before.marks_stream_id !== after.marks_stream_id;
  const fanout = before.fanout_stream_id !== after.fanout_stream_id;
  const changesMarks = change === "marks" || change === "both";
  const changesFanout = change === "fanout" || change === "both";
  if (marks !== changesMarks || fanout !== changesFanout) {
    r.fail("the identities disagree with the change");
  }
  return { changed, before, after };
}

export function encodeMarkHeld(held: MarkHeld): string {
  return JSON.stringify(decodeMarkHeld(JSON.stringify(held)));
}

export function decodeHeld(body: string | Uint8Array): Held {
  if (bodyText("held key", body) !== "") throw new Error("held key: not the empty marker");
  return {};
}

export function encodeHeld(held: Held): string {
  if (Object.keys(held).length !== 0) throw new Error("held key: not the empty marker");
  return "";
}

export function decodeIdentityRecord(body: string | Uint8Array): IdentityRecord {
  const r = parse("identity record", body, IDENTITY_RECORD_MAX_BYTES);
  return { stream_id: r.keys(["stream_id"]).streamIdentity("stream_id") };
}

export function encodeIdentityRecord(record: IdentityRecord): string {
  return JSON.stringify(decodeIdentityRecord(JSON.stringify(record)));
}

export function decodeFanoutIdentityRecord(body: string | Uint8Array): FanoutIdentityRecord {
  const r = parse("fanout identity record", body, FANOUT_IDENTITY_RECORD_MAX_BYTES);
  r.keys(["stream_id"], ["marks_stream_id"]);
  return {
    stream_id: r.streamIdentity("stream_id"),
    ...(r.has("marks_stream_id") ? { marks_stream_id: r.streamIdentity("marks_stream_id") } : {}),
  };
}

export function encodeFanoutIdentityRecord(record: FanoutIdentityRecord): string {
  return JSON.stringify(decodeFanoutIdentityRecord(JSON.stringify(record)));
}

export function decodeMarksReconciled(body: string | Uint8Array): MarksReconciled {
  const r = parse("marks-reconciled", body, MARKS_RECONCILED_MAX_BYTES);
  r.keys(["fanout_stream_id", "generation"], ["marks_stream_id"]);
  return {
    ...(r.has("marks_stream_id") ? { marks_stream_id: r.streamIdentity("marks_stream_id") } : {}),
    fanout_stream_id: r.streamIdentity("fanout_stream_id"),
    generation: r.integer("generation"),
  };
}

export function encodeMarksReconciled(reconciled: MarksReconciled): string {
  return JSON.stringify(decodeMarksReconciled(JSON.stringify(reconciled)));
}

export function decodeReconcileGen(body: string | Uint8Array): ReconcileGen {
  const r = parse("reconcile-gen", body, RECONCILE_GEN_MAX_BYTES);
  r.keys(["generation", "ended"]);
  return { generation: r.integer("generation"), ended: r.boolean("ended") };
}

export function encodeReconcileGen(gen: ReconcileGen): string {
  return JSON.stringify(decodeReconcileGen(JSON.stringify(gen)));
}

export function decodeFanoutFence(body: string | Uint8Array): FanoutFence {
  const r = parse("fanout-fence", body, MARKS_FANOUT_FENCE_MAX_BYTES);
  r.keys(["partition", "put_at"]);
  return { partition: r.integer("partition"), put_at: r.time("put_at") };
}

export function encodeFanoutFence(fence: FanoutFence): string {
  return JSON.stringify(decodeFanoutFence(JSON.stringify(fence)));
}

export function decodeWakeKeyValue(value: Uint8Array): WakeKeyValue {
  if (value.length !== WAKE_KEY_VALUE_MAX_BYTES) {
    throw new Error(`wake-key: ${value.length} bytes, not ${WAKE_KEY_VALUE_MAX_BYTES}`);
  }
  const flag = value[WAKE_KEY_BYTES];
  if (flag !== 0 && flag !== 1) throw new Error(`wake-key: a flag of ${flag}, not 0 or 1`);
  return { key: value.slice(0, WAKE_KEY_BYTES), first_wake_owed: flag === 1 };
}

export function encodeWakeKeyValue(value: WakeKeyValue): Uint8Array {
  if (!(value.key instanceof Uint8Array) || value.key.length !== WAKE_KEY_BYTES) {
    throw new TypeError(`wake-key: a key that is not ${WAKE_KEY_BYTES} bytes`);
  }
  if (typeof value.first_wake_owed !== "boolean") {
    throw new TypeError("wake-key: first_wake_owed is not true or false");
  }
  const encoded = new Uint8Array(WAKE_KEY_VALUE_MAX_BYTES);
  encoded.set(value.key);
  encoded[WAKE_KEY_BYTES] = value.first_wake_owed ? 1 : 0;
  return encoded;
}

function untouchedOf(r: RecordReader, restored: number): number {
  const untouched = r.integer("untouched");
  if (untouched > restored) r.fail("untouched is above restored");
  return untouched;
}

export function decodeMarksRepairPartition(body: string | Uint8Array): MarksRepairPartition {
  const r = parse("marks-repair partition", body, MARKS_REPAIR_PARTITION_MAX_BYTES);
  r.keys(["marks_stream_id", "window_start", "restored"], ["untouched"]);
  const restored = r.integer("restored");
  return {
    marks_stream_id: r.streamIdentity("marks_stream_id"),
    window_start: r.time("window_start"),
    restored,
    ...(r.has("untouched") ? { untouched: untouchedOf(r, restored) } : {}),
  };
}

export function encodeMarksRepairPartition(report: MarksRepairPartition): string {
  return JSON.stringify(decodeMarksRepairPartition(JSON.stringify(report)));
}

export function decodeMarksRepair(body: string | Uint8Array): MarksRepair {
  const r = parse("marks-repair", body, MARKS_REPAIR_MAX_BYTES);
  r.keys(["marks_stream_id", "restored", "untouched", "closed_at"]);
  const restored = r.integer("restored");
  return {
    marks_stream_id: r.streamIdentity("marks_stream_id"),
    restored,
    untouched: untouchedOf(r, restored),
    closed_at: r.time("closed_at"),
  };
}

export function encodeMarksRepair(report: MarksRepair): string {
  return JSON.stringify(decodeMarksRepair(JSON.stringify(report)));
}

export function decodeMoveBackRequest(body: string | Uint8Array): MoveBackRequest {
  const r = parse("move back request", body, MOVE_BACK_REQUEST_MAX_BYTES);
  r.keys(["op", "sid", "run_id"]);
  r.oneOf("op", MOVE_BACK_OPS);
  return {
    sid: r.session("sid"),
    run_id: r.matching("run_id", (value) => MOVE_BACK_RUN_ID_PATTERN.test(value), "a run id"),
  };
}

export function encodeMoveBackRequest(request: MoveBackRequest): string {
  const decoded = decodeMoveBackRequest(JSON.stringify({ op: "retire", ...request }));
  return JSON.stringify({ op: "retire", ...decoded });
}

export function decodeMoveBackReply(body: string | Uint8Array): MoveBackReply {
  const r = parse("move back reply", body, MOVE_BACK_REPLY_MAX_BYTES);
  const form = oneForm(r, ["retire", "error"] as const, "a reply");
  r.keys([form]);
  return form === "retire"
    ? { retire: r.oneOf("retire", MOVE_BACK_RETIRE_RESULTS) }
    : { error: moveBackError(r) };
}

export function encodeMoveBackReply(reply: MoveBackReply): string {
  return JSON.stringify(decodeMoveBackReply(JSON.stringify(reply)));
}
