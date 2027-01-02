import {
  decodeForm,
  encodeForm,
  type Forms,
  type FormValue,
  formMaxBytes,
} from "./envoy-native-forms";
import { PROJECT_KEY_MAX_BYTES } from "./envoy-native-frames";
import {
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  ENVOY_SESSION_LIST_MAX_BYTES,
  isNativeSessionId,
} from "./envoy-native-subjects";
import { SUBJECT_MAX_BYTES } from "./subject";

export const FANOUT_BUCKET = "envoy_fanout";
export const FANOUT_SLICES = 8;
export const FANOUT_STEPS_MAX = 255;
export const FANOUT_PROCESS_MAX_BYTES = 256;
export const FANOUT_NEW_SESSION_NAMES = 5;
export const FANOUT_LOSS_STORES = ["log", "mailboxes"] as const;
export type FanoutLossStore = (typeof FANOUT_LOSS_STORES)[number];
export const FANOUT_BEHIND_REASONS = [
  "copies_in_line",
  "mailbox_refuses",
  "mail_waited",
  "rights_not_readable",
] as const;
export type FanoutBehindReason = (typeof FANOUT_BEHIND_REASONS)[number];
export const FANOUT_STOP_CAUSES = ["sign_note", "loss_look", "hub_refused", "settings"] as const;
export type FanoutStopCause = (typeof FANOUT_STOP_CAUSES)[number];
export const FANOUT_QUESTION_VERSION = 1;
export const FANOUT_SEES = ["all", "public", "listed"] as const;
export type FanoutSees = (typeof FANOUT_SEES)[number];
export const FANOUT_INCOMPLETE_REASONS = [
  "list_unresolved",
  "private_list_unreadable",
  "private_list_unsynced",
] as const;
export type FanoutIncompleteReason = (typeof FANOUT_INCOMPLETE_REASONS)[number];
export const FANOUT_REFUSAL_CODES = ["bad_request", "answer_too_large"] as const;
export type FanoutRefusalCode = (typeof FANOUT_REFUSAL_CODES)[number];
export const FANOUT_REFUSAL_REASON_MAX_BYTES = 256;
/** The most bytes of a topic that matches a subject, in either spelling: the one that names the
 *  project apart is longer than a subject of the other by the project's token. */
export const FANOUT_TOPIC_MAX_BYTES = SUBJECT_MAX_BYTES + 1 + PROJECT_KEY_MAX_BYTES;

const KEY_SUBJECT_PREFIX = `$KV.${FANOUT_BUCKET}.`;

/** @internal The keys of FANOUT_BUCKET by the Go name of their key function: what each names
 *  after its prefix. */
export const FANOUT_KEYS = {
  Row: { prefix: "newest", names: "session" },
  Behind: { prefix: "behind", names: "session" },
  Place: { prefix: "place", names: "slice" },
  Owner: { prefix: "owner", names: "slice" },
  Sign: { prefix: "sign", names: "slice" },
  Loss: { prefix: "loss", names: "store" },
} as const;
type KeyKind = keyof typeof FANOUT_KEYS;

function sliceKey(kind: KeyKind, slice: number, session?: string): string {
  if (!Number.isInteger(slice) || slice < 0 || slice >= FANOUT_SLICES)
    throw new RangeError(`fanout slice is not from 0 to ${FANOUT_SLICES - 1}`);
  if (session !== undefined && !isNativeSessionId(session))
    throw new TypeError("fanout session is not a native session id");
  return `${FANOUT_KEYS[kind].prefix}.${slice}${session === undefined ? "" : `.${session}`}`;
}

export const fanoutRowKey = (slice: number, session: string): string =>
  sliceKey("Row", slice, session);
export const fanoutBehindKey = (slice: number, session: string): string =>
  sliceKey("Behind", slice, session);
