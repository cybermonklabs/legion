import { hashKey, type InfiniteData, type Query, type QueryClient } from "@tanstack/react-query";
import type { Json200, Op } from "../../api/paths";
import { owesRefresh, type RefreshTarget, refreshQueries } from "../../api/query-refresh";
import { deliveryRankTarget, pageRankKey } from "./issues-across-rank";

type IssuesPage = Json200<Op<"/api/v2/issues", "get">>;
type IssuesPages = InfiniteData<IssuesPage, number>;
const listQueryPrefix = ["issues-across"] as const;
const rankWaitingForList = new WeakSet<Query>();

interface IssueListEvent {
  readonly key: string;
  readonly created: boolean;
  readonly closed: boolean;
  readonly open: boolean;
  readonly changes: ReadonlySet<string> | undefined;
  readonly blockers: readonly string[];
}

export function issuesAcrossListTarget(key: string, changesList = false): RefreshTarget {
  return {
    queryKey: listQueryPrefix,
    when: (data, query) =>
      query.queryKey[3] !== undefined ||
      changesList ||
      (data as IssuesPages | undefined)?.pages.some((page) =>
        page.items?.some((issue) => issue.key === key)
      ) === true,
  };
}

function refreshRankAfterList(client: QueryClient, list: Query, rank: Query, offset: number): void {
  if (rankWaitingForList.has(rank)) return;
  rankWaitingForList.add(rank);
  const cache = client.getQueryCache();
  let waiting = true;
  const finish = () => {
    waiting = false;
    rankWaitingForList.delete(rank);
    unsubscribe();
  };
  const settle = () => {
    if (!waiting) return;
    if (!list.isActive()) {
      finish();
      rank.invalidate();
      return;
    }
    if (list.state.fetchStatus !== "idle" || owesRefresh(client, list)) return;
    finish();

    const pages = (list.state.data as IssuesPages | undefined)?.pages ?? [];
    const viewer = String(list.queryKey[1]);
    const keys = pages.map((page) => pageRankKey(viewer, page));
    if (keys.some((key) => key !== undefined && hashKey(key) === rank.queryHash)) {
      refreshQueries(client, [{ exact: true, queryKey: rank.queryKey }]);
    } else {
      rank.invalidate();
      const replacement = keys[pages.findIndex((page) => page.offset === offset)];
      if (replacement !== undefined) {
        cache.find({ exact: true, queryKey: replacement })?.invalidate();
      }
    }
  };
  const unsubscribe = cache.subscribe(({ query, type }) => {
    if (
      query === list &&
      (type === "updated" || type === "observerRemoved" || type === "removed")
    ) {
      queueMicrotask(settle);
    }
  });
  queueMicrotask(settle);
}

export function issuesAcrossTargets({
  key,
  created,
  closed,
  open,
  changes,
  blockers,
}: IssueListEvent): RefreshTarget[] {
  const changesList =
    closed ||
    changes?.has("closed_at") === true ||
    (open && (created || changes === undefined || changes.has("rank")));
  const listTarget = issuesAcrossListTarget(key, changesList);
  if (!changesList && changes?.size === 1 && changes.has("title")) {
    return [{
      ...listTarget,
      when: (data, list, client) => {
        if (listTarget.when?.(data, list, client) !== true) return false;
        if (client === undefined || list.queryKey[2] !== "open-rank") return true;
        const page = (data as IssuesPages | undefined)?.pages.find((item) =>
          item.items?.some((issue) => issue.key === key)
        );
        if (page === undefined) return false;
        const queryKey = ["issues-page-live", list.queryKey[1], page.offset];
        if (client.getQueryCache().findAll({ queryKey, type: "active" }).length === 0) return true;
        refreshQueries(client, [{ queryKey }]);
        return false;
      },
    }];
  }
  const targets = [listTarget];
  if (
    changes === undefined ||
    closed ||
    changes.has("rank") ||
    changes.has("closed_at") ||
    changes.has("blocked_by") ||
    (changes.has("status") && !open)
  ) {
    const rankTarget = deliveryRankTarget(key, blockers);
    targets.push({
      ...rankTarget,
      when: (data, rank, client) => {
        if (rankTarget.when?.(data, rank, client) !== true) return false;
        const list = client?.getQueryCache().find({
          exact: false,
          queryKey: listQueryPrefix,
          predicate: (query) => query.isActive(),
        });
        if (client === undefined || list === undefined) return true;
        const pages = (list.state.data as IssuesPages | undefined)?.pages;
        const viewer = String(list.queryKey[1]);
        const page = pages?.find((item) => {
          const queryKey = pageRankKey(viewer, item);
          return queryKey !== undefined && hashKey(queryKey) === rank.queryHash;
        });
        if (page === undefined || listTarget.when?.(list.state.data, list) !== true) return true;
        refreshRankAfterList(client, list, rank, page.offset);
        return false;
      },
    });
  }
  return targets;
}
