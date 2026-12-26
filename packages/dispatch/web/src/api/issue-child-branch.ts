import type { IssueTreeRead } from "@legion/contracts/dispatch-api-v2";
import { useInfiniteQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "./client";
import type { RefreshTarget } from "./query-refresh";
import type { DispatchEvent, IssueChild } from "./types";

export const childBranchKey = ["issue-child-branch"] as const;

export interface ChildIssuePages {
  readonly items: IssueChild[] | undefined;
  readonly failed: boolean;
  readonly fetching: boolean;
  readonly more: boolean;
  readonly remaining: number | null;
  readonly next: () => Promise<unknown>;
  readonly retry: () => Promise<unknown>;
}

export function useChildIssuePages(owner: string, parent: string, enabled = true): ChildIssuePages {
  const query = useInfiniteQuery({
    enabled,
    queryKey: [...childBranchKey, parent, owner],
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam, signal }) => api.getIssueChildBranch(owner, parent, pageParam, signal),
    getNextPageParam: (page) => page.cursor ?? undefined,
  });
  const pages = query.data?.pages;
  const items = useMemo(() => {
    if (pages === undefined) return undefined;
    const unique = new Map<string, IssueChild>();
    for (const page of pages) {
      for (const node of page.nodes) {
        if (node.child != null) unique.set(node.child.key, node.child);
      }
    }
    return [...unique.values()];
  }, [pages]);
  return {
    items,
    failed: query.isError,
    fetching: query.isFetching,
    more: query.hasNextPage,
    remaining: pages?.at(-1)?.remaining ?? null,
    next: query.fetchNextPage,
    retry: query.isFetchNextPageError ? query.fetchNextPage : query.refetch,
  };
}

export function refreshChildIssuePages(event: DispatchEvent): RefreshTarget[] {
  const key = event.issue_key;
  if (
    key === null ||
    (event.type !== "issue.created" &&
      event.type !== "issue.updated" &&
      event.type !== "issue.closed" &&
      event.type !== "issue.claimed" &&
      event.type !== "issue.released")
  ) {
    return [];
  }
  // A move names the chain the issue now sits in, so the branch it left is in no list here.
  const changed = event.payload.changed;
  if (Array.isArray(changed) && changed.includes("parent")) return [{ queryKey: childBranchKey }];
  const ancestors = event.payload.ancestors;
  if (!Array.isArray(ancestors)) return [{ queryKey: childBranchKey }];
  const parents = new Set([
    key,
    ...ancestors.filter((item): item is string => typeof item === "string"),
  ]);
  const targets: RefreshTarget[] = [...parents].map((parent) => ({
    queryKey: [...childBranchKey, parent],
  }));
  if (event.type === "issue.updated" || event.type === "issue.closed") {
    targets.push({
      queryKey: childBranchKey,
      when: (data) =>
        (data as { pages: IssueTreeRead[] } | undefined)?.pages.some((page) =>
          page.nodes.some(({ child }) => child?.blockers?.some((blocker) => blocker.key === key))
        ) === true,
    });
  }
  return targets;
}
