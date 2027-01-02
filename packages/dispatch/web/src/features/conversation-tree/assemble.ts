import type { Actor, Ask, DisplayTree } from "@legion/contracts";
import { referenceSpans } from "@legion/contracts/reference-spans";
import { withoutDirectiveLines } from "../../lib/directive-lines";
import { compareTimestamps, isTimestamp } from "../../lib/timestamps";
import { storedReading } from "../decision-card/stored-reading";
import { firstSentenceOf } from "../issue-page/first-line";
import { chipWords } from "../issue-page/node-row-chip";
import { parseDispatchReference } from "../refs/routes";
import { firstWordedBlock, linkedWordsOf } from "../refs/tree-fragment";
import {
  type Analysis,
  type AnalysisKind,
  analysisAddress,
  analysisOf,
} from "./analyses/analysis-nodes";
import {
  type ConversationNode,
  type NodeAnswer,
  type NodeResolution,
  type NodeState,
  nodeAddress,
} from "./conversation-wire";
import { readNode } from "./read-node";
import { rowIdOf } from "./row-id";
import { documentReference } from "./tree-reference";

export type RowKind =
  | "question"
  | "answer"
  | "post"
  | "constraint"
  | "requirement"
  | "check"
  | "node"
  | AnalysisKind;

export interface RowSign {
  readonly glyph: string;
  readonly name: string;
}

export interface TreeLook {
  readonly prefix: string;
  kindOf(node: ConversationNode): RowKind;
  signOf(node: ConversationNode): RowSign | undefined;
}

export interface TreeRow {
  readonly id: string;
  readonly kind: RowKind;
  readonly node: ConversationNode;
  readonly parent: string | null;
  readonly depth: number;
  readonly children: readonly string[];
  readonly text: string;
  readonly tree: DisplayTree | undefined;
  readonly by: Actor | undefined;
  readonly at: string | null;
  readonly person: boolean;
  readonly chosen: readonly string[];
  readonly chosenTrees: readonly DisplayTree[] | undefined;
  readonly state: NodeState;
  readonly address: string | undefined;
  readonly sign?: RowSign | undefined;
  readonly analysis?: Analysis;
}

export function isRemoved(state: NodeState): boolean {
  return state === "gone" || state === "rejected" || state === "withdrawn" || state === "deleted";
}

export interface MapEntry {
  readonly id: string;
  readonly kind: RowKind;
  readonly person: boolean;
  readonly words: string;
  readonly state: NodeState;
  readonly requirements: number;
  readonly waiting: boolean;
  readonly sub: boolean;
  readonly depth: number;
}

export interface AssembledTree {
  readonly prefix: string;
  readonly rows: ReadonlyMap<string, TreeRow>;
  readonly roots: readonly string[];
  readonly order: readonly string[];
  readonly byAddress: ReadonlyMap<string, string>;
}

export const NONE_ASKED_BACK: ReadonlySet<string> = new Set();

export function answerRowId(askRow: string): string {
  return `${askRow}/answer`;
}

export function rowKindOf(kind: string): RowKind {
  switch (kind) {
    case "ask":
      return "question";
    case "constraint":
    case "requirement":
    case "check":
    case "lens":
    case "finding":
    case "risk":
    case "reading":
    case "result":
      return kind;
    default:
      return "post";
  }
}

export function isProposalKind(kind: RowKind): boolean {
  return kind === "requirement" || kind === "check";
}

interface Draft {
  id: string;
  kind: RowKind;
  node: ConversationNode;
  parent: string | null;
  children: string[];
  answer: boolean;
}

const CONVERSATION_LOOK: TreeLook = {
  kindOf: (node) => rowKindOf(node.kind),
  prefix: "",
  signOf: () => undefined,
};

const AFTER_CHILDREN: Readonly<Record<string, true>> = {
  finding: true,
  lens: true,
  risk: true,
} satisfies Partial<Record<AnalysisKind, true>>;

function draftOf(node: ConversationNode, look: TreeLook): Draft {
  return {
    answer: false,
    children: [],
    id: `${look.prefix}${rowIdOf(node.kind, node.id)}`,
    kind: analysisOf(node)?.kind ?? look.kindOf(node),
    node,
    parent: null,
  };
}

