import type {
  SessionList,
  SessionMailCopy,
  SessionMailPageGap,
} from "@legion/contracts/envoy-native";
import type { ClientStart, HostWord, ListAt, RunRights, TopicChange } from "../client";
import type { Call, Give } from "../events";
import type { Expected } from "../messages";
import { type Lane, newLane } from "./lanes";

export interface Place {
  readonly seq: number;
  readonly logId: string;
  readonly logSeq: number;
}

/** What one page or one live copy has brought for the host. A gap stands before the copies of its page. */
export interface Item {
  readonly key: string;
  readonly seq: number;
  readonly what: SessionMailCopy | { readonly kind: "gap"; readonly gap: SessionMailPageGap };
  readonly by: "live" | "page";
  /** The page had a copy that is no plain message. */
  readonly isAmongBad: boolean;
  /** The library refuses it by itself, once its turn has come. */
  readonly isForHost: boolean;
}

export interface OwedRefusal {
  readonly seq: number;
  readonly mailbox: string;
  readonly at: number;
  /** What waited in the queue until its turn. */
  readonly item?: Item;
  /** An answer came after its try was given up. A library may take it, or send the refusal again. */
  mayBeOver: boolean;
}

export interface OpenItem {
  readonly give: Give;
  readonly seq: number | undefined;
  readonly mailbox: string | undefined;
}

export interface Rest {
  readonly at: number;
  readonly connection: number;
  readonly count: number;
}

export interface Row extends Place {
  readonly key: string;
}

export interface Newest extends Place {
  readonly key: string;
  readonly at: number;
  isConfirmed: boolean;
}

/** What a request was sent with, as far as its answer needs it. */
export interface SentWith {
  readonly reading: number;
  readonly number: number | undefined;
  readonly receiptAt: number;
  readonly turn: number;
}

/** What the library knows of its mail. All but the first fields begins anew with each reading of the mailbox. */
export interface Mail {
  mailbox: string | undefined;
  readonly pastMailboxes: Set<string>;
  readonly open: Map<string, OpenItem>;
  readonly words: Map<string, HostWord>;
  readonly rests: Map<string, Rest>;
  readonly refused: Set<string>;
  readonly refusalsOwed: Map<string, OwedRefusal>;
  readonly gapsSaved: Map<string, SessionMailPageGap>;
  readonly gapsOwed: Map<string, { readonly gap: SessionMailPageGap; readonly at: number }>;
  newest: Newest | undefined;
  /** The place that the last answered receipt has shown. */
  answered: Place | undefined;
  sentHighest: number;
  repairs: number;
  repairMost: number;
  lastReceiptAt: number;
  highestGiven: number;
  reach: number;
  reachMost: number;
  reading: number;
  hasPage: boolean;
  hasPageOnConnection: boolean;
  /** The highest number of an earlier reading. */
  numberEver: number;
  lateNumber: number;
  isReset: boolean;
  resetMost: number;
  number: number | undefined;
  numberMost: number;
  more: boolean;
  isCut: boolean;
  gapsHeardAt: number | undefined;
  owesAgain: boolean;
  /** Pages of reads from before a recovery count for nothing. */
  countsFrom: number;
  /** A page came after its read was given up. A library may use it or drop it. */
  hasLatePage: boolean;
  queue: Item[];
  readonly optional: Map<string, Item>;
  rows: Row[];
  throughs: Place[];
  gapHolds: { readonly key: string; readonly seq: number }[];
}

export interface Wish {
  readonly change: TopicChange;
  readonly turn: number;
  readonly at: number;
  isAnswered: boolean;
  /** Alone it was too large, so that no list has it and the host hears of that by itself. */
  isTooLarge: boolean;
}

export function isWaiting({ isAnswered, isTooLarge }: Wish): boolean {
  return !isAnswered && !isTooLarge;
}

export interface Recovery {
  readonly base: ListAt | undefined;
  /** The topics of the whole list, once they are known. */
  topics: readonly string[] | undefined;
  isGone: boolean;
}

export interface TakenList {
  readonly list: SessionList;
  readonly at: ListAt;
  readonly call: Call;
}

