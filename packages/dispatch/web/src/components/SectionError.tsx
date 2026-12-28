import type { ReactNode } from "react";

import type { PageRead } from "../api/page-error";
import { useErrorControl } from "./PageError";
import { QueryError } from "./QueryError";

export function SectionError({
  message,
  read,
}: {
  readonly message: string;
  readonly read: PageRead;
}): ReactNode {
  const control = useErrorControl([read], ({ error }) => error !== undefined);
  return (
    <QueryError
      message={message}
      onRetry={() => void read.refetch()}
      reads={[read]}
      retryRef={control}
    />
  );
}
