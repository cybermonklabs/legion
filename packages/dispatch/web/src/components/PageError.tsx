import type { ReactNode } from "react";

import type { PageRead } from "../api/page-error";
import { takeFocusOfReplaced } from "./focus-place";
import { QueryError, retryOver } from "./QueryError";

/**
 * The error that takes the place of what a page drew from `reads`, where one of them is `replaced`
 * (`ReadState` in `api/page-error.ts`). Its Retry takes the focus that went with the page.
 */
export function PageError({
  error,
  message,
  reads,
}: {
  readonly error?: unknown;
  readonly message: string;
  readonly reads: readonly PageRead[];
}): ReactNode {
  return (
    <QueryError
      error={error}
      message={message}
      onRetry={() => {
        for (const read of reads) if (read.replaced) void read.refetch();
      }}
      retryRef={takeFocusOfReplaced}
      {...retryOver(reads)}
    />
  );
}
