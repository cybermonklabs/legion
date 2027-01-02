import type { Actor, DisplayTree, IssueChild } from "@legion/contracts";
import type { ReferenceNameReading } from "../refs/reference-names";
import type { TextSource } from "../refs/text-references";
import { firstWordedBlock, wordsOf } from "../refs/tree-fragment";
import type { GapKind, NodeState, NodeType } from "./page-words";
import { titleReading } from "./statement-rules";

export interface NodeChip {
  readonly ambiguous?: true;
  readonly answered: boolean;
  readonly deletedAt?: string;
  readonly deletedBy?: Actor;
  readonly editedAt?: string;
  readonly gone: boolean;
  readonly label?: string;
  readonly localNeedId?: string;
  readonly reading?: ReferenceNameReading;
  readonly ref: string;
  readonly stale?: boolean;
  readonly status?: string;
}

export interface NodeCounts {
  readonly checks: number;
  readonly planTasks: number;
}

export interface NodeAnswer {
  readonly at: string;
  readonly by: Actor;
  readonly selected: readonly string[];
  readonly selectedTrees?: readonly DisplayTree[];
  readonly text: string;
  readonly textTree?: DisplayTree;
}

export type FactDrawing = "command" | "picture" | "text" | "word";

export interface NodeFact {
  readonly draw: FactDrawing;
  readonly name: string;
  readonly value: string;
}

export interface NodeOption {
  readonly description?: string;
  readonly descriptionTree?: DisplayTree;
  readonly label: string;
  readonly labelTree?: DisplayTree;
}

export interface ParentLine {
  readonly deletedAt?: string;
  readonly deletedBy?: Actor;
  readonly editedAt?: string;
  readonly id: string;
  readonly reference?: string;
  readonly source?: TextSource;
  readonly text: string;
  readonly tree?: DisplayTree;
  readonly type: NodeType;
}

export interface TreeNode {
  readonly alsoUnder: readonly NodeChip[];
  readonly answer?: NodeAnswer;
  readonly at?: string;
  readonly author?: Actor;
  readonly children: readonly TreeNode[];
  readonly chips: readonly NodeChip[];
  readonly counts?: NodeCounts;
  readonly decisionBlock?: true;
  readonly deletedAt?: string;
  readonly deletedBy?: Actor;
  readonly editedAt?: string;
  readonly facts: readonly NodeFact[];
  readonly gaps: readonly GapKind[];
  readonly held: number;
  readonly id: string;
  readonly child?: IssueChild;
  readonly keptBy?: Actor;
  readonly options?: readonly NodeOption[];
  readonly multiple?: true;
  readonly question: boolean;
  readonly reference?: string;
  readonly parentLine?: ParentLine;
  readonly replaced: boolean;
  readonly source?: TextSource;
  readonly state?: NodeState;
  readonly statement?: true;
  readonly text: string;
  readonly tree?: DisplayTree;
  readonly transcluded: boolean;
  readonly type: NodeType;
  readonly unsure?: true;
  readonly waiting: boolean;
}

export function isStatement(node: Pick<TreeNode, "statement">): boolean {
  return node.statement === true;
}

export function nodeWords(node: TreeNode): string {
  if (node.type === "issue") {
    const title = node.text;
    return `${node.id} ${title}`;
  }
  return node.tree === undefined ? node.text : wordsOf(node.tree);
}

export type LineReading =
  | { readonly key?: string; readonly tree: DisplayTree }
  | { readonly markdown: string }
  | { readonly none: true };

export function lineReading(node: {
  readonly id: string;
  readonly text: string;
  readonly tree?: DisplayTree | undefined;
  readonly type: NodeType;
}): LineReading {
  if (node.type === "issue") return { key: node.id, tree: titleReading(node.text) };
  if (node.type === "child_issue") return { tree: titleReading(node.text) };
  if (node.tree === undefined) return { markdown: node.text };
  const block = firstWordedBlock(node.tree);
  return block === undefined ? { none: true } : { tree: block };
}