export const fanoutPlaceKey = (slice: number): string => sliceKey("Place", slice);
export const fanoutOwnerKey = (slice: number): string => sliceKey("Owner", slice);
export const fanoutSignKey = (slice: number): string => sliceKey("Sign", slice);
export function fanoutLossKey(store: string): string {
  if (!(FANOUT_LOSS_STORES as readonly string[]).includes(store))
    throw new TypeError("fanout loss store must be log or mailboxes");
  return `${FANOUT_KEYS.Loss.prefix}.${store}`;
}

function keyMaxBytes(kind: KeyKind): number {
  const { prefix, names } = FANOUT_KEYS[kind];
  const slice = `.${FANOUT_SLICES - 1}`.length;
  const tail =
    names === "store"
      ? 1 + Math.max(...FANOUT_LOSS_STORES.map((store) => store.length))
      : names === "session"
        ? slice + 1 + ENVOY_NATIVE_SESSION_ID_MAX_BYTES
        : slice;
  return prefix.length + tail;
}

export const FANOUT_KEY_MAX_BYTES = Math.max(
  ...(Object.keys(FANOUT_KEYS) as KeyKind[]).map(keyMaxBytes)
);

export const FANOUT_ROW_SUBJECT_MAX_BYTES = KEY_SUBJECT_PREFIX.length + keyMaxBytes("Row");
export const FANOUT_BEHIND_SUBJECT_MAX_BYTES = KEY_SUBJECT_PREFIX.length + keyMaxBytes("Behind");
export const FANOUT_PLACE_SUBJECT_MAX_BYTES = KEY_SUBJECT_PREFIX.length + keyMaxBytes("Place");
export const FANOUT_OWNER_SUBJECT_MAX_BYTES = KEY_SUBJECT_PREFIX.length + keyMaxBytes("Owner");
export const FANOUT_SIGN_SUBJECT_MAX_BYTES = KEY_SUBJECT_PREFIX.length + keyMaxBytes("Sign");
export const FANOUT_LOSS_SUBJECT_MAX_BYTES = KEY_SUBJECT_PREFIX.length + keyMaxBytes("Loss");