function finish(draft: Draft, depth: number, look: TreeLook): TreeRow {
  const { node } = draft;
  if (draft.answer) {
    const answer = node.answer;
    return {
      address: undefined,
      at: answer?.at ?? null,
      by: answer?.by,
      children: draft.children,
      chosen: answer?.selected ?? [],
      chosenTrees: answer?.selected_trees,
      depth,
      id: draft.id,
      kind: "answer",
      node,
      parent: draft.parent,
      person: answer?.by?.kind === "user",
      state: isRemoved(node.state) ? node.state : "live",
      text: answer?.text ?? "",
      tree: answer?.text_tree,
    };
  }
  const by = node.author[0];
  const analysis = analysisOf(node);
  return {
    ...(analysis === undefined ? {} : { analysis }),
    address: rowAddress(draft.kind, node, analysis),
    at: node.made_at,
    by,
    children: draft.children,
    chosen: [],
    chosenTrees: undefined,
    depth,
    id: draft.id,
    kind: draft.kind,
    node,
    parent: draft.parent,
    person: by?.kind === "user",
    sign: look.signOf(node),
    state: node.state,
    text: node.text,
    tree: node.text_tree,
  };
}

export function storedNodeAddress(node: ConversationNode): string {
  return (node.kind === "block" ? documentReference(node.id) : undefined) ?? nodeAddress(node);
}

function rowAddress(
  kind: RowKind,
  node: ConversationNode,
  analysis: Analysis | undefined
): string | undefined {
  if (analysis !== undefined) return analysisAddress(analysis);
  return isProposalKind(kind) ? storedNodeAddress(node) : undefined;
}

function madeAfterAnswer(draft: Draft, answeredAt: string): boolean {
  const made = draft.node.made_at;
  if (made === null || !isTimestamp(made) || !isTimestamp(answeredAt)) return draft.kind !== "post";
  return compareTimestamps(made, answeredAt) >= 0;
}

function standsUnderAnswer(draft: Draft, answer: NodeAnswer): boolean {
  if (draft.node.kind === "reading") return true;
  if (AFTER_CHILDREN[draft.node.kind] === true) return false;
  const first = answer.first_at;
  const answeredAt = first !== undefined && isTimestamp(first) ? first : answer.at;
  return answeredAt !== undefined && madeAfterAnswer(draft, answeredAt);
}

function placeUnder(parent: Draft, child: Draft | undefined): number {
  if (child?.node.kind === "reading") return 0;
  if (child !== undefined && AFTER_CHILDREN[child.node.kind] === true) return 2;
  return parent.kind === "requirement" && child?.kind === "check" ? 0 : 1;
}

export function assembleTree(
  nodes: readonly ConversationNode[],
  look: TreeLook = CONVERSATION_LOOK
): AssembledTree {
  const drafts = new Map<string, Draft>();
  const roots: string[] = [];
  const childrenOf = (parent: string | null): string[] =>
    parent === null ? roots : (drafts.get(parent)?.children ?? roots);
  const read: Draft[] = [];
  const answers: Draft[] = [];
  for (const given of nodes) {
    const node = readNode(given);
    const draft = draftOf(node, look);
    if (drafts.has(draft.id)) continue;
    drafts.set(draft.id, draft);
    read.push(draft);
    if (draft.kind === "question" && node.answer !== undefined) {
      const answer: Draft = {
        ...draftOf(node, look),
        answer: true,
        children: [],
        id: answerRowId(draft.id),
        parent: draft.id,
      };
      drafts.set(answer.id, answer);
      answers.push(answer);
    }
  }
  for (const draft of read) {
    const { node } = draft;
    const above =
      node.parent === null || node.parent.kind === "issue"
        ? null
        : `${look.prefix}${rowIdOf(node.parent.kind, node.parent.id)}`;
    let parent = above !== null && drafts.has(above) && above !== draft.id ? above : null;
    const answer = parent === null ? undefined : drafts.get(parent)?.node.answer;
    if (parent !== null && answer !== undefined && standsUnderAnswer(draft, answer)) {
      parent = answerRowId(parent);
    }
    draft.parent = parent;
    childrenOf(parent).push(draft.id);
  }
  for (const answer of answers) childrenOf(answer.parent).push(answer.id);
  for (const draft of drafts.values()) {
    if (draft.children.length < 2) continue;
    const place = (id: string) => placeUnder(draft, drafts.get(id));
    draft.children = [...draft.children].sort((one, other) => place(one) - place(other));
  }
  const rows = new Map<string, TreeRow>();
  const order: string[] = [];
  const byAddress = new Map<string, string>();
  const walk = (ids: readonly string[], depth: number): void => {
    for (const id of ids) {
      const draft = drafts.get(id);
      if (draft === undefined || rows.has(id)) continue;
      const row = finish(draft, depth, look);
      rows.set(id, row);
      order.push(id);
      if (row.address !== undefined) byAddress.set(row.address, id);
      walk(draft.children, depth + 1);
    }
  };
  walk(roots, 0);
  return { byAddress, order, prefix: look.prefix, roots, rows };
}

