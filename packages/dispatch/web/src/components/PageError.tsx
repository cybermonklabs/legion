import { type ReactNode, type RefCallback, useCallback, useRef } from "react";

import type { PageRead, ReadState } from "../api/page-error";
import { giveFocusBack, takeFocusOfReplaced } from "./focus-place";
import { QueryError } from "./QueryError";

/**
 * The ref of the control that takes the focus of what an error of `reads` replaced, and that hands it
 * back once they have answered.
 */
export function useErrorControl(
  reads: readonly Pick<PageRead, "stateNow">[],
  stands: (read: ReadState) => boolean = ({ replaced }) => replaced
): RefCallback<HTMLElement> {
  const standsNow = useRef<() => boolean>(() => false);
  standsNow.current = () => reads.some((read) => stands(read.stateNow()));
  return useCallback((control: HTMLElement | null) => {
    if (control === null) return undefined;
    takeFocusOfReplaced(control);
    return () => giveFocusBack(control, () => !standsNow.current());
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
      reads={reads}
      retryRef={control}
    />
  );
}
