import type { CheckResult, DisplayTree } from "@legion/contracts";
import type {
  LensFindingRead,
  LensRead,
  ReasoningAuthor,
  RiskRead,
} from "@legion/contracts/dispatch-api-v2";
import { compareTimestamps, isTimestamp } from "../../../lib/timestamps";
import type { ConversationNode, TreeReading } from "../conversation-wire";
import { readNode } from "../read-node";
import { rowIdOf } from "../row-id";

export type AnalysisKind = "lens" | "finding" | "risk" | "reading" | "result";

export type Analysis =
  | { readonly kind: "lens"; readonly lens: LensRead }
  | { readonly kind: "finding"; readonly finding: LensFindingRead }
  | { readonly kind: "risk"; readonly risk: RiskRead }
  | { readonly kind: "reading"; readonly reading: TreeReading }
  | { readonly kind: "result"; readonly result: CheckResult };

interface AnalysisNode extends ConversationNode {
  readonly analysis: Analysis;
}

type Parent = ConversationNode["parent"];

interface Made {
  readonly author: ReasoningAuthor | null;
  readonly at: string | null;
  readonly state: ConversationNode["state"];
  readonly text: string;
  readonly tree: DisplayTree | undefined;
  readonly visibility: ConversationNode["visibility"];
}

const DISPATCH = "dispatch://";

function analysisNodeId(kind: AnalysisKind, address: string): string {
  const path = address.startsWith(DISPATCH) ? address.slice(DISPATCH.length) : address;
  return path.startsWith(`${kind}/`) ? path.slice(kind.length + 1) : path;
}

export function analysisRowId(kind: AnalysisKind, address: string): string {
  return rowIdOf(kind, analysisNodeId(kind, address));
}

function isAnalysisNode(node: ConversationNode): node is AnalysisNode {
  return "analysis" in node && typeof node.analysis === "object" && node.analysis !== null;
}

export function analysisOf(node: ConversationNode): Analysis | undefined {
  return isAnalysisNode(node) ? node.analysis : undefined;
}

export function analysisAddress(analysis: Analysis): string {
  switch (analysis.kind) {
    case "lens":
      return analysis.lens.address;
    case "finding":
      return analysis.finding.address;
    case "risk":
      return analysis.risk.address;
    case "reading":
      return analysis.reading.address;
    case "result":
      return `${DISPATCH}result/${analysis.result.id}`;
  }
}

function shown<Item extends { readonly address: string; readonly state: string }>(
  items: readonly Item[] | null | undefined
): readonly Item[] {
  if (!Array.isArray(items)) return [];
  return items.filter((item) => typeof item.address === "string" && item.state !== "gone");
}

export function parentOf(node: ConversationNode): NonNullable<Parent> {
  return {
    first_line: node.text.split("\n")[0] ?? "",
    id: node.id,
    kind: node.kind,
    supertag: node.supertag,
  };
}

export function nodeOf(
  kind: AnalysisKind,
  address: string,
  parent: Parent,
  analysis: Analysis,
  made: Made
): AnalysisNode {
  return {
    analysis,
    attributes: {},
    author:
      made.author === null || typeof made.author !== "object"
        ? []
        : [{ id: made.author.id, kind: made.author.kind === "person" ? "user" : "session" }],
    child_count: 0,
    id: analysisNodeId(kind, address),
    kind,
    made_at: made.at,
    parent,
    rank: null,
    role: "tree",
    state: made.state,
    supertag: kind,
    text: made.text,
    ...(made.tree === undefined ? {} : { text_tree: made.tree }),
    visibility: made.visibility,
  };
}

function lensNode(lens: LensRead, parent: Parent): AnalysisNode {
  return nodeOf(
    "lens",
    lens.address,
    parent,
    { kind: "lens", lens },
    {
      at: lens.created_at,
      author: lens.author,
      state: lens.state,
      text: lens.verdict ?? "",
      tree: lens.verdict === null ? undefined : lens.verdict_tree,
      visibility: lens.visibility,
    }
  );
}

function findingNode(finding: LensFindingRead, parent: Parent): AnalysisNode {
  return nodeOf(
    "finding",
    finding.address,
    parent,
    { finding, kind: "finding" },
    {
      at: null,
      author: null,
      state: finding.state,
      text: finding.text,
      tree: finding.text_tree,
      visibility: finding.visibility,
    }
  );
}

function riskNode(risk: RiskRead, parent: Parent): AnalysisNode {
  return nodeOf(
    "risk",
    risk.address,
    parent,
    { kind: "risk", risk },
    {
      at: null,
      author: null,
      state: risk.state,
      text: risk.heading,
      tree: risk.heading_tree,
      visibility: risk.visibility,
    }
  );
}

function readingNodes(ask: ConversationNode): readonly AnalysisNode[] {
  if (ask.kind !== "ask" || readNode(ask).answer === undefined) return [];
  return shown(ask.readings).map((reading) =>
    nodeOf(
      "reading",
      reading.address,
      parentOf(ask),
      { kind: "reading", reading },
      {
        at: reading.created_at,
        author: reading.author,
        state: reading.state,
        text: reading.text,
        tree: reading.text_tree,
        visibility: "project",
      }
    )
  );
}

