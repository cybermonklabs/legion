import type { HostWord } from "./host";

export const HOST_CALLS_MAX = 16;
export const PUT_OFF_MS = 5_000;

type Place =
  | { readonly kind: "waiting" }
  | { readonly kind: "gone"; readonly leftOut?: Place }
  | { readonly kind: "put-off"; readonly at: number; readonly old?: boolean }
  | { readonly kind: "open"; readonly call: number; readonly old: boolean };

export interface Named<T> {
  readonly key: string;
  readonly item: T;
}

export interface Entry<T> extends Named<T> {
  readonly place: Place;
  readonly since?: number | undefined;
  readonly refused?: boolean;
  readonly failed?: true;
}

export interface Row<T> {
  readonly entries: readonly Entry<T>[];
  readonly calls: number;
  readonly answeredAt: number;
  readonly paused: boolean;
  readonly pause: "whole-row" | "from-first-held";
}

const WAITING: Place = { kind: "waiting" };
const GONE: Place = { kind: "gone" };

export const EMPTY_ROW: Row<never> = {
  entries: [],
  calls: 0,
  answeredAt: 0,
  paused: false,
  pause: "whole-row",
};

export function put<T>(
  row: Row<T>,
  items: readonly Named<T>[],
  isBefore: (one: T, other: T) => boolean,
  isElsewhere: (one: T, other: T) => boolean = () => false
): Row<T> {
  const entries = [...row.entries];
  for (const { key, item } of items) {
    const gone = entries.findIndex((entry) => entry.key === key);
    const old = entries[gone];
    const place: Place =
      old !== undefined && row.paused ? { kind: "put-off", at: row.answeredAt } : WAITING;
    const entry: Entry<T> = { ...old, key, item, place };
    const hasPlace =
      old !== undefined &&
      !isElsewhere(old.item, item) &&
      !isBefore(old.item, item) &&
      !isBefore(item, old.item);
    if (hasPlace) {
      entries[gone] = entry;
      continue;
    }
    if (old !== undefined) entries.splice(gone, 1);
    const next = entries.findIndex((other) => isBefore(item, other.item));
    entries.splice(next === -1 ? entries.length : next, 0, entry);
  }
  return { ...row, entries };
}

export function putNext<T>(
  row: Row<T>,
  { key, item }: Named<T>,
  isEarlier: (other: T) => boolean
): Row<T> {
  if (row.entries.some((entry) => entry.key === key)) return row;
  const entries = [...row.entries];
  const behind = entries.reduce((last, other, at) => (isEarlier(other.item) ? at + 1 : last), 0);
  const next = entries.findIndex(
    (other, at) => at >= behind && (isWaiting(other) || isGone(other))
  );
  entries.splice(next === -1 ? entries.length : next, 0, { key, item, place: WAITING });
  return { ...row, entries };
}

/** @internal `end` is the place in the row from which on nothing is given. */
export function giveNext<T>(
  row: Row<T>,
  now: number,
  end = row.entries.length,
  mayGo: (entry: Named<T>) => boolean = () => true
): {
  readonly row: Row<T>;
  readonly give?: { readonly call: number; readonly item: T };
  readonly at?: number;
} {
  const { from, at } = row.pause === "whole-row" ? holdOfRow(row, now) : holdOfEntry(row, now);
  const index = reached(row.entries.slice(0, Math.min(from, end))).findIndex(
    (entry) => !isOpen(entry) && mayGo(entry)
  );
  const entry = row.entries[index];
  if (entry === undefined || row.entries.filter(isOpen).length >= HOST_CALLS_MAX)
    return { row, ...(at === undefined ? {} : { at }) };
  const call = row.calls + 1;
  const given: Entry<T> = {
    ...entry,
    place: { kind: "open", call, old: false },
    since: entry.since ?? now,
  };
  const isRowFree = row.pause === "whole-row";
  const entries = row.entries.map((other, at) => {
    if (at === index) return given;
    return isRowFree && isPutOff(other) ? { ...other, place: WAITING } : other;
  });
  return { row: { ...row, entries, calls: call, paused: false }, give: { call, item: entry.item } };
}

interface Hold {
  readonly from: number;
  readonly at?: number;
}

function holdOfRow({ entries, paused, answeredAt }: Row<unknown>, now: number): Hold {
  const first = entries.findIndex(isHeld);
  const at = answeredAt + PUT_OFF_MS;
  if (first !== -1 && entries.slice(first).some(isOpen)) return { from: 0 };
  return paused && now < at ? { from: 0, at } : { from: entries.length };
}

function holdOfEntry({ entries }: Row<unknown>, now: number): Hold {
  for (const [from, { place }] of entries.entries()) {
    if (place.kind !== "put-off") continue;
    if (entries.slice(from).some(isOpen)) return { from };
    if (now < place.at + PUT_OFF_MS) return { from, at: place.at + PUT_OFF_MS };
  }
  return { from: entries.length };
}