export interface List {
  at: ListAt | undefined;
  /** What the host will have once each waiting save is through. */
  topics: readonly string[] | undefined;
  owesStart: boolean;
  owesRights: boolean;
  isNew: boolean;
  heardLog: string | undefined;
  readonly pastLogs: Set<string>;
  threshold: { readonly logId: string; readonly seq: bigint } | undefined;
  context: string | undefined;
  listId: string | undefined;
  recovery: Recovery | undefined;
  /** `mail` has said that there is no list, and no `list` has had an answer since. */
  holdsReads: boolean;
  lastAnswerAt: number;
  readonly tries: Map<number, SentWith>;
  wishes: Wish[];
  /** When a topic that the service could not judge may go again, and when it has to. */
  readonly later: Map<string, { readonly least: number; readonly most: number }>;
  owedSave: TakenList | undefined;
}

/** What one program can know, from all that came to it. A judge holds the library to this and to nothing else. */
export interface Known {
  readonly start: ClientStart;
  rights: RunRights;
  connection: number | undefined;
  connectedAt: number;
  hasBeat: boolean;
  hasEnded: boolean;
  lastBeatAt: number;
  closing:
    | { readonly kind: "stop" | "end"; readonly at: number; readonly bound: number }
    | undefined;
  readonly lanes: Readonly<Record<"heartbeat" | "list" | "mail" | "receipt", Lane>>;
  readonly refusals: Map<string, Lane>;
  readonly sent: Map<number, SentWith>;
  readonly heard: Set<number>;
  readonly mail: Mail;
  readonly list: List;
}

function newMail(): Mail {
  return {
    mailbox: undefined,
    pastMailboxes: new Set(),
    open: new Map(),
    words: new Map(),
    rests: new Map(),
    refused: new Set(),
    refusalsOwed: new Map(),
    gapsSaved: new Map(),
    gapsOwed: new Map(),
    newest: undefined,
    answered: undefined,
    sentHighest: 0,
    repairs: 0,
    repairMost: 0,
    lastReceiptAt: 0,
    highestGiven: 0,
    reach: 0,
    reachMost: 0,
    reading: 0,
    hasPage: false,
    hasPageOnConnection: false,
    numberEver: 0,
    lateNumber: 0,
    isReset: false,
    resetMost: 0,
    number: undefined,
    numberMost: 0,
    more: false,
    isCut: false,
    gapsHeardAt: undefined,
    owesAgain: false,
    countsFrom: 0,
    hasLatePage: false,
    queue: [],
    optional: new Map(),
    rows: [],
    throughs: [],
    gapHolds: [],
  };
}

export function newWish(change: TopicChange, turn: number, at: number): Wish {
  return { change, turn, at, isAnswered: false, isTooLarge: false };
}

export function newKnown(start: ClientStart, now: number): Known {
  const { savedList } = start;
  return {
    start,
    rights: start.rights,
    connection: undefined,
    connectedAt: 0,
    hasBeat: false,
    hasEnded: false,
    lastBeatAt: 0,
    closing: undefined,
    lanes: { heartbeat: newLane(), list: newLane(), mail: newLane(), receipt: newLane() },
    refusals: new Map(),
    sent: new Map(),
    heard: new Set(),
    mail: newMail(),
    list: {
      at: savedList?.at,
      topics: savedList?.topics,
      owesStart: true,
      owesRights: true,
      isNew: start.isNew,
      heardLog: undefined,
      pastLogs: new Set(),
      threshold: undefined,
      context: undefined,
      listId: undefined,
      recovery: undefined,
      holdsReads: false,
      lastAnswerAt: 0,
      tries: new Map(),
      later: new Map(),
      wishes: start.changes.map((change) => newWish(change, 0, now)),
      owedSave: undefined,
    },
  };
}

export function newestWish({ list }: Known, topic: string): Wish | undefined {
  return list.wishes.filter(({ change }) => change.topic === topic).at(-1);
}

export function isSigningIn({ list }: Known): boolean {
  return (
    list.owesStart || list.owesRights || list.recovery !== undefined || list.heardLog !== undefined
  );
}

/** What becomes of a copy, by the message that it is a copy of. */
export type Gets = (copy: SessionMailCopy) => Expected["gets"];
