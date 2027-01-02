import type { DisplayTree } from "@legion/contracts";
import { replaceEqualDeep } from "@tanstack/react-query";
import { createContext, useContext } from "react";
import { compiledBlockSchema } from "../doc/schema";
import { decisionBlockOf } from "../issue/decision-text";
import { firstWordedBlock, wordsOf } from "../refs/tree-fragment";
import type { TreeNode } from "./issue-tree";
import { rowSelectorOf } from "./tree-focus";
import { pathTo } from "./tree-fold";
import { nodeWords } from "./tree-words";

export const NoteOwnAct = createContext<(reference: string) => void>(() => {});

export function useNoteOwnAct(): (reference: string) => void {
  return useContext(NoteOwnAct);
}

export type OwnAct =
  | {
      readonly id: string;
      readonly kind: "keep";
      readonly node: TreeNode;
      readonly root: TreeNode;
    }
  | {
      readonly ended: boolean;
      readonly id: string;
      readonly kind: "edit";
      readonly root: TreeNode;
      readonly row: string;
      readonly words: string;
    };

export function noteAfterDraw(
  noted: OwnAct | undefined,
  root: TreeNode,
  editingRow: string | undefined
): OwnAct | undefined {
  if (noted === undefined) return undefined;
  let held = noted;
  if (noted.root !== root) {
    if (noted.kind === "edit" && noted.ended) return undefined;
    const now = pathTo(root, noted.id)?.at(-1);
    if (now === undefined) return undefined;
    const lasts =
      noted.kind === "keep" ? sameOwnFields(noted.node, now) : drawnWords(now) !== noted.words;
    if (!lasts) return undefined;
    held = { ...noted, root };
  }
  return held.kind === "edit" && !held.ended && held.row !== editingRow
    ? { ...held, ended: true }
    : held;
}

function sameOwnFields(before: TreeNode, after: TreeNode): boolean {
  const own = { ...before, children: [], held: 0 };
  return replaceEqualDeep(own, { ...after, children: [], held: 0 }) === own;
}

function editWords(block: DisplayTree): string {
  return flatWords(wordsOf(block));
}

const AFTER_DECISION_CONTENT: ReadonlySet<string> = new Set(
  compiledBlockSchema.types
    .filter((type) => type.parents?.includes("decision") === true)
    .map((type) => type.name)
);

function decisionOwnContent(tree: DisplayTree): DisplayTree {
  const block = tree.type === "decision" ? tree : (decisionBlockOf(tree) ?? tree);
  const blocks = Array.isArray(block.content) ? (block.content as DisplayTree[]) : [];
  let end = blocks.length;
  while (end > 0 && AFTER_DECISION_CONTENT.has(blocks[end - 1]?.type ?? "")) end -= 1;
  return { content: blocks.slice(0, end), type: "decision" };
}

export function editNote(
  container: HTMLElement | null,
  row: string,
  block: DisplayTree,
  root: TreeNode
): OwnAct | undefined {
  const id = container?.querySelector<HTMLElement>(rowSelectorOf(row))?.dataset.nodeId;
  if (id === undefined) return undefined;
  const words = editWords(block.type === "decision" ? decisionOwnContent(block) : block);
  return { ended: false, id, kind: "edit", root, row, words };
}

function drawnWords(node: TreeNode): string {
  if (node.type === "decision" && node.tree !== undefined) {
    if (node.decisionBlock === true) return editWords(decisionOwnContent(node.tree));
    const block = firstWordedBlock(node.tree);
    if (block !== undefined) return editWords(block);
  }
  return flatWords(nodeWords(node));
}

function flatWords(words: string): string {
  return words.trim().replace(/\s+/g, " ");
}
