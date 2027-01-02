import type { DispatchEvent } from "@legion/contracts";
import { boardRefreshTargets } from "./board-refresh";
import type { RefreshTarget } from "./query-refresh";

type PageReadRefresh = (event: DispatchEvent, viewer: string | undefined) => RefreshTarget[];

const PAGE_READ_REFRESHES: readonly PageReadRefresh[] = [boardRefreshTargets];

export function pageReadRefreshTargets(
  event: DispatchEvent,
  viewer: string | undefined
): RefreshTarget[] {
  return PAGE_READ_REFRESHES.flatMap((refresh) => refresh(event, viewer));
}