export function takeWord<T>(
  row: Row<T>,
  call: number,
  word: HostWord,
  now: number,
  isMail: (item: T) => boolean
): {
  readonly row: Row<T>;
  readonly taken?: {
    readonly item: T;
    readonly index: number;
    readonly goes: "ended" | "from memory" | "read again";
  };
} {
  const index = row.entries.findIndex((entry) => isOfCall(entry, call));
  const entry = row.entries[index];
  if (entry?.place.kind !== "open") return { row };
  const { item } = entry;
  const refused =
    !isMail(item) && word !== "handled" && word !== "handled-before" && word !== "not-now";
  if (word !== "not-now" && !refused) {
    const entries = row.entries.filter((other) => other !== entry);
    return { row: { ...row, entries, answeredAt: now }, taken: { item, index, goes: "ended" } };
  }
  const { old } = entry.place;
  const isBehindBreak = old || row.entries.slice(0, index).some(isGone);
  const entries = row.entries.map((other, at) =>
    at === index ? { ...entry, place: { kind: "put-off" as const, at: now, old }, refused } : other
  );
  return {
    row: { ...row, entries, answeredAt: now, paused: row.pause === "whole-row" },
    taken: { item, index, goes: isBehindBreak ? "read again" : "from memory" },
  };
}

export function putBefore<T>(row: Row<T>, index: number, which: (item: T) => boolean): Row<T> {
  const isMoved = (entry: Entry<T>, at: number): boolean =>
    at > index && !isOpen(entry) && which(entry.item);
  const moved = row.entries.filter(isMoved);
  const rest = row.entries.filter((entry, at) => !isMoved(entry, at));
  return { ...row, entries: [...rest.slice(0, index), ...moved, ...rest.slice(index)] };
}

export function leave<T>(row: Row<T>, call: number): Row<T> {
  return { ...row, entries: row.entries.filter((entry) => !isOfCall(entry, call)) };
}

export function holdBack<T>(row: Row<T>, key: string, since: number): Row<T> {
  return {
    ...row,
    entries: row.entries.map((entry) =>
      entry.key === key ? { ...entry, place: { kind: "put-off", at: since } } : entry
    ),
  };
}

export function markFailed<T>(
  row: Row<T>,
  call: number
): { readonly row: Row<T>; readonly isNews: boolean } {
  const isNews = !row.entries.some((entry) => isOfCall(entry, call) && entry.failed);
  const entries = row.entries.map((entry) =>
    isOfCall(entry, call) ? { ...entry, failed: true as const } : entry
  );
  return { row: { ...row, entries }, isNews };
}

export function forget<T>(row: Row<T>, which: (item: T) => boolean): Row<T> {
  const entries = row.entries.map((entry) =>
    entry.place.kind === "open" ? { ...entry, place: { ...entry.place, old: true } } : entry
  );
  return forgetFrom({ ...row, entries }, 0, which);
}

export function forgetFrom<T>(row: Row<T>, index: number, which: (item: T) => boolean): Row<T> {
  const entries = row.entries.flatMap((entry, at) => {
    if (at < index || isOpen(entry) || !which(entry.item)) return [entry];
    return isWaiting(entry) ? [] : [{ ...entry, place: GONE }];
  });
  return { ...row, entries };
}

/** @internal A new reading brings these again. What the host has put off on this connection comes from memory where that leaves it out. */
export function readAgain<T>(row: Row<T>, which: (item: T) => boolean): Row<T> {
  const entries = row.entries.flatMap((entry): readonly Entry<T>[] => {
    const { item, place, since } = entry;
    if (place.kind === "open" || place.kind === "gone" || !which(item)) return [entry];
    if (place.kind === "waiting" && since === undefined) return [];
    const isOld = place.kind === "put-off" && place.old === true;
    return [{ ...entry, place: isOld ? GONE : { kind: "gone", leftOut: place } }];
  });
  return { ...row, entries };
}

/** @internal The new reading has gone over these without bringing them. */
export function leaveOut<T>(row: Row<T>, which: (entry: Entry<T>) => boolean): Row<T> {
  const entries = row.entries.flatMap((entry) => {
    const { place } = entry;
    if (place.kind !== "gone" || !which(entry)) return [entry];
    return place.leftOut === undefined ? [] : [{ ...entry, place: place.leftOut }];
  });
  return { ...row, entries };
}

/** @internal It can go to the host without a page that brings it. */
export const isInMemory = ({ place }: Entry<unknown>): boolean =>
  place.kind !== "gone" || place.leftOut !== undefined;

export function reached<T>(entries: readonly Entry<T>[]): readonly Entry<T>[] {
  const gone = entries.findIndex(isGone);
  return gone === -1 ? entries : entries.slice(0, gone);
}

export function hostSince({ entries }: Pick<Row<unknown>, "entries">): number | undefined {
  const times = entries.flatMap(({ since }) => (since === undefined ? [] : [since]));
  return times.length === 0 ? undefined : Math.min(...times);
}

export function refusedSince({ entries }: Row<unknown>): number | undefined {
  return entries.find(({ refused }) => refused)?.since;
}

export function hostIsDone({ entries }: Pick<Row<unknown>, "entries">): boolean {
  return !entries.some(isOpen);
}

export function isWaiting({ place }: Entry<unknown>): boolean {
  return place.kind === "waiting";
}

function isOpen({ place }: Entry<unknown>): boolean {
  return place.kind === "open";
}

function isGone({ place }: Entry<unknown>): boolean {
  return place.kind === "gone";
}

function isPutOff({ place }: Entry<unknown>): boolean {
  return place.kind === "put-off";
}

function isHeld(entry: Entry<unknown>): boolean {
  return isPutOff(entry) || isGone(entry);
}

function isOfCall({ place }: Entry<unknown>, call: number): boolean {
  return place.kind === "open" && place.call === call;
}
