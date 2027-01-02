import type { CheckBlock, CheckResult } from "@legion/contracts";
import {
  type CheckState,
  checkStanding,
  namedCommit,
  newestFirst,
  type StatementState,
  standsAsEvidence,
  stateAtCommit,
  statementState,
} from "../../../lib/check-state";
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
  const further = furtherSources(tree, row).filter((id) => id !== above);
  return above === undefined ? further : [above, ...further];
}

export function besideOf(tree: AssembledTree, row: TreeRow): readonly string[] {
  return decisionsWith(decisionAbove(tree, row) ?? row.parent ?? undefined, tree, row);
}

export function decisionsNotAbove(tree: AssembledTree, row: TreeRow): readonly string[] {
  const above = new Set<string>();
  for (let up = row.parent; up !== null; up = tree.rows.get(up)?.parent ?? null) above.add(up);
  return decisionsOf(tree, row).filter((id) => {
    const decided = tree.rows.get(id);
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
  readonly state: StatementState;
  readonly pending: boolean;
}

export interface CheckReading {
  readonly state: CheckState;
  readonly results: readonly CheckResult[];
  readonly shown?: CheckResult;
  readonly count: number;
  readonly block?: CheckBlock;
}

export interface ElsewhereEntry {
  readonly address: string;
  readonly checks: readonly string[];
}

export interface VerificationReading {
  readonly commit: string | undefined;
  readonly statements: readonly VerificationEntry[];
  readonly elsewhere: readonly ElsewhereEntry[];
  readonly loose: readonly string[];
  readonly checks: ReadonlyMap<string, CheckReading>;
}

const SERVING = new WeakMap<AssembledTree, ReadonlyMap<string, readonly string[]>>();

export function servingChecks(tree: AssembledTree): ReadonlyMap<string, readonly string[]> {
  const known = SERVING.get(tree);
  if (known !== undefined) return known;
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
  SERVING.set(tree, checksOf);
  return checksOf;
}

export type ChildChecks = ReadonlyMap<string, readonly CheckBlock[] | "unread" | "pending">;

const NO_RESULT: CheckReading = { count: 0, results: [], state: "no-result" };

const UNREAD: CheckReading = { count: 0, results: [], state: "unreadable" };

function readingOf(block: CheckBlock | undefined, commit: string | undefined): CheckReading {
  if (block === undefined) return NO_RESULT;
  const results = newestFirst(block.results ?? []);
  const standing = checkStanding(block);
  const shown = standing.stands ?? results.find(standsAsEvidence) ?? results[0];
  return {
    block,
    count: Math.max(block.result_count ?? 0, results.length),
    results,
    ...(shown === undefined ? {} : { shown }),
    state: stateAtCommit(standing, commit),
  };
}

interface Standing {
  readonly byRef: ReadonlyMap<string, CheckBlock>;
  readonly commit: string | undefined;
}

function standingOf(blocks: readonly CheckBlock[]): Standing {
  return { byRef: new Map(blocks.map((block) => [block.ref, block])), commit: namedCommit(blocks) };
}

function readVerification(
  tree: AssembledTree,
  blocks: readonly CheckBlock[],
  children: ChildChecks | undefined
): VerificationReading {
  const own = standingOf(blocks);
  const standings = new Map<string, Standing | "unread" | "pending">();
  for (const [issue, read] of children ?? []) {
    standings.set(issue, typeof read === "string" ? read : standingOf(read));
  }
  const checks = new Map<string, CheckReading>();
  const pending = new Set<string>();
  const checkRows = rowsOf(tree, "check");
  for (const row of checkRows) {
    const issue = row.node.issue;
    const standing = (issue === undefined ? undefined : standings.get(issue)) ?? own;
    if (standing === "unread") checks.set(row.id, UNREAD);
    else if (standing === "pending") pending.add(row.id);
    else {
      const block = row.address === undefined ? undefined : standing.byRef.get(row.address);
      checks.set(row.id, readingOf(block, standing.commit));
    }
  }
  const serving = servingChecks(tree);
  const served = new Set<string>();
  const statements = rowsOf(tree, "requirement").map((row) => {
    const ids = serving.get(row.id) ?? [];
    for (const id of ids) served.add(id);
    const states = ids.map((id) => ({ atCommit: (checks.get(id) ?? NO_RESULT).state }));
    return {
      checks: ids,
      pending: ids.some((id) => pending.has(id)),
      requirement: row.id,
      state: statementState(states),
    };
  });
  const elsewhere = new Map<string, string[]>();
  const loose: string[] = [];
  for (const { id } of checkRows) {
    const outside = (tree.rows.get(id)?.node.serves ?? []).filter(
      (address) => !tree.byAddress.has(address)
    );
    for (const address of new Set(outside))
      elsewhere.set(address, [...(elsewhere.get(address) ?? []), id]);
    if (!served.has(id) && outside.length === 0) loose.push(id);
  }
  return {
    checks,
    commit: own.commit,
    elsewhere: [...elsewhere].map(([address, ids]) => ({ address, checks: ids })),
    loose,
    statements,
  };
}

export function verificationEntries(
  tree: AssembledTree,
  blocks: readonly CheckBlock[],
  children?: ChildChecks
): VerificationReading {
  return readVerification(tree, blocks, children);
}

interface StatementReadings {
  readonly children: ChildChecks | undefined;
  readonly entries: ReadonlyMap<string, VerificationEntry>;
}

const STATEMENTS = new WeakMap<readonly CheckBlock[], WeakMap<AssembledTree, StatementReadings>>();

export function statementReadingOf(
  tree: AssembledTree,
  blocks: readonly CheckBlock[],
  id: string,
  children?: ChildChecks
): VerificationEntry | undefined {
  const byTree = STATEMENTS.get(blocks) ?? new WeakMap();
  STATEMENTS.set(blocks, byTree);
  let known = byTree.get(tree);
  if (known === undefined || known.children !== children) {
    const { statements } = readVerification(tree, blocks, children);
    known = { children, entries: new Map(statements.map((entry) => [entry.requirement, entry])) };
    byTree.set(tree, known);
  }
  return known.entries.get(id);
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
