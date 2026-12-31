import type { Actor, Ask, DisplayTree } from "../../api/types";
import { compareTimestamps, isTimestamp } from "../../lib/timestamps";
import {
  type ConversationNode,
  type NodeAnswer,
  type NodeResolution,
  type NodeState,
  type NodeSuperseded,
  type NodeSupersession,
  nodeAddress,
  type SupersededAnswer,
  supersessionAddress,
} from "./conversation-wire";
import { readNode } from "./read-node";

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
  readonly mark: NodeSupersession | undefined;
  readonly superseded: NodeSuperseded | undefined;
}

export function isSuperseded(row: Pick<TreeRow, "superseded">): boolean {
  return row.superseded?.state === "settled";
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
  readonly rows: ReadonlyMap<string, TreeRow>;
  readonly roots: readonly string[];
  readonly order: readonly string[];
  readonly byAddress: ReadonlyMap<string, string>;
}

const NONE_ASKED_BACK: ReadonlySet<string> = new Set();

export function rowIdOf(kind: string, id: string): string {
  return `${kind}/${id}`;
}

export function answerRowId(askRow: string): string {
  return `${askRow}/answer`;
}

function supersededAnswerRowId(askRow: string, answer: SupersededAnswer): string {
  return `${answerRowId(askRow)}/${answer.supersession.id}`;
}

