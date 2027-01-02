import type { UseQueryResult } from "@tanstack/react-query";

export type ReadState = {
  readonly replaced: boolean;
} & (
  | { readonly kind: "loading" | "current"; readonly error?: undefined }
  | { readonly kind: "old" | "refused" | "failed"; readonly error: unknown }
);

export type PageQuery = Pick<
  UseQueryResult<unknown, unknown>,
  "data" | "error" | "fetchStatus" | "refetch"
>;

export type PageRead = ReadState &
  Pick<PageQuery, "fetchStatus"> & {
    readonly ended: { readonly error: unknown };
    readonly hash: string;
    readonly refetch: () => Promise<unknown>;
    readonly stateNow: () => ReadState;
  };

export function readFailed(
  query: Pick<UseQueryResult, "errorUpdateCount" | "isError" | "isPending">
): boolean {
  return query.isError || (query.isPending && query.errorUpdateCount > 0);
}
