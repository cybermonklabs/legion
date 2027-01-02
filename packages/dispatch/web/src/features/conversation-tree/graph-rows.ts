import type { Ask } from "../../api/types";
import { compareTimestamps, isTimestamp } from "../../lib/timestamps";
import { GLYPH_TOKENS, NODE_TYPE_NAMES } from "../issue-page/page-words";
import { escapeMarkdownText } from "../threads/selection-markdown";
import type { AssembledTree, RowKind, RowSign, TreeLook } from "./assemble";
import type { ConversationNode, NodeResolution } from "./conversation-wire";
import { CHILD_ISSUES, EARLIER_COMMENTS, type GraphPlace } from "./graph-pages";
import type { DrawnItem } from "./tree-lines";
import { TREE_WORDS } from "./tree-words";

const { types } = GLYPH_TOKENS;

const SIGNS: Readonly<Record<string, RowSign>> = {
  artifact: { glyph: types.document, name: NODE_TYPE_NAMES.document },
  ask: { glyph: types.ask, name: TREE_WORDS.kinds.question },
  callout: { glyph: types.callout, name: NODE_TYPE_NAMES.callout },
  check: { glyph: types.check, name: TREE_WORDS.kinds.check },
  constraint: { glyph: types.requirement, name: TREE_WORDS.kinds.constraint },
  criteria: { glyph: types.requirement, name: "criteria" },
  criterion: { glyph: types.requirement, name: "criterion" },
  decision: { glyph: types.decision, name: NODE_TYPE_NAMES.decision },
  finding: { glyph: types.conclusion, name: "finding" },
  issue: { glyph: types.child_issue, name: NODE_TYPE_NAMES.child_issue },
  lens: { glyph: types.reading, name: "lens" },
  plan_task: { glyph: types.plan_task, name: NODE_TYPE_NAMES.plan_task },
  reading: { glyph: types.reading, name: NODE_TYPE_NAMES.reading },
  requirement: { glyph: types.requirement, name: TREE_WORDS.kinds.requirement },
  result: { glyph: types.result, name: NODE_TYPE_NAMES.result },
  risk: { glyph: types.callout, name: "risk" },
};

function typeOf(node: ConversationNode): string {
  return node.kind === "block" ? node.supertag : node.kind;
}

function kindOf(node: ConversationNode): RowKind {
  switch (typeOf(node)) {
    case "ask":
      return node.kind === "ask" ? "question" : "node";
    case "check":
      return "check";
    case "comment":
    case "message":
      return "post";
    case "constraint":
      return "constraint";
    case "requirement":
      return "requirement";
    default:
      return "node";
  }
}

function signOf(node: ConversationNode): RowSign | undefined {
  const type = typeOf(node);
  if (type === "comment" || type === "message") return undefined;
  return SIGNS[type] ?? { glyph: types.component, name: type.replaceAll("_", " ") };
}

export const GRAPH_LOOK: TreeLook = { kindOf, prefix: "graph/", signOf };

function resolutionOf(ask: Ask): NodeResolution | undefined {
  const closed = ask.resolution;
  if (closed === undefined) return undefined;
  const kind = closed.kind === "declined" || closed.kind === "retracted" ? closed.kind : "resolved";
  return { at: closed.at, by: closed.actor, kind, reason: closed.reason };
}

function withAnswer(node: ConversationNode, ask: Ask): ConversationNode {
  const { answer } = ask;
  const resolution = resolutionOf(ask);
  return {
    ...node,
    ...(answer === null
      ? {}
      : {
          answer: {
            at: answer.at,
            by: { id: answer.user, kind: "user" as const },
            selected: answer.selected ?? [],
            text: answer.text,
          },
        }),
    ...(resolution === undefined ? {} : { resolution }),
  };
}

function blockPlace(artifact: string | undefined, block: string | null | undefined): string {
  return `${artifact ?? ""}#${block ?? ""}`;
}

function blockOfAsk(issueKey: string, ask: Ask): string | undefined {
  if (ask.block_artifact === undefined || ask.block_id == null) return undefined;
  return `${issueKey}/${ask.block_artifact.slug}#${ask.block_id}`;
}

export function askInDocument(
  issueKey: string,
  asks: readonly Ask[] | undefined,
  id: string | null
): string | null {
  const ask = asks?.find((each) => each.id === id);
  return (ask === undefined ? undefined : blockOfAsk(issueKey, ask)) ?? id;
}

export function askOfBlock(
  issueKey: string,
  asks: readonly Ask[] | undefined,
  id: string | null
): string | null {
  return asks?.find((ask) => id !== null && blockOfAsk(issueKey, ask) === id)?.id ?? id;
}

