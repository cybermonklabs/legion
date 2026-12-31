import { type QueryKey, type UseQueryResult, useQueryClient } from "@tanstack/react-query";
import type { ReactElement } from "react";

import { usePageRead } from "../../api/page-error";
import { failedRead } from "../../api/query-client";
import { QueryError } from "../../components/QueryError";

export interface ListRead {
  readonly line: ReactElement | null;
  readonly refused: boolean;
}

export function useListRead(
  what: string,
  queryKey: QueryKey,
  query: Pick<UseQueryResult<unknown, unknown>, "data" | "error" | "fetchStatus" | "refetch">
): ListRead {
  const client = useQueryClient();
  const read = usePageRead(queryKey, query);
  if (read.error === undefined || failedRead(client, queryKey)?.nextPage === true) {
    return { line: null, refused: false };
  }
  return {
    line: (
      <QueryError
        key={what}
        message={
          read.replaced
            ? `Could not load the ${what}.`
            : `Could not refresh the ${what}. Showing what was last loaded.`
        }
        onRetry={() => void query.refetch({ cancelRefetch: false })}
        reads={[read]}
        retryName={`Retry loading the ${what}`}
      />
    ),
    refused: read.kind === "refused",
  };
}
