import { issueState } from "./throughput";

export interface DependencyRecord {
  issue_key: string;
  parent_key: string;
  blockers: [issue: string, status: string][];
  has_blockers: 0 | 1;
}

export interface Prerequisite {
  issue: string;
  status: string | null;
  inScope: boolean;
}

export interface IssueWait {
  issue: string;
  parent: string | null;
  waitsFor: Prerequisite[];
}

export interface OpenDependencies {
  blockedCount: number;
  prerequisiteCount: number;
  waiting: IssueWait[];
  parentEdges: { issue: string; parent: string }[];
  longestChain: string[] | null;
  cycle: string[] | null;
  missingIssueKeys: string[];
}

function traceChain(graph: ReadonlyMap<string, string[]>) {
  const parents = new Map<string, string[]>();
  const remaining = new Map<string, number>();
  const best = new Map<string, { length: number; next: string | null }>();
  for (const [issue, waitsFor] of graph) {
    remaining.set(issue, waitsFor.length);
    for (const blocker of waitsFor) {
      if (!remaining.has(blocker)) remaining.set(blocker, 0);
      const users = parents.get(blocker) ?? [];
      users.push(issue);
      parents.set(blocker, users);
    }
  }
  const ready = [...remaining].filter(([, count]) => count === 0).map(([issue]) => issue);
  let longest = { issue: "", length: 1 };
  for (const issue of ready) {
    const length = best.get(issue)?.length ?? 1;
    if (
      length > longest.length ||
      (length === longest.length && length > 1 && issue < longest.issue)
    ) {
      longest = { issue, length };
    }
    for (const user of parents.get(issue) ?? []) {
      const previous = best.get(user);
      if (
        !previous ||
        length + 1 > previous.length ||
        (length + 1 === previous.length && issue < (previous.next ?? ""))
      ) {
        best.set(user, { length: length + 1, next: issue });
      }
      const count = (remaining.get(user) ?? 1) - 1;
      remaining.set(user, count);
      if (count === 0) ready.push(user);
    }
  }
  const stuck = [...remaining].find(([, count]) => count > 0)?.[0];
  if (stuck) {
    const path: string[] = [];
    const visited = new Map<string, number>();
    let issue = stuck;
    for (;;) {
      const start = visited.get(issue);
      if (start !== undefined) return { longestChain: null, cycle: [...path.slice(start), issue] };
      visited.set(issue, path.length);
      path.push(issue);
      const next = graph.get(issue)?.find((key) => (remaining.get(key) ?? 0) > 0);
      if (!next) throw new Error("An unresolved dependency has no recorded successor.");
      issue = next;
    }
  }
  const chain: string[] = [];
  for (let issue: string | null = longest.issue; issue; issue = best.get(issue)?.next ?? null)
    chain.push(issue);
  return { longestChain: chain, cycle: null };
}

export function openDependencies(
  scope: ReadonlyMap<string, string>,
  records: readonly DependencyRecord[]
): OpenDependencies {
  const snapshots = new Map(records.map((row) => [row.issue_key, row]));
  const waiting: IssueWait[] = [];
  const parentEdges: OpenDependencies["parentEdges"] = [];
  const missingIssueKeys: string[] = [];
  const graph = new Map<string, string[]>();
  const prerequisites = new Set<string>();
  for (const issue of [...scope.keys()].sort()) {
    const record = snapshots.get(issue);
    const parent = record?.parent_key || null;
    if (parent) parentEdges.push({ issue, parent });
    if (issueState(scope.get(issue) ?? "") !== "open") continue;
    if (!record?.has_blockers) {
      missingIssueKeys.push(issue);
      continue;
    }
    const waitsFor: Prerequisite[] = [];
    const confirmed: string[] = [];
    for (const [blocker, projectedStatus] of new Map(record.blockers)) {
      const recorded = scope.get(blocker) ?? projectedStatus;
      const status = recorded && recorded !== "unknown" ? recorded : null;
      if (status !== null && issueState(status) !== "open") continue;
      waitsFor.push({ issue: blocker, status, inScope: scope.has(blocker) });
      if (status !== null) {
        confirmed.push(blocker);
        prerequisites.add(blocker);
      }
    }
    if (confirmed.length) graph.set(issue, confirmed);
    if (waitsFor.length) waiting.push({ issue, parent, waitsFor });
  }
  return {
    blockedCount: graph.size,
    prerequisiteCount: prerequisites.size,
    waiting,
    parentEdges,
    ...traceChain(graph),
    missingIssueKeys,
  };
}
