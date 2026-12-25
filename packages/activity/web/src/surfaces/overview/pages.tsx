import { Button } from "@legion/design/ui";
import { useInfiniteQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import type { ZodType } from "zod";
import {
  type Coverage,
  errorSchema,
  type Page,
  type Receipt,
  selectionParams,
} from "../../../../shared/contract";
import { LoadError } from "../../receipt";
import { NoRows } from "./layout";

/** A later page of a list, with the claim its response gave for the list's figure. */
export type ClaimedPage<T> = { page: Page<T>; claim: Coverage };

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

/**
 * A list read a page at a time. `note` says, above the rows, what is not known about the rows
 * shown, so the rows leave that out. A later page keeps the claim its response gave: when that
 * claim differs from `claim`, the first page's, and is not complete, its state and reason follow
 * the rows it brought. `more` names the button that reads the next page.
 */
export function PagedRows<T>({
  queryKey,
  first,
  claim,
  read,
  render,
  note,
  empty,
  more = "Show more",
  reload,
}: {
  queryKey: readonly unknown[];
  first: Page<T>;
  claim: Coverage;
  read: (cursor: string, signal: AbortSignal) => Promise<ClaimedPage<T>>;
  render: (row: T) => ReactNode;
  note?: (rows: readonly T[]) => ReactNode;
  empty: string;
  more?: string;
  reload: () => void;
}) {
  const pages = useInfiniteQuery({
    queryKey,
    queryFn: ({ pageParam, signal }) =>
      pageParam === null ? Promise.resolve({ page: first, claim }) : read(pageParam, signal),
    initialPageParam: null as string | null,
    initialData: { pages: [{ page: first, claim }], pageParams: [null] },
    getNextPageParam: (last) => last.page.next,
    enabled: false,
    retry: false,
  });
  const rows = pages.data.pages.flatMap(({ page }) => page.rows);
  const said = ({ state, detail }: Coverage) => `${state}: ${detail ?? ""}`;
  const later = new Map(
    pages.data.pages
      .slice(1)
      .flatMap(({ claim: page }) =>
        page.state === "complete" || said(page) === said(claim) ? [] : [[said(page), page] as const]
      )
  );
  return (
    <>
      {rows.length > 0 ? (
        <>
          {note?.(rows)}
          <ul className="overview-list">{rows.map(render)}</ul>
        </>
      ) : (
        <NoRows label={empty} />
      )}
      {[...later].map(([key, page]) => (
        <p key={key} className="overview-muted" data-page-claim={page.state}>
          {page.state === "unknown" ? `Unknown · ${page.detail}` : page.detail}
        </p>
      ))}
      {pages.error && <LoadError error={pages.error} reload={reload} action="Reload Overview" />}
      {!pages.error && pages.hasNextPage && (
        <div className="overview-pager">
          <Button
            type="button"
            variant="secondary-compact"
            pending={pages.isFetchingNextPage}
            onClick={() => void pages.fetchNextPage()}
          >
            {pages.isFetchingNextPage ? "Loading…" : more}
          </Button>
        </div>
      )}
    </>
  );
}
