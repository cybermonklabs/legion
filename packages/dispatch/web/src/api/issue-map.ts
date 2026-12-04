import type { IssueMapResponse } from "@legion/contracts";
import { queryOptions } from "@tanstack/react-query";

import { EVENT_FRESH } from "../features/refs/reference-target";
import { type ApiError, api, isMapTooLarge } from "./client";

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
 * A walk refused at its bound costs the database the whole of that bound. Keep that refusal as
 * an answer, rather than a failed query: another observer, window focus or reconnect must not
 * repeat an unchanged walk. An event invalidates it just like a drawn map, since a reparent can
 * take the tree under the bound. Retain visited maps for this query client's lifetime so time
 * spent away cannot discard a refusal and cause another full walk without an event. Transient
 * failures still throw and follow the usual retry and recovery policy.
 */
export const issueMapQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue-map", key],
    queryFn: async (): Promise<IssueMapResponse | { refusal: ApiError }> => {
      try {
        return await api.getIssueMap(key);
      } catch (error) {
        if (isMapTooLarge(error)) return { refusal: error };
        throw error;
      }
    },
    ...EVENT_FRESH,
    gcTime: Number.POSITIVE_INFINITY,
  });