export function visibleRows(tree: AssembledTree, folded: ReadonlySet<string>): readonly string[] {
  const shown: string[] = [];
  const walk = (ids: readonly string[]): void => {
    for (const id of ids) {
      const row = tree.rows.get(id);
      if (row === undefined) continue;
      shown.push(id);
      if (!folded.has(id)) walk(row.children);
    }
  };
  walk(tree.roots);
  return shown;
}

export function checksServingOnly(tree: AssembledTree, requirement: string): readonly string[] {
  const address = tree.rows.get(requirement)?.address;
  if (address === undefined) return [];
  const live = (each: string): boolean => {
    const id = tree.byAddress.get(each);
    const row = id === undefined ? undefined : tree.rows.get(id);
    return row !== undefined && !isRemoved(row.state);
  };
  const only: string[] = [];
  for (const id of tree.order) {
    const row = tree.rows.get(id);
    if (row?.kind !== "check" || isRemoved(row.state)) continue;
    const serves = row.node.serves ?? [];
    if (!serves.includes(address)) continue;
    if (serves.every((each) => each === address || !live(each))) only.push(id);
  }
  return only;
}

type WordedRow = Pick<TreeRow, "chosen" | "chosenTrees" | "text" | "tree">;

function firstWordsOf(tree: DisplayTree): string {
  const block = firstWordedBlock(tree);
  return block === undefined ? "" : linkedWordsOf(block);
}

export function chosenWords({ chosen, chosenTrees }: WordedRow): string {
  return chosen
    .map(
      (label, index) => firstWordsOf(chosenTrees?.[index] ?? storedReading(label)).trim() || label
    )
    .join(", ");
}

function firstLineOfRow(row: WordedRow): string {
  const words = firstWordsOf(row.tree ?? storedReading(withoutDirectiveLines(row.text), row));
  return firstSentenceOf(words.trim() === "" ? chosenWords(row) : words);
}

function citedWords(tree: AssembledTree, address: string): string {
  const cited = tree.rows.get(tree.byAddress.get(address) ?? "");
  if (cited !== undefined) return firstLineOfRow(cited);
  const route = parseDispatchReference(address);
  return route?.kind === "issue" ? route.key : "";
}

export function firstLineIn(tree: AssembledTree, row: WordedRow, limit = 80): string {
  const line = firstLineOfRow(row);
  const citedLines = new Map<string, string>();
  let named = "";
  let at = 0;
  for (const { start, value } of referenceSpans(line, "dispatch://")) {
    if (named.length > limit) break;
    let words = citedLines.get(value);
    if (words === undefined) {
      words = citedWords(tree, value);
      citedLines.set(value, words);
    }
    if (words === "") continue;
    named += `${line.slice(at, start)}${words}`;
    at = start + value.length;
  }
  named += line.slice(at);
  return chipWords(named, limit);
}

export function rowWaits(row: TreeRow, maySettle: boolean): boolean {
  return maySettle && isProposalKind(row.kind) && row.state === "proposed";
}

function liveRequirement(row: TreeRow): boolean {
  return row.kind === "requirement" && !isRemoved(row.state);
}

