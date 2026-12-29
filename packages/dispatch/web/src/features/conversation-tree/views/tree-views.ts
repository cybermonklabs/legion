import { type AssembledTree, answerRowId, rowIdOf, type TreeRow } from "../assemble";
import type { NodeState } from "../conversation-wire";

const STANDING: ReadonlySet<NodeState> = new Set(["live", "proposed", "settled"]);

const NODE_ADDRESS = /^dispatch:\/\/(?:[A-Z][A-Z0-9]*-\d+\/)?([a-z_]+)\/([^/?#\s]+)$/;

/** A node the views draw: accepted, waiting or written by a person; never rejected or overtaken. An answer stands with its question. */
export function stands(tree: AssembledTree, row: TreeRow): boolean {
  if (row.kind !== "answer") return STANDING.has(row.state);
  const question = row.parent === null ? undefined : tree.rows.get(row.parent);
  return question !== undefined && STANDING.has(question.state);
}

function rowsOf(tree: AssembledTree, kind: TreeRow["kind"]): readonly TreeRow[] {
  const rows: TreeRow[] = [];
  for (const id of tree.order) {
    const row = tree.rows.get(id);
    if (row?.kind === kind && stands(tree, row)) rows.push(row);
  }
  return rows;
}

function sourceRowOf(tree: AssembledTree, address: string): string | undefined {
  const exact = tree.byAddress.get(address);
  if (exact !== undefined) return exact;
  const match = NODE_ADDRESS.exec(address);
  if (match === null) return undefined;
  const row = rowIdOf(match[1] ?? "", match[2] ?? "");
  const answer = answerRowId(row);
  if (tree.rows.has(answer)) return answer;
  return tree.rows.has(row) ? row : undefined;
}

/** The rows a requirement names as further answers that informed it, beside its parent: each once, standing, in the order it names them. */
export function furtherSources(tree: AssembledTree, row: TreeRow): readonly string[] {
  const named = "informed_by" in row.node ? row.node.informed_by : undefined;
  if (!Array.isArray(named)) return [];
  const found: string[] = [];
  for (const address of named) {
    if (typeof address !== "string") continue;
    const id = sourceRowOf(tree, address);
    if (id === undefined || id === row.id || id === row.parent || found.includes(id)) continue;
    const source = tree.rows.get(id);
    if (source !== undefined && stands(tree, source)) found.push(id);
  }
  return found;
}

export interface SpecGroup {
  /** The row whose words caused the requirements, or null for requirements at the root. */
  readonly source: string | null;
  readonly requirements: readonly string[];
}

/** The standing requirements in the tree's order; neighbours caused by the same words share one group. */
export function specGroups(tree: AssembledTree): readonly SpecGroup[] {
  const groups: { source: string | null; requirements: string[] }[] = [];
  for (const row of rowsOf(tree, "requirement")) {
    const last = groups.at(-1);
    if (last !== undefined && last.source === row.parent) last.requirements.push(row.id);
    else groups.push({ requirements: [row.id], source: row.parent });
  }
  return groups;
}

export interface VerificationEntry {
  readonly requirement: string;
  /** The standing checks that serve the requirement or stand under it, in the tree's order. */
  readonly checks: readonly string[];
}

export function verificationEntries(tree: AssembledTree): readonly VerificationEntry[] {
  const checksOf = new Map<string, string[]>();
  const add = (requirement: string, check: string): void => {
    const checks = checksOf.get(requirement) ?? [];
    if (!checks.includes(check)) checks.push(check);
    checksOf.set(requirement, checks);
  };
  for (const check of rowsOf(tree, "check")) {
    for (const address of check.node.serves ?? []) {
      const served = tree.byAddress.get(address);
      if (served !== undefined) add(served, check.id);
    }
    if (check.parent !== null && tree.rows.get(check.parent)?.kind === "requirement") {
      add(check.parent, check.id);
    }
  }
  return rowsOf(tree, "requirement").map((row) => ({
    checks: checksOf.get(row.id) ?? [],
    requirement: row.id,
  }));
}

export interface DecisionEntry {
  readonly question: string;
  readonly answer: string;
  /** The standing requirements the answer caused or informed, in the tree's order. */
  readonly requirements: readonly string[];
}

/** The nearest answer above a row, through rejected proposals, replies and other requirements. */
function answerAbove(tree: AssembledTree, row: TreeRow): string | null {
  for (let up = row.parent; up !== null; up = tree.rows.get(up)?.parent ?? null) {
    if (tree.rows.get(up)?.kind === "answer") return up;
  }
  return null;
}

export function decisionEntries(tree: AssembledTree): readonly DecisionEntry[] {
  const requirements = rowsOf(tree, "requirement");
  const ledTo = new Map<string, string[]>();
  for (const row of requirements) {
    for (const source of new Set([answerAbove(tree, row), ...furtherSources(tree, row)])) {
      if (source === null) continue;
      ledTo.set(source, [...(ledTo.get(source) ?? []), row.id]);
    }
  }
  return rowsOf(tree, "question")
    .filter((row) => row.node.answer !== undefined && tree.rows.has(answerRowId(row.id)))
    .map((row) => {
      const answer = answerRowId(row.id);
      return { answer, question: row.id, requirements: ledTo.get(answer) ?? [] };
    });
}
