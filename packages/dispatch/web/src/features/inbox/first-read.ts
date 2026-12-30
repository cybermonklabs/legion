import type { UseQueryResult } from "@tanstack/react-query";

type Read = Pick<UseQueryResult, "data" | "isFetched" | "isFetching" | "refetch">;

export interface FirstRead {
  readonly failed: boolean;
  readonly retry: () => void;
  readonly retrying: boolean;
}

export function failedUnread(read: Pick<Read, "data" | "isFetched">): boolean {
  return read.isFetched && read.data === undefined;
}

export function firstRead(...reads: readonly Read[]): FirstRead | undefined {
  if (reads.every((read) => read.data !== undefined)) return undefined;
  const failed = reads.filter(failedUnread);
  return {
    failed: failed.length > 0,
    retry: () => {
      for (const read of failed) void read.refetch();
    },
    retrying: failed.some((read) => read.isFetching),
  };
}
