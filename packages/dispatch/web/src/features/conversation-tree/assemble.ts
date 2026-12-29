import type { Actor, DisplayTree } from "../../api/types";
import { type ConversationNode, type NodeState, nodeAddress } from "./conversation-wire";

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
  readonly kept: boolean;
}

export interface KeptRow {
  readonly node: ConversationNode;
  readonly parent: string | null;
  readonly index: number;
  readonly depth: number;
  readonly children: readonly string[];
}

export interface MapEntry {
  readonly id: string;
  readonly kind: RowKind;
  readonly person: boolean;
  readonly words: string;
  readonly requirements: number;
  readonly waiting: boolean;
  readonly sub: boolean;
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
  kept: boolean;
  answer: boolean;
}

function draftOf(node: ConversationNode, kept: boolean): Draft {
  return {
    answer: false,
    children: [],
    id: rowIdOf(node.kind, node.id),
    kind: rowKindOf(node.kind),
    kept,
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
      kept: draft.kept,
      kind: "answer",
      node,
      parent: draft.parent,
      person: answer?.by.kind === "user",
      state: "live",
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
    kept: draft.kept,
    kind: draft.kind,
    node,
    parent: draft.parent,
    person: by?.kind === "user",
    state: node.state,
    text: node.text,
    tree: node.text_tree,
  };
}

export interface HeldPlace {
  readonly after: string | null;
}

