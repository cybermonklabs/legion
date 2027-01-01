import type { UnsentChange } from "../shell/sign-in-channel";
import { entryNames, readEntry, removeEntry } from "../writes/tab-storage";
import type { Line, StoredNode } from "./tree-lines";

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

const MADE_KEPT = 50;

type MadeRow = readonly [key: string, stored: StoredNode];

const MADE_ENDING = ":made";

function madeRowsEntry(login: string, issueKey: string): string {
  return `${keptLinesEntry(login, issueKey)}${MADE_ENDING}`;
}

function madeRows(login: string, issueKey: string): readonly MadeRow[] {
  const held = readEntry(window.localStorage, madeRowsEntry(login, issueKey));
  return Array.isArray(held) ? (held as readonly MadeRow[]) : [];
}

export function keepMadeRow(login: string, issueKey: string, key: string, made: StoredNode): void {
  try {
    const others = madeRows(login, issueKey).filter(([row]) => row !== key);
    const rows = [...others, [key, { id: made.id, kind: made.kind }]];
    const entry = madeRowsEntry(login, issueKey);
    window.localStorage.setItem(entry, JSON.stringify(rows.slice(-MADE_KEPT)));
  } catch {
    return;
  }
}

export function madeRowOf(login: string, issueKey: string, key: string): StoredNode | undefined {
  try {
    return madeRows(login, issueKey).find(([made]) => made === key)?.[1];
  } catch {
    return undefined;
  }
}

const ANSWERED_ENDING = ":answered";

export interface AnsweredWords {
  readonly revision: string;
  readonly text: string;
  readonly negative?: string;
}

type AnsweredRow = readonly [row: string, words: AnsweredWords];

export function answeredEntry(login: string, issueKey: string): string {
  return `${keptLinesEntry(login, issueKey)}${ANSWERED_ENDING}`;
}

export function answeredIn(raw: string | null): ReadonlyMap<string, AnsweredWords> {
  try {
    const held: unknown = JSON.parse(raw ?? "[]");
    return new Map(Array.isArray(held) ? (held as readonly AnsweredRow[]) : []);
  } catch {
    return new Map();
  }
}

export function keepAnswered(login: string, issueKey: string, row: string, words: AnsweredWords) {
  try {
    const entry = answeredEntry(login, issueKey);
    const others = [...answeredIn(window.localStorage.getItem(entry))].filter(
      ([each]) => each !== row
    );
    window.localStorage.setItem(entry, JSON.stringify([...others, [row, words]].slice(-MADE_KEPT)));
  } catch {
    return;
  }
}

export function dropRowRecords(login: string): void {
  const storage = window.localStorage;
  for (const entry of entryNames(storage, prefixOf(login))) {
    if (entry.endsWith(MADE_ENDING) || entry.endsWith(ANSWERED_ENDING)) removeEntry(storage, entry);
  }
}

const trimmed = (words: string | undefined) => (words ?? "").trim();

export type EarlierEditPlace = "row" | "saved" | "none";

export function keepEarlierEdit(login: string, issueKey: string, line: Line): EarlierEditPlace {
  try {
    const storage = window.localStorage;
    const entry = keptLinesEntry(login, issueKey);
    const held = JSON.parse(storage.getItem(entry) ?? "[]") as readonly Line[];
    const before = held.find((each) => each.key === line.key);
    if (before?.savedText !== undefined) {
      const same = [before.savedText, before.text].some(
        (words) => trimmed(words) === trimmed(line.text)
      );
      return same ? "saved" : "none";
    }
    storage.setItem(entry, JSON.stringify([...held.filter((each) => each !== before), line]));
    return "row";
  } catch {
    return "none";
  }
}

function isOnItsWay({ create, edit, failed, negative, stored, text }: Line): boolean {
  const out = stored === undefined ? create : edit;
  if (failed !== undefined || out === undefined) return false;
  return trimmed(text) === trimmed(out.text) && trimmed(negative) === trimmed(out.negative);
}

function holdsUnsaved({ guess, negative, savedNegative, savedText, text }: Line): boolean {
  if (trimmed(text) === "" && trimmed(negative) === "") return false;
  if (guess?.typedOver !== undefined) return true;
  const saved = guess ?? { negative: savedNegative, text: savedText };
  return trimmed(text) !== trimmed(saved.text) || trimmed(negative) !== trimmed(saved.negative);
}

function unsavedLines(login: string): { readonly entry: string; readonly line: Line }[] {
  try {
    const storage = window.localStorage;
    return entryNames(storage, prefixOf(login)).flatMap((entry) => {
      const held = readEntry(storage, entry);
      return (Array.isArray(held) ? (held as readonly Line[]) : [])
        .filter(holdsUnsaved)
        .map((line) => ({ entry, line }));
    });
  } catch {
    return [];
  }
}

export function unsentLines(login: string): UnsentChange[] {
  return unsavedLines(login).map(({ entry, line }) => ({
    key: `${entry}:${line.key}`,
    label: `Words in the conversation of ${entry.slice(prefixOf(login).length)}`,
  }));
}

export const LINE_SAVES_MS = 2_000;

async function lineSavesOut(login: string): Promise<void> {
  const pause = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));
  const until = Date.now() + LINE_SAVES_MS;
  await pause(0);
  while (Date.now() < until && unsavedLines(login).some(({ line }) => isOnItsWay(line))) {
    await pause(50);
  }
}

export function lineSavesAnswered(login: string): Promise<void> | undefined {
  return unsavedLines(login).length === 0 ? undefined : lineSavesOut(login);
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
