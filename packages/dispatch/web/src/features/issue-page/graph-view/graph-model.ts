import { namedNodeLine, projectConversation } from "../outline/conversation-model";
import { type OutlineKind, outlineKind } from "../outline/node-kind-tables";
import {
  nextChildrenWindow,
  type OutlineNode,
  type OutlinePlacement,
  type OutlineSource,
} from "../outline/outline-source";
import type { ReaderFolds } from "../outline/reader-fold";

/** One placement Graph draws: a stored node under the drawn row the read answers as its parent,
 *  with the rows drawn under it. A node the read places twice - a check under each statement it
 *  serves, and every node under such a check - is two rows with one `nodeId`. */
export interface GraphRow {
  /** Unique among the drawn rows: the path of placements down to this one. Fold and focus use
   *  `nodeId`, so every placement of one node folds together. */
  readonly placementKey: string;
  readonly nodeId: string;
  /** The drawn row it stands under, or null for a row at Graph's top. */
  readonly parentId: string | null;
  readonly node: OutlineNode;
  readonly kind: OutlineKind;
  /** 1 for a row at the top of the drawn scope. */
  readonly level: number;
  /** How many rows stand under it at every depth, which a folded row says it holds. */
  readonly held: number;
  readonly children: readonly GraphRow[];
}

/** One step of the zoom path: the issue (`nodeId` null), each drawn ancestor of the zoomed row,
 *  then the zoomed row itself (`current`). */
export interface GraphCrumb {
  readonly nodeId: string | null;
  /** The node's first line (root R6 permits a crumb to show no more), or the issue's title. */
  readonly line: string;
  readonly current: boolean;
}

export interface GraphViewOptions {
  readonly view?: "conversation" | "graph";
  /** The node the reader zoomed into: the scope draws that row and what stands under it. */
  readonly zoomRootId?: string;
  /** The node an address, a chip, a Contents entry, `q` or `w` names. */
  readonly addressedNodeId?: string;
}

export interface GraphViewModel {
  readonly issue: string | undefined;
  /** The memo block the read marks, which is no row: its surface draws its sentences. */
  readonly memo: OutlineNode | undefined;
  /** The top rows of the drawn scope: the whole graph, or the zoomed row alone. */
  readonly rows: readonly GraphRow[];
  /** Every drawn placement of each stored node in the scope, by the node's id, in drawn order. */
  readonly placements: ReadonlyMap<string, readonly GraphRow[]>;
  /** The zoom path, issue first; empty while the whole graph is drawn. */
  readonly breadcrumbs: readonly GraphCrumb[];
  /** The zoomed node, where the scope draws it; undefined for the whole graph, and for a zoom
   *  root the read no longer holds, which draws the whole graph. */
  readonly zoomRootId: string | undefined;
  /** The drawn node the address lands on, whatever its state (R18.20): the addressed node where
   *  the scope draws it, and for a decision that restates a person's answer, which is no row, the
   *  question it restates. Undefined where the address names none or the scope draws none. */
  readonly addressedNodeId: string | undefined;
  /** The row the focus goes to first: the addressed row; else the first open question that is
   *  not at or under an overtaken node; else the first row that is not at or under one. */
  readonly firstFocusNodeId: string | undefined;
}

/** Whether a node counts as serving what it names: a proposed check or plan task serves nothing,
 *  so a statement whose only checks are proposed has no check (R18.6). Its row is still drawn
 *  and still counted in its filter. */
export function isProposedServingActive(node: Pick<OutlineNode, "state">): boolean {
  return node.state !== "proposed";
}

/** The kind Graph draws a node by: its typed kind, and "Text" for a block whose supertag names
 *  no kind of the tables (prose). A storage kind the tables do not hold draws no row. */
export function graphKind(node: Pick<OutlineNode, "kind" | "supertag">): OutlineKind | undefined {
  return outlineKind(node) ?? (node.kind === "block" ? "block" : undefined);
}

/**
 * Graph's rows over one canonical answer (`projectOutline`): every node the read holds that is a
 * row, under the parent the server answered, in the read's order. Nodes Conversation leaves out
 * stand here: recorded results, plan tasks, constraints, lenses and their findings, risks,
 * producer-less statements and criteria, callouts that are not the memo, child issues, checks,
 * asks, decisions, comments and messages. The page gives no node a parent of its own:
 *
 * - A node whose returned parent is no row (the issue itself, a document, a kind that is data of
 *   another row) stands under the nearest drawn node on the read's own parent chain, and at the
 *   top where that chain holds none. A parent the read does not hold is not guessed.
 * - A shared node keeps one `nodeId` on each of its placements; each placement has its own
 *   `placementKey`, and so has each row under it.
 * - The memo the server marks is no row and is handed on as `memo`; any other callout is a row.
 * - Nothing is folded or cut here: `visibleGraphRows` applies the reader's folds and the pages
 *   of 50 children.
 */
