import { keptLinesEntry } from "../conversation-tree/unsaved-line";
import { keepFolds, keptFolds } from "../writes/kept-folds";
import type { EditorOptions } from "./editor";

export function documentFoldEntry(login: string, ownerKey: string, artifactId: string): string {
  return `${keptLinesEntry(login, ownerKey)}:doc:${artifactId}:folds`;
}

export function documentFoldStore(entry: string): NonNullable<EditorOptions["outlineFoldStore"]> {
  return {
    read: () => keptFolds(entry),
    keep: (folded, opened) => keepFolds(entry, folded, opened),
  };
}
