import type {
  CanonicalScope,
  EnvoyPresence,
  HeartbeatMailRequest,
  NativeHeaders,
  SessionHandled,
  SessionList,
  SessionMailCopy,
  SessionMailPageGap,
  SessionPlace,
  SessionRefuseReason,
  SessionReplaced,
} from "@legion/contracts/envoy-native";

export interface Clock {
  now(): number;
  setTimer(ms: number, run: () => void): () => void;
}

export type Verb = "list" | "mail" | "receipt" | "refuse" | "read" | "heartbeat";
export interface Frame {
  readonly subject: string;
  readonly headers: NativeHeaders;
  readonly body: Uint8Array;
  readonly reply?: string;
}
export interface Delivery extends Frame {
  readonly kind: "answer" | "live";
  readonly connection: string;
  readonly at: number;
}

/** @internal raw and unknownCode replace encoded answers with deliberately invalid or future wire bytes. raw can name $request_id. */
export interface Fault {
  readonly request?: "lost" | { readonly lateBy: number } | { readonly twiceBy: number };
  readonly answer?:
    | "lost"
    | "bad_request"
    | { readonly lateBy: number }
    | { readonly raw: string }
    | { readonly tryAgain: number }
    | { readonly unknownCode: string }
    | { readonly mailUnknown: number };
}
export type LiveFault =
  | "lost"
  | {
      readonly lateBy?: number;
      readonly headers?: Readonly<Record<string, string | null>>;
      readonly body?: string;
    };
export interface Call {
  readonly at: number;
  readonly connection: string;
  readonly verb: Verb;
  readonly request: Frame;
  readonly arrivals: number[];
  readonly answers: Delivery[];
}
export interface Settings {
  isAway: boolean;
  unavailable?: number;
  canWritePresence: boolean;
  canNoteGaps: boolean;
  canReadMoves: boolean;
  isFanoutHeld: boolean;
  pageSize: number;
  seesUpTo?: bigint;
  /** @internal The store of the CI events gives no answer. */
  isCiStoreSilent?: boolean;
  /** @internal Numbers at which the log gives no answer. */
  unreadableLog?: readonly bigint[];
  /** @internal Numbers at which the log says that it has nothing, though it has lower and higher ones. */
  holesInLog?: readonly bigint[];
}
export type TopicRule =
  | { readonly refused: string; readonly instead?: string }
  | { readonly later: number }
  | { readonly leaves_out: readonly string[] };

export interface StoredList {
  /** @internal `list_seq` is the number of the first writing, which a renewal keeps. */
  list: SessionList;
  /** @internal The entry's own number in the log. */
  log_seq: bigint;
  readonly write_id: string;
  /** @internal Its first writing's place among all writes, which no restore takes back. */
  readonly since: number;
  /** @internal The write id of the entry on which this one was written, absent if there was none. */
  readonly write_before?: string;
  /** @internal The write id of its first writing, only in a list that the service has written again. */
  readonly first_write?: string;
  readonly writtenLog: string;
  /** @internal The records whose copy this is. Under another identity the same running number can be another list. */
  readonly writtenRecords: string;
  count: bigint;
  ended: boolean;
  /** @internal Who gets the session's direct mail since its replacement, and when the log stored that. Then `list` is the one
   * before the replacement, and `ended` says whether that was the session's own end. */
  readonly handover?: { readonly to: string; readonly since: number; readonly storedAt: number };
  writtenAt: number;
  context: string;
  scope: CanonicalScope;
  waiting: Map<string, number>;
  came_back?: {
    readonly after: bigint;
    readonly projects: readonly string[];
    readonly others: boolean;
  };
}
export interface Message {
  readonly id: string;
  readonly body: string;
  readonly project: string;
  readonly kind: string;
  readonly first_at: number;
  readonly log_id: string;
  readonly log_seq: bigint;
  /** @internal Its writing's place among all writes. */
  readonly since: number;
  readonly isDamaged: boolean;
  /** @internal The daemon's instruction to this session alone. */
  readonly isInstruction?: true;
  readonly mentions: readonly string[];
  /** @internal The text of the CI event of which the body is the reference, as long as its store has it. */
  readonly event?: string;
  readonly origin_subject: string;
  readonly publisher: string;
}
export interface CopyEntry extends SessionPlace {
  readonly type: "copy";
  readonly copy: SessionMailCopy;
  readonly message: Message;
  readonly context: string;
  readonly storedAt: number;
  /** @internal The move that began the stay of the list by which it was made. */
  readonly came_by?: bigint;
  lost: boolean;
  /** @internal Whether no page shows the copy now. It is neither lost nor read. */
  hidden?: boolean;
}
export interface GapEntry extends SessionPlace {
  readonly type: "gap";
  readonly before: bigint;
  readonly list_seq: bigint;
  /** @internal Why fan-out wrote it, and since when it says that mail can be missing. */
  readonly reason: string;
  readonly since: number;
  readonly came_by?: bigint;
  readonly context: string;
  readonly first_at: number;
}
export type Entry = CopyEntry | GapEntry;
export type LogEntry =
  | {
      readonly kind: "list";
      readonly session: string;
      readonly entry: StoredList;
      readonly storedAt: number;
    }
  | { readonly kind: "message"; readonly session: string; readonly message: Message };
