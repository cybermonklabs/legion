import type { HostWord } from "./host";

export const HOST_CALLS_MAX = 16;
export const PUT_OFF_MS = 5_000;

type Place =
  | { readonly kind: "waiting" | "put-off" | "gone" }
  | { readonly kind: "open"; readonly call: number; readonly old: boolean };

export interface Named<T> {
  readonly key: string;
  readonly item: T;
}

export interface Entry<T> extends Named<T> {
  readonly place: Place;
  readonly since?: number;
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
const PUT_OFF: Place = { kind: "put-off" };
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
  isBefore: (one: T, other: T) => boolean
): Row<T> {
  const entries = [...row.entries];
  for (const { key, item } of items) {
    const gone = entries.findIndex((entry) => entry.key === key && isGone(entry));
    const old = entries[gone];
    const place = old !== undefined && row.paused ? PUT_OFF : WAITING;
    const entry: Entry<T> = { ...old, key, item, place };
    if (old !== undefined && !isBefore(old.item, item) && !isBefore(item, old.item)) {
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
  const isLater = (other: Entry<T>): boolean =>
    row.pause === "from-first-held" ? !isOpen(other) : isWaiting(other) || isGone(other);
  const next = entries.findIndex((other, at) => at >= behind && isLater(other));
  entries.splice(next === -1 ? entries.length : next, 0, { key, item, place: WAITING });
  return { ...row, entries };
}

export function giveNext<T>(
  row: Row<T>,
  now: number
): {
  readonly row: Row<T>;
  readonly give?: { readonly call: number; readonly item: T };
  readonly at?: number;
} {
  const first = row.entries.findIndex(isHeld);
  const at = row.answeredAt + PUT_OFF_MS;
  const holdsRow = row.pause === "whole-row";
  const isLaterOpen = first !== -1 && row.entries.slice(first).some(isOpen);
  const paused = row.paused && (isLaterOpen || (now < at && (holdsRow || first !== -1)));
  const entries = paused
    ? row.entries
    : row.entries.map((entry) =>
        entry.place.kind === "put-off" ? { ...entry, place: WAITING } : entry
      );
  const free = paused ? entries.slice(0, holdsRow ? 0 : first) : entries;
  const index = reached(free).findIndex(isWaiting);
  const entry = entries[index];
  if (entry === undefined || entries.filter(isOpen).length >= HOST_CALLS_MAX)
    return { row, ...(paused && !isLaterOpen ? { at } : {}) };
  const call = row.calls + 1;
  const given: Entry<T> = {
    ...entry,
    place: { kind: "open", call, old: false },
    since: entry.since ?? now,
  };
  return {
    row: {
      ...row,
      entries: entries.map((other, at) => (at === index ? given : other)),
      calls: call,
      paused,
    },
    give: { call, item: entry.item },
  };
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
    const isBeforeHeld = row.entries.slice(index).some(isHeld);
    const answeredAt = row.pause === "from-first-held" && isBeforeHeld ? row.answeredAt : now;
    return { row: { ...row, entries, answeredAt }, taken: { item, index, goes: "ended" } };
  }
  const isBehindBreak = entry.place.old || row.entries.slice(0, index).some(isGone);
  const entries = row.entries.map((other, at) =>
    at === index ? { ...entry, place: PUT_OFF, refused } : other
  );
  return {
    row: { ...row, entries, answeredAt: now, paused: true },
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

/** @internal The word of a call that no longer concerns this row: its entry goes, and it pauses nothing. */
export function leave<T>(row: Row<T>, call: number): Row<T> {
  return { ...row, entries: row.entries.filter((entry) => !isOfCall(entry, call)) };
}

/** @internal An entry that was put off at `since`, before it came into this row: its pause runs from then. */
export function holdBack<T>(row: Row<T>, key: string, since: number): Row<T> {
  return {
    ...row,
    entries: row.entries.map((entry) =>
      entry.key === key && isWaiting(entry) ? { ...entry, place: PUT_OFF } : entry
    ),
    paused: true,
    answeredAt: row.paused ? Math.max(row.answeredAt, since) : since,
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

export function reached<T>(entries: readonly Entry<T>[]): readonly Entry<T>[] {
  const gone = entries.findIndex(isGone);
  return gone === -1 ? entries : entries.slice(0, gone);
}

export function hostSince({ entries }: Row<unknown>): number | undefined {
  const times = entries.flatMap(({ since }) => (since === undefined ? [] : [since]));
  return times.length === 0 ? undefined : Math.min(...times);
}

export function refusedSince({ entries }: Row<unknown>): number | undefined {
  return entries.find(({ refused }) => refused)?.since;
}

export function hostIsDone({ entries }: Row<unknown>): boolean {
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

function isHeld({ place }: Entry<unknown>): boolean {
  return place.kind === "put-off" || place.kind === "gone";
}

function isOfCall({ place }: Entry<unknown>, call: number): boolean {
  return place.kind === "open" && place.call === call;
}
