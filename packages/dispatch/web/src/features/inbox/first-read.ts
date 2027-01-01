import type { UseQueryResult } from "@tanstack/react-query";

type Read = Pick<UseQueryResult, "data" | "isFetched" | "isFetching" | "refetch">;
type ItemRead = Read & Pick<UseQueryResult, "fetchStatus" | "isError">;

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

export function firstReadOfItem(read: ItemRead, held: boolean): FirstRead | undefined {
  if (held) return undefined;
  if (read.data === undefined) return firstRead(read);
  if (!read.isError && read.fetchStatus === "idle") return undefined;
  return { failed: read.isError, retry: () => void read.refetch(), retrying: read.isFetching };
}