export interface LogStore {
  id: string;
  last: bigint;
  lastAt?: number;
  writes: { readonly through: bigint; readonly at: number }[];
  /** @internal Each identity that the log has left, and up to which number and time it still held the same under the next one. */
  returns: readonly { readonly before: string; readonly at: number; readonly through: bigint }[];
  lists: Map<string, StoredList>;
  entries: LogEntry[];
}
export interface SessionRecord {
  mailbox_id: string;
  log_id: string;
  records_id: string;
  fanout_id: string;
  stated_records_id: string;
  writtenAt: number;
  place: SessionPlace;
  refused: {
    readonly seq: bigint;
    readonly reason: SessionRefuseReason;
    readonly notice: string;
  }[];
  gaps: SessionMailPageGap[];
  told: bigint[];
  /** @internal How far others have handled the mailbox of this session. */
  others_place?: SessionPlace;
  /** @internal The newest copy of which a loss of a store hides who has handled it. */
  maybe_up_to?: bigint;
  /** @internal The session has signed in over a handover. */
  woke?: true;
  /** @internal The highest number of the log that any former reader had handled when this session took its mail back, or confirmed in
   * a mailbox of its own. */
  former_handled?: { readonly log_id: string; readonly log_seq: bigint };
  handled?: SessionHandled;
  /** @internal What an operator gives again of this mailbox: the handled copies from `next` to `to`. */
  given_again?: {
    next: bigint;
    readonly to: bigint;
    readonly since: number;
    readonly given_at: number;
  };
  /** @internal The copies of this mailbox that a server brought late. */
  late?: readonly { readonly seq: bigint; readonly given_at: number }[];
  last_given_at?: number;
  context?: string;
  /** @internal The move for which the place was last set, and whether the first list after it still has to come. */
  place_set_for?: bigint;
  first_list_open?: true;
  /** @internal The list that has to go into the log again, and the number of that log above which it has to stand. Its loss has
   * its gap. While that log is below the number nothing takes this off the record. */
  write_back?: { readonly write_id: string; readonly log_id: string; readonly above: bigint };
  whole_wanted?: {
    readonly log_id: string;
    readonly above?: bigint;
    readonly every?: true;
    readonly since: number;
  };
}

/** @internal The sessions that one has named as replaced, the newest first. They give nobody any mail: only a handover does. */
export interface ReplacedNames {
  readonly sessions: readonly {
    readonly session: string;
    readonly since: number;
    /** @internal A move back to the old path took its mail away again. */
    readonly isBack?: true;
  }[];
  readonly left_out: number;
  readonly left_out_since?: number;
}

/** @internal Who waits for the mail of a session that has to be gone first. The former reader comes last, and only once the session has
 * been gone for five minutes. */
