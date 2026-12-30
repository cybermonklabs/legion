import type { SessionList, SessionMailPage, SessionPlace } from "@legion/contracts/envoy-native";
import type { Deferred } from "./deferral";
import type { Dropped, ObservedCopy } from "./dropped";
import type { Ending } from "./ending";
import type { ListEvidence, ListLoss, ListStores } from "./list-loss";
import type { Overtaken } from "./overtaken";
import { NO_RECEIPTS, type Receipts } from "./receipts";
import { NO_REFUSALS, type Refusals } from "./refusals";
import { type Expected, type Moment, NO_REMOVALS, type Removals } from "./removals";
import type { ListObservation } from "./restoration";
import type { Stands } from "./standstill";
import type { WaitingList } from "./taking";
import type { TooLarge } from "./too-large";
import type { SessionRequest } from "./types";

export const PUT_OFF_MS = 5_000;
export const UNANSWERED_MS = 5_000;
/** @internal A read without an answer for so long is given up, and its page counts as one that got lost. */
export const GIVEN_UP_MS = 2 * 60_000;

export interface Hearing {
  readonly store: string;
  readonly seq: bigint;
  readonly link: number;
  readonly rights: number;
  readonly call: number | undefined;
  readonly behind: readonly string[];
}

export interface NumberedCopy {
  readonly store: string;
  readonly seq: bigint;
}

/** @internal `confirmed` is "known" from the answer that settles the place of the message until a moment in which no read is out and
 * none from the start is owed. From then on the library may have forgotten the message. */
export interface Taken {
  readonly store: string;
  readonly seq: bigint;
  readonly link: number;
  readonly confirmed?: "known" | "over";
}

/** @internal The greatest received number whose use is required, and the calls after which it counts. */
export interface Had {
  readonly store: string;
  readonly seq: bigint;
  readonly since: number;
  readonly last: number;
}

export interface Slept {
  readonly isLost: boolean;
  readonly after: number | undefined;
  /** @internal The newest call when a sign-in of this recovery was stored first: while the host's mark stands, each page of a
   * later read is one of the recovery. */
  readonly from: number | undefined;
  /** @internal A page of a read from after `from` has come. */
  readonly isShown: boolean;
  readonly gaps: ReadonlyMap<string, "may" | "has to" | "told">;
}

export interface Sent {
  readonly request: SessionRequest["request"];
  readonly text: string;
  readonly at: number;
  readonly causes: number;
  readonly progress: number;
}

export interface Asked {
  readonly request: SessionRequest;
  readonly id: string;
  readonly at: number;
  readonly link: number;
  readonly store: string;
  readonly target: string | undefined;
  readonly moment: Moment;
  readonly wishes: ReadonlySet<string>;
  readonly shown: bigint | undefined;
  /** @internal The gaps of this receipt that a page has named while it was out: its answer does not confirm them. */
  readonly again: ReadonlySet<string>;
}

