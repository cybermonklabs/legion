import type { SessionList, SessionPlace } from "@legion/contracts/envoy-native";
import type { Confirming } from "./confirming";
import type { Deferred } from "./deferral";
import type { Dropped, ObservedCopy } from "./dropped";
import type { Elsewhere } from "./elsewhere";
import type { Ending } from "./ending";
import type { Burst } from "./list-burst";
import type { ListEvidence, ListLoss, ListStores } from "./list-loss";
import type { Overtaken } from "./overtaken";
import type { HeardPage } from "./page-place";
import type { Lacking } from "./projects";
import type { Receipts } from "./receipts";
import type { Refusals } from "./refusals";
import type { Expected, Moment, Removals } from "./removals";
import type { ListObservation } from "./restoration";
import type { Stands } from "./standstill";
import type { WaitingList } from "./taking";
import type { TooLarge } from "./too-large";
import type { SessionRequest } from "./types";
import type { NamedWait } from "./waits";

/** @internal The id of a call whose answer could not be read or came too late: no other answer to it counts, and it waits as one
 * without any, until another try has an answer that counts. */
export const UNREAD = "";

export const PUT_OFF_MS = 5_000;
export const UNANSWERED_MS = 5_000;

/** @internal How long the library waits at least for the answer to the call of this `callKey`. */
export const unansweredMs = (key: string): number => (key === "list" ? 10_000 : UNANSWERED_MS);
/** @internal A read without an answer for so long is given up, and its page counts as one that got lost. */
export const GIVEN_UP_MS = 2 * 60_000;

