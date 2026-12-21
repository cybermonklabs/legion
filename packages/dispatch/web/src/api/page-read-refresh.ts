import type { RefreshTarget } from "./query-refresh";
import type { DispatchEvent } from "./types";

type PageReadRefresh = (event: DispatchEvent, viewer: string | undefined) => RefreshTarget[];

/** One entry for each read module of a page's narrow reads (`api/*-reads.ts`): the reads of its
 *  own keys an event can change. `eventRefreshTargets` adds them for every event type. */
const PAGE_READ_REFRESHES: readonly PageReadRefresh[] = [];

export function pageReadRefreshTargets(
  event: DispatchEvent,
  viewer: string | undefined
): RefreshTarget[] {
  return PAGE_READ_REFRESHES.flatMap((refresh) => refresh(event, viewer));
}