/** @internal The generator reads these fields so that both languages keep one wire layout. */
export const FANOUT_WIRE_FORMS = {
  FanoutListEntry: [
    { name: "log_seq", go: "LogSeq", kind: "uint", doc: "The entry's own number in the log." },
    { name: "write_id", go: "WriteID", kind: "id", doc: "Its Envoy-List-Write id." },
    {
      name: "first_seq",
      go: "FirstSeq",
      kind: "uint",
      doc: "The number of its first writing, which a renewal keeps.",
    },
    {
      name: "write_before",
      go: "WriteBefore",
      kind: "id",
      optional: true,
      doc: "The Envoy-List-Write id of the entry it names before it (Envoy-List-Write-Before), absent where it names none.",
    },
    {
      name: "stored_at",
      go: "StoredAt",
      kind: "time",
      doc: "Its server stored time as the slice read it, in nanoseconds since 1970.",
    },
    {
      name: "log_id",
      go: "LogID",
      kind: "store",
      doc: "The complete log identity under which the slice accepted it.",
    },
    {
      name: "records_id",
      go: "RecordsID",
      kind: "store",
      doc: "The identity of the session records under which the slice accepted it.",
    },
  ],
  FanoutListID: [
    { name: "log_seq", go: "LogSeq", kind: "uint", doc: "The entry's own number in the log." },
    { name: "write_id", go: "WriteID", kind: "id", doc: "Its Envoy-List-Write id." },
  ],
  FanoutSubagentBeforeList: [
    {
      name: "log_seq",
      go: "LogSeq",
      kind: "uint",
      doc: "The log number of the first subagent message while no list or end of the session counted.",
    },
    {
      name: "stored_at",
      go: "StoredAt",
      kind: "time",
      doc: "Its server stored time, in nanoseconds since 1970.",
    },
  ],
  FanoutRow: [
    {
      name: "copy",
      go: "Copy",
      kind: "uint",
      zero: "v105 design, Lists, historical chains and move starts: behind mark, row move note, then first copy",
      doc: "The number of the session's newest copy or gap entry in its mailbox, 0 before the first.",
    },
    {
      name: "gap",
      go: "Gap",
      kind: "true",
      when: "copy",
      optional: true,
      doc: "True when that newest entry is a gap, which names no source message.",
    },
    {
      name: "stored_at",
      go: "StoredAt",
      kind: "time",
      when: "copy",
      doc: "Its server stored time in the mailbox, in nanoseconds since 1970.",
    },
    {
      name: "mailbox_id",
      go: "MailboxID",
      kind: "store",
      when: "copy",
      kept: true,
      doc: "The mailbox identity under which copy and steps count.",
    },
    {
      name: "message_id",
      go: "MessageID",
      kind: "digest",
      when: "copy",
      doc: "Its Envoy-Message-Id.",
    },
    {
      name: "log_id",
      go: "LogID",
      kind: "store",
      doc: "The log identity under which log_seq, from_list_log_seq and removal_seq count. list and previous_list each name their own, ready_owed is compared by its write id, and subagent_before_list counts by standing here.",
    },
    {
      name: "log_seq",
      go: "LogSeq",
      kind: "uint",
      when: "copy",
      optionalWith: "gap",
      doc: "The log number that the row goes by: the newest copy's Envoy-Log-Seq, or the last_lost_log_seq of a later gap that names a higher one. Any other gap of the same stay and log leaves it and its time as they are.",
    },
    {
      name: "log_time",
      go: "LogTime",
      kind: "time",
      when: "log_seq",
      optionalWith: "gap",
      doc: "When the log stored the message at log_seq, in nanoseconds since 1970 (Envoy-Log-Time), where a copy gave that number.",
    },
    {
      name: "gap_at",
      go: "GapAt",
      kind: "time",
      when: "log_seq",
      unless: "log_time",
      doc: "When the mailbox stored the gap that gave log_seq, in nanoseconds since 1970. log_seq covers no message that the log stored later.",
    },
    {
      name: "change",
      go: "Change",
      kind: "uint",
      zero: "calls v58 lines 99, 401",
      when: "copy",
      doc: "The change by which the session came to its path, as the newest copy or gap names it (Envoy-Change).",
    },
    {
      name: "from_change",
      go: "FromChange",
      kind: "uint",
      optional: true,
      doc: "The move-start note: the came_by of the move whose from fan-out took, written before that move's first copy.",
    },
    {
      name: "from_list_log_seq",
      go: "FromListLogSeq",
      kind: "uint",
      when: "from_change",
      doc: "The note's list: the own log number of the list entry whose start fan-out took. The note is void where a restored log ended before that number.",
    },
    {
      name: "list",
      go: "List",
      kind: "FanoutListEntry",
      optional: true,
      doc: "The newest list entry at or below the slice's place.",
    },
    {
      name: "previous_list",
      go: "PreviousList",
      kind: "FanoutListEntry",
      optional: true,
      doc: "The list entry before it.",
    },
    {
      name: "removal_seq",
      go: "RemovalSeq",
      kind: "uint",
      optional: true,
      doc: "The own log number of the newest entry whose project_removed word is stored.",
    },
    {
      name: "steps",
      go: "Steps",
      kind: "uints",
      max: FANOUT_STEPS_MAX,
      zero: "calls v58 line 387",
      when: "copy",
      doc: "Older copy numbers, newest first, ending with the number that the oldest of them names before it: a hint.",
    },
    {
      name: "subagent_before_list",
      go: "SubagentBeforeList",
      kind: "FanoutSubagentBeforeList",
      optional: true,
      doc: "The first subagent message that came while no list or end of the session counted; no text.",
    },
    {
      name: "ready_owed",
      go: "ReadyOwed",
      kind: "FanoutListID",
      optional: true,
      doc: "The list entry whose delivery_ready is owed.",
    },
  ],
  FanoutStop: [
    {
      name: "cause",
      go: "Cause",
      kind: "word",
      words: FANOUT_STOP_CAUSES,
      wordPrefix: "FanoutStop",
      doc: "Why the slice stands still.",
    },
    {
      name: "since",
      go: "Since",
      kind: "time",
      doc: "When it first stood still, in nanoseconds since 1970.",
    },
  ],
  FanoutBegan: [
    {
      name: "log_id",
      go: "LogID",
      kind: "store",
      doc: "The log identity of the slice's first place under this bucket.",
    },
    {
      name: "log_seq",
      go: "LogSeq",
      kind: "uint",
      zero: "v105 design, Rows, places and behind marks: the log place; a first place on an empty log is 0",
      doc: "That place's log number.",
    },
  ],
  FanoutPlace: [
    { name: "log_id", go: "LogID", kind: "store", doc: "The log identity of log_seq." },
    {
      name: "log_seq",
      go: "LogSeq",
      kind: "uint",
      zero: "v105 design, Rows, places and behind marks: the log place",
      doc: "The log number up to which every recipient has its row or behind mark.",
    },
    {
      name: "log_at",
      go: "LogAt",
      kind: "time",
      when: "log_seq",
      doc: "That message's server stored time, in nanoseconds since 1970.",
    },
    {
      name: "look_sum",
      go: "LookSum",
      kind: "checksum",
      optional: true,
      doc: "The checksum of what the slice read of the log above look_seq and up to log_seq, under log_id. A place without it holds neither look_seq nor look_at, and its next look starts at log_seq.",
    },
    {
      name: "look_seq",
      go: "LookSeq",
      kind: "uint",
      zero: "v109 design, The stored start of the look: a first start in an empty log is 0",
      beside: "look_sum",
      notAbove: "log_seq",
      doc: "The log number at which the slice's next look starts, under log_id.",
    },
    {
      name: "look_at",
      go: "LookAt",
      kind: "time",
      zero: "v109 design, The stored start of the look: 0 where no message stands at the start",
      beside: "look_sum",
      doc: "The server stored time of the message at look_seq, in nanoseconds since 1970, and 0 where no message stands there.",
    },
    {
      name: "began",
      go: "Began",
      kind: "FanoutBegan",
      readOptional: "calls v91 part 2",
      doc: "Where the slice began under this bucket. The writer sets it at the slice's first place there, and changes it only where an owner could not read it, and then to number 0. A reader that finds it absent or malformed reads the place without it, as not known, and a write without it is refused (calls v91 part 2).",
    },
    {
      name: "mailbox_id",
      go: "MailboxID",
      kind: "store",
      doc: "The mailbox identity of mailbox_seq.",
    },
    {
      name: "mailbox_seq",
      go: "MailboxSeq",
      kind: "uint",
      zero: "v105 design, Rows, places and behind marks: the mailbox place",
      doc: "The mailbox number through which the rows' copy numbers are right.",
    },
    {
      name: "named_seq",
      go: "NamedSeq",
      kind: "uint",
      zero: "v105 design, Rows, places and behind marks: the mailbox place",
      doc: "The highest log number that a copy at or below mailbox_seq names.",
    },
    {
      name: "named_log_id",
      go: "NamedLogID",
      kind: "store",
      when: "named_seq",
      doc: "The log identity under which named_seq and named_at count.",
    },
    {
      name: "named_at",
      go: "NamedAt",
      kind: "time",
      when: "named_seq",
      doc: "That message's server stored time, in nanoseconds since 1970.",
    },
    {
      name: "empty_at",
      go: "EmptyAt",
      kind: "time",
      zero: "v105 design, Rows, places and behind marks: the log place records whether nothing remained",
      doc: "0 unless this write found nothing left to read; then when it wrote, in nanoseconds since 1970. A place that moved on after an empty one holds 0.",
    },
    {
      name: "stopped",
      go: "Stopped",
      kind: "FanoutStop",
      optional: true,
      doc: "Why the slice stands still, until the next write that moves its place.",
    },
  ],
  FanoutOwner: [
    {
      name: "process",
      go: "Process",
      kind: "text",
      max: FANOUT_PROCESS_MAX_BYTES,
      doc: "The owning process's id, fresh at each start.",
    },
  ],
  FanoutNameCount: [
    {
      name: "count",
      go: "Count",
      kind: "uint",
      zero: "v105 design, Rows, places and behind marks: the behind key's new-session counts",
      doc: "How many messages to the name waited at the session's first list.",
    },
    {
      name: "last_seq",
      go: "LastSeq",
      kind: "uint",
      zero: "v105 design, Rows, places and behind marks: the behind key's new-session counts",
      doc: "The name's last log number then.",
    },
  ],
  FanoutNewSession: [
    {
      name: "counts",
      go: "Counts",
      kind: "FanoutNameCount",
      exactly: FANOUT_NEW_SESSION_NAMES,
      doc: "One count for each of the session's ordinary direct names.",
    },
    {
      name: "log_first",
      go: "LogFirst",
      kind: "uint",
      doc: "The log's first number at the count.",
    },
  ],
  FanoutBehind: [
    { name: "log_id", go: "LogID", kind: "store", doc: "The log identity of log_seq." },
    {
      name: "log_seq",
      go: "LogSeq",
      kind: "uint",
      zero: "v105 design, Rows, places and behind marks: after recovery the owed position is the resume point, 0 after a rebuild",
      doc: "The session's own place in the log.",
    },
    {
      name: "log_at",
      go: "LogAt",
      kind: "time",
      when: "log_seq",
      optional: true,
      doc: "When the log stored the message at log_seq, in nanoseconds since 1970, where the owner has read it.",
    },
    {
      name: "list",
      go: "List",
      kind: "list",
      max: ENVOY_SESSION_LIST_MAX_BYTES,
      doc: "The list entry in force at that place: one JSON object.",
    },
    {
      name: "list_log_seq",
      go: "ListLogSeq",
      kind: "uint",
      doc: "That list entry's own number in the log.",
    },
    {
      name: "list_log_id",
      go: "ListLogID",
      kind: "store",
      doc: "The log identity under which list_log_seq counts.",
    },
    {
      name: "list_write_id",
      go: "ListWriteID",
      kind: "id",
      doc: "That list entry's Envoy-List-Write id.",
    },
    {
      name: "list_count_from",
      go: "ListCountFrom",
      kind: "uint",
      zero: "v105 design, Rows, places and behind marks: a moved stay's first list counts from its capped from; Lists, historical chains and move starts: the start is the least of n and the caps",
      doc: "The position in the log from which that list entry counts.",
    },
    {
      name: "change",
      go: "Change",
      kind: "uint",
      zero: "calls v58 lines 99, 401",
      doc: "The change by which the session came to its path.",
    },
    {
      name: "reason",
      go: "Reason",
      kind: "word",
      words: FANOUT_BEHIND_REASONS,
      wordPrefix: "FanoutBehind",
      doc: "Why the session's copies wait.",
    },
    {
      name: "new_session",
      go: "NewSession",
      kind: "FanoutNewSession",
      optional: true,
      doc: "For a new session: the mail that waited for it at its first list.",
    },
    {
      name: "owes_since",
      go: "OwesSince",
      kind: "int",
      optional: true,
      doc: "Only while the session is owed a gap that its mailbox refused or did not answer: the since of that gap, as the gap would store it, in milliseconds since 1970.",
    },
  ],
  FanoutSign: [
    {
      name: "store",
      go: "Store",
      kind: "store",
      doc: "The identity of the store that shows the sign.",
    },
    { name: "bucket", go: "Bucket", kind: "store", doc: "The identity of FanoutBucket." },
    {
      name: "seq",
      go: "Seq",
      kind: "uint",
      doc: "The number that the sign names: a copy's or a log message's number, a list entry's own number in the log, or the log number of the slice's stored place.",
    },
    {
      name: "publication_digest",
      go: "PublicationDigest",
      kind: "digest",
      optional: true,
      doc: "Only where the sign names a copy or a log message: the digest of the message noted at that number.",
    },
    {
      name: "write_id",
      go: "WriteID",
      kind: "id",
      optional: true,
      unless: "publication_digest",
      doc: "Only where the sign names a list entry that a row keeps: the entry's Envoy-List-Write id.",
    },
    {
      name: "stored_at",
      go: "StoredAt",
      kind: "uint",
      doc: "The server stored time that the owner noted for seq, in milliseconds since 1970.",
    },
    {
      name: "look_sum",
      go: "LookSum",
      kind: "checksum",
      optional: true,
      unless: ["publication_digest", "write_id"],
      doc: "Only where the sign names the slice's stored place: that place's look_sum, the checksum of what the slice read of the log above look_seq and up to seq.",
    },
    {
      name: "look_seq",
      go: "LookSeq",
      kind: "uint",
      zero: "v109 design, The stored start of the look: a first start in an empty log is 0",
      beside: "look_sum",
      notAbove: "seq",
      doc: "That place's look_seq, the log number at which the slice's next look starts.",
    },
    {
      name: "look_at",
      go: "LookAt",
      kind: "uint",
      zero: "v109 design, The stored start of the look: 0 where no message stands at the start",
      beside: "look_sum",
      doc: "That place's look_at, the server stored time of the message at look_seq, in milliseconds since 1970, and 0 where no message stands there.",
    },
  ],
  FanoutLoss: [
    { name: "value", go: "Value", kind: "id", doc: "The store's loss value now." },
    {
      name: "before",
      go: "Before",
      kind: "prior_id",
      doc: "The loss value before it, empty at the first draw and where a rebuild of the key finds no copy that carries an older stream's value, or proves the present value where the log lost messages between the two.",
    },
    {
      name: "through",
      go: "Through",
      kind: "uint",
      zero: "v105 design, Rows, places and behind marks: the loss keys, through 0 at first use and after a rebuild",
      doc: "The store's last number up to which nothing was lost. It is 0 at the first draw and after a rebuild that cannot prove one. A rebuild of the log's key proves the highest number that a place names where the same message still stands there, also while before is empty.",
    },
    {
      name: "at",
      go: "At",
      kind: "uint",
      doc: "The server stored time of the store's entry at through, or, where that entry no longer stands, of the nearest lower entry that does, in milliseconds since 1970. Where no entry stands at or below through, or through is 0, 72 hours before the newest time that any of fan-out's places holds for that store under the lost identity: log_at for the log, named_at for the mailboxes, where 0 or an absent named_at counts as none and a place that already names the new identity does not count. Only where no place holds one, as after a bucket rebuild, is it 144 hours before the draw (calls v73).",
    },
    {
      name: "stream_id",
      go: "StreamID",
      kind: "stream",
      doc: "The store's envoy_stream_id.",
    },
  ],
  FanoutRequester: [
    {
      name: "sees",
      go: "Sees",
      kind: "word",
      words: FANOUT_SEES,
      wordPrefix: "FanoutSees",
      doc: "What the requester may see. all is every project, for an asker that judges for its own callers. public is each project that is not private, and the private ones that projects names. listed is what projects names alone, a restricted member's rights.",
    },
    {
      name: "projects",
      go: "Projects",
      kind: "project_key",
      many: "some",
      optional: true,
      doc: "The projects that the requester may see by name, absent where there are none.",
    },
  ],
  FanoutQuestion: [
    {
      name: "v",
      go: "V",
      kind: "int",
      max: FANOUT_QUESTION_VERSION,
      doc: "The version of this form.",
    },
    {
      name: "requester",
      go: "Requester",
      kind: "FanoutRequester",
      doc: "For whom the question is asked.",
    },
    {
      name: "topic",
      go: "Topic",
      kind: "subject",
      doc: "The topic that the question is about: a subject without a wildcard, as a message is stored on.",
    },
  ],
  FanoutFollower: [
    {
      name: "session",
      go: "Session",
      kind: "session",
      doc: "The session's id.",
    },
    {
      name: "topics",
      go: "Topics",
      kind: "text",
      max: FANOUT_TOPIC_MAX_BYTES,
      many: "some",
      doc: "The topics of the session's list that match the asked one, as the list writes them and in its order.",
    },
  ],
  FanoutRefusal: [
    {
      name: "code",
      go: "Code",
      kind: "word",
      words: FANOUT_REFUSAL_CODES,
      wordPrefix: "FanoutRefused",
      doc: "bad_request for a question that this build does not read, and answer_too_large for a slice's answer above the server's limit for a message.",
    },
    {
      name: "reason",
      go: "Reason",
      kind: "text",
      max: FANOUT_REFUSAL_REASON_MAX_BYTES,
      doc: "For a log line. It holds no value of the question.",
    },
  ],
  FanoutAnswer: [
    {
      name: "v",
      go: "V",
      kind: "int",
      max: FANOUT_QUESTION_VERSION,
      doc: "The version of this form.",
    },
    {
      name: "refusal",
      go: "Refusal",
      kind: "FanoutRefusal",
      optional: true,
      doc: "Why there is no answer. The fields below stand only without it.",
    },
    {
      name: "slice",
      go: "Slice",
      kind: "int",
      zero: "v105 design, Ownership, liveness and takeover: a slice is a remainder modulo FANOUT_SLICES",
      max: FANOUT_SLICES - 1,
      unless: "refusal",
      doc: "The slice that answers.",
    },
    {
      name: "log_id",
      go: "LogID",
      kind: "store",
      unless: "refusal",
      doc: "The log identity of log_seq.",
    },
    {
      name: "log_seq",
      go: "LogSeq",
      kind: "int",
      zero: "v105 design, Rows, places and behind marks: the log place; a first place on an empty log is 0",
      unless: "refusal",
      doc: "The log number at which the answer stands.",
    },
    {
      name: "followers",
      go: "Followers",
      kind: "FanoutFollower",
      many: "any",
      unless: "refusal",
      doc: "The slice's sessions whose list in force follows the topic, in no order. A session that the requester may not see is left out without a word, and the answer is no less whole for it.",
    },
    {
      name: "incomplete",
      go: "Incomplete",
      kind: "word",
      words: FANOUT_INCOMPLETE_REASONS,
      wordPrefix: "FanoutIncomplete",
      many: "some",
      optional: true,
      unless: "refusal",
      doc: "Why followers can be missing, naming no session and no count. list_unresolved is a session whose list the slice cannot read or has yet to find. The others are why the list of private projects does not count, where only that list could show who is a follower.",
    },
  ],
} as const satisfies Forms;

