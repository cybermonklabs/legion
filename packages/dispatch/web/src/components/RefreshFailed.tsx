import type { ReactNode, Ref } from "react";

import { useReadAgainOnceBack } from "../hooks/useReadAgainOnceBack";
import type { PageRead } from "../lib/page-read";
import { QueryError } from "./QueryError";

export function RefreshFailed({
  className,
  drawn = true,
  reads,
  ref,
  retryWhat,
  what,
}: {
  readonly className?: string;
  readonly drawn?: boolean;
  readonly reads: readonly PageRead[];
  readonly ref?: Ref<HTMLDivElement>;
  readonly retryWhat?: string;
  readonly what: string;
}): ReactNode {
  useReadAgainOnceBack(reads);
  const failed = reads.filter((read) => read.kind === "old");
  const [first] = failed;
  if (first === undefined || !drawn) return null;
  return (
    <div className={className} ref={ref}>
      <QueryError
        error={first.error}
        message={`Could not refresh ${what}. Showing what was last loaded.`}
        onRetry={() => {
          for (const read of failed) void read.refetch();
        }}
        reads={failed}
        {...(retryWhat === undefined ? {} : { retryWhat })}
      />
    </div>
  );
}
