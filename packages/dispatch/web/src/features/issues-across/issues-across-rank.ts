import { queryOptions, type UseQueryResult, useQueries } from "@tanstack/react-query";
import { api } from "../../api/client";
import { issueRanksKey, type IssuesPage } from "../../api/issue-list";
import type { Json200, Op } from "../../api/paths";
import type { RefreshTarget } from "../../api/query-refresh";

type RankAnswer = Json200<Op<"/api/v2/delivery-rank", "post">>;
type RankPage = Extract<RankAnswer, { order: unknown }>;

export type RankKey = readonly [...typeof issueRanksKey, string, readonly string[]];

export type RankExplanation = RankPage["order"][number];
export type RankStackLoan = RankPage["stack_lending"][number];

export interface IssueRanks {
  readonly entries: ReadonlyMap<string, RankExplanation>;
  readonly loans: ReadonlyMap<string, readonly RankStackLoan[]>;
}

function rankByIssue(reads: readonly UseQueryResult<RankAnswer>[]): IssueRanks {
  const entries = new Map<string, RankExplanation>();
  const loans = new Map<string, RankStackLoan[]>();
  for (const read of reads) {
    if (!read.isSuccess || !("order" in read.data)) continue;
    for (const entry of read.data.order) {
      entries.set(entry.issue, entry);
      loans.delete(entry.issue);
    }
    for (const loan of read.data.stack_lending) {
      const held = loans.get(loan.issue);
      if (held === undefined) loans.set(loan.issue, [loan]);
      else held.push(loan);
    }
  }
  return { entries, loans };
}

export function pageRankKey(
  viewer: string,
  { items }: { readonly items?: readonly Pick<NonNullable<IssuesPage["items"]>[number], "key">[] | null }
): RankKey | undefined {
  if (!items?.length) return undefined;
  return [...issueRanksKey, viewer, items.map(({ key }) => key).sort()];
}

export function useIssuesAcrossRank(viewer: string, pages: readonly IssuesPage[]) {
  return useQueries({
    queries: pages.flatMap((page) => {
      const queryKey = pageRankKey(viewer, page);
      if (queryKey === undefined) return [];
      return [
        queryOptions({
          queryFn: ({ signal }) => api.readDeliveryRank([...queryKey[2]], signal),
          queryKey,
          refetchOnReconnect: false,
          refetchOnWindowFocus: false,
          retry: false,
          staleTime: Number.POSITIVE_INFINITY,
        }),
      ];
    }),
    combine: rankByIssue,
  });
}

export function deliveryRankTarget(key: string, blockers: readonly string[]): RefreshTarget {
  return {
    queryKey: issueRanksKey,
    when: (data) => {
      const answer = data as RankAnswer | undefined;
      if (answer === undefined || !("order" in answer)) return false;
      return answer.order.some(
        (entry) =>
          entry.issue === key ||
          entry.rank_inputs.includes(key) ||
          entry.done_boundary.includes(key) ||
          blockers.some((blocker) => blocker === entry.issue || entry.rank_inputs.includes(blocker))
      );
    },
  };
}