export function projectGraphView(
  source: OutlineSource,
  options: GraphViewOptions = {}
): GraphViewModel {
  const issue = source.pages[0]?.issue;
  const conversation =
    options.view === "conversation" ? projectConversation(source).placements : undefined;
  const drawn = new Set<string>();
  for (const placement of source.placements) {
    if (
      graphKind(placement.node) !== undefined &&
      (conversation === undefined || conversation.has(placement.nodeId))
    ) {
      drawn.add(placement.nodeId);
    }
  }
  /** The nearest drawn node from `parentId` up the read's parent chain; null for the top. */
  const anchorOf = (parentId: string | null): string | null => {
    const seen = new Set<string>();
    let id = parentId;
    while (id !== null && !drawn.has(id)) {
      if (seen.has(id)) return null;
      seen.add(id);
      id = source.nodes.get(id)?.parent?.id ?? null;
    }
    return id;
  };
  const under = new Map<string | null, OutlinePlacement[]>();
  for (const placement of source.placements) {
    if (!drawn.has(placement.nodeId)) continue;
    if (
      conversation !== undefined &&
      !conversation
        .get(placement.nodeId)
        ?.some((row) => row.placementKey === placement.placementKey)
    ) {
      continue;
    }
    const anchor = anchorOf(placement.parentId);
    const held = under.get(anchor);
    if (held === undefined) under.set(anchor, [placement]);
    else held.push(placement);
  }
  const rowsUnder = (
    parentId: string | null,
    parentKey: string | null,
    level: number,
    above: ReadonlySet<string>
  ): GraphRow[] =>
    (under.get(parentId) ?? []).flatMap((placement) => {
      // A node already on the path above is not drawn under itself.
      if (above.has(placement.nodeId)) return [];
      const kind = graphKind(placement.node);
      if (kind === undefined) return [];
      const placementKey =
        parentKey === null ? placement.placementKey : `${parentKey}>${placement.placementKey}`;
      const children = rowsUnder(
        placement.nodeId,
        placementKey,
        level + 1,
        new Set([...above, placement.nodeId])
      );
      return [
        {
          children,
          held: children.reduce((count, child) => count + 1 + child.held, 0),
          kind,
          level,
          node: placement.node,
          nodeId: placement.nodeId,
          parentId,
          placementKey,
        },
      ];
    });
  const whole = rowsUnder(null, null, 1, new Set());
  const path = options.zoomRootId === undefined ? undefined : pathTo(whole, options.zoomRootId);
  const zoomed = path?.at(-1);
  const rows = zoomed === undefined ? whole : [relevel(zoomed, zoomed.level - 1)];
  const placements = new Map<string, GraphRow[]>();
  const index = (row: GraphRow): void => {
    const held = placements.get(row.nodeId);
    if (held === undefined) placements.set(row.nodeId, [row]);
    else held.push(row);
    for (const child of row.children) index(child);
  };
  for (const row of rows) index(row);
  const breadcrumbs: GraphCrumb[] =
    path === undefined || zoomed === undefined
      ? []
      : [
          {
            current: false,
            line: (issue === undefined ? undefined : source.nodes.get(issue)?.text) ?? issue ?? "",
            nodeId: null,
          },
          ...path.map((row) => ({
            current: row === zoomed,
            line: namedNodeLine(row.node),
            nodeId: row.nodeId,
          })),
        ];
  const addressed = [
    options.addressedNodeId,
    source.restated.get(options.addressedNodeId ?? ""),
  ].find((id) => id !== undefined && placements.has(id));
  return {
    addressedNodeId: addressed,
    breadcrumbs,
    firstFocusNodeId: addressed ?? firstFocus(rows),
    issue,
    memo: source.memo,
    placements,
    rows,
    zoomRootId: zoomed?.nodeId,
  };
}

/** The rows from the top down to the first placement of `nodeId`, that row last. */
function pathTo(rows: readonly GraphRow[], nodeId: string): GraphRow[] | undefined {
  for (const row of rows) {
    if (row.nodeId === nodeId) return [row];
    const below = pathTo(row.children, nodeId);
    if (below !== undefined) return [row, ...below];
  }
  return undefined;
}

