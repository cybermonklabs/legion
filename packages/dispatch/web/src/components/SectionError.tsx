import type { ReactNode } from "react";

import type { PageRead, ReadState } from "../lib/page-read";
import { useErrorControl } from "./PageError";
import { QueryError } from "./QueryError";

const failed = ({ error }: ReadState) => error !== undefined;

export function SectionError({
  error,
  message,
  reads,
}: {
  readonly error?: unknown;
  readonly message: string;
  readonly reads: readonly PageRead[];
}): ReactNode {
  const control = useErrorControl(reads, failed);
  const again = reads.filter(failed);
  return (
    <QueryError
      error={error}
      errorControl={control}
      message={message}
      onRetry={() => {
        for (const read of again) void read.refetch();
      }}
      reads={again}
    />
  );
}
