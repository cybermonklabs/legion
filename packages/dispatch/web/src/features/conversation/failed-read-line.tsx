import type { QueryClient, QueryKey } from "@tanstack/react-query";
import type { ReactElement } from "react";

import { failedRead } from "../../api/query-client";
import { QueryError } from "../../components/QueryError";

export interface ListRead {
  readonly data: unknown;
  readonly errorUpdateCount: number;
  readonly isFetching: boolean;
  readonly refetch: (options: { cancelRefetch: boolean }) => unknown;
}

export function failedReadLine(
  client: QueryClient,
  what: string,
  queryKey: QueryKey,
  read: ListRead
): ReactElement | null {
  const { data, errorUpdateCount } = read;
  const unread = data === undefined;
  const failed = unread ? errorUpdateCount > 0 : failedRead(client, queryKey)?.nextPage === false;
  if (!failed) return null;
  return (
    <QueryError
      key={what}
      message={
        unread
          ? `Could not load the ${what}.`
          : `Could not refresh the ${what}. Showing what was last loaded.`
      }
      onRetry={() => void read.refetch({ cancelRefetch: false })}
      retrying={read.isFetching}
    />
  );
}
