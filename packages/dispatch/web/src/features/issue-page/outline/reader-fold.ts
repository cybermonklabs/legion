import { useState } from "react";
import { type KeyBinding, useKeymap } from "../../shell/keymap";
import { drawnLine, firstLineOf } from "../first-line";
import type { TreeNode } from "../issue-tree";
import { CONTROL_LABELS } from "../page-words";
import type { DrawnRow } from "../tree-fold";

/** A host owns one set for this load. Stored node ids, never placement keys, identify folds. */
export type ReaderFolds = ReadonlySet<string>;
export function createReaderFolds(): ReaderFolds {
  return new Set();
}

export function foldNode(folds: ReaderFolds, nodeId: string): ReaderFolds {
  return folds.has(nodeId) ? folds : new Set([...folds, nodeId]);
}

export function unfoldNode(folds: ReaderFolds, nodeId: string): ReaderFolds {
  if (!folds.has(nodeId)) return folds;
  const next = new Set(folds);
  next.delete(nodeId);
  return next;
}

export function unfoldAll(folds: ReaderFolds): ReaderFolds {
  return folds.size === 0 ? folds : createReaderFolds();
}

export function readerFoldKey(folds: ReaderFolds, nodeId: string, key: string): ReaderFolds {
  if (key === "ArrowLeft") return foldNode(folds, nodeId);
  if (key === "ArrowRight") return unfoldNode(folds, nodeId);
  if (key === "o") return folds.has(nodeId) ? unfoldNode(folds, nodeId) : foldNode(folds, nodeId);
  return key === "z" ? unfoldAll(folds) : folds;
}

/** Reuses the outline's sentence parsing and Unicode-safe, word-boundary 100-character cut. */
export function foldPreview(text: string): string {
  return drawnLine(firstLineOf(text));
}

/** The caller supplies the held total, including unloaded children, not a loaded row count. */
export function heldChildrenSummary(count: number): string {
  return `${count.toLocaleString()} ${count === 1 ? CONTROL_LABELS.folded_row : CONTROL_LABELS.folded_rows}`;
}

export interface ReaderFoldBindingOptions {
  readonly folds: ReaderFolds;
  readonly nodeId: string | undefined;
  readonly hasChildren: boolean;
  readonly hasRowFocus: () => boolean;
  readonly onChange: (folds: ReaderFolds) => void;
}

/** Register once per outline with useKeymap, never once per placement or on window directly. */
export function readerFoldBindings(options: ReaderFoldBindingOptions): readonly KeyBinding[] {
  const { folds, nodeId, onChange } = options;
  const rowHasChildren = () => nodeId !== undefined && options.hasChildren && options.hasRowFocus();
  return [
    {
      id: "reader-fold",
      keys: ["ArrowLeft", "o"],
      label: CONTROL_LABELS.fold,
      effect: "moves nothing",
      when: () => rowHasChildren() && !folds.has(nodeId ?? ""),
      run: () => {
        if (nodeId !== undefined) onChange(foldNode(folds, nodeId));
      },
    },
    {
      id: "reader-unfold",
      keys: ["ArrowRight", "o"],
      label: CONTROL_LABELS.unfold,
      effect: "moves nothing",
      when: () => rowHasChildren() && folds.has(nodeId ?? ""),
      run: () => {
        if (nodeId !== undefined) onChange(unfoldNode(folds, nodeId));
      },
    },
    {
      id: "reader-unfold-all",
      keys: "z",
      label: CONTROL_LABELS.unfold,
      effect: "moves nothing",
      when: () => folds.size > 0 && options.hasRowFocus(),
      run: () => onChange(unfoldAll(folds)),
    },
  ];
}

export function useReaderFolds(options: Omit<ReaderFoldBindingOptions, "folds" | "onChange">) {
  const [folds, setFolds] = useState(createReaderFolds);
  useKeymap("issue", readerFoldBindings({ ...options, folds, onChange: setFolds }));
  return {
    folds,
    setFolds,
    toggle: (nodeId: string) => setFolds((held) => readerFoldKey(held, nodeId, "o")),
  };
}

/** The legacy tree adapter retains TreeRows' row shape, without frontier or depth auto-folds. */
export function readerTreeRows(
  root: TreeNode,
  folds: ReaderFolds = createReaderFolds(),
  above: readonly string[] = []
): DrawnRow[] {
  const rows: DrawnRow[] = [];
  const walk = (node: TreeNode, level: number, trail: readonly string[]): void => {
    const holds = node.children.length > 0;
    const folded = folds.has(node.id);
    rows.push({
      kind: "node",
      node,
      level,
      trail,
      ...(holds ? { expanded: !folded } : {}),
      ...(holds && folded ? { folded: node.held } : {}),
    });
    if (folded) return;
    const below = [...trail, node.id];
    for (const child of node.children) walk(child, level + 1, below);
  };
  walk(root, 1, above);
  return rows;
}
