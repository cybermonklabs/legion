import { entryNames, removeEntry } from "../writes/tab-storage";

const KEPT_PREFIX = "dispatch.tree-lines.v2:";

function prefixOf(login: string): string {
  return `${KEPT_PREFIX}${encodeURIComponent(login)}:`;
}

export function keptLinesEntry(login: string, issueKey: string): string {
  return `${prefixOf(login)}${issueKey}`;
}

export function keptLinesSignedOut(login: string): void {
  try {
    const storage = window.localStorage;
    for (const entry of entryNames(storage, prefixOf(login))) removeEntry(storage, entry);
  } catch {
    return;
  }
}