type Form<N extends keyof typeof FANOUT_WIRE_FORMS> = FormValue<typeof FANOUT_WIRE_FORMS, N>;
export type FanoutListEntry = Form<"FanoutListEntry">;
export type FanoutListID = Form<"FanoutListID">;
export type FanoutSubagentBeforeList = Form<"FanoutSubagentBeforeList">;
export type FanoutRow = Form<"FanoutRow">;
export type FanoutStop = Form<"FanoutStop">;
export type FanoutPlace = Form<"FanoutPlace">;
export type FanoutOwner = Form<"FanoutOwner">;
export type FanoutNameCount = Form<"FanoutNameCount">;
export type FanoutNewSession = Form<"FanoutNewSession">;
export type FanoutBehind = Form<"FanoutBehind">;
export type FanoutSign = Form<"FanoutSign">;
export type FanoutLoss = Form<"FanoutLoss">;
export type FanoutRequester = Form<"FanoutRequester">;
export type FanoutQuestion = Form<"FanoutQuestion">;
export type FanoutFollower = Form<"FanoutFollower">;
export type FanoutRefusal = Form<"FanoutRefusal">;
export type FanoutAnswer = Form<"FanoutAnswer">;

export const FANOUT_ROW_MAX_BYTES = formMaxBytes(FANOUT_WIRE_FORMS, "FanoutRow");
export const FANOUT_PLACE_MAX_BYTES = formMaxBytes(FANOUT_WIRE_FORMS, "FanoutPlace");
export const FANOUT_OWNER_MAX_BYTES = formMaxBytes(FANOUT_WIRE_FORMS, "FanoutOwner");
export const FANOUT_BEHIND_MAX_BYTES = formMaxBytes(FANOUT_WIRE_FORMS, "FanoutBehind");
export const FANOUT_SIGN_MAX_BYTES = formMaxBytes(FANOUT_WIRE_FORMS, "FanoutSign");
export const FANOUT_LOSS_MAX_BYTES = formMaxBytes(FANOUT_WIRE_FORMS, "FanoutLoss");

