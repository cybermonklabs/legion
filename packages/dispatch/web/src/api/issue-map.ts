import { queryOptions } from "@tanstack/react-query";

import { EVENT_FRESH, refetchFailedOnFocus } from "../features/refs/reference-target";
import { api, isMapTooLarge } from "./client";

/**
 * The map of one issue tree (`GET /api/v1/issues/{key}/map`): the issue's children and
 * grandchildren as cards in lanes, the arrows lifted from the blocked-by links of the whole
 * subtree, and the outside issues those cards wait on. One request draws the map, and the map
 * draws it once each list of children asks for it.
 *
 * The read is kept fresh by events alone (`EVENT_FRESH`): no timer asks for it, and what asks
 * again is an event of an issue of the tree, whose rule names this key (`issueMapTargets` in
 * `api/event-refresh.ts`).
 *
 * A walk refused at its bound (`isMapTooLarge`) costs the database the whole of that bound, and
 * the tree is as large on the next read, so that refusal is read once: the shared retry policy
 * does not retry it (`isRetryableQueryError`), the tab's focus does not read it again, though an
 * event-fresh read in error is read on focus (`refetchFailedOnFocus`), and neither does the
 * network's return. An event of the tree still reads it again, since a reparent can take the tree
 * under the bound.
 */
export const issueMapQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue-map", key],
    queryFn: () => api.getIssueMap(key),
    ...EVENT_FRESH,
    refetchOnReconnect: (query) => !isMapTooLarge(query.state.error),
    refetchOnWindowFocus: (query) =>
      isMapTooLarge(query.state.error) ? false : refetchFailedOnFocus(query),
  });
