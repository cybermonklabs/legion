import type { IssueMapResponse } from "@legion/contracts";
import { queryOptions } from "@tanstack/react-query";

import { EVENT_FRESH } from "../features/refs/reference-target";
import { type ApiError, isMapTooLarge } from "./client";
import { readerOf } from "./read-purpose";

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
 * take the tree under the bound. Retain only refusal records for this query client's lifetime,
 * so time spent away cannot cause another full walk without an event. Successful maps use the
 * client's normal collection policy. Transient failures still throw and follow the usual retry
 * and recovery policy.
 */
export const issueMapQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue-map", key],
    queryFn: async (context): Promise<IssueMapResponse | { refusal: ApiError }> => {
      const { client, queryKey } = context;
      const query = client.getQueryCache().find({ exact: true, queryKey });
      try {
        const answer = await readerOf(context).getIssueMap(key);
        if (query?.gcTime === Number.POSITIVE_INFINITY) {
          // TanStack normally keeps the longest retention ever requested. A recovered map must
          // release the refusal's lifetime retention before applying the client's normal default.
          query.gcTime = 0;
          query.setOptions({
            ...query.options,
            gcTime: client.defaultQueryOptions({ queryKey }).gcTime,
          });
        }
        return answer;
      } catch (error) {
        if (isMapTooLarge(error)) {
          query?.setOptions({ ...query.options, gcTime: Number.POSITIVE_INFINITY });
          return { refusal: error };
        }
        throw error;
      }
    },
    ...EVENT_FRESH,
  });
