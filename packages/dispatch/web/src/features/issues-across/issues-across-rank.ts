import { useQueries } from "@tanstack/react-query";

import { api } from "../../api/client";
import type { Json200, Op } from "../../api/paths";
import type { RefreshTarget } from "../../api/query-refresh";
import type { IssuesAcrossPageData } from "./issues-across-pages";

export type DeliveryRankPage = Extract<
  Json200<Op<"/api/v2/delivery-rank", "post">>,
  { order: unknown }
>;

const rankQueryKey = ["issues-across-rank"] as const;

export function useIssuesAcrossRank(pages: readonly IssuesAcrossPageData[]) {
  return useQueries({
    queries: pages.flatMap(({ items }) => {
      if (!items?.length) return [];
      const keys = items.map(({ key }) => key).sort();
      return [
        {
          queryKey: [...rankQueryKey, keys],
          queryFn: async ({ signal }: { signal: AbortSignal }): Promise<DeliveryRankPage> => {
            const result = await api.readDeliveryRank(keys, signal);
            if (!("order" in result)) throw new Error("Dispatch could not read delivery rank.");
            return result;
          },
          staleTime: Number.POSITIVE_INFINITY,
          refetchOnWindowFocus: false,
        },
      ];
    }),
  });
}

export function deliveryRankTarget(
  key: string,
  changed: ReadonlySet<string> | undefined,
  status: string | undefined,
  blockers: readonly string[]
): RefreshTarget | undefined {
  const rank = changed === undefined || changed.has("rank");
  const state = changed === undefined || changed.has("status");
  const links = changed === undefined || changed.has("blocked_by");
  if (!rank && !state && !links) return undefined;
  return {
    queryKey: rankQueryKey,
    when: (data) => {
      const page = data as DeliveryRankPage | undefined;
      return (
        page?.order.some((entry) => {
          const inputs = entry.rank_inputs;
          const known = entry.issue === key || inputs.includes(key);
          const boundary = entry.done_boundary.includes(key);
          return (
            (rank && known) ||
            (state &&
              ((known && (status === "done" || status === undefined)) ||
                (boundary && status !== "done"))) ||
            (links &&
              (known ||
                boundary ||
                blockers.some((blocker) => blocker === entry.issue || inputs.includes(blocker))))
          );
        }) ?? false
      );
    },
  };
}
