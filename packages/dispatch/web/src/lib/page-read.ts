import type { RefetchOptions, UseQueryResult } from "@tanstack/react-query";

export type ReadState = {
  readonly replaced: boolean;
} & (
  | { readonly kind: "loading" | "current"; readonly error?: undefined }
  | { readonly kind: "old" | "refused" | "failed"; readonly error: unknown }
);

export type PageQuery = Pick<UseQueryResult<unknown, unknown>, "data" | "error" | "fetchStatus"> & {
  readonly refetch: (options?: RefetchOptions) => Promise<unknown>;
};

export type PageRead = ReadState &
  Pick<PageQuery, "fetchStatus" | "refetch"> & {
    readonly ended: { readonly error: unknown };
    readonly hash: string;
    readonly stateNow: () => ReadState;
  };

export function readFailed(
  query: Pick<UseQueryResult, "errorUpdateCount" | "isError" | "isPending">
): boolean {
  return query.isError || (query.isPending && query.errorUpdateCount > 0);
}