/** @internal Every value records a call, answer, delivery, host word or store observation; branches share immutable values. */
export interface Facts {
  readonly link: number;
  readonly rights: number;
  readonly causes: number;
  readonly progress: number;
  readonly newest: number;
  readonly open: ReadonlyMap<number, Asked>;
  readonly waits: ReadonlyMap<
    string,
    { readonly call: number; readonly at: number; readonly ms: number }
  >;
  readonly bad: ReadonlySet<string>;
  readonly answeredCalls: ReadonlyMap<string, number>;
  readonly store: string;
  readonly left: ReadonlySet<string>;
  readonly pageThrough: SessionPlace | undefined;
  readonly liveThrough: SessionPlace | undefined;
  /** @internal The last page that counted. */
  readonly page: { readonly call: number; readonly page: SessionMailPage } | undefined;
  /** @internal The newest call when a sign-in for another log became owed: the library may take the page of a read from before that,
   * or drop it. */
  readonly otherLogAt: number;
  /** @internal A new reading has left out this copy of such a page, which is right only if the library has taken it: then the host gets it. */
  readonly claimed: string | undefined;
  readonly invalidatedThrough: number;
  readonly resolveAfter: number | undefined;
  readonly highestHeard: bigint;
  readonly resetReach: bigint;
  readonly copies: readonly ObservedCopy[];
  readonly settled: ReadonlySet<string>;
  readonly refusing: ReadonlyMap<string, { readonly store: string; readonly seq: bigint }>;
  readonly storedList:
    | { readonly call: number; readonly rights: number; readonly list: SessionList }
    | undefined;
  readonly firstList: { readonly rights: number; readonly list: SessionList } | undefined;
  readonly noList: number | undefined;
  readonly logHeard: string | undefined;
  /** @internal A list was taken in, and no other log has been named since. */
  readonly holdsList: boolean;
  readonly startNeededAfter: number | undefined;
  /** @internal The newest call when a read from before the last `no_list` of a list heard `no_list` too, beside a newer read: the
   * library may begin a second recovery, and need not. */
  readonly mayStartAfter: number | undefined;
  readonly listResetThrough: number;
  readonly signIn: number;
  /** @internal What the host has called handled, as far as the library has to know it still. */
  readonly completed: ReadonlySet<string>;
  readonly heard: ReadonlyMap<string, Hearing>;
  readonly taken: ReadonlyMap<string, Taken>;
  readonly highestById: ReadonlyMap<string, NumberedCopy>;
  readonly dropped: ReadonlyMap<string, Dropped>;
  readonly passed: ReadonlySet<string>;
  readonly had: Had;
  readonly putOff: ReadonlyMap<string, number>;
  /** @internal The call after the last one from before the reading began anew for a put-off copy, or 0 once its page has come. */
  readonly droppedThrough: number;
  /** @internal The gaps that the host has saved, and whether a receipt of each has been confirmed since a page last named it. */
  readonly gaps: ReadonlyMap<string, boolean>;
  readonly sent: ReadonlyMap<string, Sent>;
  readonly slept: Slept;
  readonly refusals: Refusals;
  readonly overtaken: Overtaken;
  readonly removals: Removals;
  /** @internal What each heartbeat without an answer knew when it went out. */
  readonly beats: ReadonlyMap<number, Moment>;
  readonly saves: number;
  readonly listAnswers: number;
  /** @internal The topics that the tries of the open list call add. */
  readonly trying: ReadonlySet<string>;
  readonly waitingList: WaitingList | undefined;
  readonly expected: readonly Expected[];
  readonly broughtGaps: ReadonlySet<string>;
  readonly ownList: Pick<SessionList, "log_id" | "list_seq" | "topics"> | null;
  readonly mayAsk: boolean;
  readonly hasToAsk: boolean;
  readonly question: "open" | "answered" | undefined;
  readonly place: { readonly store: string; readonly seq: bigint };
  readonly isSilent: boolean;
  readonly stands: Stands;
  /** @internal When the last sign-in was stored: until then the list holds the reads. */
  readonly signedAt: number;
  readonly burst: { readonly at: number; readonly calls: number };
  readonly listStores: ListStores | undefined;
  readonly confirmedList: ListEvidence | undefined;
  readonly lostLists: readonly ListLoss[];
  /** @internal The gaps that the host had when the lists of the log and the records last changed. */
  readonly gapsAtChange: ReadonlySet<string>;
  readonly listObservations: readonly ListObservation[];
  readonly newestListId: string | undefined;
  readonly ending: Ending | undefined;
  /** @internal How far the service has said, in its answers to receipts, that the present mailbox is settled. */
  readonly confirmedPlace: bigint;
  /** @internal The copies that answered receipts have named as handled. */
  readonly namedDone: ReadonlySet<string>;
  readonly receipts: Receipts;
  /** @internal The newest call when a mailbox that was left was named once more: until a page of a later read, a read may go
   * without a mailbox and without a number. */
  readonly doubts: ReadonlyMap<string, number>;
  /** @internal The newest call when an answer left open which of two mailboxes stands, until a page of a later read has come. */
  readonly openAt: number | undefined;
  /** @internal A receipt has heard of a mailbox that was left, so the next one may wait for a page. */
  readonly isElsewhere: boolean;
  /** @internal The newest call when the library went on to the present mailbox: no page of a read from before counts. */
  readonly movedAt: number;
  /** @internal The newest call when the last page was taken: a read from before is another try of one that has its page. */
  readonly pagedAt: number;
  /** @internal How many tries of a read in a row have brought no page, and when the last one heard `no_list`: the next one may
   * wait out a pause. */
  readonly refusedReads: { readonly tries: number; readonly at: number };
  /** @internal The highest number of the present mailbox that a page or a live copy has reached. */
  readonly reached: bigint;
  /** @internal A list of this program is lost, and no answer has named another one since. */
  readonly isRecovering: boolean;
  /** @internal The topics whose removal the host has been told, and that no save has told as followed since. */
  readonly toldOff: ReadonlySet<string>;
  readonly deferred: Deferred;
  readonly tooLarge: readonly TooLarge[];
  /** @internal The places that a page has ended with, or that a copy has. */
  readonly spots: ReadonlySet<string>;
}

