import type {
  CanonicalScope,
  EnvoyPresence,
  HeartbeatMailRequest,
  NativeHeaders,
  SessionHandled,
  SessionList,
  SessionListLacks,
  SessionMailCopy,
  SessionMailPageGap,
  SessionPlace,
  SessionRefuseReason,
} from "@legion/contracts/envoy-native";

export interface Clock {
  now(): number;
  setTimer(ms: number, run: () => void): () => void;
}

export type Verb = "list" | "mail" | "receipt" | "refuse" | "heartbeat";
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
  pageSize: number;
  seesUpTo?: bigint;
}
export type TopicRule =
  | { readonly refused: string; readonly instead?: string }
  | { readonly later: number }
  | { readonly leaves_out: readonly string[] };

export interface StoredList {
  list: SessionList;
  readonly writtenLog: string;
  /** @internal The records whose copy this is. Under another identity the same running number can be another list. */
  readonly writtenRecords: string;
  count: bigint;
  ended: boolean;
  writtenAt: number;
  context: string;
  scope: CanonicalScope;
  waiting: Map<string, number>;
  came_back?: SessionListLacks & { readonly after: bigint };
}
export interface Message {
  readonly id: string;
  readonly body: string;
  readonly project: string;
  readonly kind: string;
  readonly first_at: number;
  readonly log_id: string;
  readonly log_seq: bigint;
  readonly isDamaged: boolean;
  readonly origin_subject: string;
  readonly publisher: string;
}
export interface CopyEntry extends SessionPlace {
  readonly type: "copy";
  readonly copy: SessionMailCopy;
  readonly message: Message;
  readonly context: string;
  readonly storedAt: number;
  lost: boolean;
}
export interface GapEntry extends SessionPlace {
  readonly type: "gap";
  readonly before: bigint;
  readonly list_seq: bigint;
  readonly context: string;
  readonly first_at: number;
}
export type Entry = CopyEntry | GapEntry;
export interface LogStore {
  id: string;
  last: bigint;
  recovery?: { readonly before: string; readonly through: bigint; readonly at: number };
  /** @internal The messages by number, each list with its id. A run by which the log grew is one, at its last number. */
  entries: {
    readonly seq: bigint;
    readonly write?: string;
    readonly at: number;
  }[];
  lists: Map<string, StoredList>;
  messages: Map<string, Message>;
}
export interface SessionRecord {
  mailbox_id: string;
  log_id: string;
  records_id: string;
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
  handled?: SessionHandled;
  context?: string;
  /** @internal The list that the log lacks and whose loss has its gap. */
  told_list?: { readonly log_id: string; readonly list_seq: bigint };
  whole_wanted?: {
    readonly log_id: string;
    readonly above?: bigint;
    readonly every?: true;
    readonly since: number;
  };
}
export interface RecordStore {
  id: string;
  sessions: Map<string, SessionRecord>;
  lists: Map<string, StoredList>;
}
export interface MailboxStore {
  id: string;
  last: bigint;
  entries: Map<string, Entry[]>;
  recovery?: { readonly before: string; readonly through: bigint; readonly at: number };
}
export interface Moment {
  readonly log: LogStore;
  readonly records: RecordStore;
  readonly mailboxes: MailboxStore;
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
  holds: Record<string, number>;
  serial: number;
  connectionSerial: number;
  noticeSerial: number;
  order: number;
  writeSerial: number;
  gapSerial: number;
}