/** `row` and everything under it, `by` levels nearer the top. */
function relevel(row: GraphRow, by: number): GraphRow {
  if (by === 0) return row;
  return {
    ...row,
    children: row.children.map((child) => relevel(child, by)),
    level: row.level - by,
  };
}

/** Whether a question still waits for an answer, as the read's own fields say it. */
function isOpenQuestion(row: GraphRow): boolean {
  if (row.kind !== "ask") return false;
  const ask = row.node.ask;
  const held =
    ask !== null && typeof ask === "object" && "answer_state" in ask
      ? ask.answer_state
      : row.node.attributes.answer_state;
  return held === undefined || held === null || held === "open";
}

function firstFocus(rows: readonly GraphRow[]): string | undefined {
  let question: string | undefined;
  let first: string | undefined;
  const walk = (row: GraphRow): void => {
    // The first focus skips an overtaken node and everything under it (R18.15).
    if (question !== undefined || row.node.state === "overtaken") return;
    first ??= row.nodeId;
    if (isOpenQuestion(row)) {
      question = row.nodeId;
      return;
    }
    for (const child of row.children) walk(child);
  };
  for (const row of rows) walk(row);
  return question ?? first;
}

/** The node an address target names in the read, by the id the read gives it: an ask, a comment
 *  or a message by its own id, and a block by its block id in the document the address names, or
 *  in the first document holding it where the address names none. */
export function resolveGraphAddress(
  source: OutlineSource,
  target:
    | { readonly kind: "item"; readonly id: string }
    | { readonly kind: "block"; readonly id: string; readonly document?: string }
): string | undefined {
  if (target.kind === "item") return source.nodes.has(target.id) ? target.id : undefined;
  for (const node of source.nodes.values()) {
    if (node.block_id !== target.id) continue;
    const document = node.document;
    const slug =
      document !== null && typeof document === "object" && "slug" in document
        ? document.slug
        : undefined;
    if (target.document === undefined || slug === target.document) return node.id;
  }
  return undefined;
}

/** What `visibleGraphRows` draws in order: a row, or the control after a node's drawn children
 *  that names how many remain and draws the next 50 (R16.22). */
export type GraphEntry =
  | { readonly kind: "row"; readonly row: GraphRow }
  | {
      readonly kind: "more";
      /** The key the page of this node's children is kept under: the node's id, "" at the top. */
      readonly pageKey: string;
      readonly level: number;
      readonly shown: number;
      readonly remaining: number;
    };

export interface GraphDrawOptions {
  /** The nodes the reader folded, by stored id: no row under one is drawn. */
  readonly folds: ReaderFolds;
  /** How many children each node draws, by `pageKey`, where the reader pressed for more. */
  readonly shown: ReadonlyMap<string, number>;
  /** A node drawn with every sibling before it, whatever the pages say: the one the address or
   *  the focus names. */
  readonly revealNodeId?: string;
}

/** The scope's rows as drawn, in order: every row whole, none under a node the reader folded, and
 *  each node's children 50 at a time with the exact remaining count. Paging is no fold: a page
 *  once drawn stays drawn. */
export function visibleGraphRows(
  model: Pick<GraphViewModel, "rows" | "placements">,
  options: GraphDrawOptions
): GraphEntry[] {
  // The named node and every row above each of its placements.
  const revealed = new Set<string>();
  if (options.revealNodeId !== undefined && model.placements.has(options.revealNodeId)) {
    const mark = (rows: readonly GraphRow[]): boolean => {
      let holds = false;
      for (const row of rows) {
        if (row.nodeId === options.revealNodeId || mark(row.children)) {
          revealed.add(row.nodeId);
          holds = true;
        }
      }
      return holds;
    };
    mark(model.rows);
  }
  const entries: GraphEntry[] = [];
  const draw = (rows: readonly GraphRow[], pageKey: string, level: number): void => {
    let needed = 0;
    rows.forEach((row, at) => {
      if (revealed.has(row.nodeId)) needed = at + 1;
    });
    const asked = options.shown.get(pageKey) ?? nextChildrenWindow(rows.length).shown;
    const shown = Math.min(rows.length, Math.max(asked, needed));
    for (const row of rows.slice(0, shown)) {
      entries.push({ kind: "row", row });
      if (!options.folds.has(row.nodeId)) draw(row.children, row.nodeId, row.level + 1);
    }
    if (shown < rows.length) {
      entries.push({ kind: "more", level, pageKey, remaining: rows.length - shown, shown });
    }
  };
  draw(model.rows, "", model.rows[0]?.level ?? 1);
  return entries;
}
