import { useCallback, useSyncExternalStore } from "react";

const NONE: ReadonlySet<string> = new Set();

const unfolded = new Map<string, ReadonlySet<string>>();
const lastShown = new Map<string, string>();
const listeners = new Set<() => void>();

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

function change(issueKey: string, next: ReadonlySet<string>): void {
  unfolded.set(issueKey, next);
  for (const listener of listeners) listener();
}

export function resetFolds(): void {
  unfolded.clear();
  lastShown.clear();
  for (const listener of listeners) listener();
}

export function noteShownDocument(issueKey: string, documentId: string): void {
  lastShown.set(issueKey, documentId);
}

export function takeShownDocument(issueKey: string): string | undefined {
  const documentId = lastShown.get(issueKey);
  lastShown.delete(issueKey);
  return documentId;
}

export interface Folds {
  readonly open: ReadonlySet<string>;
  readonly toggle: (folderId: string) => void;
  readonly unfold: (folderIds: readonly string[]) => void;
}

export function useFolds(issueKey: string): Folds {
  const open = useSyncExternalStore(subscribe, () => unfolded.get(issueKey) ?? NONE);
  const toggle = useCallback(
    (folderId: string) => {
      const next = new Set(unfolded.get(issueKey));
      if (!next.delete(folderId)) next.add(folderId);
      change(issueKey, next);
    },
    [issueKey]
  );
  const unfold = useCallback(
    (folderIds: readonly string[]) => {
      const was = unfolded.get(issueKey) ?? NONE;
      if (folderIds.every((id) => was.has(id))) return;
      change(issueKey, new Set([...was, ...folderIds]));
    },
    [issueKey]
  );
  return { open, toggle, unfold };
}