export const NONE: Had = { store: "", seq: 0n, since: 0, last: 0 };
export const NOTHING: Facts = {
  link: 0,
  rights: 0,
  causes: 0,
  progress: 0,
  newest: 0,
  open: new Map(),
  waits: new Map(),
  bad: new Set(),
  answeredCalls: new Map(),
  store: "",
  left: new Set(),
  pageThrough: undefined,
  liveThrough: undefined,
  page: undefined,
  otherLogAt: 0,
  claimed: undefined,
  invalidatedThrough: 0,
  resolveAfter: undefined,
  highestHeard: 0n,
  resetReach: 0n,
  copies: [],
  settled: new Set(),
  refusing: new Map(),
  storedList: undefined,
  startNeededAfter: undefined,
  mayStartAfter: undefined,
  firstList: undefined,
  noList: undefined,
  logHeard: undefined,
  holdsList: false,
  listResetThrough: 0,
  signIn: 0,
  completed: new Set(),
  heard: new Map(),
  taken: new Map(),
  highestById: new Map(),
  dropped: new Map(),
  passed: new Set(),
  had: NONE,
  putOff: new Map(),
  droppedThrough: 0,
  gaps: new Map(),
  sent: new Map(),
  slept: { isLost: false, after: undefined, from: undefined, isShown: false, gaps: new Map() },
  refusals: NO_REFUSALS,
  overtaken: { tries: 0, least: 0, since: undefined, link: 0, isFree: false },
  removals: NO_REMOVALS,
  beats: new Map(),
  saves: 0,
  listAnswers: 0,
  trying: new Set(),
  waitingList: undefined,
  expected: [],
  broughtGaps: new Set(),
  ownList: null,
  mayAsk: false,
  hasToAsk: false,
  question: undefined,
  place: { store: "", seq: 0n },
  isSilent: false,
  stands: new Map(),
  signedAt: 0,
  burst: { at: 0, calls: 0 },
  listStores: undefined,
  confirmedList: undefined,
  lostLists: [],
  gapsAtChange: new Set(),
  listObservations: [],
  newestListId: undefined,
  ending: undefined,
  confirmedPlace: 0n,
  namedDone: new Set(),
  receipts: NO_RECEIPTS,
  doubts: new Map(),
  openAt: undefined,
  isElsewhere: false,
  movedAt: 0,
  pagedAt: 0,
  refusedReads: { tries: 0, at: 0 },
  reached: 0n,
  isRecovering: false,
  toldOff: new Set(),
  deferred: new Map(),
  tooLarge: [],
  spots: new Set(),
};

export const momentOf = ({ listAnswers, saves }: Facts): Moment => ({
  answers: listAnswers,
  saves,
});
