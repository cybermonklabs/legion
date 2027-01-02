import type { Actor, CheckBlock, DisplayTree, RequirementCoverage } from "@legion/contracts";

export interface ServingCheck {
  readonly address: string;
  readonly issue: string;
  readonly text: string;
  readonly text_tree?: DisplayTree;
  readonly author?: readonly Actor[];
  readonly made_at?: string;
  readonly state: string;
  readonly revision?: string;
  readonly serves?: readonly string[];
  readonly attributes?: Readonly<Record<string, string>>;
  readonly parent?: string;
}

export type ServedStatement = RequirementCoverage & {
  readonly served_by_descendants?: readonly ServingCheck[];
};

export interface IssueChecks {
  readonly issue: string;
  readonly checks: readonly CheckBlock[];
}

export interface StatementChecks {
  readonly statement: ServedStatement;
  readonly own: readonly CheckBlock[];
  readonly below: readonly IssueChecks[];
  readonly count: number;
}

export function issuesNamedBelow(
  statements: readonly ServedStatement[],
  read: ReadonlySet<string>
): string[] {
  const named = new Set<string>();
  for (const statement of statements) {
    for (const serving of statement.served_by_descendants ?? []) {
      if (!read.has(serving.issue)) named.add(serving.issue);
    }
  }
  return [...named];
}

export function placeChecks(
  statements: readonly ServedStatement[],
  own: readonly CheckBlock[],
  children: readonly IssueChecks[],
  standing: ReadonlyMap<string, readonly CheckBlock[]>
): StatementChecks[] {
  const placed: StatementChecks[] = [];
  for (const statement of statements) {
    const mine = own.filter((check) => check.serves?.includes(statement.ref));
    const below = new Map<string, CheckBlock[]>();
    const seen = new Set<string>();
    const add = (issue: string, check: CheckBlock) => {
      if (seen.has(check.ref)) return;
      seen.add(check.ref);
      below.set(issue, [...(below.get(issue) ?? []), check]);
    };
    for (const child of children) {
      for (const check of child.checks) {
        if (check.serves?.includes(statement.ref)) add(child.issue, check);
      }
    }
    for (const serving of statement.served_by_descendants ?? []) {
      const check = standing.get(serving.issue)?.find((one) => one.ref === serving.address);
      if (check !== undefined) add(serving.issue, check);
    }
    const count = mine.length + seen.size;
    if (count > 0) {
      placed.push({
        below: [...below].map(([issue, checks]) => ({ checks, issue })),
        count,
        own: mine,
        statement,
      });
    }
  }
  return placed;
}