export function treeMap(
  tree: AssembledTree,
  maySettle: boolean,
  reader: string | undefined,
  askedBack: ReadonlySet<string> = NONE_ASKED_BACK
): readonly MapEntry[] {
  const entries: MapEntry[] = [];
  const walk = (row: TreeRow, depth: number): { requirements: number; waits: boolean } => {
    const children = row.children.flatMap((id) => tree.rows.get(id) ?? []);
    const direct = children.filter(liveRequirement).length;
    const question = row.kind === "question" && !isRemoved(row.state);
    const listed = depth === 0 || direct > 0 || question;
    const slot = entries.length;
    if (listed) entries.length += 1;
    let requirements = liveRequirement(row) ? 1 : 0;
    let waitsBelow = false;
    for (const child of children) {
      const below = walk(child, listed ? depth + 1 : depth);
      requirements += below.requirements;
      waitsBelow ||= below.waits;
    }
    const waits = waitsOnReader(row, maySettle, reader, askedBack);
    if (listed) {
      entries[slot] = {
        depth,
        id: row.id,
        kind: row.kind,
        person: row.person,
        requirements: depth === 0 ? requirements : direct,
        state: row.state,
        sub: depth > 0,
        waiting: waitsBelow || ((depth === 0 || question) && waits),
        words: firstLineIn(tree, row, depth === 0 ? 80 : 60),
      };
    }
    return { requirements, waits: waits || waitsBelow };
  };
  for (const id of tree.roots) {
    const root = tree.rows.get(id);
    if (root !== undefined) walk(root, 0);
  }
  return entries;
}

export function closedOf(row: TreeRow): NodeResolution | undefined {
  return row.kind === "question" && row.node.answer === undefined ? row.node.resolution : undefined;
}

export function isOpenQuestion(row: TreeRow): boolean {
  return (
    row.kind === "question" &&
    row.node.answer === undefined &&
    closedOf(row) === undefined &&
    !isRemoved(row.state)
  );
}

export function askedBy(row: TreeRow, reader: string | undefined): boolean {
  return row.kind === "question" && wroteBy(row, reader);
}

export function isAskedBack(ask: Pick<Ask, "state" | "waiting_on">): boolean {
  return ask.state === "open" && ask.waiting_on !== undefined && ask.waiting_on !== "human";
}

export function waitsOnOthers(
  ask: Pick<Ask, "state" | "waiting_on" | "waiting_on_person">,
  reader: string
): boolean {
  const person = ask.waiting_on_person ?? reader;
  return isAskedBack(ask) || (ask.state === "open" && person !== reader);
}

export function waitsOnReader(
  row: TreeRow,
  maySettle: boolean,
  reader: string | undefined,
  askedBack: ReadonlySet<string> = NONE_ASKED_BACK
): boolean {
  if (row.kind === "question") {
    return isOpenQuestion(row) && !askedBy(row, reader) && !askedBack.has(row.node.id);
  }
  return rowWaits(row, maySettle);
}

export function wroteBy(row: TreeRow, reader: string | undefined): boolean {
  return reader !== undefined && row.by?.kind === "user" && row.by.id === reader;
}

function asNewAs(at: string | null, other: string | null): boolean {
  if (other === null) return true;
  return at !== null && compareTimestamps(at, other) >= 0;
}

function firstWaitingQuestion(
  tree: AssembledTree,
  reader: string | undefined,
  onOthers: ReadonlySet<string>
): string | undefined {
  return tree.order.find((id) => {
    const row = tree.rows.get(id);
    return row?.kind === "question" && waitsOnReader(row, false, reader, onOthers);
  });
}

export function hereOf(
  tree: AssembledTree,
  reader: string | undefined,
  onOthers: ReadonlySet<string> = NONE_ASKED_BACK
): string | undefined {
  const waiting = firstWaitingQuestion(tree, reader, onOthers);
  if (waiting !== undefined) return waiting;
  let newest: string | undefined;
  let newestAt: string | null = null;
  for (const id of tree.order) {
    const at = tree.rows.get(id)?.at ?? null;
    const time = at !== null && isTimestamp(at) ? at : null;
    if (asNewAs(time, newestAt)) {
      newest = id;
      newestAt = time;
    }
  }
  return newest;
}

export function landingOf(
  tree: AssembledTree,
  reader: string | undefined,
  onOthers: ReadonlySet<string> = NONE_ASKED_BACK
): string | undefined {
  return firstWaitingQuestion(tree, reader, onOthers) ?? tree.order[0];
}
