import type { ReactNode } from "react";

import type { PageRead } from "../api/page-error";
import { QueryError, retryOver } from "./QueryError";

/**
 * The line over a page that keeps what it last loaded, while a read of it may be `old`
 * (`ReadState` in `api/page-error.ts`). `what` names the page's content, as in "this issue".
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
  const failed = reads.filter((read) => read.kind === "old");
  const [first] = failed;
  if (first === undefined) return null;
  return (
    <div className={className}>
      <QueryError
        error={first.error}
        message={`Could not refresh ${what}. Showing what was last loaded.`}
        onRetry={() => {
          for (const read of failed) void read.refetch();
        }}
        {...retryOver(failed)}
      />
    </div>
  );
}
