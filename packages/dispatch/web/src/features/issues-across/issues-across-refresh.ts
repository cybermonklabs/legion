import type { InfiniteData } from "@tanstack/react-query";
import type { Json200, Op } from "../../api/paths";
import type { RefreshTarget } from "../../api/query-refresh";
import { deliveryRankTarget } from "./issues-across-rank";

type IssuesPage = Json200<Op<"/api/v2/issues", "get">>;

interface IssueListEvent {
  readonly key: string;
  readonly created: boolean;
  readonly status: string | undefined;
  readonly changes: ReadonlySet<string> | undefined;
  readonly blockers: readonly string[];
}

export function issuesAcrossTargets({
  key,
  created,
  status,
  changes,
  blockers,
}: IssueListEvent): RefreshTarget[] {
  const canEnter =
    status !== "done" &&
    (created ||
      changes === undefined ||
      changes.has("rank") ||
      changes.has("status") ||
      changes.has("closed_at"));
  const targets: RefreshTarget[] = [
    {
      queryKey: ["issues-across"],
      when: (data) => {
        const list = data as InfiniteData<IssuesPage, number> | undefined;
        return (
          canEnter ||
          (list?.pages.some((page) => page.items?.some((issue) => issue.key === key)) ?? false)
        );
      },
    },
  ];
  if (
    changes === undefined ||
    changes.has("rank") ||
    changes.has("status") ||
    changes.has("blocked_by")
  ) {
    targets.push(deliveryRankTarget(key, blockers));
  }
  return targets;
}
