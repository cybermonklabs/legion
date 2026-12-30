import type {
  SessionMailCopy,
  SessionMailPageGap,
  SessionRefuseReason,
} from "@legion/contracts/envoy-native";
import type {
  ClientStart,
  ListAt,
  ReadReason,
  RunRights,
  RunVerb,
  SessionItem,
  SessionNews,
  SessionRunOutside,
  TopicChange,
} from "../client";
import type { Flaw } from "./flaws";

export interface Place {
  readonly seq: number;
  readonly logId: string;
  readonly logSeq: number;
}

export interface Try {
  readonly id: string;
  readonly at: number;
  readonly connection: number;
  isAnswered: boolean;
}

/** One kind of call: at most one try is awaited, and the pauses between them grow. */
export interface Lane {
  readonly verb: RunVerb;
  open: Try | undefined;
  step: number;
  pausedUntil: number;
  namedUntil: number;
  waitsForBeat: boolean;
}

export interface Queued {
  readonly key: string;
  readonly seq: number;
  readonly from: "live" | "page";
  readonly item: { readonly kind: "gap"; readonly gap: SessionMailPageGap } | SessionMailCopy;
}

export interface OpenItem {
  readonly queued: Queued;
  readonly item: SessionItem;
  readonly at: number;
  readonly connection: number;
  readonly mailboxId: string | undefined;
}

/** A copy in the reading of the present mailbox. It holds the place until its message is done. */
export interface Row extends Place {
  readonly messageId: string;
}

export interface Refusal {
  readonly messageId: string;
  seq: number | undefined;
  readonly reason: SessionRefuseReason;
  readonly lane: Lane;
}

export interface MailState {
  mailboxId: string | undefined;
  readonly pastMailboxes: Set<string>;
  number: number | undefined;
  numberMost: number;
  reach: number;
  hasPage: boolean;
  /** Pages of reads that were sent under an earlier reading count for nothing. */
  reading: number;
  readNotBefore: number;
  isReset: boolean;
  queue: Queued[];
  more: boolean;
  /** The page ended before its time, and the service has named a wait. */
  isCut: boolean;
  readonly open: Map<string, OpenItem>;
  readonly rest: Map<string, number>;
  readonly notNows: Map<string, number>;
  readonly handled: Set<string>;
  readonly refused: Set<string>;
  readonly refusals: Map<string, Refusal>;
  rows: Row[];
  throughs: Place[];
  gapHolds: { readonly key: string; readonly seq: number }[];
  answered: Place | undefined;
  sentHighest: number;
  repairStep: number;
  repairUntil: number;
  readonly gapsSaved: Set<string>;
  readonly gapsOwed: Map<string, SessionMailPageGap>;
  gapsHeardAt: number | undefined;
  lastReceiptAt: number;
  isReceiptGood: boolean;
  newest: (Row & { isConfirmed: boolean }) | undefined;
  highestGiven: number;
  toldLast: boolean;
  owesReadAt: number | undefined;
  cameLive: number;
  cameByPage: number;
  droppedLive: number;
  readonly reads: Partial<Record<ReadReason, number>>;
  placeMovedAt: number | undefined;
}

export interface Waiting {
  readonly change: TopicChange;
  readonly since: number;
  /** A save that ends the change waits. */
  isSettled: boolean;
  isTold: boolean;
}

export interface Removal {
  readonly at: ListAt | undefined;
  savedAt: number | undefined;
}

export interface PendingSave {
  readonly news: SessionNews;
  readonly isHolding: boolean;
  readonly whenSaved: () => void;
}

export interface Recovery {
  readonly base: ListAt | undefined;
  topics: readonly string[] | undefined;
  isFromHost: boolean;
}

export interface ListState {
  at: ListAt | undefined;
  base: ListAt | undefined;
  /** What the host's saved list will hold once the waiting saves are through. */
  topics: readonly string[] | undefined;
  context: string | undefined;
  listId: string | undefined;
  owesStart: boolean;
  owesRights: boolean;
  isNew: boolean;
  heardLog: string | undefined;
  readonly pastLogs: Set<string>;
  threshold: { readonly logId: string; readonly seq: bigint } | undefined;
  changes: Waiting[];
  /** Until when the service wants to hear no more of a topic that it cannot judge now. */
  readonly laterUntil: Map<string, number>;
  readonly words: Set<string>;
  readonly removals: Map<string, Removal>;
  recovery: Recovery | undefined;
  isAsking: boolean;
  isWanted: boolean;
  /** Another program's list, over which a flawed library writes its own. */
  above: ListAt | undefined;
  /** A flawed library brings its list back after the end of the session. */
  isReopened: boolean;
  /** A flawed library lets the sign-in wait for one more save. */
  awaitsLaterSave: boolean;
  /** `mail` said that there is no list, so no read goes before `list` has an answer. */
  holdsReads: boolean;
  /** Pages of reads from before the sign-in of a recovery count for nothing. */
  readsCountFrom: number;
  readonly passiveStoredAt: Map<string, number>;
  passiveNotBefore: number;
  alone: string[];
  hasMark: boolean;
  isMarkOver: boolean;
  /** The gaps of the pages of this connection, and of the last one until a new page comes. */
  readonly markGaps: Set<string>;
  lastAnswerAt: number;
  readonly losses: Map<string, number>;
  saves: PendingSave[];
  isSaving: boolean;
  savesNotBefore: number;
  readonly starts: Set<Try>;
  /** One logical call is open until its first definite answer, over all its tries. */
  isCallOpen: boolean;
  calls: number;
  /** The topics that the open call asks for. */
  adding: ReadonlySet<string>;
  passiveStep: number;
}

export interface Closing {
  readonly kind: "stop" | "end";
  readonly since: number;
  readonly bound: number;
  hasGoneOut: boolean;
  pause: number;
  readonly ends: { readonly what: "presence" | "list"; nextAt: number; isAnswered: boolean }[];
}

/** One program. All that it knows is here, and it loses it when it dies. */
export interface Client {
  readonly outside: SessionRunOutside;
  readonly start: ClientStart;
  readonly flaw: Flaw | undefined;
  rights: RunRights;
  connection: number | undefined;
  isGone: boolean;
  requests: number;
  readonly lanes: Readonly<Record<"heartbeat" | "list" | "mail" | "receipt", Lane>>;
  hasBeat: boolean;
  lastBeatAt: number;
  confirmedAt: number | undefined;
  nothingMissingAt: number | undefined;
  readonly unfit: Set<RunVerb>;
  readonly troubles: Map<string, number>;
  hasToldSilence: boolean;
  readonly silentTopics: Set<string>;
  readonly mail: MailState;
  readonly list: ListState;
  closing: Closing | undefined;
  wakeAt: number;
}
