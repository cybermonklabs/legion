import type { IssueMapResponse } from "@legion/contracts/dispatch-api-internal";
import { queryOptions } from "@tanstack/react-query";

import { EVENT_FRESH } from "../features/refs/reference-queries";
import { type ApiError, api, isMapTooLarge } from "./client";

export const issueMapQuery = (key: string) =>
  queryOptions({
    queryKey: ["issue-map", key],
    queryFn: async ({ client, queryKey }): Promise<IssueMapResponse | { refusal: ApiError }> => {
      const query = client.getQueryCache().find({ exact: true, queryKey });
      try {
        const answer = await api.getIssueMap(key);
        if (query?.gcTime === Number.POSITIVE_INFINITY) {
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
