import { type QueryKey, useQueryClient } from "@tanstack/react-query";
import type { ReactElement } from "react";

import { useFailedRead } from "../../api/query-client";
import { QueryError } from "../../components/QueryError";

export interface ListRead {
  readonly data: unknown;
  readonly isFetching: boolean;
  readonly refetch: (options: { cancelRefetch: boolean }) => unknown;
}

export function useFailedReadLine(
  what: string,
  queryKey: QueryKey,
  read: ListRead
): ReactElement | null {
  const client = useQueryClient();
  const failed = useFailedRead(queryKey);
  if (failed === undefined || failed.nextPage) return null;
  return (
    <QueryError
      error={failed.error}
      failure={client.getQueryState(queryKey)?.errorUpdateCount}
      key={what}
      message={
        read.data === undefined
          ? `Could not load the ${what}.`
          : `Could not refresh the ${what}. Showing what was last loaded.`
      }
      onRetry={() => read.refetch({ cancelRefetch: false })}
      retryName={`Retry loading the ${what}`}
      retrying={read.isFetching}
    />
  );
}
