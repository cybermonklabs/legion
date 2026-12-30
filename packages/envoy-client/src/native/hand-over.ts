import type { Envelope } from "@legion/contracts";
import type { RoleCatchupAnswer, RoleMailCopy } from "@legion/contracts/envoy-native";
import type { HostWord, RefusalReason, RoleItem } from "./host";
import {
  EMPTY_ROW,
  type Entry,
  forget,
  forgetFrom,
  isWaiting,
  markFailed,
  type Named,
  giveNext as nextOf,
  put,
  putNext,
  type Row,
  reached,
  takeWord,
} from "./row";

type RoleMailPage = Extract<RoleCatchupAnswer, { readonly result: "page" }>;

export type CopyReading =
  | { readonly known: Envelope }
  | { readonly never: RefusalReason }
  | { readonly newer: number };

export interface NewerCopy {
  readonly mail: RoleMailCopy;
  readonly format: number;
}

export type Ending = { readonly copy: string; readonly seq: bigint } & (
  | { readonly kind: "receipt" }
  | { readonly kind: "refuse"; readonly reason: RefusalReason }
);

export interface HandOver extends Row<RoleItem> {
  readonly held: boolean;
  readonly isOfOther: boolean;
  readonly endings: readonly Ending[];
  readonly endedInRead: ReadonlySet<string>;
  readonly toldNewer: ReadonlySet<string>;
  readonly savedGap: number;
  readonly toldUnreadable: ReadonlySet<string>;
  readonly reading: boolean;
  readonly next: bigint | undefined;
  readonly owed: boolean;
  readonly isStale: boolean;
  readonly asked: boolean;
}

const NONE: ReadonlySet<string> = new Set();

export function newHandOver(): HandOver {
  return {
    ...EMPTY_ROW,
    held: false,
    isOfOther: false,
    endings: [],
    endedInRead: NONE,
    toldNewer: NONE,
    savedGap: 0,
    toldUnreadable: NONE,
    reading: false,
    next: undefined,
    owed: false,
    isStale: false,
    asked: false,
  };
}

export function cut(state: HandOver): HandOver {
  return {
    ...state,
    ...forget(state, isCopy),
    endedInRead: NONE,
    reading: false,
    next: undefined,
    owed: true,
    isStale: true,
    asked: false,
  };
}

export function hold(state: HandOver): HandOver {
  return { ...cut(state), held: true, isOfOther: false };
}

export function lose(state: HandOver): HandOver {
  const left = cut(state);
  return {
    ...left,
    entries: left.entries.map(({ key, item, place, since }) =>
      untimed({ key, item, place, ...(since === undefined ? {} : { since }) })
    ),
    held: false,
    toldUnreadable: NONE,
    toldNewer: NONE,
  };
}

export function drop(state: HandOver): HandOver {
  return { ...lose(state), isOfOther: true, endings: [] };
}

export function pushed(state: HandOver): HandOver {
  return { ...state, asked: true };
}

export function readWanted(state: HandOver): bigint | undefined {
  if (!state.held || state.reading) return undefined;
  if (state.owed) return 0n;
  if (state.next !== undefined) {
    const isFull = reached(state.entries).some(({ place }) => place.kind !== "open");
    return isFull ? undefined : state.next;
  }
  return state.asked && !state.entries.some(isWaiting) ? 0n : undefined;
}

export function startRead(state: HandOver): { readonly state: HandOver; readonly after: bigint } {
  const after = readWanted(state);
  if (after === undefined) throw new Error("no read of the role's mail is due");
  return { after, state: repeatRead({ ...state, reading: true }, after) };
}

export function repeatRead(state: HandOver, after: bigint): HandOver {
  return { ...state, endedInRead: NONE, asked: state.asked && after !== 0n };
}

