import { entryNames, removeEntry } from "../writes/tab-storage";
import type { Line } from "./tree-lines";

const KEPT_PREFIX = "dispatch.tree-lines.v2:";

function prefixOf(login: string): string {
  return `${KEPT_PREFIX}${encodeURIComponent(login)}:`;
}

export function keptLinesEntry(login: string, issueKey: string): string {
  return `${prefixOf(login)}${issueKey}`;
}

export const LINE_PREFIX = "line:";

export const ROW_LINE_PREFIX = `${LINE_PREFIX}row:`;

export function rowLineKey(row: string): string {
  return `${ROW_LINE_PREFIX}${row}`;
}

export function keepEarlierEdit(login: string, issueKey: string, line: Line): boolean {
  try {
    const storage = window.localStorage;
    const entry = keptLinesEntry(login, issueKey);
    const held = JSON.parse(storage.getItem(entry) ?? "[]") as readonly Line[];
    const before = held.find((each) => each.key === line.key);
    if (before?.savedText !== undefined) return false;
    storage.setItem(entry, JSON.stringify([...held.filter((each) => each !== before), line]));
    return true;
  } catch {
    return false;
  }
}

const signingOut = new Set<(login: string) => void>();

export function onKeptLinesSignedOut(listener: (login: string) => void): void {
  signingOut.add(listener);
}

export function keptLinesSignedOut(login: string): void {
  for (const listener of signingOut) listener(login);
  try {
    const storage = window.localStorage;
    for (const entry of entryNames(storage, prefixOf(login))) removeEntry(storage, entry);
  } catch {
    return;
  }
}
