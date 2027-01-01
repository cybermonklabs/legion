import type { WriteRequest } from "../../api/client";
import type { TreeRow } from "./assemble";
import type { NodeOperation, NodeOperationsAnswer } from "./conversation-wire";
import type { FrozenEdit, LineKind, LineWords, StoredNode } from "./tree-lines";

export type ActKind = "accept" | "move" | "reject" | "reopen" | "undo";

export interface NodePlace {
  readonly under: string;
  readonly after?: string;
}

export interface UndoStep {
  readonly kind: Exclude<ActKind, "undo"> | "create" | "text";
  readonly rows: readonly string[];
  readonly addresses: readonly string[];
  readonly text?: string;
  readonly wrote?: string;
  readonly opening?: Opening;
  readonly created?: StoredNode & { readonly line: string };
  readonly place?: NodePlace;
  readonly request?: WriteRequest;
  readonly remakes?: LineKind;
  readonly shown?: readonly (LineWords | undefined)[];
  readonly back?: () => boolean;
}

export interface Press {
  readonly act: ActKind;
  readonly ops: readonly NodeOperation[];
  readonly request?: WriteRequest;
  readonly rows: readonly string[];
  readonly step?: UndoStep;
  readonly undone?: UndoStep;
  readonly landed?: string;
}

export type PressAnswer = { readonly nodes: NodeOperationsAnswer } | { readonly made: unknown };

export interface Opening {
  readonly from: string;
}

export function openingBefore({ over }: FrozenEdit): Opening {
  return { from: over[0]?.text ?? "" };
}

export interface NodeActs {
  readonly notes: ReadonlyMap<string, string>;
  readonly pending: ReadonlySet<string>;
  readonly undoSteps: readonly UndoStep[];
  accept(row: TreeRow): void;
  drop(row: TreeRow, gone: WriteRequest | undefined, again: WriteRequest | undefined): void;
  edited(stored: StoredNode, edit: FrozenEdit, of: readonly Opening[], answer: unknown): void;
  move(row: TreeRow, address: string, to: NodePlace, back: NodePlace): void;
  reject(row: TreeRow): void;
  reopen(row: TreeRow): void;
  say(row: string, words: string | undefined): void;
  remember(step: UndoStep): void;
  undo(): void;
}