export function takePage(
  state: HandOver,
  after: bigint,
  page: RoleMailPage,
  read: (mail: RoleMailCopy) => CopyReading
): {
  readonly state: HandOver;
  readonly refusals: readonly Extract<Ending, { kind: "refuse" }>[];
  readonly newer: readonly NewerCopy[];
  readonly unreadable: readonly string[];
} {
  if (state.owed && after !== 0n) {
    const row = putGap(state, page.gap_at, state.savedGap, after);
    return { state: { ...state, ...row, reading: false }, refusals: [], newer: [], unreadable: [] };
  }
  const end = page.more ? page.next : undefined;
  const brought = new Set(page.copies.map((mail) => mail.copy));
  const entries = state.entries.filter(({ item, place }) => {
    if (place.kind !== "gone" || item.kind === "gap") return true;
    const { copy, seq } = item.mail;
    return brought.has(copy) || seq <= after || (end !== undefined && seq > end);
  });
  const inWork = new Set([...state.endings.map((end) => end.copy), ...state.endedInRead]);
  for (const { item, place } of entries) {
    if (item.kind === "copy" && place.kind !== "gone") inWork.add(item.mail.copy);
  }
  const known: Named<RoleItem>[] = [];
  const refusals: Extract<Ending, { kind: "refuse" }>[] = [];
  const newer: NewerCopy[] = [];
  const unreadable: string[] = [];
  const toldNewer = new Set(state.toldNewer);
  const toldUnreadable = new Set(state.toldUnreadable);
  for (const mail of page.copies) {
    if (inWork.has(mail.copy)) continue;
    const reading = read(mail);
    if ("newer" in reading) {
      if (!toldNewer.has(mail.copy)) newer.push({ mail, format: reading.newer });
      toldNewer.add(mail.copy);
    } else if ("known" in reading) {
      known.push({ key: mail.copy, item: { kind: "copy", mail, envelope: reading.known } });
    } else {
      refusals.push({ kind: "refuse", copy: mail.copy, seq: mail.seq, reason: reading.never });
      if (reading.never.kind === "unreadable") {
        if (!toldUnreadable.has(mail.copy)) unreadable.push(mail.copy);
        toldUnreadable.add(mail.copy);
      }
    }
  }
  const row = put({ ...state, entries }, known, isStoredBefore);
  return {
    state: {
      ...state,
      ...putGap(row, page.gap_at, state.savedGap, after),
      endings: [...state.endings, ...refusals],
      toldNewer,
      toldUnreadable,
      reading: false,
      next: end,
      owed: false,
      isStale: false,
    },
    refusals,
    newer,
    unreadable,
  };
}

function putGap(
  row: Row<RoleItem>,
  at: number | null,
  saved: number,
  after: bigint
): Row<RoleItem> {
  if (at === null || at <= saved) return row;
  const isEarlier = (item: RoleItem) => item.kind === "gap" || item.mail.seq <= after;
  return putNext(row, { key: `gap ${at}`, item: { kind: "gap", at } }, isEarlier);
}

export function giveNext(
  state: HandOver,
  now: number
): {
  readonly state: HandOver;
  readonly give?: { readonly call: number; readonly item: RoleItem };
  readonly at?: number;
} {
  if (!state.held || state.isStale) return { state };
  const { row, ...next } = nextOf(state, now);
  return { ...next, state: { ...state, ...row } };
}

export function takeAnswer(
  state: HandOver,
  call: number,
  word: HostWord,
  now: number
): { readonly state: HandOver; readonly end?: Ending } {
  const { row, taken } = takeWord(state, call, word, now, isCopy);
  if (taken === undefined) return { state };
  const { item, index, goes } = taken;
  const answered = { ...state, ...row };
  if (goes !== "ended") {
    if (state.held && (goes === "from memory" || !isCopy(item))) return { state: answered };
    const left = state.held
      ? row
      : {
          ...row,
          entries: row.entries.map((entry, at) => (at === index ? untimed(entry) : entry)),
        };
    return {
      state: { ...answered, ...forgetFrom(left, index, isCopy), next: undefined, owed: true },
    };
  }
  if (item.kind === "gap") {
    return { state: { ...answered, savedGap: Math.max(state.savedGap, item.at) } };
  }
  if (state.isOfOther) return { state: answered };
  const { copy, seq } = item.mail;
  const end: Ending =
    word === "handled" || word === "handled-before"
      ? { kind: "receipt", copy, seq }
      : {
          kind: "refuse",
          copy,
          seq,
          reason:
            typeof word === "string"
              ? { kind: "host_refused" }
              : { kind: "agent_input_refused", case: word.never },
        };
  return { state: { ...answered, endings: [...state.endings, end] }, end };
}

export function takeFailure(
  state: HandOver,
  call: number,
  now: number
): { readonly state: HandOver; readonly isNews: boolean } {
  const { row, isNews } = markFailed(state, call);
  return { state: takeAnswer({ ...state, ...row }, call, "not-now", now).state, isNews };
}

export function ended(state: HandOver, copy: string): HandOver {
  return {
    ...state,
    endings: state.endings.filter((end) => end.copy !== copy),
    endedInRead: state.reading ? new Set([...state.endedInRead, copy]) : state.endedInRead,
  };
}

function isCopy({ kind }: RoleItem): boolean {
  return kind === "copy";
}

function isStoredBefore(one: RoleItem, other: RoleItem): boolean {
  return one.kind === "copy" && other.kind === "copy" && one.mail.seq < other.mail.seq;
}

function untimed(entry: Entry<RoleItem>): Entry<RoleItem> {
  if (entry.place.kind === "open") return entry;
  const { since: _since, ...untimed } = entry;
  return untimed;
}
