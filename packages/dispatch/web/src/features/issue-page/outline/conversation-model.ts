import { drawnLine, firstLineOf } from "../first-line";
import { type OutlineKind, outlineKind } from "./node-kind-tables";
import type { OutlineNode, OutlinePlacement, OutlineSource } from "./outline-source";

/**
 * The kinds Conversation draws at its top, under the issue: the exchanges (a question, a post,
 * a message), a child issue (root R12's fallback for a child with no filing placement) and a
 * decision the read gives no other parent (content map C10). Every other node the read places
 * under the issue is no Conversation row: a requirement or a criterion with no producing
 * exchange (D3), a callout, prose, a check, a constraint or a lens on a document. Each of those
 * stands in its own view and in Graph.
 */
const TOP_KINDS: Readonly<Partial<Record<OutlineKind, true>>> = {
  ask: true,
  comment: true,
  decision: true,
  issue: true,
  message: true,
};

/** Kinds that are no Conversation row anywhere: results and plan tasks stand in Verification,
 *  Plan and Graph (C09), and a constraint is one of Graph's top rows and a line on the
 *  statements it binds (C02). */
const NOT_DRAWN: Readonly<Partial<Record<OutlineKind, true>>> = {
  check_result: true,
  constraint: true,
  plan_task: true,
  result: true,
};

/** One placement Conversation draws: a stored node under the drawn row its read returned as its
 *  parent, with the rows drawn under it. */
export interface ConversationRow {
  /** The placement's own key, unique among the rows; fold and focus use `nodeId`. */
  readonly placementKey: string;
  readonly nodeId: string;
  /** The drawn row it stands under, or null for a row at Conversation's top. */
  readonly parentId: string | null;
  readonly node: OutlineNode;
  readonly kind: OutlineKind;
  /** 1 for a row at the top. */
  readonly level: number;
  /** Whether the row draws its author and time. A child issue draws neither: the read gives it
   *  no author, and "Author unknown" would be false of an issue that has a maker (R16.14). */
  readonly authorLine: boolean;
  /** The decisions that restate this question's answer (R19.3), which have no row of their own:
   *  the question's row names each of them (R19.5). Empty for every other row. */
  readonly restatedBy: readonly OutlineNode[];
  readonly children: readonly ConversationRow[];
}

export interface ConversationModel {
  readonly issue: string | undefined;
  /** The memo block the read marks, which is no row: its surface draws its three sentences
   *  (`MemoSurface.tsx`). */
  readonly memo: OutlineNode | undefined;
  readonly rows: readonly ConversationRow[];
  /** Every drawn placement of each stored node, by the node's id. */
  readonly placements: ReadonlyMap<string, readonly ConversationRow[]>;
  /** Each restating decision's id, to the ask whose row names it. */
  readonly restated: ReadonlyMap<string, string>;
}

/**
 * Conversation's rows over one canonical answer (Task 2's `projectOutline`): each question with
 * its answer, each post with its replies and each produced item under the exchange its read
 * returned as its parent, in the read's order, with the recorded authors. Membership is the
 * read's and the kind tables'; the words of a node never move it.
 *
 * - At the top stand only `TOP_KINDS`, under the issue, under no parent or under a document
 *   (an approval question's parent). A requirement or a criterion at the top has no producer and
 *   is no row (D3). Its lenses, checks and every other node under a node that is no row are not
 *   drawn either: each stands in Graph.
 * - A message stands only where something it produced stands under it (R16.13).
 * - A child issue is one row with no rows under it and no author line (R16.14, R17.27).
 * - The memo, a comment on selected text (its margin thread) and a decision that restates a
 *   person's answer are no rows (R16.12); the read's projection leaves them out of every
 *   placement already.
 * - Paging is no fold: every row is whole, and nothing here folds or cuts one.
 */
export function projectConversation(source: OutlineSource): ConversationModel {
  const issue = source.pages[0]?.issue;
  const restatedBy = new Map<string, OutlineNode[]>();
  for (const [decision, ask] of source.restated) {
    const node = source.nodes.get(decision);
    if (node === undefined) continue;
    const named = restatedBy.get(ask);
    if (named === undefined) restatedBy.set(ask, [node]);
    else named.push(node);
  }
  const placements = new Map<string, ConversationRow[]>();
  const rowOf = (
    placement: OutlinePlacement,
    parentId: string | null,
    level: number,
    above: ReadonlySet<string>
  ): ConversationRow | undefined => {
    const kind = outlineKind(placement.node);
    if (kind === undefined || NOT_DRAWN[kind] === true || above.has(placement.nodeId)) {
      return undefined;
    }
    const child = kind === "issue";
    const children = child ? [] : rowsUnder(placement.nodeId, level + 1, above);
    if (kind === "message" && children.length === 0) return undefined;
    return {
      authorLine: !child,
      children,
      kind,
      level,
      node: placement.node,
      nodeId: placement.nodeId,
      parentId,
      placementKey: placement.placementKey,
      restatedBy: restatedBy.get(placement.nodeId) ?? [],
    };
  };
  const rowsUnder = (
    parentId: string,
    level: number,
    above: ReadonlySet<string>
  ): ConversationRow[] => {
    const path = new Set([...above, parentId]);
    return (source.childrenByParent.get(parentId) ?? []).flatMap((placement) => {
      const row = rowOf(placement, parentId, level, path);
      return row === undefined ? [] : [row];
    });
  };
  const top = (placement: OutlinePlacement): boolean => {
    const parent = placement.parentId;
    if (parent !== null && parent !== issue && !source.documents.has(parent)) return false;
    const kind = outlineKind(placement.node);
    return kind !== undefined && TOP_KINDS[kind] === true;
  };
  const rows = source.placements.filter(top).flatMap((placement) => {
    const row = rowOf(placement, null, 1, new Set());
    return row === undefined ? [] : [row];
  });
  const index = (row: ConversationRow): void => {
    const held = placements.get(row.nodeId);
    if (held === undefined) placements.set(row.nodeId, [row]);
    else held.push(row);
    for (const child of row.children) index(child);
  };
  for (const row of rows) index(row);
  return { issue, memo: source.memo, placements, restated: source.restated, rows };
}

/**
 * Where an address naming `nodeId` lands in Conversation: the node itself where Conversation
 * draws it, and for a decision that restates a person's answer, the question it restates, whose
 * row names it (R19.5). Undefined for a node Conversation does not draw, which its own view and
 * Graph reach.
 */
export function resolveConversationTarget(
  model: ConversationModel,
  nodeId: string
): string | undefined {
  if (model.placements.has(nodeId)) return nodeId;
  const ask = model.restated.get(nodeId);
  return ask !== undefined && model.placements.has(ask) ? ask : undefined;
}

/** A directive's fence line of a block's stored text (`:::decision{…}`, `:::`), which holds none
 *  of the block's words. */
const FENCE = /^\s*:{3,}.*$/gmu;

/** The first line of a node's words, as a line naming a node it does not draw draws it (root R6):
 *  its first sentence, or its first words cut at a word with an ellipsis. */
export function namedNodeLine(node: Pick<OutlineNode, "text">): string {
  return drawnLine(firstLineOf(node.text.replace(FENCE, " ")));
}
