import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, type Ref, useEffect, useRef } from "react";

import { type PageRead, readUnansweredAgain } from "../api/page-error";
import { QueryError } from "./QueryError";

function useReadAgainOnceBack(reads: readonly PageRead[]): void {
  const client = useQueryClient();
  const old = useRef<readonly string[]>([]);
  useEffect(() => {
    const before = old.current;
    old.current = reads.filter(({ kind }) => kind === "old").map(({ hash }) => hash);
    if (before.length === 0 || old.current.length > 0) return;
    const back = (hash: string) =>
      reads.some((read) => read.hash === hash && read.kind === "current");
    if (before.every(back)) readUnansweredAgain(client);
  });
}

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
