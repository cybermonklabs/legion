import type { CheckBlock, IssueCheckResults } from "@legion/contracts";
import { type QueryObserverResult, useQueries } from "@tanstack/react-query";
import { useMemo } from "react";
import { canReadAgain } from "../../api/client";
import { standingResultsQuery } from "../../api/queries";
import type { AssembledTree } from "./assemble";
import { type ChildChecks, stands } from "./views/tree-views";

export interface ChildStanding {
  readonly checks: ChildChecks | undefined;
  readonly pending: boolean;
  readonly errors: readonly Error[];
  readonly retry: () => void;
}

interface ChildRead {
  readonly checks: readonly CheckBlock[] | undefined;
  readonly error: Error | null;
  readonly refetch: () => unknown;
}

const NO_ISSUES: readonly string[] = [];

const NO_BLOCKS: readonly CheckBlock[] = [];

function childIssuesOf(tree: AssembledTree, issueKey: string): readonly string[] {
  const issues = new Set<string>();
  for (const id of tree.order) {
    const row = tree.rows.get(id);
    const issue = row?.node.issue;
    if (row?.kind !== "check" || issue === undefined || issue === issueKey) continue;
    if (stands(tree, row)) issues.add(issue);
  }
  return issues.size === 0 ? NO_ISSUES : [...issues];
}

function childReads(results: QueryObserverResult<IssueCheckResults>[]): readonly ChildRead[] {
  return results.map((result) => ({
    checks: result.data === undefined ? undefined : (result.data.checks ?? NO_BLOCKS),
    error: result.error,
    refetch: result.refetch,
  }));
}

export function useChildStanding(
  tree: AssembledTree,
  issueKey: string,
  reads: boolean,
  enabled: boolean
): ChildStanding {
  const issues = useMemo(
    () => (reads ? childIssuesOf(tree, issueKey) : NO_ISSUES),
    [issueKey, reads, tree]
  );
  const results = useQueries({
    combine: childReads,
    queries: issues.map((issue) => ({ ...standingResultsQuery(issue, true), enabled })),
  });
  return useMemo(() => {
    const checks = new Map<string, readonly CheckBlock[] | "unread" | "pending">();
    const failed: (ChildRead & { readonly error: Error })[] = [];
    for (const [at, read] of results.entries()) {
      const issue = issues[at];
      if (issue === undefined) continue;
      if (read.error !== null) {
        checks.set(issue, "unread");
        failed.push({ ...read, error: read.error });
      } else checks.set(issue, read.checks ?? "pending");
    }
    return {
      checks: issues.length === 0 ? undefined : checks,
      errors: failed.map((read) => read.error),
      pending: [...checks.values()].includes("pending"),
      retry: () => {
        for (const read of failed) if (canReadAgain(read.error)) void read.refetch();
      },
    };
  }, [issues, results]);
}
