import { type ReactNode, type RefCallback, useCallback, useLayoutEffect, useRef } from "react";

import type { PageRead, ReadState } from "../api/page-error";
import {
  giveFocusBack,
  oweFocusOfReplaced,
  takeFocusOfReplaced,
  useFocusOfReplaced,
} from "./focus-place";
import { QueryError } from "./QueryError";

export function useErrorControl(
  reads: readonly Pick<PageRead, "replaced" | "stateNow">[],
  stands: (read: ReadState) => boolean = ({ replaced }) => replaced
): RefCallback<HTMLElement> {
  const goes = useFocusOfReplaced();
  const standsNow = useRef<() => boolean>(() => false);
  standsNow.current = () => reads.some((read) => stands(read.stateNow()));
  const drawn = useRef<HTMLElement | null>(null);
  const replaced = useRef<readonly boolean[]>([]);
  useLayoutEffect(() => {
    const before = replaced.current;
    replaced.current = reads.map((read) => read.replaced);
    const oneMore = replaced.current.some((now, at) => now && before[at] !== true);
    if (!oneMore) return;
    if (drawn.current === null) oweFocusOfReplaced(goes.current);
    else takeFocusOfReplaced(drawn.current, goes.current);
  });
  return useCallback(
    (control: HTMLElement | null) => {
      if (control === null) return undefined;
      drawn.current = control;
      takeFocusOfReplaced(control, goes.current);
      return () => {
        drawn.current = null;
        giveFocusBack(control, () => !standsNow.current());
      };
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