export const decodeFanoutRow = (body: string | Uint8Array): FanoutRow =>
  decodeForm(FANOUT_WIRE_FORMS, "FanoutRow", body, FANOUT_ROW_MAX_BYTES);
export const encodeFanoutRow = (value: FanoutRow): string =>
  encodeForm(FANOUT_WIRE_FORMS, "FanoutRow", value, FANOUT_ROW_MAX_BYTES);
export const decodeFanoutPlace = (body: string | Uint8Array): FanoutPlace =>
  decodeForm(FANOUT_WIRE_FORMS, "FanoutPlace", body, FANOUT_PLACE_MAX_BYTES);
export const encodeFanoutPlace = (value: FanoutPlace): string =>
  encodeForm(FANOUT_WIRE_FORMS, "FanoutPlace", value, FANOUT_PLACE_MAX_BYTES);
export const decodeFanoutOwner = (body: string | Uint8Array): FanoutOwner =>
  decodeForm(FANOUT_WIRE_FORMS, "FanoutOwner", body, FANOUT_OWNER_MAX_BYTES);
export const encodeFanoutOwner = (value: FanoutOwner): string =>
  encodeForm(FANOUT_WIRE_FORMS, "FanoutOwner", value, FANOUT_OWNER_MAX_BYTES);
export const decodeFanoutBehind = (body: string | Uint8Array): FanoutBehind =>
  decodeForm(FANOUT_WIRE_FORMS, "FanoutBehind", body, FANOUT_BEHIND_MAX_BYTES);
