import type { IssueTreeRead } from "@legion/contracts/dispatch-api-v2";
import { type QueryClient, useInfiniteQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "./client";
import type { RefreshTarget } from "./query-refresh";
import type { DispatchEvent, IssueChild, IssueDetails } from "./types";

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

function pagesHold(data: unknown, key: string): boolean {
  return (
    (data as { pages: IssueTreeRead[] } | undefined)?.pages.some((page) =>
      page.nodes.some(({ child }) => child?.key === key)
    ) === true
  );
}

// Older live removals name the former parent but not its ancestors. Ignore invalidated
// branches: they can still contain a child from an earlier move.
function formerChain(client: QueryClient, key: string): ReadonlySet<string> {
  const chain = new Set([key]);
  const branches = client.getQueryCache().findAll({ queryKey: childBranchKey });
  for (const item of chain) {
    const detail =
      client.getQueryState<IssueDetails>(["issue", item]) ??
      client.getQueryState<IssueDetails>(["issue", item, "full"]);
    const above = detail?.data?.parent;
    if (!detail?.isInvalidated && typeof above === "string") {
      chain.add(above);
      continue;
    }
    for (const branch of branches) {
      if (branch.state.isInvalidated) continue;
      const parent = branch.queryKey[childBranchKey.length];
      if (typeof parent !== "string" || chain.has(parent)) continue;
      const data = branch.state.data as { pages: IssueTreeRead[] } | undefined;
      let holds = pagesHold(data, item);
      if (!holds && data?.pages.at(-1)?.remaining) {
        // The issue read can identify a child on an unread page. Its departure still
        // changes the remaining count.
        const issue =
          client.getQueryState<IssueDetails>(["issue", parent]) ??
          client.getQueryState<IssueDetails>(["issue", parent, "full"]);
        if (!issue?.isInvalidated) {
          holds = issue?.data?.children?.some((child) => child.key === item) === true;
        }
      }
      if (!holds) continue;
      chain.add(parent);
      break;
    }
  }
  return chain;
}

export function refreshChildIssuePages(event: DispatchEvent): RefreshTarget[] {
  const key = event.issue_key;
  if (
    key === null ||
    (event.type !== "issue.created" &&
      event.type !== "issue.updated" &&
      event.type !== "issue.closed" &&
      event.type !== "child.removed" &&
      event.type !== "issue.claimed" &&
      event.type !== "issue.released")
  ) {
    return [];
  }
  // A move also emits child.removed on the former parent, including a move that closes
  // the child. No child page needs to contain the moved key for that event to reach us.
  const removed = event.type === "child.removed";
  const moved =
    (event.type === "issue.updated" || event.type === "issue.closed") &&
    event.payload.changed?.includes("parent") === true;
  const ancestors = Array.isArray(event.payload.ancestors) ? event.payload.ancestors : undefined;
  if (!removed && ancestors === undefined) return [{ queryKey: childBranchKey }];
  const parents = new Set([
    key,
    ...(ancestors ?? []).filter((item): item is string => typeof item === "string"),
  ]);
  const targets: RefreshTarget[] = [...parents].map((parent) => ({
    queryKey: [...childBranchKey, parent],
  }));
  if (moved || (removed && ancestors === undefined)) {
    let former: ReadonlySet<string> | undefined;
    targets.push({
      queryKey: childBranchKey,
      when: (data, query, client) => {
        if (client === undefined) return pagesHold(data, key);
        former ??= formerChain(client, key);
        const parent = query.queryKey[childBranchKey.length];
        return (
          (typeof parent === "string" && former.has(parent)) ||
          (former.size === 1 && !query.state.isInvalidated && pagesHold(data, key))
        );
      },
    });
  }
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
