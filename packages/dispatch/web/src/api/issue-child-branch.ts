import type { IssueTreeRead } from "@legion/contracts/dispatch-api-v2";
import {
  type InfiniteData,
  type Query,
  type QueryClient,
  useInfiniteQuery,
} from "@tanstack/react-query";
import { useMemo } from "react";

import { api } from "./client";
import { type RefreshTarget, refreshQueries } from "./query-refresh";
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

function issueState(client: QueryClient, key: string) {
  return (
    client.getQueryState<IssueDetails>(["issue", key]) ??
    client.getQueryState<IssueDetails>(["issue", key, "full"])
  );
}

function issueDetailKey(query: Query): string | undefined {
  const [, key, view] = query.queryKey;
  if (
    typeof key === "string" &&
    (query.queryKey.length === 2 ||
      (query.queryKey.length === 3 && view === "full") ||
      view === "coverage")
  ) {
    return key;
  }
}

// Older live removals name the former parent but not its ancestors. Ignore invalidated
// branches: they can still contain a child from an earlier move.
function formerChain(client: QueryClient, key: string): ReadonlySet<string> {
  const chain = new Set([key]);
  const branches = client.getQueryCache().findAll({ queryKey: childBranchKey });
  for (const item of chain) {
    const detail = issueState(client, item);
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
        const issue = issueState(client, parent);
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

function removeChildFromBranch(client: QueryClient, branch: Query, child: string): void {
  if (!pagesHold(branch.state.data, child)) return;
  const data = branch.state.data as InfiniteData<IssueTreeRead>;
  const stale = branch.state.isInvalidated;
  client.setQueryData<InfiniteData<IssueTreeRead>>(branch.queryKey, {
    ...data,
    pages: data.pages.map((page) => ({
      ...page,
      nodes: page.nodes.filter((node) => node.child?.key !== child),
    })),
  });
  if (stale) branch.invalidate();
}

export function removeCachedChildRow(
  client: QueryClient,
  event: Extract<DispatchEvent, { type: "child.removed" }>
): void {
  const parent = event.issue_key;
  const child = event.payload.child_key;
  if (parent === null || typeof child !== "string") return;
  const cache = client.getQueryCache();
  for (const branch of cache.findAll({ queryKey: [...childBranchKey, parent] })) {
    const pending = branch.state.fetchStatus === "idle" ? undefined : branch.promise;
    if (pending !== undefined) {
      const stop = cache.subscribe((change) => {
        if (change.query !== branch) return;
        if (change.type === "removed") {
          stop();
          return;
        }
        if (change.type !== "updated" || branch.state.fetchStatus !== "idle") return;
        stop();
        if (
          change.action.type === "success" &&
          change.action.manual !== true &&
          branch.promise === pending
        ) {
          removeChildFromBranch(client, branch, child);
        }
      });
    }
    removeChildFromBranch(client, branch, child);
  }
}

async function refreshLegacyChildRemovalAncestors(
  client: QueryClient,
  chain: ReadonlySet<string>
): Promise<void> {
  const cache = client.getQueryCache();
  const hasOtherDetails = cache.findAll({ queryKey: ["issue"] }).some((query) => {
    const issue = issueDetailKey(query);
    return issue !== undefined && !chain.has(issue);
  });
  if (
    !hasOtherDetails &&
    cache.findAll({ queryKey: childBranchKey }).every((branch) => {
      const parent = branch.queryKey[childBranchKey.length];
      const pages = (branch.state.data as InfiniteData<IssueTreeRead> | undefined)?.pages;
      if (pages === undefined) return true;
      const last = pages.at(-1);
      return (
        typeof parent === "string" &&
        !chain.has(parent) &&
        !branch.state.isInvalidated &&
        last !== undefined &&
        !last.cursor &&
        !last.remaining &&
        pages.every((page) =>
          page.nodes.every(({ child }) => child != null && child.subtree_total === 1)
        )
      );
    })
  ) {
    return;
  }
  const visited = new Set(chain);
  const targets: RefreshTarget[] = [];
  let item = [...chain].at(-1);
  while (item !== undefined) {
    const detail = issueState(client, item);
    if (detail?.data?.parent === null && !detail.isInvalidated) break;
    const key: string = item;
    const parent = await client
      .fetchQuery({
        queryKey: ["child-removal-parent", key],
        staleTime: 0,
        retry: false,
        queryFn: async ({ signal }) => {
          const response = await api.get(
            "/api/v2/issues/{key}",
            { key },
            { exclude: ["artifacts"] },
            { signal, trees: false }
          );
          return response.parent ?? null;
        },
      })
      .catch(() => undefined);
    if (typeof parent !== "string" || visited.has(parent)) break;
    for (const ancestor of formerChain(client, parent)) {
      if (visited.has(ancestor)) continue;
      visited.add(ancestor);
      item = ancestor;
      targets.push(
        { queryKey: [...childBranchKey, ancestor] },
        { exact: true, queryKey: ["issue", ancestor] },
        { exact: true, queryKey: ["issue", ancestor, "full"] },
        { queryKey: ["issue", ancestor, "coverage"] }
      );
    }
  }
  if (targets.length > 0) refreshQueries(client, targets);
}

export function refreshChildIssuePages(event: DispatchEvent): RefreshTarget[] {
  if (event.type === "project.access_changed" || event.type === "access_group.changed") {
    return [{ queryKey: childBranchKey }];
  }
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
  const issueWrite = event.type === "issue.updated" || event.type === "issue.closed";
  const changed = issueWrite ? event.payload.changed : undefined;
  const moved = changed?.includes("parent") === true;
  const titleOnly =
    event.type === "issue.updated" && changed?.length === 1 && changed[0] === "title";
  const ancestors = Array.isArray(event.payload.ancestors) ? event.payload.ancestors : undefined;
  if (!removed && ancestors === undefined) return [{ queryKey: childBranchKey }];
  const legacyRemoval = removed && ancestors === undefined;
  const parents = new Set([
    ...(titleOnly || legacyRemoval ? [] : [key]),
    ...(ancestors ?? []).filter((item): item is string => typeof item === "string"),
  ]);
  const targets: RefreshTarget[] = [...parents].map((parent) => ({
    queryKey: [...childBranchKey, parent],
  }));
  if (moved || legacyRemoval) {
    let former: ReadonlySet<string> | undefined;
    const findFormerChain = (client: QueryClient) => {
      if (former === undefined) {
        former = formerChain(client, key);
        if (legacyRemoval) void refreshLegacyChildRemovalAncestors(client, former);
      }
      return former;
    };
    targets.push({
      queryKey: childBranchKey,
      when: (data, query, client) => {
        if (client === undefined) return pagesHold(data, key);
        const former = findFormerChain(client);
        const parent = query.queryKey[childBranchKey.length];
        return (
          (typeof parent === "string" && former.has(parent)) ||
          (former.size === 1 && !query.state.isInvalidated && pagesHold(data, key))
        );
      },
    });
    if (legacyRemoval) {
      targets.push({
        queryKey: ["issue"],
        when: (_data, query, client) => {
          const issue = issueDetailKey(query);
          return (
            client !== undefined &&
            issue !== undefined &&
            issue !== key &&
            findFormerChain(client).has(issue)
          );
        },
      });
    }
  }
  if (
    issueWrite &&
    (!Array.isArray(changed) || changed.includes("title") || changed.includes("status"))
  ) {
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
