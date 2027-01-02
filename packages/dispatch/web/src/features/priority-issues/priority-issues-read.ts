import type { IssueListItemV2 } from "@legion/contracts/dispatch-api-v2";
import { queryOptions } from "@tanstack/react-query";

import { api } from "../../api/client";

export const PRIORITY_LABEL = "priority";
const PAGE = 200;
const MOST = 2_000;

export const priorityIssuesKey = ["priority-issues", "list"] as const;

/** The open and closed issues with the label "priority", in the order of their rank. */
export async function readPriorityIssues(signal?: AbortSignal): Promise<IssueListItemV2[]> {
  const rows: IssueListItemV2[] = [];
  for (let offset = 0; offset < MOST; offset += PAGE) {
    const { items, total } = await api.get(
      "/api/v2/issues",
      {},
      { label: [PRIORITY_LABEL], limit: PAGE, offset, sort: "rank" },
      { signal, trees: false }
    );
    const page = items ?? [];
    rows.push(...page);
    if (page.length < PAGE || rows.length >= (total ?? 0)) break;
  }
  return rows;
}

export const priorityIssuesQuery = () =>
  queryOptions({
    queryKey: priorityIssuesKey,
    queryFn: ({ signal }) => readPriorityIssues(signal),
  });

/** The issues that do a milestone's work, read for who holds them. */
export const milestoneMembersQuery = (keys: readonly string[]) =>
  queryOptions({
    queryKey: ["priority-issues", "members", [...keys].sort()],
    queryFn: async ({ signal }) => {
      const { items } = await api.get(
        "/api/v2/issues",
        {},
        { key: [...keys], limit: keys.length },
        { signal, trees: false }
      );
      return new Map((items ?? []).map((item) => [item.key, item]));
    },
    enabled: keys.length > 0,
  });
