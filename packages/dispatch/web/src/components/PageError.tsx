import type { ReactNode } from "react";

import type { PageRead } from "../api/page-error";
import { takeFocusOfReplaced } from "./focus-place";
import { QueryError, retryOver } from "./QueryError";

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
