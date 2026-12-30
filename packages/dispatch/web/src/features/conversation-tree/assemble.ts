import type { Actor, DisplayTree } from "../../api/types";
import { compareTimestamps, isTimestamp } from "../../lib/timestamps";
import {
  type ConversationNode,
  type NodeResolution,
  type NodeState,
  nodeAddress,
} from "./conversation-wire";

export type RowKind = "question" | "answer" | "post" | "constraint" | "requirement" | "check";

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
  readonly state: NodeState;
  readonly address: string | undefined;
}

export function isRemoved(state: NodeState): boolean {
  return state === "gone" || state === "rejected" || state === "withdrawn" || state === "deleted";
}

export interface MapEntry {
  readonly id: string;
  readonly kind: RowKind;
  readonly person: boolean;
  readonly words: string;
  readonly requirements: number;
  readonly waiting: boolean;
  readonly sub: boolean;
  /** How many entries stand above this one: a post the map does not list adds no step. */
  readonly depth: number;
}

export interface AssembledTree {
  readonly rows: ReadonlyMap<string, TreeRow>;
  readonly roots: readonly string[];
  readonly order: readonly string[];
  readonly byAddress: ReadonlyMap<string, string>;
}

export function rowIdOf(kind: string, id: string): string {
  return `${kind}/${id}`;
}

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

function draftOf(node: ConversationNode): Draft {
  return {
    answer: false,
    children: [],
    id: rowIdOf(node.kind, node.id),
    kind: rowKindOf(node.kind),
    node,
    parent: null,
  };
}

function finish(draft: Draft, depth: number): TreeRow {
  const { node } = draft;
  if (draft.answer) {
    const answer = node.answer;
    return {
      address: undefined,
      at: answer?.at ?? null,
      by: answer?.by,
      children: draft.children,
      chosen: answer?.selected ?? [],
      depth,
      id: draft.id,
      kind: "answer",
      node,
      parent: draft.parent,
      person: answer?.by.kind === "user",
      state: isRemoved(node.state) ? node.state : "live",
      text: answer?.text ?? "",
      tree: answer?.text_tree,
    };
  }
  const by = node.author[0];
  return {
    address: isProposalKind(draft.kind) ? nodeAddress(node) : undefined,
    at: node.made_at,
    by,
    children: draft.children,
    chosen: [],
    depth,
    id: draft.id,
    kind: draft.kind,
    node,
    parent: draft.parent,
    person: by?.kind === "user",
    state: node.state,
    text: node.text,
    tree: node.text_tree,
  };
}

function madeAfterAnswer(draft: Draft, answeredAt: string): boolean {
  const made = draft.node.made_at;
  if (made === null || !isTimestamp(made) || !isTimestamp(answeredAt)) return draft.kind !== "post";
  return compareTimestamps(made, answeredAt) >= 0;
}

