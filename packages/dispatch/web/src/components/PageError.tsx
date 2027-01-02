import { type ReactNode, type RefCallback, useCallback, useLayoutEffect, useRef } from "react";

import type { PageRead, ReadState } from "../lib/page-read";
import {
  errorGoes,
  giveFocusBack,
  oweFocusOfReplaced,
  takeFocusOfReplaced,
  useFocusOfReplaced,
} from "./focus-place";
import { QueryError } from "./QueryError";

type WatchedRead = Pick<PageRead, "hash" | "replaced" | "stateNow">;

export function useErrorControl(
  reads: readonly WatchedRead[],
  stands: (read: ReadState) => boolean = ({ replaced }) => replaced,
  alsoTakes: readonly WatchedRead[] = []
): RefCallback<HTMLElement> {
  const standsNow = useRef<() => boolean>(() => false);
  standsNow.current = () => reads.some((read) => stands(read.stateNow()));
  const takes = [...reads, ...alsoTakes];
  const goes = useFocusOfReplaced(takes.some((read) => stands(read.stateNow())));
  const drawn = useRef<HTMLElement | null>(null);
  const replaced = useRef<ReadonlySet<string>>(new Set());
  useLayoutEffect(() => {
    const before = replaced.current;
    replaced.current = new Set(takes.flatMap((read) => (read.replaced ? [read.hash] : [])));
    const oneMore = [...replaced.current].some((hash) => !before.has(hash));
    const went = goes.current;
    goes.current = { goes: false };
    if (!oneMore) return;
    if (drawn.current === null) oweFocusOfReplaced(went);
    else takeFocusOfReplaced(drawn.current, went);
  });
  return useCallback(
    (control: HTMLElement | null) => {
      if (control === null) return undefined;
      drawn.current = control;
      takeFocusOfReplaced(control, goes.current);
      return () => {
        drawn.current = null;
        errorGoes(control);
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
  const refused = reads.filter(({ replaced }) => replaced);
  return (
    <QueryError
      error={error}
      errorControl={control}
      message={message}
      onRetry={() => {
        for (const read of refused) void read.refetch();
      }}
      reads={refused}
    />
  );
}
