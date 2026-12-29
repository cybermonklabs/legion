import type { Envelope } from "@legion/contracts";
import type { RoleCatchupAnswer, RoleMailCopy } from "@legion/contracts/envoy-native";
import type { RefusalReason, RoleItem, RoleWord } from "./host";

export const HOST_CALLS_MAX = 16;
export const PUT_OFF_MS = 5_000;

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

type Place =
  | { readonly kind: "waiting" | "put-off" | "gone" }
  | { readonly kind: "open"; readonly call: number; readonly old: boolean };

interface Entry {
  readonly item: RoleItem;
  readonly place: Place;
  readonly since?: number;
  readonly refused?: boolean;
  readonly failed?: true;
}

export interface HandOver {
  readonly held: boolean;
  readonly isOfOther: boolean;
  readonly row: readonly Entry[];
  readonly endings: readonly Ending[];
  readonly endedInRead: ReadonlySet<string>;
  readonly toldNewer: ReadonlySet<string>;
  readonly savedGap: number;
  readonly toldUnreadable: ReadonlySet<string>;
  readonly calls: number;
  readonly answeredAt: number;
  readonly paused: boolean;
  readonly reading: boolean;
  readonly next: bigint | undefined;
  readonly owed: boolean;
  readonly isStale: boolean;
  readonly asked: boolean;
}

const WAITING: Place = { kind: "waiting" };
const PUT_OFF: Place = { kind: "put-off" };
const GONE: Place = { kind: "gone" };
const NONE: ReadonlySet<string> = new Set();

