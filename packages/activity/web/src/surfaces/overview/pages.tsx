import { Button } from "@legion/design/ui";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useState } from "react";
import type { ZodType } from "zod";
import {
  type Coverage,
  type Page,
  type Receipt,
  selectionParams,
} from "../../../../shared/contract";
import { readActivityResponse } from "../../api";
import { LoadError } from "../../receipt";
import { NoRows } from "./layout";

/** A later page of a list, with the claim its response gave for the list's figure. */
export type ClaimedPage<T> = { page: Page<T>; claim: Coverage };

export async function readOverviewPage<T>(
  path: string,
  schema: ZodType<T>,
  receipt: Receipt,
  query: Record<string, string>,
  signal: AbortSignal,
  headers?: HeadersInit
): Promise<T> {
  const params = selectionParams(receipt);
  for (const [key, value] of Object.entries(query)) params.set(key, value);
  const response = await fetch(`${path}?${params}`, { signal, headers });
  // The shared reader keeps the server's error code, so a refused page reads as a refusal.
  return readActivityResponse(
    response,
    schema,
    "The server returned an invalid activity page.",
    signal
  );
}

/**
 * A list read a page at a time. `note` says, above the rows, what is not known about the rows
 * shown, so the rows leave that out. A later page keeps the claim its response gave: when that
 * claim differs from `claim`, the first page's, and is not complete, its state and reason follow
 * the rows it brought. `more` names the button that reads the next page; with `folded`, the rows
 * it picks wait behind that button too. With `all`, the button reads every remaining page.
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
  folded,
  all = false,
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
  folded?: (row: T) => boolean;
  all?: boolean;
  reload: () => void;
}) {
  const [open, setOpen] = useState(false);
  const client = useQueryClient();
  const start = { pages: [{ page: first, claim }], pageParams: [null] };
  const pages = useInfiniteQuery({
    queryKey,
    queryFn: ({ pageParam, signal }) =>
      pageParam === null ? Promise.resolve({ page: first, claim }) : read(pageParam, signal),
    initialPageParam: null as string | null,
    initialData: start,
    getNextPageParam: (last) => last.page.next,
    enabled: false,
    retry: false,
  });
  // The parent keeps the same first page while a new read gives the same rows. A first page with
  // other rows (a hold withheld some) starts the list over: the later pages it had read belong to
  // the list it replaces, so they are not shown again.
  const current = pages.data.pages[0]?.page === first;
  useEffect(() => {
    if (!current) client.setQueryData(queryKey, start);
  });
  const data = current ? pages.data : start;
  const hasNextPage = current ? pages.hasNextPage : first.next !== null;
  const rows = data.pages.flatMap(({ page }) => page.rows);
  const shown = folded && !open ? rows.filter((row) => !folded(row)) : rows;
  const said = ({ state, detail }: Coverage) => `${state}: ${detail ?? ""}`;
  const later = new Map(
    data.pages
      .slice(1)
      .flatMap(({ claim: page }) =>
        page.state === "complete" || said(page) === said(claim) ? [] : [[said(page), page] as const]
      )
  );
  async function showMore() {
    setOpen(true);
    let next = hasNextPage;
    while (next) {
      const result = await pages.fetchNextPage();
      next = all && !result.isError && result.hasNextPage;
    }
  }
  return (
    <>
      {rows.length === 0 ? (
        <NoRows label={empty} />
      ) : (
        shown.length > 0 && (
          <>
            {note?.(shown)}
            <ul className="overview-list">{shown.map(render)}</ul>
          </>
        )
      )}
      {[...later].map(([key, page]) => (
        <p key={key} className="overview-muted" data-page-claim={page.state}>
          {page.state === "unknown" ? `Unknown · ${page.detail}` : page.detail}
        </p>
      ))}
      {pages.error && <LoadError error={pages.error} reload={reload} action="Reload Overview" />}
      {!pages.error && (hasNextPage || shown.length < rows.length) && (
        <div className="overview-pager">
          <Button
            type="button"
            variant="secondary-compact"
            pending={pages.isFetchingNextPage}
            onClick={() => void showMore()}
          >
            {pages.isFetchingNextPage ? "Loading…" : more}
          </Button>
        </div>
      )}
    </>
  );
}
