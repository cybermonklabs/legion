import type {
  Actor,
  ArtifactBlock,
  Ask,
  AskWithTrees,
  Comment,
  CommentWithTrees,
  DisplayTree,
  IssueCheckResults,
  IssueChild,
  IssueCoverage,
  IssueDecisions,
  IssueDetails,
  MessageRead,
  ReferenceTarget,
} from "@legion/contracts";
import { storedReading } from "../decision-card/stored-reading";
import type { ReferenceNameReading } from "../refs/reference-names";
import type { TextSource } from "../refs/text-references";
import { firstWordedBlock, wordsOf } from "../refs/tree-fragment";
import { isThreadsOnly } from "./agents-only";
import type { GapKind, NodeState, NodeType } from "./page-words";
import { titleReading } from "./statement-rules";
import { treeContext } from "./target-naming";
import { type Draft, treeDrafts } from "./tree-drafts";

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
  /** An outside address the value links to, drawn only where it is http or https. */
  readonly href?: string;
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

export function parentLineOf(node: TreeNode): ParentLine {
  return {
    ...(node.deletedAt === undefined ? {} : { deletedAt: node.deletedAt }),
    ...(node.deletedBy === undefined ? {} : { deletedBy: node.deletedBy }),
    ...(node.editedAt === undefined ? {} : { editedAt: node.editedAt }),
    id: node.id,
    ...(node.reference === undefined ? {} : { reference: node.reference }),
    ...(node.source === undefined ? {} : { source: node.source }),
    text: node.text,
    ...(node.tree === undefined ? {} : { tree: node.tree }),
    type: node.type,
  };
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

export function isCheck(node: Pick<TreeNode, "state" | "type">): boolean {
  return node.type === "check" && node.state !== undefined;
}

export interface DocumentBlocks {
  readonly artifactId: string;
  readonly blocks: readonly ArtifactBlock[];
}

export type TreeAsk = Omit<Ask, "answer" | "options" | "resolution"> &
  Pick<AskWithTrees, "answer" | "options" | "question_tree" | "resolution">;

export interface IssueTreeReads {
  readonly asks?: readonly TreeAsk[];
  readonly coverage?: IssueCoverage;
  readonly decisions?: IssueDecisions;
  readonly comments?: readonly (Comment &
    Pick<CommentWithTrees, "body_tree" | "question_document">)[];
  readonly documents?: readonly DocumentBlocks[];
  readonly issue: IssueDetails;
  readonly messages?: readonly MessageRead[];
  readonly results?: IssueCheckResults;
  readonly targets?: readonly ReferenceTarget[];
  readonly viewer?: string;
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

export function lineWordsRaw(node: {
  readonly text: string;
  readonly tree?: DisplayTree;
  readonly type?: NodeType;
}): string {
  if (node.type === "issue" || node.type === "child_issue") {
    return firstBlockWordsRaw(titleReading(node.text)).replace(/\s+/gu, " ").trim();
  }
  if (node.tree !== undefined) return firstBlockWordsRaw(node.tree);
  return firstBlockWordsRaw(storedReading(node.text, node)).replace(/\s+/gu, " ").trim();
}

export function firstBlockWordsRaw(reading: DisplayTree): string {
  const block = firstWordedBlock(reading);
  return block === undefined ? "" : wordsOf(block);
}

export function buildIssueTree(reads: IssueTreeReads): TreeNode {
  const context = treeContext(reads);
  const messages = reads.messages?.filter((thread) => !isThreadsOnly(thread));
  const outline = messages === undefined ? reads : { ...reads, messages };
  return assemble(reads.issue, [...treeDrafts(outline, context).values()], context.chipOf);
}

export function heldBy(children: readonly TreeNode[]): number {
  return children.reduce((held, child) => held + child.held + 1, 0);
}

function drawOrder(one: Draft, other: Draft): number {
  return one.order - other.order || one.id.localeCompare(other.id);
}

function assemble(
  issue: IssueDetails,
  drafts: readonly Draft[],
  chipOf: (reference: string) => NodeChip
): TreeNode {
  const key = issue.key;
  const byParent = new Map<string, Draft[]>();
  const references = new Map<string, string>();
  const known = new Set(drafts.map((draft) => draft.id));
  const placements = new Map<string, readonly string[]>();
  for (const draft of drafts) {
    references.set(draft.id, draft.reference ?? draft.id);
    const named = [...new Set(draft.parents)].filter((parent) => known.has(parent));
    placements.set(draft.id, named.length === 0 ? [key] : named);
  }
  bringHome(key, drafts, placements);
  for (const draft of drafts) {
    for (const parent of placements.get(draft.id) ?? []) {
      const siblings = byParent.get(parent);
      if (siblings === undefined) byParent.set(parent, [draft]);
      else siblings.push(draft);
    }
  }
  const childrenOf = (id: string, above: readonly string[]): readonly TreeNode[] =>
    (byParent.get(id) ?? [])
      .filter((child) => child.id !== id && !above.includes(child.id))
      .sort(drawOrder)
      .map((child) => build(child, id, [...above, id]));
  const build = (draft: Draft, parent: string, above: readonly string[]): TreeNode => {
    const children = childrenOf(draft.id, above);
    const parents = placements.get(draft.id) ?? [];
    const others = parents.filter((one) => one !== parent);
    return {
      alsoUnder: others.map((one) => chipOf(references.get(one) ?? one)),
      ...(draft.answer === undefined ? {} : { answer: draft.answer }),
      ...(draft.at === undefined ? {} : { at: draft.at }),
      ...(draft.author === undefined ? {} : { author: draft.author }),
      children,
      chips: draft.chips,
      ...(draft.counts === undefined ? {} : { counts: draft.counts }),
      ...(draft.decisionBlock === undefined ? {} : { decisionBlock: draft.decisionBlock }),
      ...(draft.deletedAt === undefined ? {} : { deletedAt: draft.deletedAt }),
      ...(draft.deletedBy === undefined ? {} : { deletedBy: draft.deletedBy }),
      ...(draft.editedAt === undefined ? {} : { editedAt: draft.editedAt }),
      facts: draft.facts,
      gaps: draft.gaps,
      held: heldBy(children),
      id: draft.id,
      ...(draft.child === undefined ? {} : { child: draft.child }),
      ...(draft.keptBy === undefined ? {} : { keptBy: draft.keptBy }),
      ...(draft.multiple === undefined ? {} : { multiple: draft.multiple }),
      ...(draft.options === undefined ? {} : { options: draft.options }),
      question: draft.question,
      ...(draft.reference === undefined ? {} : { reference: draft.reference }),
      replaced: draft.replaced,
      ...(draft.source === undefined ? {} : { source: draft.source }),
      ...(draft.state === undefined ? {} : { state: draft.state }),
      ...(draft.statement === undefined ? {} : { statement: draft.statement }),
      text: draft.text,
      transcluded: parents.indexOf(parent) > 0,
      ...(draft.tree === undefined ? {} : { tree: draft.tree }),
      type: draft.type,
      ...(draft.unsure === undefined ? {} : { unsure: draft.unsure }),
      waiting: draft.waiting,
    };
  };
  const children = childrenOf(key, [key]);
  return {
    alsoUnder: [],
    at: issue.created_at,
    ...(issue.created_by === null ? {} : { author: issue.created_by }),
    children,
    chips: [],
    facts: [],
    gaps: [],
    held: heldBy(children),
    id: key,
    question: false,
    replaced: false,
    text: issue.title,
    transcluded: false,
    type: "issue",
    waiting: false,
  };
}

function bringHome(
  key: string,
  drafts: readonly Draft[],
  placements: Map<string, readonly string[]>
): void {
  const below = new Map<string, string[]>();
  for (const draft of drafts) {
    for (const parent of placements.get(draft.id) ?? []) {
      const siblings = below.get(parent);
      if (siblings === undefined) below.set(parent, [draft.id]);
      else siblings.push(draft.id);
    }
  }
  const reached = new Set<string>([key]);
  const walk = (from: string): void => {
    const queue = [from];
    for (;;) {
      const id = queue.pop();
      if (id === undefined) return;
      for (const child of below.get(id) ?? []) {
        if (reached.has(child)) continue;
        reached.add(child);
        queue.push(child);
      }
    }
  };
  walk(key);
  const ordered = [...drafts].sort(drawOrder);
  const inRing = (id: string): boolean => {
    const seen = new Set<string>();
    const queue = [...(placements.get(id) ?? [])];
    for (;;) {
      const above = queue.pop();
      if (above === undefined) return false;
      if (above === id) return true;
      if (seen.has(above)) continue;
      seen.add(above);
      queue.push(...(placements.get(above) ?? []));
    }
  };
  for (;;) {
    const member = ordered.find((draft) => !reached.has(draft.id) && inRing(draft.id));
    if (member === undefined) break;
    placements.set(member.id, [key]);
    reached.add(member.id);
    walk(member.id);
  }
}