export function newHandOver(): HandOver {
  return {
    held: false,
    isOfOther: false,
    row: [],
    endings: [],
    endedInRead: NONE,
    toldNewer: NONE,
    savedGap: 0,
    calls: 0,
    answeredAt: 0,
    toldUnreadable: NONE,
    paused: false,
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
    row: state.row
      .map(
        (entry): Entry =>
          entry.place.kind === "open" ? { ...entry, place: { ...entry.place, old: true } } : entry
      )
      .flatMap(forgotten),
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
  const { row, ...rest } = cut(state);
  return {
    ...rest,
    row: row.map(({ item, place, since }) => ({
      item,
      place,
      ...(place.kind === "open" && since !== undefined ? { since } : {}),
    })),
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
    const held = reached(state.row).some(
      ({ place }) => place.kind === "waiting" || place.kind === "put-off"
    );
    return held ? undefined : state.next;
  }
  return state.asked && !state.row.some(isWaiting) ? 0n : undefined;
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
    const row = [...state.row];
    putGap(row, page.gap_at, state.savedGap, after);
    return { state: { ...state, row, reading: false }, refusals: [], newer: [], unreadable: [] };
  }
  const end = page.more ? page.next : undefined;
  const brought = new Set(page.copies.map((mail) => mail.copy));
  const row = state.row.filter(({ item, place }) => {
    if (place.kind !== "gone" || item.kind === "gap") return true;
    const { copy, seq } = item.mail;
    return brought.has(copy) || seq <= after || (end !== undefined && seq > end);
  });
  const inWork = new Set([...state.endings.map((end) => end.copy), ...state.endedInRead]);
  for (const { item, place } of row) {
    if (item.kind === "copy" && place.kind !== "gone") inWork.add(item.mail.copy);
  }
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
      put(row, { kind: "copy", mail, envelope: reading.known }, state.paused);
    } else {
      refusals.push({ kind: "refuse", copy: mail.copy, seq: mail.seq, reason: reading.never });
      if (reading.never.kind === "unreadable") {
        if (!toldUnreadable.has(mail.copy)) unreadable.push(mail.copy);
        toldUnreadable.add(mail.copy);
      }
    }
  }
  putGap(row, page.gap_at, state.savedGap, after);
  return {
    state: {
      ...state,
      row,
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

function put(row: Entry[], item: Extract<RoleItem, { kind: "copy" }>, paused: boolean): void {
  const { mail } = item;
  const gone = row.findIndex((entry) => isGone(entry, mail));
  const old = row[gone];
  const entry: Entry = { ...old, item, place: old !== undefined && paused ? PUT_OFF : WAITING };
  if (old?.item.kind === "copy" && old.item.mail.seq === mail.seq) {
    row[gone] = entry;
    return;
  }
  if (old !== undefined) row.splice(gone, 1);
  const at = row.findIndex((other) => other.item.kind === "copy" && other.item.mail.seq > mail.seq);
  row.splice(at === -1 ? row.length : at, 0, entry);
}

function putGap(row: Entry[], at: number | null, saved: number, after: bigint): void {
  if (at === null || at <= saved) return;
  if (row.some(({ item }) => item.kind === "gap" && item.at === at)) return;
  let older = -1;
  for (let index = 0; index < row.length; index += 1)
    if (row[index]?.item.kind === "gap") older = index;
  const before = row.findIndex(
    ({ item, place }, index) =>
      index > older &&
      (place.kind === "waiting" || place.kind === "gone") &&
      (item.kind === "gap" || item.mail.seq > after)
  );
  row.splice(before === -1 ? row.length : before, 0, {
    item: { kind: "gap", at },
    place: WAITING,
  });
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
  let { row } = state;
  if (state.paused) {
    const first = row.findIndex(({ place }) => place.kind === "put-off" || place.kind === "gone");
    if (first !== -1 && row.slice(first).some(({ place }) => place.kind === "open"))
      return { state };
    const at = state.answeredAt + PUT_OFF_MS;
    if (now < at) return { state, at };
    row = row.map((entry) =>
      entry.place.kind === "put-off" ? { ...entry, place: WAITING } : entry
    );
  }
  const open = row.filter(({ place }) => place.kind === "open").length;
  const index = reached(row).findIndex(isWaiting);
  const entry = row[index];
  if (entry === undefined || open >= HOST_CALLS_MAX) return { state };
  const call = state.calls + 1;
  return {
    state: {
      ...state,
      row: replaced(row, index, {
        ...entry,
        place: { kind: "open", call, old: false },
        since: entry.since ?? now,
      }),
      calls: call,
      paused: false,
    },
    give: { call, item: entry.item },
  };
}

function reread(state: HandOver, row: readonly Entry[], index: number): HandOver {
  return {
    ...state,
    row: row.flatMap((entry, at) => (at < index ? [entry] : forgotten(entry))),
    next: undefined,
    owed: true,
  };
}

function forgotten(entry: Entry): Entry[] {
  if (entry.item.kind === "gap" || entry.place.kind === "open") return [entry];
  return entry.place.kind === "waiting" ? [] : [{ ...entry, place: GONE }];
}

export function takeAnswer(
  state: HandOver,
  call: number,
  word: RoleWord,
  now: number
): { readonly state: HandOver; readonly end?: Ending } {
  const index = state.row.findIndex(({ place }) => place.kind === "open" && place.call === call);
  const entry = state.row[index];
  if (entry?.place.kind !== "open") return { state };
  const { item } = entry;
  const answered = { ...state, answeredAt: now };
  const refused =
    item.kind === "gap" && word !== "handled" && word !== "handled-before" && word !== "not-now";
  if (word === "not-now" || refused) {
    const { since, ...rest } = entry;
    const left = state.held && since !== undefined ? { ...rest, since } : rest;
    const row = replaced(state.row, index, { ...left, place: PUT_OFF, refused });
    const putOff = { ...answered, paused: true };
    const kept =
      item.kind === "gap" ||
      (!entry.place.old && !state.row.slice(0, index).some(({ place }) => place.kind === "gone"));
    return { state: state.held && kept ? { ...putOff, row } : reread(putOff, row, index) };
  }
  const row = state.row.filter((other) => other !== entry);
  if (item.kind === "gap") {
    return { state: { ...answered, row, savedGap: Math.max(state.savedGap, item.at) } };
  }
  if (state.isOfOther) return { state: { ...answered, row } };
  const { copy, seq } = item.mail;
  const end: Ending =
    word === "handled" || word === "handled-before"
      ? { kind: "receipt", copy, seq }
      : {
          kind: "refuse",
          copy,
          seq,
          reason:
            word === "never"
              ? { kind: "host_refused" }
              : { kind: "agent_input_refused", case: word.never },
        };
  return { state: { ...answered, row, endings: [...state.endings, end] }, end };
}

export function takeFailure(
  state: HandOver,
  call: number,
  now: number
): { readonly state: HandOver; readonly isNews: boolean } {
  const isOfCall = ({ place }: Entry) => place.kind === "open" && place.call === call;
  const isNews = !state.row.some((entry) => isOfCall(entry) && entry.failed);
  const row = state.row.map((entry) =>
    isOfCall(entry) ? { ...entry, failed: true as const } : entry
  );
  return { state: takeAnswer({ ...state, row }, call, "not-now", now).state, isNews };
}

export function ended(state: HandOver, copy: string): HandOver {
  return {
    ...state,
    endings: state.endings.filter((end) => end.copy !== copy),
    endedInRead: state.reading ? new Set([...state.endedInRead, copy]) : state.endedInRead,
  };
}

export function hostSince(state: HandOver): number | undefined {
  const times = state.row.flatMap(({ since }) => (since === undefined ? [] : [since]));
  return times.length === 0 ? undefined : Math.min(...times);
}

export function refusedGapSince(state: HandOver): number | undefined {
  return state.row.find(({ refused }) => refused)?.since;
}

export function hostIsDone(state: HandOver): boolean {
  return !state.row.some(({ place }) => place.kind === "open");
}

function reached(row: readonly Entry[]): readonly Entry[] {
  const gone = row.findIndex(({ place }) => place.kind === "gone");
  return gone === -1 ? row : row.slice(0, gone);
}

function isWaiting(entry: Entry): boolean {
  return entry.place.kind === "waiting";
}

function isGone(entry: Entry | undefined, mail: RoleMailCopy): boolean {
  return (
    entry?.place.kind === "gone" && entry.item.kind === "copy" && entry.item.mail.copy === mail.copy
  );
}

function replaced(row: readonly Entry[], index: number, entry: Entry): readonly Entry[] {
  return row.map((other, at) => (at === index ? entry : other));
}
