import type { UnsentChange } from "../shell/sign-in-channel";
import { entryNames, readEntry, removeEntry } from "../writes/tab-storage";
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

const trimmed = (words: string | undefined) => (words ?? "").trim();

function isOnItsWay({ create, edit, failed, negative, stored, text }: Line): boolean {
  const out = stored === undefined ? create : edit;
  if (failed !== undefined || out === undefined) return false;
  return trimmed(text) === trimmed(out.text) && trimmed(negative) === trimmed(out.negative);
}

function holdsUnsaved(line: Line): boolean {
  const { negative, savedNegative, savedText, text } = line;
  if ((trimmed(text) === "" && trimmed(negative) === "") || isOnItsWay(line)) return false;
  return trimmed(text) !== trimmed(savedText) || trimmed(negative) !== trimmed(savedNegative);
}

export function unsentLines(login: string): UnsentChange[] {
  try {
    const storage = window.localStorage;
    const prefix = prefixOf(login);
    return entryNames(storage, prefix).flatMap((entry) => {
      const held = readEntry(storage, entry);
      return (Array.isArray(held) ? (held as readonly Line[]) : [])
        .filter(holdsUnsaved)
        .map(({ key }) => ({
          key: `${entry}:${key}`,
          label: `Words in the conversation of ${entry.slice(prefix.length)}`,
        }));
    });
  } catch {
    return [];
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
