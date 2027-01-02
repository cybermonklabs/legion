import type { DisplayTree } from "@legion/contracts";
import type { BlockWidget, ProseMirrorNode, TextDecoration } from "@legion/proof-editor/display";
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

function addedBlock(text: TextDecoration[], blockIndex: number, gained: string): void {
  text.push({ blockIndex, className: CHANGED_BLOCK_CLASS });
  if (gained.length > 0) {
    text.push({
      blockIndex,
      className: ADDED_WORDS_CLASS,
      range: { from: 0, to: gained.length },
    });
  }
}

export function changeMarksAgainst(
  baseline: ChangeBaseline | undefined,
  doc: ProseMirrorNode
): ChangeMarks {
  if (baseline === undefined) return noMarks();
  const rendered = blockTexts(doc);
  if (baseline.markdown === "") {
    const whole = noMarks();
    if (rendered.some((block) => block !== "")) {
      for (const [blockIndex, gained] of rendered.entries()) {
        addedBlock(whole.text, blockIndex, gained);
      }
    }
    return whole;
  }
  const engine = loadedEngine();
  const baselineDoc = engine === undefined ? undefined : documentOf(engine, baseline);
  if (baselineDoc === undefined) return noMarks();

  const before = blockTexts(baselineDoc);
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
      addedBlock(text, pair.after, rendered[pair.after] ?? "");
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
  if (baseline.markdown === "") {
    const rendered = blockTexts(versionDoc);
    return rendered.some((block) => block !== "") ? rendered.length : 0;
  }
  const baselineDoc = documentOf(engine, baseline);
  if (baselineDoc === undefined) return undefined;
  return pairBlocks(blockTexts(baselineDoc), blockTexts(versionDoc)).filter(
    (pair) => pair.kind !== "unchanged"
  ).length;
}
