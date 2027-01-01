import type { CheckBlock } from "../../../api/types";
import {
  checkStanding,
  namedCommit,
  newestFirst,
  standsAsEvidence,
  standsAtBasis,
  stateAtCommit,
  statementState,
} from "../../verification/check-state";
import { isCheck, isStatement, type TreeNode } from "../issue-tree";
import type { CheckState, StatementState } from "../page-words";

export const STATEMENT_STATES: readonly StatementState[] = ["met", "not_met", "unknown"];

export interface CheckReading {
  readonly atBasis: boolean;
  readonly atCommit?: CheckState;
  readonly earlier: readonly TreeNode[];
  readonly latest?: TreeNode;
  readonly standsOn?: string;
  readonly node: TreeNode;
  readonly state?: CheckState;
}

export interface StatementReading {
  readonly checks: readonly CheckReading[];
  readonly node: TreeNode;
  readonly state: StatementState;
}

export interface VerificationReading {
  readonly commit?: string;
  readonly covered: number;
  readonly loose: readonly CheckReading[];
  readonly others: readonly TreeNode[];
  readonly statements: readonly StatementReading[];
}

export function verificationReading({
  checks,
  view,
}: {
  readonly checks: readonly CheckBlock[];
  readonly view: TreeNode;
}): VerificationReading {
  const commit = namedCommit(checks);
  const read = checkReader(checks, commit);
  const statements = view.children.filter(isStatement).map((node): StatementReading => {
    const readings = node.children.filter(isCheck).map(read);
    return { checks: readings, node, state: statementState(readings) };
  });
  return {
    ...(commit === undefined ? {} : { commit }),
    covered: statements.filter((statement) => carriesCheck(statement.node, statement.checks))
      .length,
    loose: view.children.filter(isCheck).map(read),
    others: view.children.filter((node) => !isStatement(node) && !isCheck(node)),
    statements,
  };
}

function carriesCheck(node: TreeNode, checks: readonly CheckReading[]): boolean {
  return checks.length > 0 || (node.counts?.checks ?? 0) > 0;
}

export interface StatementStanding {
  readonly covered: boolean;
  readonly state: StatementState;
}

export function statementStandings(
  root: TreeNode,
  checks: readonly CheckBlock[]
): ReadonlyMap<string, StatementStanding> {
  const read = checkReader(checks, namedCommit(checks));
  const standings = new Map<string, StatementStanding>();
  const walk = (node: TreeNode): void => {
    if (isStatement(node) && !standings.has(node.id)) {
      const readings = node.children.filter(isCheck).map(read);
      standings.set(node.id, {
        covered: carriesCheck(node, readings),
        state: statementState(readings),
      });
    }
    for (const child of node.children) walk(child);
  };
  walk(root);
  return standings;
}

export function statementCounts(
  statements: readonly StatementReading[]
): Readonly<Record<StatementState, number>> {
  const counts: Record<StatementState, number> = { met: 0, not_met: 0, unknown: 0 };
  for (const statement of statements) counts[statement.state] += 1;
  return counts;
}

function checkReader(
  checks: readonly CheckBlock[],
  commit: string | undefined
): (node: TreeNode) => CheckReading {
  const blocks = new Map(
    checks.filter((check) => check.ref !== "").map((check) => [check.ref, check])
  );
  return (node) => checkReading(node, blocks.get(node.reference ?? ""), commit);
}

function checkReading(
  node: TreeNode,
  block: CheckBlock | undefined,
  commit: string | undefined
): CheckReading {
  if (block === undefined) return { atBasis: false, earlier: [], node };
  const standing = checkStanding(block);
  const { state, stands } = standing;
  const atBasis = stands !== undefined && standsAtBasis(stands);
  const deciding = block.when === "after_merge" && atBasis ? stands : undefined;
  const results = newestFirst(block.results ?? []);
  const latest = deciding ?? results.find(standsAsEvidence) ?? results[0];
  const resultNodes = new Map(
    node.children.filter((child) => child.type === "result").map((child) => [child.id, child])
  );
  const drawnResult = latest === undefined ? undefined : resultNodes.get(latest.id);
  return {
    atBasis,
    atCommit: stateAtCommit(standing, commit),
    earlier: results.flatMap((result) => {
      const held = resultNodes.get(result.id);
      return held === undefined || result.id === latest?.id ? [] : [held];
    }),
    ...(drawnResult === undefined ? {} : { latest: drawnResult }),
    node,
    ...(stands === undefined ? {} : { standsOn: stands.id }),
    state,
  };
}
