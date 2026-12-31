import { type AssembledTree, answerRowId, rowIdOf, type TreeRow } from "../assemble";
import type { NodeState } from "../conversation-wire";

const STANDING: ReadonlySet<NodeState> = new Set(["live", "proposed", "settled"]);

const NODE_ADDRESS = /^dispatch:\/\/(?:[A-Z][A-Z0-9]*-\d+\/)?([a-z_]+)\/([^/?#\s]+)$/;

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
  readonly key: string;
  readonly source: string | null;
  readonly requirements: readonly string[];
}

export function specGroups(tree: AssembledTree): readonly SpecGroup[] {
  const groups: { key: string; source: string | null; requirements: string[] }[] = [];
  const groupsOf = new Map<string | null, number>();
  for (const row of rowsOf(tree, "requirement")) {
    const last = groups.at(-1);
    if (last !== undefined && last.source === row.parent) {
      last.requirements.push(row.id);
      continue;
    }
    const nth = (groupsOf.get(row.parent) ?? 0) + 1;
    groupsOf.set(row.parent, nth);
    groups.push({ key: `${row.parent ?? ""} ${nth}`, requirements: [row.id], source: row.parent });
  }
  return groups;
}

export interface VerificationEntry {
  readonly requirement: string;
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
  readonly requirements: readonly string[];
}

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
      const led = ledTo.get(source);
      if (led === undefined) ledTo.set(source, [row.id]);
      else led.push(row.id);
    }
  }
  return rowsOf(tree, "question")
    .filter((row) => row.node.answer !== undefined && tree.rows.has(answerRowId(row.id)))
    .map((row) => {
      const answer = answerRowId(row.id);
      return { answer, question: row.id, requirements: ledTo.get(answer) ?? [] };
    });
}
