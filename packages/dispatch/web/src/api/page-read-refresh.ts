import { runRefreshTargets } from "../features/going/plan-card/run-reads";
import { boardRefreshTargets } from "./board-refresh";
import type { RefreshTarget } from "./query-refresh";
import type { DispatchEvent } from "./types";

type PageReadRefresh = (event: DispatchEvent, viewer: string | undefined) => RefreshTarget[];

const PAGE_READ_REFRESHES: readonly PageReadRefresh[] = [boardRefreshTargets, runRefreshTargets];

export function pageReadRefreshTargets(
  event: DispatchEvent,
  viewer: string | undefined
): RefreshTarget[] {
  return PAGE_READ_REFRESHES.flatMap((refresh) => refresh(event, viewer));
}
