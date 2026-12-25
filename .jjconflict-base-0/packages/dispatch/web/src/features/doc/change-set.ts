import { diffArrays, diffWordsWithSpace } from "diff";

export type ChangeKind = "unchanged" | "changed" | "removed" | "added";

export interface ChangePair {
  kind: ChangeKind;
  before: number | undefined;
  after: number | undefined;
}

export interface WordPart {
  kind: "same" | "removed" | "added";
  value: string;
}

export function pairBlocks(before: readonly string[], after: readonly string[]): ChangePair[] {
  const parts = diffArrays(before as string[], after as string[]);
  const pairs: ChangePair[] = [];
  let beforeIndex = 0;
  let afterIndex = 0;
  let part = 0;
  while (part < parts.length) {
    const current = parts[part];
    if (!current.added && !current.removed) {
      for (let i = 0; i < current.value.length; i += 1) {
        pairs.push({ kind: "unchanged", before: beforeIndex, after: afterIndex });
        beforeIndex += 1;
        afterIndex += 1;
      }
      part += 1;
      continue;
    }
    let removedCount = 0;
    let addedCount = 0;
    while (part < parts.length && (parts[part].added || parts[part].removed)) {
      if (parts[part].added) addedCount += parts[part].value.length;
      else removedCount += parts[part].value.length;
      part += 1;
    }
    const paired = Math.min(removedCount, addedCount);
    for (let i = 0; i < paired; i += 1) {
      pairs.push({ kind: "changed", before: beforeIndex, after: afterIndex });
      beforeIndex += 1;
      afterIndex += 1;
    }
    for (let i = paired; i < removedCount; i += 1) {
      pairs.push({ kind: "removed", before: beforeIndex, after: undefined });
      beforeIndex += 1;
    }
    for (let i = paired; i < addedCount; i += 1) {
      pairs.push({ kind: "added", before: undefined, after: afterIndex });
      afterIndex += 1;
    }
  }
  return pairs;
}

const MAX_WORD_EDITS = 800;

export function changedWords(before: string, after: string): WordPart[] {
  const parts = diffWordsWithSpace(before, after, { maxEditLength: MAX_WORD_EDITS });
  if (parts === undefined) {
    return [
      { kind: "removed", value: before },
      { kind: "added", value: after },
    ];
  }
  return parts.map((part) => ({
    kind: part.added ? "added" : part.removed ? "removed" : "same",
    value: part.value,
  }));
}
