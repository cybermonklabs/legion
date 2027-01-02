import { referenceSpans } from "@legion/contracts/reference-spans";

import { parseDispatchReference } from "../../refs/routes";
import { type AssembledTree, answerRowId, firstLineIn, type TreeRow } from "../assemble";
import { type NodeState, nodeAddress } from "../conversation-wire";
import { rowIdOf } from "../row-id";

const STANDING: ReadonlySet<NodeState> = new Set(["live", "proposed", "settled"]);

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
  const route = parseDispatchReference(address);
  if (route !== undefined && "id" in route) {
    const row = rowIdOf(route.kind, route.id);
    const answer = answerRowId(row);
    if (tree.rows.has(answer)) return answer;
    if (tree.rows.has(row)) return row;
  }
  return tree.order.find((id) => {
    const node = tree.rows.get(id)?.node;
    return node !== undefined && nodeAddress(node) === address;
  });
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

function citedAnswers(tree: AssembledTree, row: TreeRow): readonly string[] {
  const found: string[] = [];
  for (const { value } of referenceSpans(row.text, "dispatch://")) {
    const route = parseDispatchReference(value);
    if (route?.kind !== "ask" || !("id" in route)) continue;
    const answer = answerRowId(rowIdOf("ask", route.id));
    const decided = tree.rows.get(answer);
    if (decided !== undefined && stands(tree, decided) && !found.includes(answer))
      found.push(answer);
  }
  return found;
}

function decisionAbove(tree: AssembledTree, row: TreeRow): string | undefined {
  for (let up = row.parent; up !== null; ) {
    const above = tree.rows.get(up);
    if (above === undefined) return undefined;
    if (above.kind === "answer" || above.kind === "constraint") return above.id;
    if (above.kind === "question") {
      const answer = answerRowId(above.id);
      return tree.rows.has(answer) ? answer : undefined;
    }
    if (above.kind === "post" && above.person) return above.id;
    if (above.kind !== "post" && above.kind !== "requirement") return undefined;
    up = above.parent;
  }
  return undefined;
}

export function decisionsOf(tree: AssembledTree, row: TreeRow): readonly string[] {
  return decisionsWith(decisionAbove(tree, row), tree, row);
}

function decisionsWith(
  above: string | undefined,
  tree: AssembledTree,
  row: TreeRow
): readonly string[] {
  const further = [...furtherSources(tree, row), ...citedAnswers(tree, row)].filter(
    (id, at, all) => id !== above && all.indexOf(id) === at
  );
  return above === undefined ? further : [above, ...further];
}

export function besideOf(tree: AssembledTree, row: TreeRow): readonly string[] {
  return decisionsWith(decisionAbove(tree, row) ?? row.parent ?? undefined, tree, row);
}

export function decisionsNotAbove(tree: AssembledTree, row: TreeRow): readonly string[] {
  const above = new Set<string>();
  for (let up = row.parent; up !== null; up = tree.rows.get(up)?.parent ?? null) above.add(up);
  const named = new Set(furtherSources(tree, row));
  const cited = new Set(citedAnswers(tree, row));
  return decisionsOf(tree, row).filter((id) => {
    const decided = tree.rows.get(id);
    if (cited.has(id) && !named.has(id)) return false;
    return !above.has(id) && !(decided?.kind === "answer" && above.has(decided.parent ?? ""));
  });
}

export interface SpecGroup {
  readonly beside: readonly string[];
  readonly requirements: readonly string[];
}

export function specGroups(tree: AssembledTree): readonly SpecGroup[] {
  const groups: { beside: readonly string[]; requirements: string[] }[] = [];
  for (const row of rowsOf(tree, "requirement")) {
    const beside = besideOf(tree, row);
    const last = groups.at(-1);
    const same =
      last?.beside.length === beside.length && beside.every((id, at) => last.beside[at] === id);
    if (last !== undefined && same) last.requirements.push(row.id);
    else groups.push({ beside, requirements: [row.id] });
  }
  return groups;
}

export function rowWordsOf(tree: AssembledTree, max: number): ReadonlyMap<string, string> {
  const words = new Map<string, string>();
  for (const id of tree.order) {
    const row = tree.rows.get(id);
    if (row?.address === undefined) continue;
    if (row.kind !== "requirement" && row.kind !== "check") continue;
    words.set(row.address, firstLineIn(tree, row, max));
  }
  return words;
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

export interface PlanStep {
  readonly id: string;
  readonly serves: readonly string[];
}

export interface PlanEntry<Step extends PlanStep> {
  readonly requirement: string;
  readonly steps: readonly Step[];
}

export function planEntries<Step extends PlanStep>(
  tree: AssembledTree,
  steps: readonly Step[]
): readonly PlanEntry<Step>[] {
  const stepsOf = new Map<string, Step[]>();
  for (const step of steps) {
    for (const served of new Set(step.serves.map((address) => tree.byAddress.get(address)))) {
      if (served === undefined) continue;
      const under = stepsOf.get(served);
      if (under === undefined) stepsOf.set(served, [step]);
      else under.push(step);
    }
  }
  const entries = rowsOf(tree, "requirement").map((row) => ({
    requirement: row.id,
    steps: stepsOf.get(row.id) ?? [],
  }));
  return entries.some((entry) => entry.steps.length > 0) ? entries : [];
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
