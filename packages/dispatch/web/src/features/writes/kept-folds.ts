import { readEntry, removeEntry } from "./tab-storage";

function browserStorage(): Storage | undefined {
  try {
    return window.localStorage;
  } catch {
    return undefined;
  }
}

function heldRows(storage: Storage, entry: string): string[] {
  const held = readEntry(storage, entry);
  return Array.isArray(held) ? held.filter((id): id is string => typeof id === "string") : [];
}

function writeRows(storage: Storage, entry: string, rows: readonly string[]): void {
  try {
    if (rows.length === 0) storage.removeItem(entry);
    else storage.setItem(entry, JSON.stringify(rows));
  } catch {
    removeEntry(storage, entry);
  }
}

export function keptFolds(entry: string): ReadonlySet<string> {
  const storage = browserStorage();
  return new Set(storage === undefined ? [] : heldRows(storage, entry));
}

export function keepFolds(entry: string, fold: readonly string[], open: readonly string[]): void {
  const storage = browserStorage();
  if (storage === undefined) return;
  const opened = new Set(open);
  const rows = new Set(heldRows(storage, entry).filter((id) => !opened.has(id)));
  for (const id of fold) if (!opened.has(id)) rows.add(id);
  writeRows(storage, entry, [...rows]);
}

export function trimKeptFolds(entry: string, holds: (id: string) => boolean): void {
  const storage = browserStorage();
  if (storage === undefined) return;
  const held = heldRows(storage, entry);
  const rows = held.filter(holds);
  if (rows.length < held.length) writeRows(storage, entry, rows);
}
