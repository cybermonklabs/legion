import type { BlockWidget, ProseMirrorNode, TextDecoration } from "@legion/proof-editor/display";

import type { DisplayTree } from "../../api/types";
import { loadedEngine, type MarkdownEngine } from "../refs/markdown-engine";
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

function documentOf(engine: MarkdownEngine, text: ChangeBaseline): ProseMirrorNode | undefined {
  return text.tree === undefined ? engine.parse(text.markdown) : engine.draw(text.tree);
}

export function changeMarksAgainst(
  baseline: ChangeBaseline | undefined,
  doc: ProseMirrorNode
): ChangeMarks {
  if (baseline === undefined || baseline.markdown === "") return noMarks();
  const engine = loadedEngine();
  const baselineDoc = engine === undefined ? undefined : documentOf(engine, baseline);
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
    if (pair.kind === "added" && pair.after !== undefined) {
      const gained = rendered[pair.after] ?? "";
      text.push({ blockIndex: pair.after, className: CHANGED_BLOCK_CLASS });
      if (gained.length > 0) {
        text.push({
          blockIndex: pair.after,
          className: ADDED_WORDS_CLASS,
          range: { from: 0, to: gained.length },
        });
      }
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

export function changeCount(
  engine: MarkdownEngine,
  baseline: ChangeBaseline,
  version: ChangeBaseline
): number | undefined {
  const versionDoc = documentOf(engine, version);
  if (versionDoc === undefined) return undefined;
  if (baseline.markdown === "") return version.markdown === "" ? 0 : versionDoc.childCount;
  const baselineDoc = documentOf(engine, baseline);
  if (baselineDoc === undefined) return undefined;
  return pairBlocks(blockTexts(baselineDoc), blockTexts(versionDoc)).filter(
    (pair) => pair.kind !== "unchanged"
  ).length;
}
