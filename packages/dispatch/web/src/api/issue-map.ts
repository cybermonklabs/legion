import { queryOptions } from "@tanstack/react-query";

import { EVENT_FRESH } from "../features/refs/reference-target";
import { api } from "./client";

/**
 * The map of one issue tree (`GET /api/v1/issues/{key}/map`): the issue's children and
 * grandchildren as cards in lanes, the arrows lifted from the blocked-by links of the whole
 * subtree, and the outside issues those cards wait on. One request draws the map, and the map
 * draws it once each list of children asks for it (spec R11).
 *
 * The read is kept fresh by events alone (`EVENT_FRESH`): no timer asks for it, and what asks
 * again is an event of an issue of the tree, whose rule names this key
 * (`issueMapTargets` in `api/event-refresh.ts`). A tree too large to walk is refused once: the
 * refusal is definitive and costs the database its whole bound, so the shared retry policy leaves
 * it alone (`isMapTooLarge` in `api/client.ts`).
 */
export const issueMapQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue-map", key],
    queryFn: () => api.getIssueMap(key),
    ...EVENT_FRESH,
  });
