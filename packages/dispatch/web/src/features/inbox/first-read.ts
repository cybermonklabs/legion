import type { UseQueryResult } from "@tanstack/react-query";

import { errorWorthRetry } from "../../api/client";

type Read = Pick<UseQueryResult, "data" | "error" | "isFetched" | "isFetching" | "refetch">;
type ItemRead = Read & Pick<UseQueryResult, "fetchStatus" | "isError">;

export interface FirstRead {
  readonly error: unknown;
  readonly failed: boolean;
  readonly retry: () => Promise<unknown>;
  readonly retrying: boolean;
}

export function failedUnread(read: Pick<Read, "data" | "isFetched">): boolean {
  return read.isFetched && read.data === undefined;
}

export function firstRead(...reads: readonly Read[]): FirstRead | undefined {
  if (reads.every((read) => read.data !== undefined)) return undefined;
  const failed = reads.filter(failedUnread);
  return {
    error: errorWorthRetry(failed.map((read) => read.error)),
    failed: failed.length > 0,
    retry: () => Promise.all(failed.map((read) => read.refetch())),
    retrying: failed.some((read) => read.isFetching),
  };
}

export function firstReadOfItem(read: ItemRead, held: boolean): FirstRead | undefined {
  if (held) return undefined;
  if (read.data === undefined) return firstRead(read);
  if (!read.isError && read.fetchStatus === "idle") return undefined;
  return {
    error: read.error,
    failed: read.isError,
    retry: () => read.refetch(),
    retrying: read.isFetching,
  };
}
