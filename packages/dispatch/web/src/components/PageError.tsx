import { type ReactNode, type RefCallback, useCallback, useRef } from "react";

import type { PageRead } from "../api/page-error";
import { giveFocusBack, takeFocusOfReplaced } from "./focus-place";
import { QueryError, retryOver } from "./QueryError";

/**
 * The ref of the control that takes the focus of what an error of `reads` replaced, and that hands it
 * back once they have answered.
 */
export function useErrorControl(
  reads: readonly Pick<PageRead, "replacedNow">[]
): RefCallback<HTMLElement> {
  const latest = useRef(reads);
  latest.current = reads;
  return useCallback((control: HTMLElement | null) => {
    if (control === null) return undefined;
    takeFocusOfReplaced(control);
    return () => giveFocusBack(control, () => !latest.current.some((read) => read.replacedNow()));
  }, []);
}

export function PageError({
  error,
  message,
  reads,
}: {
  readonly error?: unknown;
  readonly message: string;
  readonly reads: readonly PageRead[];
}): ReactNode {
  const control = useErrorControl(reads);
  return (
    <QueryError
      error={error}
      message={message}
      onRetry={() => {
        for (const read of reads) if (read.replaced) void read.refetch();
      }}
      retryRef={control}
      {...retryOver(reads)}
    />
  );
}