export const encodeFanoutBehind = (value: FanoutBehind): string =>
  encodeForm(FANOUT_WIRE_FORMS, "FanoutBehind", value, FANOUT_BEHIND_MAX_BYTES);
export const decodeFanoutSign = (body: string | Uint8Array): FanoutSign =>
  decodeForm(FANOUT_WIRE_FORMS, "FanoutSign", body, FANOUT_SIGN_MAX_BYTES);
export const encodeFanoutSign = (value: FanoutSign): string =>
  encodeForm(FANOUT_WIRE_FORMS, "FanoutSign", value, FANOUT_SIGN_MAX_BYTES);
export const decodeFanoutLoss = (body: string | Uint8Array): FanoutLoss =>
  decodeForm(FANOUT_WIRE_FORMS, "FanoutLoss", body, FANOUT_LOSS_MAX_BYTES);
export const encodeFanoutLoss = (value: FanoutLoss): string =>
  encodeForm(FANOUT_WIRE_FORMS, "FanoutLoss", value, FANOUT_LOSS_MAX_BYTES);

export const decodeFanoutQuestion = (body: string | Uint8Array): FanoutQuestion =>
  decodeForm(FANOUT_WIRE_FORMS, "FanoutQuestion", body);
export const encodeFanoutQuestion = (value: FanoutQuestion): string =>
  encodeForm(FANOUT_WIRE_FORMS, "FanoutQuestion", value);
export const decodeFanoutAnswer = (body: string | Uint8Array): FanoutAnswer =>
  decodeForm(FANOUT_WIRE_FORMS, "FanoutAnswer", body);
export const encodeFanoutAnswer = (value: FanoutAnswer): string =>
  encodeForm(FANOUT_WIRE_FORMS, "FanoutAnswer", value);
