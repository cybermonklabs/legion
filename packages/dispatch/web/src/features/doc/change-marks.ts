import type { BlockWidget, ProseMirrorNode, TextDecoration } from "@legion/proof-editor/display";

import type { DisplayTree } from "../../api/types";
import { loadedEngine } from "../refs/markdown-engine";
import { changedWords, pairBlocks } from "./change-set";

export const CHANGED_BLOCK_CLASS = "dispatch-change-block";
export const ADDED_WORDS_CLASS = "dispatch-change-added";
export const REMOVED_BLOCK_CLASS = "dispatch-change-removed";
export const REMOVED_WORDS_CLASS = "dispatch-change-removed-words";

export interface ChangeMarks {
  text: TextDecoration[];
  widgets: BlockWidget[];
}

export interface ChangeBaseline {
  markdown: string;
  tree: DisplayTree | undefined;
}

function noMarks(): ChangeMarks {
  return { text: [], widgets: [] };
}

function blockTexts(doc: ProseMirrorNode): string[] {
  const texts: string[] = [];
  doc.forEach((block) => {
    texts.push(block.textContent);
  });
  return texts;
}

export function changeMarksAgainst(
  baseline: ChangeBaseline | undefined,
  doc: ProseMirrorNode
): ChangeMarks {
  if (baseline === undefined || baseline.markdown === "") return noMarks();
  const engine = loadedEngine();
  const baselineDoc =
    baseline.tree === undefined ? engine?.parse(baseline.markdown) : engine?.draw(baseline.tree);
  if (baselineDoc === undefined) return noMarks();

  const before = blockTexts(baselineDoc);
  const rendered = blockTexts(doc);
  const pairs = pairBlocks(before, rendered);
  const text: TextDecoration[] = [];
  const widgets: BlockWidget[] = [];
  let pendingRemovals: string[] = [];
  const drawRemovals = (blockIndex: number): void => {
    for (const removed of pendingRemovals) {
      widgets.push({ blockIndex, className: REMOVED_BLOCK_CLASS, text: removed });
    }
    pendingRemovals = [];
  };

  for (const pair of pairs) {
    if (pair.after !== undefined) drawRemovals(pair.after);
    if (pair.kind === "removed" && pair.before !== undefined) {
      pendingRemovals.push(before[pair.before]);
      continue;
    }
    if (pair.kind !== "changed" || pair.before === undefined || pair.after === undefined) continue;
    const blockIndex = pair.after;
    text.push({ blockIndex, className: CHANGED_BLOCK_CLASS });
    let offset = 0;
    for (const part of changedWords(before[pair.before], rendered[blockIndex])) {
      if (part.kind === "removed") {
        widgets.push({ blockIndex, className: REMOVED_WORDS_CLASS, offset, text: part.value });
        continue;
      }
      if (part.kind === "added") {
        text.push({
          blockIndex,
          className: ADDED_WORDS_CLASS,
          range: { from: offset, to: offset + part.value.length },
        });
      }
      offset += part.value.length;
    }
  }
  drawRemovals(doc.childCount);
  return { text, widgets };
}
