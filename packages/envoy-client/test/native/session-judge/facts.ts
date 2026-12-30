import type {
  SessionList,
  SessionMailCopy,
  SessionMailPage,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import type { SessionRequest } from "./types";
import type { Ending } from "./ending";
import type { ListEvidence, ListLoss, ListStores } from "./list-loss";
import type { ListObservation } from "./restoration";
import { type Expected, type Moment, NO_REMOVALS, type Removals } from "./removals";
import { NO_REFUSALS, type Refusals } from "./refusals";
import { NO_RECEIPTS, type Receipts } from "./receipts";
import type { WaitingList } from "./taking";

export const PUT_OFF_MS = 5_000;
export const UNANSWERED_MS = 5_000;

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

export interface Confirmed {
  readonly reads: readonly number[];
}
export interface Taken {
  readonly store: string;
  readonly seq: bigint;
  readonly link: number;
  readonly confirmed?: Confirmed;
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
}

export interface ObservedCopy {
  readonly store: string;
  readonly copy: SessionMailCopy;
  readonly call: number | undefined;
  readonly link: number;
  readonly signIn: number;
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
  readonly page: { readonly call: number; readonly page: SessionMailPage } | undefined;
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
  readonly listResetThrough: number;
  readonly signIn: number;
  readonly completed: ReadonlySet<string>;
  readonly heard: ReadonlyMap<string, Hearing>;
  readonly taken: ReadonlyMap<string, Taken>;
  readonly highestById: ReadonlyMap<string, NumberedCopy>;
  readonly passed: ReadonlySet<string>;
  readonly had: Had;
  readonly putOff: ReadonlyMap<string, number>;
  readonly gaps: ReadonlyMap<string, Confirmed | undefined>;
  readonly sent: ReadonlyMap<string, Sent>;
  readonly slept: Slept;
  readonly refusals: Refusals;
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
  readonly burst: { readonly at: number; readonly calls: number };
  readonly listStores: ListStores | undefined;
  readonly confirmedList: ListEvidence | undefined;
  readonly lostLists: readonly ListLoss[];
  readonly listObservations: readonly ListObservation[];
  /** @internal How far the service has said, in its answers to receipts, that the present mailbox is settled. */
  readonly newestListId: string | undefined;
  readonly ending: Ending | undefined;
  readonly confirmedPlace: bigint;
  readonly receipts: Receipts;
  /** @internal A mailbox that was left has been named once more, so a read may go without a mailbox and without a number. */
  readonly isDoubted: boolean;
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
  invalidatedThrough: 0,
  resolveAfter: undefined,
  highestHeard: 0n,
  resetReach: 0n,
  copies: [],
  settled: new Set(),
  refusing: new Map(),
  storedList: undefined,
  startNeededAfter: undefined,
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
  passed: new Set(),
  had: NONE,
  putOff: new Map(),
  gaps: new Map(),
  sent: new Map(),
  slept: { isLost: false, after: undefined, gaps: new Map() },
  refusals: NO_REFUSALS,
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
  burst: { at: 0, calls: 0 },
  listStores: undefined,
  confirmedList: undefined,
  lostLists: [],
  listObservations: [],
  newestListId: undefined,
  ending: undefined,
  confirmedPlace: 0n,
  receipts: NO_RECEIPTS,
  isDoubted: false,
};

export const momentOf = ({ listAnswers, saves }: Facts): Moment => ({
  answers: listAnswers,
  saves,
});

export function callKey(request: SessionRequest): string {
  return request.verb === "refuse"
    ? `refuse/${request.request.mailbox_id}/${request.request.seq}`
    : request.verb;
}

/** @internal The furthest point any eligible observation permits, not the mandatory number in `had`. */
export function readingOf({ pageThrough, liveThrough }: Facts): SessionPlace | undefined {
  return pageThrough === undefined ||
    (liveThrough !== undefined && liveThrough.seq > pageThrough.seq)
    ? liveThrough
    : pageThrough;
}

export function waitUntil({ at, ms }: { readonly at: number; readonly ms: number }): number {
  return at + Math.max(1_000, Math.min(86_400_000, ms));
}

export function movesTo(facts: Facts, store: string): Facts {
  if (facts.store === store || facts.left.has(store)) return facts;
  return {
    ...facts,
    store,
    left: new Set([...facts.left, ...(facts.store === "" ? [] : [facts.store])]),
    pageThrough: undefined,
    liveThrough: undefined,
    page: undefined,
    highestHeard: 0n,
    resetReach: 0n,
    confirmedPlace: 0n,
    receipts: NO_RECEIPTS,
    had: NONE,
    settled: new Set(),
    refusing: new Map([...facts.refusing].filter(([, one]) => one.store === store)),
    waits: new Map([...facts.waits].filter(([key]) => key !== "page")),
  };
}
