import { Button } from "@legion/design/ui";
import { useInfiniteQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import type { ZodType } from "zod";
import { errorSchema, type Page, type Receipt, selectionParams } from "../../../../shared/contract";
import { LoadError } from "../../receipt";
import { NoRows } from "./layout";

export async function readOverviewPage<T>(
  path: string,
  schema: ZodType<T>,
  receipt: Receipt,
  query: Record<string, string>,
  signal: AbortSignal
): Promise<T> {
  const params = selectionParams(receipt);
  for (const [key, value] of Object.entries(query)) params.set(key, value);
  const response = await fetch(`${path}?${params}`, { signal });
  const json: unknown = await response.json().catch(() => null);
  if (!response.ok) {
    const error = errorSchema.safeParse(json);
    throw new Error(
      error.success ? error.data.error.message : `The server returned HTTP ${response.status}.`
    );
  }
  const page = schema.safeParse(json);
  if (!page.success) throw new Error("The server returned an invalid activity page.");
  return page.data;
}

export function PagedRows<T>({
  queryKey,
  first,
  read,
  render,
  empty,
  reload,
  filter,
}: {
  queryKey: readonly unknown[];
  first: Page<T>;
  read: (cursor: string, signal: AbortSignal) => Promise<Page<T>>;
  render: (row: T) => ReactNode;
  empty: string;
  reload: () => void;
  filter?: (row: T) => boolean;
}) {
  const pages = useInfiniteQuery({
    queryKey,
    queryFn: ({ pageParam, signal }) =>
      pageParam === null ? Promise.resolve(first) : read(pageParam, signal),
    initialPageParam: null as string | null,
    initialData: { pages: [first], pageParams: [null] },
    getNextPageParam: (last) => last.next,
    enabled: false,
    retry: false,
  });
  const rows = pages.data.pages.flatMap((page) => (filter ? page.rows.filter(filter) : page.rows));
  return (
    <>
      {rows.length > 0 ? (
        <ul className="overview-list">{rows.map(render)}</ul>
      ) : (
        <NoRows label={empty} />
      )}
      {pages.error && <LoadError error={pages.error} reload={reload} action="Reload Overview" />}
      {!pages.error && pages.hasNextPage && (
        <div className="overview-pager">
          <Button
            type="button"
            variant="secondary-compact"
            pending={pages.isFetchingNextPage}
            onClick={() => void pages.fetchNextPage()}
          >
            {pages.isFetchingNextPage ? "Loading…" : "Show more"}
          </Button>
        </div>
      )}
    </>
  );
}
