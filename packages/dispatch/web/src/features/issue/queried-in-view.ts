import { useQuery } from "@tanstack/react-query";

import { issueDecisionsQuery } from "../doc/spec-marks";
import type { IssueRoute } from "../refs/page-routes";
import { EVENT_FRESH } from "../refs/reference-queries";
import type { ItemRoute } from "./useItemLanding";

export function useQueriedInView(
  route: IssueRoute,
  queried: ItemRoute | undefined
): boolean | undefined {
  const onDecisions = route.kind === "decisions" && queried !== undefined;
  const decisions = useQuery({ ...issueDecisionsQuery(route.key, onDecisions), ...EVENT_FRESH });
  if (!onDecisions) return false;
  if (decisions.isPending) return undefined;
  return (decisions.data?.entries ?? []).some((entry) => entry.node.id === queried.id);
}