interface Held {
  readonly nodes: Map<string, ConversationNode>;
  readonly joined: Map<ConversationNode, ConversationNode>;
}

function joinedNode(kept: ConversationNode, made: AnalysisNode): AnalysisNode {
  const { text_tree: _tree, ...place } = kept;
  const words = made.text === "" ? kept : made;
  return {
    ...place,
    analysis: made.analysis,
    author: made.author.length > 0 ? made.author : kept.author,
    made_at: made.made_at ?? kept.made_at,
    state: made.state,
    text: words.text,
    ...(words.text_tree === undefined ? {} : { text_tree: words.text_tree }),
    visibility: made.visibility,
  };
}

function taken(held: Held, node: AnalysisNode): boolean {
  const kept = held.nodes.get(node.id);
  if (kept === undefined) {
    held.nodes.set(node.id, node);
    return true;
  }
  if (!isAnalysisNode(kept)) {
    const joined = joinedNode(kept, node);
    held.nodes.set(node.id, joined);
    held.joined.set(kept, joined);
  }
  return false;
}

function lensNodes(
  lenses: readonly LensRead[] | null | undefined,
  host: ConversationNode | null,
  held: Held
): AnalysisNode[] {
  const listed = shown(lenses);
  const holders = new Set<string>();
  for (const lens of listed) {
    holders.add(lens.address);
    for (const finding of shown(lens.findings)) holders.add(finding.address);
    for (const risk of shown(lens.risks)) holders.add(risk.address);
  }
  const under = new Map<string | null, LensRead[]>();
  for (const lens of listed) {
    const { on } = lens;
    const above = on !== null && on !== lens.address && holders.has(on) ? on : null;
    const standing = under.get(above) ?? [];
    standing.push(lens);
    under.set(above, standing);
  }
  const made: AnalysisNode[] = [];
  const placed = new Set<string>();
  const add = (node: AnalysisNode): Parent => {
    if (taken(held, node)) made.push(node);
    const kept = held.nodes.get(node.id);
    return kept === undefined ? null : parentOf(kept);
  };
  const walk = (above: string | null, parent: Parent): void => {
    for (const lens of under.get(above) ?? []) {
      if (placed.has(lens.address)) continue;
      placed.add(lens.address);
      const here = add(lensNode(lens, parent));
      for (const finding of shown(lens.findings)) {
        walk(finding.address, add(findingNode(finding, here)));
      }
      for (const risk of shown(lens.risks)) walk(risk.address, add(riskNode(risk, here)));
      walk(lens.address, here);
    }
  };
  walk(null, host === null ? null : parentOf(host));
  return made;
}

function isRoot(node: ConversationNode, keys: ReadonlySet<string>): boolean {
  const { parent } = node;
  if (parent === null || parent.kind === "issue") return true;
  const above = rowIdOf(parent.kind, parent.id);
  return above === rowIdOf(node.kind, node.id) || !keys.has(above);
}

function byTime(
  nodes: readonly ConversationNode[],
  top: readonly AnalysisNode[]
): ConversationNode[] {
  const keys = new Set(nodes.map((node) => rowIdOf(node.kind, node.id)));
  const seen = new Set<string>();
  const placed: ConversationNode[] = [];
  let next = 0;
  for (const node of nodes) {
    const key = rowIdOf(node.kind, node.id);
    const at = node.made_at;
    if (!seen.has(key) && isRoot(node, keys) && at !== null && isTimestamp(at)) {
      for (; next < top.length; next += 1) {
        const lens = top[next];
        const lensAt = lens?.made_at ?? null;
        if (lens === undefined || lensAt === null || !isTimestamp(lensAt)) break;
        if (compareTimestamps(lensAt, at) >= 0) break;
        placed.push(lens);
      }
    }
    seen.add(key);
    placed.push(node);
  }
  placed.push(...top.slice(next));
  return placed;
}

export function withAnalyses(
  nodes: readonly ConversationNode[],
  issueLenses?: readonly LensRead[] | null
): readonly ConversationNode[] {
  const held: Held = { joined: new Map(), nodes: new Map() };
  for (const node of nodes) if (!held.nodes.has(node.id)) held.nodes.set(node.id, node);
  const made: AnalysisNode[] = [];
  for (const node of nodes) {
    made.push(...lensNodes(node.lenses, node, held));
    made.push(...readingNodes(node).filter((reading) => taken(held, reading)));
  }
  const onIssue = lensNodes(issueLenses, null, held);
  if (made.length === 0 && onIssue.length === 0 && held.joined.size === 0) return nodes;
  const kept = nodes.map((node) => held.joined.get(node) ?? node);
  const top = onIssue.filter((node) => node.parent === null);
  const under = onIssue.filter((node) => node.parent !== null);
  return [...byTime(kept, top), ...made, ...under];
}
