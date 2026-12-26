import { boardRefreshTargets } from "./board-refresh";
import { refreshChildIssuePages } from "./issue-child-branch";
import type { RefreshTarget } from "./query-refresh";
import type { DispatchEvent } from "./types";

type PageReadRefresh = (event: DispatchEvent, viewer: string | undefined) => RefreshTarget[];

const PAGE_READ_REFRESHES: readonly PageReadRefresh[] = [
  boardRefreshTargets,
  refreshChildIssuePages,
];

export function pageReadRefreshTargets(
  event: DispatchEvent,
  viewer: string | undefined
): RefreshTarget[] {
  return PAGE_READ_REFRESHES.flatMap((refresh) => refresh(event, viewer));
}
