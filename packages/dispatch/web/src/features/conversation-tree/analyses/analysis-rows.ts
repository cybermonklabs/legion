import type { DisplayTree } from "@legion/contracts";
import type {
  LensFindingRead,
  LensRead,
  ReasoningAuthor,
  RiskRead,
} from "@legion/contracts/dispatch-api-v2";
import { compareTimestamps, isTimestamp } from "../../../lib/timestamps";
import type { ConversationNode, TreeReading } from "../conversation-wire";
import { rowIdOf } from "../row-id";

export type AnalysisKind = "lens" | "finding" | "risk" | "reading";

export type Analysis =
  | { readonly kind: "lens"; readonly lens: LensRead }
  | { readonly kind: "finding"; readonly finding: LensFindingRead }
  | { readonly kind: "risk"; readonly risk: RiskRead }
  | { readonly kind: "reading"; readonly reading: TreeReading };

export interface AnalysisDraft {
  readonly id: string;
  readonly kind: AnalysisKind;
  readonly node: ConversationNode;
  readonly parent: string | null;
  readonly address: string;
  readonly analysis: Analysis;
}

interface Made {
  readonly author: ReasoningAuthor | null;
  readonly at: string | null;
  readonly state: ConversationNode["state"];
  readonly text: string;
  readonly tree: DisplayTree | undefined;
  readonly visibility: ConversationNode["visibility"];
}

const DISPATCH = "dispatch://";

const NO_LENSES: readonly LensRead[] = [];

const ISSUE_LENSES = new WeakMap<readonly ConversationNode[], readonly LensRead[]>();

function ownPath(kind: AnalysisKind, address: string): string {
  const path = address.startsWith(DISPATCH) ? address.slice(DISPATCH.length) : address;
  return path.startsWith(`${kind}/`) ? path.slice(kind.length + 1) : path;
}

export function analysisRowId(kind: AnalysisKind, address: string): string {
  return rowIdOf(kind, ownPath(kind, address).replaceAll(/[^\w-]/gu, "-"));
}

export function holdIssueLenses(
  nodes: readonly ConversationNode[],
  lenses: readonly LensRead[] | null | undefined
): readonly ConversationNode[] {
  if (Array.isArray(lenses) && lenses.length > 0) ISSUE_LENSES.set(nodes, lenses);
  return nodes;
}

export function issueLensesOf(nodes: readonly ConversationNode[]): readonly LensRead[] {
  return ISSUE_LENSES.get(nodes) ?? NO_LENSES;
}

function shown<Item extends { readonly address: string; readonly state: string }>(
  items: readonly Item[] | null | undefined
): readonly Item[] {
  if (!Array.isArray(items)) return [];
  return items.filter((item) => typeof item.address === "string" && item.state !== "gone");
}

function draftOf(
  kind: AnalysisKind,
  address: string,
  parent: string | null,
  analysis: Analysis,
  made: Made
): AnalysisDraft {
  return {
    address,
    analysis,
    id: analysisRowId(kind, address),
    kind,
    node: {
      attributes: {},
      author:
        made.author === null || typeof made.author !== "object"
          ? []
          : [{ id: made.author.id, kind: made.author.kind === "person" ? "user" : "session" }],
      child_count: 0,
      id: ownPath(kind, address),
      kind,
      made_at: made.at,
      parent: null,
      rank: null,
      role: "tree",
      state: made.state,
      supertag: kind,
      text: made.text,
      ...(made.tree === undefined ? {} : { text_tree: made.tree }),
      visibility: made.visibility,
    },
    parent,
  };
}

function lensDraft(lens: LensRead, parent: string | null): AnalysisDraft {
  return draftOf(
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

function findingDraft(finding: LensFindingRead, parent: string): AnalysisDraft {
  return draftOf(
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

function riskDraft(risk: RiskRead, parent: string): AnalysisDraft {
  return draftOf(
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

export function readingDrafts(
  readings: readonly TreeReading[] | null | undefined,
  answerRow: string
): readonly AnalysisDraft[] {
  return shown(readings).map((reading) =>
    draftOf(
      "reading",
      reading.address,
      answerRow,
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

export function lensDrafts(
  lenses: readonly LensRead[] | null | undefined,
  host: string | null
): readonly AnalysisDraft[] {
  const listed = shown(lenses);
  const holders = new Map<string, string>();
  for (const lens of listed) {
    holders.set(lens.address, analysisRowId("lens", lens.address));
    for (const finding of shown(lens.findings)) {
      holders.set(finding.address, analysisRowId("finding", finding.address));
    }
    for (const risk of shown(lens.risks)) {
      holders.set(risk.address, analysisRowId("risk", risk.address));
    }
  }
  const under = new Map<string | null, LensRead[]>();
  for (const lens of listed) {
    const above = lens.on === null ? undefined : holders.get(lens.on);
    const parent = above === undefined || above === holders.get(lens.address) ? host : above;
    const held = under.get(parent) ?? [];
    held.push(lens);
    under.set(parent, held);
  }
  const drafts: AnalysisDraft[] = [];
  const placed = new Set<string>();
  const walk = (parent: string | null): void => {
    for (const lens of under.get(parent) ?? []) {
      const made = lensDraft(lens, parent);
      if (placed.has(made.id)) continue;
      placed.add(made.id);
      drafts.push(made);
      for (const finding of shown(lens.findings)) {
        const found = findingDraft(finding, made.id);
        drafts.push(found);
        walk(found.id);
      }
      for (const risk of shown(lens.risks)) {
        const held = riskDraft(risk, made.id);
        drafts.push(held);
        walk(held.id);
      }
      walk(made.id);
    }
  };
  walk(host);
  return drafts;
}

export function placeByTime(
  roots: readonly string[],
  madeAt: (id: string) => string | null,
  top: readonly AnalysisDraft[]
): string[] {
  const placed: string[] = [];
  let next = 0;
  for (const id of roots) {
    const at = madeAt(id);
    while (next < top.length && at !== null && isTimestamp(at)) {
      const lensAt = top[next]?.node.made_at ?? null;
      if (lensAt === null || !isTimestamp(lensAt) || compareTimestamps(lensAt, at) >= 0) break;
      placed.push(top[next]?.id ?? "");
      next += 1;
    }
    placed.push(id);
  }
  for (const made of top.slice(next)) placed.push(made.id);
  return placed;
}