const ONE_NODE = /^dispatch:\/\/(?:[A-Z][A-Z0-9]*-\d+\/)?([a-z_]+)\/([^/?#\s]+)$/;

export function rowOfAddress(address: string): string | undefined {
  const match = ONE_NODE.exec(address);
  return match === null ? undefined : rowIdOf(match[1] ?? "", match[2] ?? "");
}

export function isFormerAnswer(row: TreeRow): boolean {
  return row.kind === "answer" && row.parent !== null && row.id !== answerRowId(row.parent);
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
  answer?: NodeAnswer;
  mark: NodeSupersession | undefined;
}

function draftOf(node: ConversationNode): Draft {
  const mark = node.supersession;
  return {
    children: [],
    id: rowIdOf(node.kind, node.id),
    kind: rowKindOf(node.kind),
    mark: mark?.of === "answer" ? undefined : mark,
    node,
    parent: null,
  };
}

function answerDraft(
  ask: Draft,
  id: string,
  answer: NodeAnswer,
  mark: NodeSupersession | undefined
): Draft {
  return { answer, children: [], id, kind: "answer", mark, node: ask.node, parent: ask.id };
}

function supersededOf({ mark, node }: Draft): NodeSuperseded | undefined {
  const own = mark && { by: mark.id, state: mark.state };
  return own?.state === "settled" || node.superseded?.state !== "settled"
    ? (own ?? node.superseded)
    : node.superseded;
}

function finish(draft: Draft, depth: number): TreeRow {
  const { answer, node } = draft;
  if (answer !== undefined) {
    return {
      address: undefined,
      at: answer.at ?? null,
      by: answer.by,
      children: draft.children,
      chosen: answer.selected,
      depth,
      id: draft.id,
      kind: "answer",
      mark: draft.mark,
      node,
      parent: draft.parent,
      person: answer.by?.kind === "user",
      state: isRemoved(node.state) ? node.state : "live",
      superseded: supersededOf(draft),
      text: answer.text ?? "",
      tree: answer.text_tree,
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
    mark: draft.mark,
    node,
    parent: draft.parent,
    person: by?.kind === "user",
    state: node.state,
    superseded: node.superseded,
    text: node.text,
    tree: node.text_tree,
  };
}

function madeAfterAnswer(draft: Draft, answeredAt: string): boolean {
  const made = draft.node.made_at;
  if (made === null || !isTimestamp(made) || !isTimestamp(answeredAt)) return draft.kind !== "post";
  return compareTimestamps(made, answeredAt) >= 0;
}

function madeWhileAnswered(draft: Draft, { first_at, replaced_at }: SupersededAnswer): boolean {
  const made = draft.node.made_at;
  if (made === null || !isTimestamp(made) || compareTimestamps(made, first_at) < 0) return false;
  return replaced_at === undefined || compareTimestamps(made, replaced_at) < 0;
}

function formerAnswers(node: ConversationNode): readonly SupersededAnswer[] {
  return (node.superseded_answers ?? []).filter(
    (each) => each.replaced_at !== undefined || node.answer === undefined
  );
}

function placeUnder(above: Draft, draft: Draft): string {
  const { answer } = above.node;
  const former = formerAnswers(above.node).find((each) => madeWhileAnswered(draft, each));
  if (former !== undefined) return supersededAnswerRowId(above.id, former);
  const first = answer?.first_at;
  const answeredAt = first !== undefined && isTimestamp(first) ? first : answer?.at;
  return answeredAt !== undefined && madeAfterAnswer(draft, answeredAt)
    ? answerRowId(above.id)
    : above.id;
}

export function assembleTree(nodes: readonly ConversationNode[]): AssembledTree {
  const drafts = new Map<string, Draft>();
  const roots: string[] = [];
  const childrenOf = (parent: string | null): string[] =>
    parent === null ? roots : (drafts.get(parent)?.children ?? roots);
  const read: Draft[] = [];
  const answers: Draft[] = [];
  for (const given of nodes) {
    const node = readNode(given);
    const draft = draftOf(node);
    if (drafts.has(draft.id)) continue;
    drafts.set(draft.id, draft);
    read.push(draft);
    if (draft.kind !== "question") continue;
    if (node.answer !== undefined) {
      const mark = node.superseded_answers?.find((each) => each.replaced_at === undefined);
      answers.push(answerDraft(draft, answerRowId(draft.id), node.answer, mark?.supersession));
    }
    for (const former of [...formerAnswers(node)].reverse()) {
      const id = supersededAnswerRowId(draft.id, former);
      answers.push(answerDraft(draft, id, former, former.supersession));
    }
  }
  for (const answer of answers) drafts.set(answer.id, answer);
  for (const draft of read) {
    const { node } = draft;
    const above =
      node.parent === null || node.parent.kind === "issue"
        ? null
        : rowIdOf(node.parent.kind, node.parent.id);
    const under = above === null || above === draft.id ? undefined : drafts.get(above);
    draft.parent = under === undefined ? null : placeUnder(under, draft);
    childrenOf(draft.parent).push(draft.id);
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
      if (row.mark !== undefined) byAddress.set(supersessionAddress(row.mark), id);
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

export function markWaits(row: TreeRow): boolean {
  return row.mark?.state === "proposed" && !isSuperseded(row);
}

export function nobodySettled(tree: AssembledTree, mark: NodeSupersession): boolean {
  if (mark.state === "proposed") return true;
  return !tree.order.some((id) => {
    const row = tree.rows.get(id);
    return row?.kind === "requirement" && !isRemoved(row.state) && row.superseded?.by === mark.id;
  });
}

export function branchHoldsRequirement(tree: AssembledTree, head: string): boolean {
  const responders = new Map<string, string[]>();
  for (const id of tree.order) {
    const row = tree.rows.get(id);
    const to = row === undefined || row.kind === "answer" ? undefined : row.node.responds_to;
    const target = to === undefined ? undefined : rowOfAddress(to);
    if (target !== undefined) responders.set(target, [...(responders.get(target) ?? []), id]);
  }
  const branch = [head];
  const seen = new Set(branch);
  for (const id of branch) {
    const row = tree.rows.get(id);
    if (row?.kind === "requirement" && !isRemoved(row.state)) return true;
    for (const next of [...(row?.children ?? []), ...(responders.get(id) ?? [])]) {
      if (seen.has(next)) continue;
      seen.add(next);
      branch.push(next);
    }
  }
  return false;
}

export function rowWaits(row: TreeRow, maySettle: boolean): boolean {
  if (!maySettle || isSuperseded(row)) return false;
  return markWaits(row) || (isProposalKind(row.kind) && row.state === "proposed");
}

function liveRequirement(row: TreeRow): boolean {
  return row.kind === "requirement" && !isRemoved(row.state) && !isSuperseded(row);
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
        waiting: waitsBelow || ((depth === 0 || question || markWaits(row)) && waits),
        words: firstLineIn(tree, row.text || row.chosen.join(", "), depth === 0 ? 80 : 60),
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

export function isAskedBack(ask: Pick<Ask, "state" | "waiting_on">): boolean {
  return ask.state === "open" && ask.waiting_on !== undefined && ask.waiting_on !== "human";
}

export function waitsOnReader(
  row: TreeRow,
  maySettle: boolean,
  reader: string | undefined,
  askedBack: ReadonlySet<string> = NONE_ASKED_BACK
): boolean {
  if (rowWaits(row, maySettle)) return true;
  if (!isOpenQuestion(row) || isSuperseded(row)) return false;
  return !askedBy(row, reader) && !askedBack.has(row.node.id);
}

export function wroteBy(row: TreeRow, reader: string | undefined): boolean {
  return reader !== undefined && row.by?.kind === "user" && row.by.id === reader;
}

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