export function assembleTree(nodes: readonly ConversationNode[]): AssembledTree {
  const drafts = new Map<string, Draft>();
  const roots: string[] = [];
  const childrenOf = (parent: string | null): string[] =>
    parent === null ? roots : (drafts.get(parent)?.children ?? roots);
  const read: Draft[] = [];
  const answers: Draft[] = [];
  for (const node of nodes) {
    const draft = draftOf(node);
    if (drafts.has(draft.id)) continue;
    drafts.set(draft.id, draft);
    read.push(draft);
    if (draft.kind === "question" && node.answer !== undefined) {
      const answer: Draft = {
        ...draftOf(node),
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
        : rowIdOf(node.parent.kind, node.parent.id);
    let parent = above !== null && drafts.has(above) && above !== draft.id ? above : null;
    const answer = parent === null ? undefined : drafts.get(parent)?.node.answer;
    const answeredAt = answer?.first_at;
    if (parent !== null && answeredAt !== undefined && madeAfterAnswer(draft, answeredAt)) {
      parent = answerRowId(parent);
    }
    draft.parent = parent;
    childrenOf(parent).push(draft.id);
  }
  for (const answer of answers) childrenOf(answer.parent).push(answer.id);
  for (const draft of read) {
    if (draft.kind !== "requirement" || draft.children.length < 2) continue;
    const isCheck = (id: string) => drafts.get(id)?.kind === "check";
    draft.children = [
      ...draft.children.filter(isCheck),
      ...draft.children.filter((id) => !isCheck(id)),
    ];
  }
  const rows = new Map<string, TreeRow>();
  const order: string[] = [];
  const byAddress = new Map<string, string>();
  const walk = (ids: readonly string[], depth: number): void => {
    for (const id of ids) {
      const draft = drafts.get(id);
      if (draft === undefined || rows.has(id)) continue;
      const row = finish(draft, depth);
      rows.set(id, row);
      order.push(id);
      if (row.address !== undefined) byAddress.set(row.address, id);
      walk(draft.children, depth + 1);
    }
  };
  walk(roots, 0);
  return { byAddress, order, roots, rows };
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

export function firstLine(text: string, limit = 80): string {
  const line =
    text
      .split("\n")
      .map((each) =>
        each
          .replace(/^\s*(?:[#>*+-]|\d+[.)])+\s*/, "")
          .replace(/[*_`]/g, "")
          .trim()
      )
      .find((each) => each !== "") ?? "";
  return line.length > limit ? `${line.slice(0, limit - 1).trimEnd()}…` : line;
}

const LINK_TO_ADDRESS = /\[([^\]\n]*)\]\(\s*<?(dispatch:\/\/[^)\s>]+)>?\s*\)/g;

const NODE_ADDRESS = /dispatch:\/\/(?:[A-Z][A-Z0-9]*-\d+\/)?([a-z_]+)\/([\w-]+)/g;

/** A text's first line as the tree reads it: a link to a row of this tree reads as that row's own
    first words, as the outline draws a stored address. */
export function firstLineIn(tree: AssembledTree, text: string, limit = 80): string {
  const wordsOf = (address: string, kind: string, id: string): string => {
    const found = tree.byAddress.get(`dispatch://${kind}/${id}`);
    const row = found === undefined ? undefined : tree.rows.get(found);
    const words =
      row === undefined
        ? ""
        : firstLine(row.text || row.chosen.join(", "), Number.POSITIVE_INFINITY);
    return words === "" ? address : words;
  };
  const read = text
    .replace(LINK_TO_ADDRESS, (_, label: string, address: string) =>
      label.trim() === "" ? address : label
    )
    .replace(NODE_ADDRESS, wordsOf);
  return firstLine(read, limit);
}

function subtree(tree: AssembledTree, id: string): readonly TreeRow[] {
  const found: TreeRow[] = [];
  const walk = (each: string): void => {
    const row = tree.rows.get(each);
    if (row === undefined) return;
    found.push(row);
    for (const child of row.children) walk(child);
  };
  walk(id);
  return found;
}

export function rowWaits(row: TreeRow, maySettle: boolean): boolean {
  return maySettle && isProposalKind(row.kind) && row.state === "proposed";
}

export function treeMap(
  tree: AssembledTree,
  maySettle: boolean,
  reader: string | undefined
): readonly MapEntry[] {
  const entries: MapEntry[] = [];
  const listed = new Set<string>();
  for (const root of tree.roots) {
    const top = tree.rows.get(root);
    if (top === undefined) continue;
    const all = subtree(tree, root);
    listed.add(root);
    entries.push({
      depth: 0,
      id: root,
      kind: top.kind,
      person: top.person,
      requirements: all.filter((row) => row.kind === "requirement" && !isRemoved(row.state)).length,
      sub: false,
      waiting: all.some((row) => waitsOnReader(row, maySettle, reader)),
      words: firstLineIn(tree, top.text || top.chosen.join(", ")),
    });
    for (const row of all) {
      if (row === top) continue;
      const requirements = row.children.filter((child) => {
        const each = tree.rows.get(child);
        return each?.kind === "requirement" && !isRemoved(each.state);
      }).length;
      const question = row.kind === "question" && !isRemoved(row.state);
      if (requirements === 0 && !question) continue;
      let depth = 0;
      for (let up = row.parent; up != null; up = tree.rows.get(up)?.parent ?? null) {
        if (listed.has(up)) depth += 1;
      }
      listed.add(row.id);
      entries.push({
        depth,
        id: row.id,
        kind: row.kind,
        person: row.person,
        requirements,
        sub: true,
        waiting: subtree(tree, row.id).some(
          (each) => (each !== row || question) && waitsOnReader(each, maySettle, reader)
        ),
        words: firstLineIn(tree, row.text || row.chosen.join(", "), 60),
      });
    }
  }
  return entries;
}

export function rootOf(tree: AssembledTree, id: string): string | undefined {
  let row = tree.rows.get(id);
  while (row?.parent !== null && row !== undefined) row = tree.rows.get(row.parent);
  return row?.id;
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

export function waitsOnReader(
  row: TreeRow,
  maySettle: boolean,
  reader: string | undefined
): boolean {
  if (row.kind === "question") return isOpenQuestion(row) && !askedBy(row, reader);
  return rowWaits(row, maySettle);
}

export function wroteBy(row: TreeRow, reader: string | undefined): boolean {
  return reader !== undefined && row.by?.kind === "user" && row.by.id === reader;
}

/** Whether a row made at this time is as new as the other or newer; a row with no time is older
 *  than each row that has one. */
function asNewAs(at: string | null, other: string | null): boolean {
  if (other === null) return true;
  return at !== null && compareTimestamps(at, other) >= 0;
}

export function hereOf(
  tree: AssembledTree,
  reader: string | undefined,
  maySettle: boolean
): string | undefined {
  let last = -1;
  let lastAt: string | null = null;
  let newest: string | undefined;
  let newestAt: string | null = null;
  const waiting: { readonly id: string; readonly index: number; readonly at: string | null }[] = [];
  tree.order.forEach((id, index) => {
    const row = tree.rows.get(id);
    if (row === undefined) return;
    const at = row.at !== null && isTimestamp(row.at) ? row.at : null;
    if (wroteBy(row, reader) && asNewAs(at, lastAt)) {
      last = index;
      lastAt = at;
    }
    if (asNewAs(at, newestAt)) {
      newest = id;
      newestAt = at;
    }
    if (waitsOnReader(row, maySettle, reader)) waiting.push({ at, id, index });
  });
  const lastId = tree.order[last];
  if (lastId !== undefined) {
    const branch = rootOf(tree, lastId);
    const near = waiting
      .filter((each) => rootOf(tree, each.id) === branch)
      .sort((a, b) => Math.abs(a.index - last) - Math.abs(b.index - last) || b.index - a.index)[0];
    if (near !== undefined) return near.id;
  }
  const latest = waiting.reduce<(typeof waiting)[number] | undefined>(
    (best, each) => (best === undefined || asNewAs(each.at, best.at) ? each : best),
    undefined
  );
  return latest?.id ?? newest;
}