function asAsked(
  nodes: readonly ConversationNode[],
  asks: readonly Ask[]
): readonly ConversationNode[] {
  const written = new Map(
    asks.flatMap((ask) =>
      ask.block_artifact === undefined || ask.block_id == null
        ? []
        : [[blockPlace(ask.block_artifact.id, ask.block_id), ask] as const]
    )
  );
  const askOf = new Map(
    nodes.flatMap((node) => {
      if (node.kind !== "block" || node.supertag !== "ask") return [];
      const ask = written.get(blockPlace(node.document?.artifact_id, node.block_id));
      return ask === undefined ? [] : [[node.id, ask] as const];
    })
  );
  if (askOf.size === 0) return nodes;
  return nodes.map((node) => {
    const above = node.parent?.kind === "block" ? askOf.get(node.parent.id) : undefined;
    const parent =
      above === undefined || node.parent === null
        ? node.parent
        : { ...node.parent, id: above.id, kind: "ask" as const };
    const ask = askOf.get(node.id);
    if (ask === undefined) return { ...node, parent };
    return {
      ...node,
      author: [ask.author],
      id: ask.id,
      kind: "ask" as const,
      made_at: ask.created_at,
      parent,
      supertag: "ask",
      text: ask.question,
    };
  });
}

function isDated(node: ConversationNode): boolean {
  return node.kind === "comment" || node.kind === "ask" || node.kind === "message";
}

function byTime(one: ConversationNode, other: ConversationNode): number {
  const [at, than] = [one.made_at, other.made_at];
  if (at === null || than === null || !isTimestamp(at) || !isTimestamp(than)) return 0;
  return compareTimestamps(at, than) || one.id.localeCompare(other.id);
}

function interleaved(
  placed: readonly ConversationNode[],
  dated: readonly ConversationNode[]
): readonly ConversationNode[] {
  const merged: ConversationNode[] = [];
  let at = 0;
  for (const node of placed) {
    for (let next = dated[at]; next !== undefined && byTime(next, node) < 0; next = dated[at]) {
      merged.push(next);
      at += 1;
    }
    merged.push(node);
  }
  return [...merged, ...dated.slice(at)];
}

interface Siblings {
  readonly dated: ConversationNode[];
  readonly others: ConversationNode[];
  readonly placed: ConversationNode[];
}

export function graphNodes(
  issueKey: string,
  nodes: readonly ConversationNode[],
  conversation: readonly ConversationNode[],
  asks: readonly Ask[] | undefined
): readonly ConversationNode[] {
  const askOf = new Map(asks?.map((ask) => [ask.id, ask]));
  const childIssues: ConversationNode[] = [];
  const families = new Map<string, Siblings>();
  const siblingsOf = (node: ConversationNode): Siblings => {
    const parent = node.parent?.id ?? issueKey;
    const known = families.get(parent) ?? { dated: [], others: [], placed: [] };
    families.set(parent, known);
    return known;
  };
  const drawnOnce = new Set<string>();
  for (const node of conversation) {
    drawnOnce.add(node.id);
    siblingsOf(node).placed.push(node);
  }
  for (const node of asAsked(nodes, asks ?? [])) {
    if (drawnOnce.has(node.id)) continue;
    drawnOnce.add(node.id);
    if (node.kind === "issue") {
      const title = escapeMarkdownText(node.child?.title ?? "");
      childIssues.push({
        ...node,
        text: `dispatch://${node.id} ${title}`.trimEnd(),
        text_tree: undefined,
      });
      continue;
    }
    const ask = node.kind === "ask" ? askOf.get(node.id) : undefined;
    const drawn = ask === undefined ? node : withAnswer(node, ask);
    const siblings = siblingsOf(node);
    (isDated(node) ? siblings.dated : siblings.others).push(drawn);
  }
  return [
    ...[...families.values()].flatMap(({ dated, others, placed: first }) => [
      ...interleaved(first, dated.sort(byTime)),
      ...others,
    ]),
    ...childIssues,
  ];
}

export interface GraphMore {
  readonly depth: number;
  readonly id: string;
  readonly left: number | undefined;
  readonly place: string;
}

export type GraphLine = { readonly item: DrawnItem } | { readonly more: GraphMore };

export function moreId(place: string): string {
  return `graph/more/${place}`;
}

export function graphLines(
  issueKey: string,
  tree: AssembledTree,
  items: readonly DrawnItem[],
  places: ReadonlyMap<string, GraphPlace>,
  folded: ReadonlySet<string>,
  zoomed: boolean
): readonly GraphLine[] {
  const lines: GraphLine[] = [];
  const more = (place: string, depth: number) => {
    const at = places.get(place);
    if (at !== undefined) lines.push({ more: { depth, id: moreId(place), left: at.left, place } });
  };
  const open: DrawnItem[] = [];
  const closeTo = (depth: number) => {
    for (let last = open.at(-1); last !== undefined && last.depth >= depth; last = open.at(-1)) {
      open.pop();
      const row = tree.rows.get(last.id);
      if (row === undefined || row.kind === "answer" || folded.has(last.id)) continue;
      const { block_id, document, id, kind } = row.node;
      const inDocument = kind === "ask" && document != null && block_id != null;
      more(inDocument ? `${issueKey}/${document.slug}#${block_id}` : id, last.depth + 1);
    }
  };
  let rootsDrawn = zoomed;
  const endRoots = () => {
    if (rootsDrawn) return;
    rootsDrawn = true;
    more(issueKey, 0);
  };
  if (!zoomed) more(EARLIER_COMMENTS, 0);
  for (const item of items) {
    closeTo(item.depth);
    if (tree.rows.get(item.id)?.node.kind === "issue") endRoots();
    lines.push({ item });
    open.push(item);
  }
  closeTo(0);
  endRoots();
  if (!zoomed) more(CHILD_ISSUES, 0);
  return lines;
}