export interface Hearing {
  readonly store: string;
  readonly seq: bigint;
  readonly link: number;
  readonly rights: number;
  readonly call: number | undefined;
  /** @internal The read that has brought it, or the newest call when it came live. */
  readonly after: number;
  readonly behind: readonly string[];
  /** @internal A page has brought it before this live copy. */
  readonly isPaged?: true;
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
  /** @internal The library may have forgotten it before a higher number of it came. */
  readonly mayBeNew?: true;
  /** @internal The mailbox from which the host got it, where only a page of another one has shown it since. */
  readonly from?: string;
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
  /** @internal Whether the item of each such gap says that they slept. `if given` is a gap that the library may drop with its page, up to
   * the next page that brings it. */
  readonly gaps: ReadonlyMap<string, "may" | "if given" | "has to" | "told">;
  /** @internal The own losses that a page of a full record brought before a sign-in of its connection was stored. They say that the
   * follows slept also where no ask for the list stands. */
  readonly early: ReadonlySet<string>;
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
  readonly rights: number;
  readonly store: string;
  readonly target: string | undefined;
  readonly moment: Moment;
  readonly wishes: ReadonlySet<string>;
  readonly shown: bigint | undefined;
  /** @internal What the sign-in is for: the newest call that made one owed. A repeat has the same. */
  readonly need: number;
  /** @internal A newer try has gone out since. For a refusal that goes by its message. */
  readonly isRepeated: boolean;
  /** @internal An older receipt has heard of another mailbox since the answer without use: the pause may be over, and need not. */
  readonly mayGoAgain?: true;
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
  readonly waits: ReadonlyMap<string, NamedWait>;
  /** @internal How many pages have named a wait. */
  readonly namedWaits: number;
  /** @internal A heartbeat has said that gaps wait, and no page has come since. */
  readonly hasGapWord: boolean;
  /** @internal By kind of call and mailbox, how often in a row such a call has heard of another mailbox. */
  readonly elsewhere: ReadonlyMap<string, Elsewhere>;
  readonly bad: ReadonlyMap<string, number>;
  /** @internal A list was called malformed in whose place a sign-in goes: the host may hear it, and nothing stops. */
  readonly isListMalformed: boolean;
  /** @internal The refusals called malformed that may go once more, since a page has named another mailbox than the present one. */
  readonly freed: ReadonlySet<string>;
  /** @internal No connection stands, so nothing can go out. */
  readonly isCut: boolean;
  /** @internal A read has gone out on this connection. */
  readonly hasRead: boolean;
  readonly answeredCalls: ReadonlyMap<string, number>;
  readonly store: string;
  readonly left: ReadonlySet<string>;
  readonly pageThrough: SessionPlace | undefined;
  readonly liveThrough: SessionPlace | undefined;
  /** @internal The last page that counted. */
  readonly page: { readonly call: number; readonly page: HeardPage } | undefined;
  /** @internal The newest call when a sign-in for another log became owed: the library may take the page of a read from before that,
   * or drop it. */
  readonly otherLogAt: number;
  /** @internal A new reading has left out this copy of such a page, which is right only if the library has taken it: then the host gets it. */
  readonly claimed: string | undefined;
  readonly invalidatedThrough: number;
  readonly resolveAfter: number | undefined;
  /** @internal The newest call when a word named the present mailbox, or the read whose page did. */
  readonly storeFrom: number;
  readonly highestHeard: bigint;
  readonly resetReach: bigint;
  readonly copies: readonly ObservedCopy[];
  /** @internal The highest number of each mailbox from the times when it was the present one. It may count once more there. */
  readonly heardBefore: ReadonlyMap<string, bigint>;
  readonly settled: ReadonlySet<string>;
  /** @internal The refusals without an answer that counts. A page may no longer show the message under the number that one names. */
  readonly refusing: ReadonlyMap<
    string,
    { readonly store: string; readonly seq: bigint; readonly id: string | undefined }
  >;
  readonly storedList:
    | { readonly call: number; readonly rights: number; readonly list: SessionList }
    | undefined;
  readonly firstList: { readonly rights: number; readonly list: SessionList } | undefined;
  readonly noList: number | undefined;
  /** @internal What the last `no_list` said that a whole list has to answer, and whether the host has named its topics for that stay. */
  readonly lost:
    | {
        readonly lastWrite: string | null;
        readonly cameBy: bigint | undefined;
        readonly isNamed: boolean;
      }
    | undefined;
  readonly logHeard: string | undefined;
  /** @internal The other logs that have begun a sign-in, until a list stands under them. */
  readonly askedLogs: ReadonlySet<string>;
  /** @internal A list was taken in, and no other log has been named since. */
  readonly holdsList: boolean;
  readonly startNeededAfter: number | undefined;
  readonly listResetThrough: number;
  readonly signIn: number;
  /** @internal What the host has called handled, as far as the library has to know it still. */
  readonly completed: ReadonlySet<string>;
  readonly heard: ReadonlyMap<string, Hearing>;
  readonly taken: ReadonlyMap<string, Taken>;
  readonly highestById: ReadonlyMap<string, NumberedCopy>;
  readonly dropped: ReadonlyMap<string, Dropped>;
  /** @internal The highest number under which a live copy has shown each message while another mailbox was the present one. */
  readonly shownAway: ReadonlyMap<string, NumberedCopy>;
  readonly passed: ReadonlySet<string>;
  readonly had: Had;
  readonly putOff: ReadonlyMap<string, number>;
  /** @internal The copies that the host had put off at that time, and that a page from the start has left out since. */
  readonly leftOut: readonly { readonly id: string; readonly seq: bigint; readonly at: number }[];
  /** @internal The call after the last one from before the reading began anew for a put-off copy, or 0 once its page has come. */
  readonly droppedThrough: number;
  /** @internal The call after the last one whose copies the library has dropped. They stay so once the reading is over. */
  readonly forgottenThrough: number;
  /** @internal The gaps that the host has saved, and whether a receipt of each has been confirmed since a page last named it. */
  readonly gaps: ReadonlyMap<string, boolean>;
  /** @internal The gaps that a receipt of this program has named, whatever has become of that receipt. */
  readonly namedGaps: ReadonlySet<string>;
  /** @internal The gaps that a page of a full record has brought and that no answered receipt has named, while its mailbox stands. */
  readonly fullGaps: ReadonlySet<string>;
  /** @internal The connection of the newest page, where that came from a full record. Until a normal one comes, a read is owed. */
  readonly fullOn: number | undefined;
  /** @internal The newest connection on which a sign-in has been stored. */
  readonly signedInOn: number | undefined;
  readonly sent: ReadonlyMap<string, Sent>;
  /** @internal The read that has gone out last, whatever has become of it. */
  readonly newestRead: number;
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
  readonly ownList: Pick<SessionList, "log_id" | "list_seq" | "topics" | "write"> | null;
  readonly mayAsk: boolean;
  readonly hasToAsk: boolean;
  readonly question: "open" | "answered" | undefined;
  readonly place: { readonly store: string; readonly seq: bigint };
  readonly isSilent: boolean;
  /** @internal The same for the receipts and the refusals. */
  readonly isReceiptSilent: boolean;
  readonly stands: Stands;
  /** @internal Since when the reads can stand still for a library that still knows each message of the pages since then. */
  readonly mayStandSince: number | undefined;
  /** @internal Since when a sign-in is owed. The mail waits for a list from then on, and for no change of a topic. */
  readonly owedAt: number | undefined;
  /** @internal Since when this connection owes the service a place. */
  readonly receiptOwedAt: number | undefined;
  /** @internal When the last sign-in was stored: until then the list holds the reads. */
  readonly signedAt: number;
  readonly burst: Burst;
  readonly listStores: ListStores | undefined;
  readonly confirmedList: ListEvidence | undefined;
  readonly lostLists: readonly ListLoss[];
  /** @internal The gaps that the host had when the lists of the log and the records last changed. */
  readonly gapsAtChange: ReadonlySet<string>;
  readonly listObservations: readonly ListObservation[];
  readonly newestListId: string | undefined;
  /** @internal The newest call of which an answer has named a list. */
  readonly newestListCall: number;
  /** @internal The sign-ins that one for another reason has overtaken. Their answers still name a list, up to `until`. */
  readonly pastStarts: ReadonlyMap<number, { readonly id: string; readonly until: number }>;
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
  /** @internal The reads in a row that have found no list, and when the last one did. `least` counts from the last regular heartbeat that let
   * a refused read go again. */
  readonly refusedReads: {
    readonly tries: number;
    readonly least: number;
    readonly at: number;
    readonly link: number;
  };
  /** @internal The highest number of the present mailbox that a page or a live copy has reached. */
  readonly reached: bigint;
  /** @internal A list of this program is lost, and no answer has named another one since. */
  readonly isRecovering: boolean;
  /** @internal The topics whose removal the host has been told, and that no save has told as followed since. */
  readonly toldOff: ReadonlySet<string>;
  /** @internal The topics that the host was told are on again, and that no saved list has had since. */
  readonly toldOn: ReadonlySet<string>;
  readonly deferred: Deferred;
  readonly tooLarge: readonly TooLarge[];
  readonly confirming: Confirming;
  /** @internal The newest call when a heartbeat named another list than the last one taken in. */
  readonly otherNamedAt: number | undefined;
  readonly lacking: Lacking;
  /** @internal The places that a page has ended with, or that a copy has. */
  readonly spots: ReadonlySet<string>;
}