export interface OpenLook {
  readonly since: number;
  readonly askers: readonly string[];
  readonly former?: { readonly reader: string; readonly leftAt?: number };
}
export interface RecordStore {
  id: string;
  sessions: Map<string, SessionRecord>;
  lists: Map<string, StoredList>;
  names: Map<string, ReplacedNames>;
  looks: Map<string, OpenLook>;
}
export interface MailboxStore {
  id: string;
  last: bigint;
  entries: Map<string, Entry[]>;
  recovery?: { readonly before: string; readonly through: bigint; readonly at: number };
}
export interface FanoutRow extends StoredList {
  /** @internal The log had lost the list on which this one was written. The gap goes in before the first copy. */
  isGapDue: boolean;
  /** @internal The identity that the records had when fan-out took this entry. */
  readonly takenUnder: string;
}

/** @internal How far fan-out has read, when the log stored that entry, and when it stored the newest message that has a copy. */
export interface FanoutPlace {
  readonly log_id: string;
  readonly log_seq: bigint;
  readonly log_at?: number;
  readonly named_at?: number;
}

/** @internal What fan-out has read of the log: how far, and for each session the list by which it copies. */
export interface FanoutStore {
  id: string;
  place: FanoutPlace;
  /** @internal The first place that was written under this bucket's identity. */
  readonly began?: { readonly log_id: string; readonly log_seq: bigint };
  rows: Map<string, FanoutRow>;
  /** @internal The sessions for which fan-out is behind, and the place that it had then. */
  behind: Map<string, { readonly log_id: string; readonly log_seq: bigint }>;
}
export interface Moment {
  readonly log: LogStore;
  readonly records: RecordStore;
  readonly mailboxes: MailboxStore;
  readonly fanout: FanoutStore;
}
export interface Presence {
  readonly presence: EnvoyPresence;
  readonly mail?: HeartbeatMailRequest;
  readonly at: number;
}
export interface Connection {
  readonly session: string;
  readonly program: string;
  readonly rights: CanonicalScope;
  readonly context: string;
  up: boolean;
  liveAt: number;
}
export type Pending =
  | {
      readonly kind: "request";
      readonly at: number;
      readonly order: number;
      readonly call: number;
      readonly fault: Fault;
    }
  | {
      readonly kind: "delivery";
      readonly at: number;
      readonly order: number;
      readonly frame: Delivery;
      readonly call?: number;
    };

/** @internal All search state is plain data, including queued requests; callback functions never enter a snapshot. */
export interface ServiceState extends Moment {
  log: LogStore;
  records: RecordStore;
  mailboxes: MailboxStore;
  fanout: FanoutStore;
  settings: Settings;
  connections: Record<string, Connection>;
  presences: Map<string, Map<string, Presence>>;
  asked: Call[];
  output: Delivery[];
  pending: Pending[];
  faults: Partial<Record<Verb, Fault[]>>;
  liveFaults: Record<string, LiveFault[]>;
  notices: {
    readonly session: string;
    readonly seq: bigint;
    readonly reason: SessionRefuseReason;
    readonly notice: string;
  }[];
  topicRules: Map<string, TopicRule>;
  cameBy: Map<string, bigint>;
  /** @internal The identity that the log had at each session's move, from the record of that move. */
  movedUnder: Map<string, string>;
  /** @internal What each session followed on the old path, from the record of its move. */
  oldTopics: Map<string, readonly string[]>;
  /** @internal The sessions whose newest move led back to the old path. */
  back: Set<string>;
  /** @internal The answers to a name in `replaces` that a test sets in place of what the stores say. */
  replacedWords: Map<string, SessionReplaced>;
  /** @internal For a number in the log, when a look for a `base` first found nothing there. */
  emptyLooks: Map<string, number>;
  holds: Record<string, number>;
  /** @internal Until when the read of one message runs that each session has asked for last. */
  reading: Map<string, number>;
  serial: number;
  connectionSerial: number;
  noticeSerial: number;
  order: number;
  writeSerial: number;
  gapSerial: number;
}