export function assembleTree(
  nodes: readonly ConversationNode[],
  kept: ReadonlyMap<string, KeptRow> = new Map(),
  placed: ReadonlyMap<string, string | null> = new Map(),
  held: ReadonlyMap<string, HeldPlace> = new Map()
): AssembledTree {
  const drafts = new Map<string, Draft>();
  const roots: string[] = [];
  const childrenOf = (parent: string | null): string[] =>
    parent === null ? roots : (drafts.get(parent)?.children ?? roots);
  const read: Draft[] = [];
  for (const node of nodes) {
    const draft = draftOf(node, false);
    if (drafts.has(draft.id)) continue;
    drafts.set(draft.id, draft);
    read.push(draft);
    if (draft.kind === "question" && node.answer !== undefined) {
      const answer: Draft = {
        ...draftOf(node, false),
        answer: true,
        children: [],
        id: answerRowId(draft.id),
        parent: draft.id,
      };
      drafts.set(answer.id, answer);
      draft.children.push(answer.id);
    }
  }
  const underKept: { readonly draft: Draft; readonly parent: string }[] = [];
  for (const draft of read) {
    const { node } = draft;
    const readParent =
      node.parent === null || node.parent.kind === "issue"
        ? null
        : rowIdOf(node.parent.kind, node.parent.id);
    const parentId =
      readParent === null && placed.has(draft.id) ? (placed.get(draft.id) ?? null) : readParent;
    if (parentId !== null && !drafts.has(parentId) && kept.has(parentId)) {
      underKept.push({ draft, parent: parentId });
      continue;
    }
    let parent =
      parentId !== null && drafts.has(parentId) && parentId !== draft.id ? parentId : null;
    if (parent !== null && draft.kind !== "post") {
      const answer = answerRowId(parent);
      if (drafts.has(answer)) parent = answer;
    }
    draft.parent = parent;
    childrenOf(parent).push(draft.id);
  }
  const drawnKept = [...kept.entries()]
    .filter(([id]) => !drafts.has(id))
    .sort(([, a], [, b]) => a.depth - b.depth);
  const keptIds = new Set(drawnKept.map(([id]) => id));
  for (const [, row] of drawnKept) {
    for (const child of row.children) {
      const moved = drafts.get(child);
      if (moved === undefined || keptIds.has(child)) continue;
      const siblings = childrenOf(moved.parent);
      const at = siblings.indexOf(child);
      if (at !== -1) siblings.splice(at, 1);
    }
  }
  for (const [id, row] of drawnKept) {
    const draft: Draft = { ...draftOf(row.node, true), id };
    const parent = row.parent !== null && drafts.has(row.parent) ? row.parent : null;
    draft.parent = parent;
    for (const child of row.children) {
      const moved = drafts.get(child);
      if (moved === undefined || keptIds.has(child)) continue;
      moved.parent = id;
      draft.children.push(child);
    }
    drafts.set(id, draft);
    const siblings = childrenOf(parent);
    siblings.splice(Math.min(row.index, siblings.length), 0, id);
  }
  for (const { draft, parent } of underKept) {
    const holder = drafts.get(parent);
    draft.parent = holder === undefined ? null : parent;
    const siblings = holder === undefined ? roots : holder.children;
    if (!siblings.includes(draft.id)) siblings.push(draft.id);
  }
  for (const [id, place] of held) {
    const draft = drafts.get(id);
    if (draft === undefined) continue;
    const siblings = childrenOf(draft.parent);
    const at = siblings.indexOf(id);
    if (at === -1) continue;
    const before = place.after === null ? -1 : siblings.indexOf(place.after);
    if (place.after !== null && before === -1) continue;
    siblings.splice(at, 1);
    siblings.splice(place.after === null ? 0 : siblings.indexOf(place.after) + 1, 0, id);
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

export function keptRowOf(tree: AssembledTree, id: string): KeptRow | undefined {
  const row = tree.rows.get(id);
  if (row === undefined) return undefined;
  const siblings = row.parent === null ? tree.roots : (tree.rows.get(row.parent)?.children ?? []);
  return {
    children: row.children,
    depth: row.depth,
    index: Math.max(0, siblings.indexOf(id)),
    node: row.node,
    parent: row.parent,
  };
}

export function checksServingOnly(tree: AssembledTree, requirement: string): readonly string[] {
  const address = tree.rows.get(requirement)?.address;
  if (address === undefined) return [];
  const live = (each: string): boolean => {
    const id = tree.byAddress.get(each);
    const row = id === undefined ? undefined : tree.rows.get(id);
    return row !== undefined && row.state !== "gone";
  };
  const only: string[] = [];
  for (const id of tree.order) {
    const row = tree.rows.get(id);
    if (row?.kind !== "check" || row.state === "gone") continue;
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

export function treeMap(tree: AssembledTree, maySettle: boolean): readonly MapEntry[] {
  const entries: MapEntry[] = [];
  for (const root of tree.roots) {
    const top = tree.rows.get(root);
    if (top === undefined) continue;
    const all = subtree(tree, root);
    entries.push({
      id: root,
      kind: top.kind,
      person: top.person,
      requirements: all.filter((row) => row.kind === "requirement" && row.state !== "gone").length,
      sub: false,
      waiting: all.some((row) => rowWaits(row, maySettle)),
      words: firstLine(top.text || top.chosen.join(", ")),
    });
    for (const row of all) {
      if (row === top) continue;
      const requirements = row.children.filter((child) => {
        const each = tree.rows.get(child);
        return each?.kind === "requirement" && each.state !== "gone";
      }).length;
      if (requirements === 0) continue;
      entries.push({
        id: row.id,
        kind: row.kind,
        person: row.person,
        requirements,
        sub: true,
        waiting: subtree(tree, row.id).some((each) => each !== row && rowWaits(each, maySettle)),
        words: firstLine(row.text || row.chosen.join(", "), 60),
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

export function waitsOnReader(row: TreeRow, maySettle: boolean): boolean {
  if (row.kind === "question") return row.node.answer === undefined && row.state !== "gone";
  return rowWaits(row, maySettle);
}

function wroteBy(row: TreeRow, reader: string | undefined): boolean {
  return reader !== undefined && row.by?.kind === "user" && row.by.id === reader;
}

export function hereOf(
  tree: AssembledTree,
  reader: string | undefined,
  maySettle: boolean
): string | undefined {
  let last = -1;
  let lastAt = "";
  let newest: string | undefined;
  let newestAt = "";
  const waiting: { readonly id: string; readonly index: number; readonly at: string }[] = [];
  tree.order.forEach((id, index) => {
    const row = tree.rows.get(id);
    if (row === undefined) return;
    const at = row.at ?? "";
    if (wroteBy(row, reader) && at >= lastAt) {
      last = index;
      lastAt = at;
    }
    if (at >= newestAt) {
      newest = id;
      newestAt = at;
    }
    if (waitsOnReader(row, maySettle)) waiting.push({ at, id, index });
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
    (best, each) => (best === undefined || each.at >= best.at ? each : best),
    undefined
  );
  return latest?.id ?? newest;
}
