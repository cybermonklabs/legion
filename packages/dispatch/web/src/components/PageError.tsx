import { type ReactNode, type RefCallback, useCallback, useRef } from "react";

import type { PageRead, ReadState } from "../api/page-error";
import { giveFocusBack, takeFocusOfReplaced, useFocusOfReplaced } from "./focus-place";
import { QueryError } from "./QueryError";

export function useErrorControl(
  reads: readonly Pick<PageRead, "stateNow">[],
  stands: (read: ReadState) => boolean = ({ replaced }) => replaced
): RefCallback<HTMLElement> {
  const goes = useFocusOfReplaced();
  const standsNow = useRef<() => boolean>(() => false);
  standsNow.current = () => reads.some((read) => stands(read.stateNow()));
  return useCallback(
    (control: HTMLElement | null) => {
      if (control === null) return undefined;
      takeFocusOfReplaced(control, goes.current);
      return () => giveFocusBack(control, () => !standsNow.current());
    },
    [goes]
  );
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
