import { heldBy, isCheck, isStatement, nodeWords, parentLineOf, type TreeNode } from "./issue-tree";
import type { FILTER_SIGNAL_WORDS, NodeType, Preset } from "./page-words";

export type Filter = Exclude<Preset, "artifacts" | "conversation" | "dashboard" | "threads">;

export function isFilter(preset: Preset): preset is Filter {
  return (
    preset !== "artifacts" &&
    preset !== "conversation" &&
    preset !== "dashboard" &&
    preset !== "threads"
  );
}

const ROW_KINDS: Readonly<Record<Filter, readonly NodeType[]>> = {
  decisions: ["ask", "decision"],
  plan: ["plan_task"],
  spec: ["requirement"],
  verification: ["check", "result"],
};

const CONTEXT_KINDS: Readonly<Record<Filter, readonly NodeType[]>> = {
  decisions: [],
  plan: [],
  spec: [],
  verification: ["requirement"],
};

const COUNTED_KINDS: Readonly<Record<Filter, readonly NodeType[]>> = {
  decisions: ["ask", "decision"],
  plan: ["plan_task"],
  spec: ["requirement"],
  verification: ["check"],
};

const EMPTY: ReadonlySet<string> = new Set();

export interface PresetView {
  readonly context: ReadonlySet<string>;
  readonly filtering: boolean;
  readonly matches: number;
  readonly root: TreeNode;
  readonly rootRow: boolean;
}

function kindOf(node: TreeNode): NodeType | undefined {
  if (node.type === "requirement" && !isStatement(node)) return undefined;
  if (node.type === "check" && !isCheck(node)) return undefined;
  return node.type;
}

function holds(node: TreeNode, wanted: string): boolean {
  return (
    wanted === "" ||
    (node.deletedAt === undefined && nodeWords(node).toLowerCase().includes(wanted))
  );
}

export function presetView(
  root: TreeNode,
  preset: Preset,
  query: string,
  named: ReadonlySet<string> = EMPTY,
  memo?: string
): PresetView {
  const wanted = query.trim().toLowerCase();
  return isFilter(preset)
    ? filterView(root, preset, wanted, named)
    : conversationView(root, wanted, named, memo);
}

function conversationView(
  root: TreeNode,
  wanted: string,
  named: ReadonlySet<string>,
  memo: string | undefined
): PresetView {
  const context = new Set<string>();
  const matched = new Set<string>();
  const prune = (node: TreeNode): TreeNode | undefined => {
    if (node.id === memo && !named.has(node.id)) return undefined;
    const children = node.children
      .map(prune)
      .filter((child): child is TreeNode => child !== undefined);
    const own = named.has(node.id) || holds(node, wanted);
    if (!own && children.length === 0) return undefined;
    if (own) matched.add(node.id);
    else context.add(node.id);
    return { ...node, children, held: heldBy(children) };
  };
  const filtering = wanted !== "";
  const pruned = prune(root);
  if (pruned !== undefined) {
    return { context, filtering, matches: matched.size, root: pruned, rootRow: true };
  }
  context.add(root.id);
  return {
    context,
    filtering,
    matches: 0,
    root: { ...root, children: [], held: 0 },
    rootRow: true,
  };
}

function filterView(
  root: TreeNode,
  filter: Filter,
  wanted: string,
  named: ReadonlySet<string>
): PresetView {
  const rows = ROW_KINDS[filter];
  const contextKinds = CONTEXT_KINDS[filter];
  const counted = COUNTED_KINDS[filter];
  const everyPlacement = filter === "verification";
  const context = new Set<string>();
  const matched = new Set<string>();
  const lift = (node: TreeNode): { readonly drawn: boolean; readonly rows: TreeNode[] } => {
    if (!everyPlacement && node.transcluded) return { drawn: false, rows: [] };
    const parts = node.children.map(lift);
    const kind = kindOf(node);
    const own =
      named.has(node.id) || (kind !== undefined && rows.includes(kind) && holds(node, wanted));
    const placing =
      !own &&
      kind !== undefined &&
      contextKinds.includes(kind) &&
      (wanted === "" || holds(node, wanted) || parts.some((part) => part.rows.length > 0));
    const drawn = own || placing;
    const line = drawn || !parts.some((part) => part.drawn) ? undefined : parentLineOf(node);
    const below = parts.flatMap((part) =>
      part.drawn && line !== undefined
        ? part.rows.map((row) => ({ ...row, parentLine: line }))
        : part.rows
    );
    if (!drawn) return { drawn: false, rows: below };
    if (own && kind !== undefined && counted.includes(kind)) matched.add(node.id);
    if (placing) context.add(node.id);
    return { drawn: true, rows: [{ ...node, children: below, held: heldBy(below) }] };
  };
  const top = root.children.flatMap((child) => lift(child).rows);
  return {
    context,
    filtering: true,
    matches: matched.size,
    root: { ...root, children: top, held: heldBy(top) },
    rootRow: false,
  };
}

export interface PresetSignal {
  readonly count: number;
  readonly flag?: { readonly count: number; readonly word: keyof typeof FILTER_SIGNAL_WORDS };
  readonly unit?: keyof typeof FILTER_SIGNAL_WORDS;
}

function countOf(root: TreeNode, type: NodeType, counts: (node: TreeNode) => boolean): number {
  const found = new Set<string>();
  const walk = (node: TreeNode): void => {
    if (kindOf(node) === type && counts(node)) found.add(node.id);
    for (const child of node.children) walk(child);
  };
  walk(root);
  return found.size;
}

export function filterSignals(
  root: TreeNode,
  query: string
): Readonly<Record<Filter, PresetSignal>> {
  const view = (filter: Filter) => presetView(root, filter, query);
  const verification = view("verification");
  const decisions = view("decisions");
  const failing = countOf(verification.root, "check", (node) => node.state === "failed");
  const toReview = countOf(decisions.root, "decision", (node) => node.waiting);
  return {
    decisions: {
      count: decisions.matches,
      ...(toReview === 0 ? {} : { flag: { count: toReview, word: "to_review" } }),
    },
    plan: { count: view("plan").matches, unit: "steps" },
    spec: { count: view("spec").matches },
    verification: {
      count: verification.matches,
      ...(failing === 0 ? {} : { flag: { count: failing, word: "failing" } }),
    },
  };
}
