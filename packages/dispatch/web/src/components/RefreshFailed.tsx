import type { UseQueryResult } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { QueryError } from "./QueryError";

/** The parts of a page's query that its failed-refresh line reads. */
export type PageRead = Pick<UseQueryResult, "error" | "fetchStatus" | "isError" | "refetch">;

/**
 * The line over a page that keeps what it last loaded, while its newest read has failed
 * (`useErrorReplaces` in `api/page-error.ts`). `what` names the page's content, as in "this issue".
 */
export function RefreshFailed({
  className,
  reads,
  what,
}: {
  readonly className?: string;
  readonly reads: readonly PageRead[];
  readonly what: string;
}): ReactNode {
  const failed = reads.filter((read) => read.isError);
  const [first] = failed;
  if (first === undefined) return null;
  const reading = failed.some((read) => read.fetchStatus !== "idle");
  return (
    <div className={className}>
      <QueryError
        error={first.error}
        message={`Could not refresh ${what}. Showing what was last loaded.`}
        onRetry={() => {
          for (const read of failed) void read.refetch();
        }}
        retryLabel={reading ? "Retrying…" : "Retry"}
        retrying={reading}
      />
    </div>
  );
}
