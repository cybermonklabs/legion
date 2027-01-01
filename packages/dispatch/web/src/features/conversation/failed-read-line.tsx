import { type QueryKey, useQueryClient } from "@tanstack/react-query";
import type { ReactElement } from "react";

import { type PageQuery, usePageRead } from "../../api/page-error";
import { failedRead } from "../../api/query-client";
import { QueryError } from "../../components/QueryError";

export interface ListRead {
  // biome-ignore lint/plugin/free-element-prop: this is the result of a hook and not a prop; the tab draws the line above the list whose read failed
  readonly line: ReactElement | null;
  readonly refused: boolean;
}

export function useListRead(what: string, queryKey: QueryKey, query: PageQuery): ListRead {
  const client = useQueryClient();
  const read = usePageRead(queryKey, query);
  const refused = read.kind === "refused";
  if (read.error === undefined || (!refused && failedRead(client, queryKey)?.nextPage === true)) {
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
        retryWhat={`the ${what}`}
      />
    ),
    refused,
  };
}
