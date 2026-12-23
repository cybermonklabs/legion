import { Button, Field, Input } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import {
  type ColumnDef,
  flexRender,
  getCoreRowModel,
  getFilteredRowModel,
  getPaginationRowModel,
  getSortedRowModel,
  type SortingState,
  useReactTable,
} from "@tanstack/react-table";
import { type ReactNode, useState } from "react";
import { api, scopeParams } from "../../lib/api";
import type { ViewProps } from "../../routes";

export const dateTime = new Intl.DateTimeFormat("en", {
  month: "short",
  day: "numeric",
  hour: "numeric",
  minute: "2-digit",
  timeZone: "UTC",
  hourCycle: "h23",
});
export const displayDate = new Intl.DateTimeFormat("en", {
  month: "short",
  day: "numeric",
  timeZone: "UTC",
});
const dispatchOrigin = import.meta.env.VITE_DISPATCH_URL?.replace(/\/$/, "");
export const sourceLink =
  "text-text underline decoration-border-strong underline-offset-4 hover:decoration-current";

export function dispatchHref(issue: string, kind?: "comment" | "ask", id?: string) {
  const root = dispatchOrigin ? `${dispatchOrigin}/issues/` : "dispatch://";
  if (!kind || !id) return `${root}${issue}`;
  return `${root}${issue}/${dispatchOrigin ? `${kind}s` : kind}/${id}`;
}

export function pullHref({ repo, number }: { repo: string; number: number }) {
  return `https://github.com/${repo}/pull/${number}`;
}

export function titleCase(value: string) {
  const words = value.replaceAll("_", " ").toLowerCase();
  return words ? words.charAt(0).toUpperCase() + words.slice(1) : "Not recorded";
}

export function duration(ms: number) {
  const minutes = Math.round(ms / 60_000);
  if (minutes === 0) return ms === 0 ? "0 min" : "<1 min";
  if (minutes < 60) return `${minutes} min`;
  if (minutes < 24 * 60) return `${Math.round((minutes / 60) * 10) / 10} hr`;
  return `${Math.round((minutes / (24 * 60)) * 10) / 10} days`;
}

const clockTime = new Intl.DateTimeFormat("en", {
  hour: "numeric",
  minute: "2-digit",
  timeZone: "UTC",
  hourCycle: "h23",
});
export function RecordTime({ at, compact = false }: { at: number; compact?: boolean }) {
  return (
    <time
      className="whitespace-nowrap tabular-nums"
      dateTime={new Date(at).toISOString()}
      title={dateTime.format(at)}
    >
      {(compact ? clockTime : dateTime).format(at)}
    </time>
  );
}

export function SourcesRead({ at }: { at: number }) {
  return (
    <p className="text-xs text-text-muted">
      Sources read <RecordTime at={at} /> UTC
    </p>
  );
}

export function useActivityView<T>(
  view: string,
  { rootKey, tree }: ViewProps,
  filters: Record<string, string> = {},
  retainScope = false
) {
  const params = scopeParams(rootKey, tree.relatedRoots);
  const scope = params.toString();
  for (const [key, value] of Object.entries(filters)) params.set(key, value);
  const address = `/api/${view}?${params}`;
  return useQuery({
    queryKey: [view, scope, address],
    queryFn: ({ signal }) => api<T>(address, { signal }),
    placeholderData: (previous, query) =>
      retainScope && query?.queryKey[1] === scope ? previous : undefined,
  });
}

export function Figures({ items }: { items: { value: number | "—"; label: string }[] }) {
  return (
    <dl className="flex flex-wrap gap-x-6 gap-y-2 sm:gap-x-12">
      {items.map(({ value, label }) => (
        <div key={label} className="flex min-w-0 flex-col-reverse">
          <dt className="text-xs font-medium text-text-muted sm:text-sm">{label}</dt>
          <dd className="text-3xl leading-tight font-semibold tabular-nums">{value}</dd>
        </div>
      ))}
    </dl>
  );
}

export function ViewState({ error, retry }: { error: Error | null; retry?: () => void }) {
  return error ? (
    <div className="flex items-start gap-3">
      <p role="alert" className="pt-2 text-sm text-danger">
        {error.message}
      </p>
      {retry && (
        <Button variant="secondary" onClick={retry}>
          Retry
        </Button>
      )}
    </div>
  ) : (
    <p role="status" className="text-sm text-text-muted">
      Reading sources…
    </p>
  );
}

export function ActivityTable<T>({
  rows,
  columns,
  description,
  matches,
  empty,
  initialSorting,
  numeric,
  pageSize = 20,
}: {
  rows: T[];
  columns: ColumnDef<T>[];
  description: string;
  matches: string;
  empty: ReactNode;
  initialSorting: SortingState;
  numeric?: string[];
  pageSize?: number;
}) {
  const [sorting, setSorting] = useState(initialSorting);
  const [globalFilter, setGlobalFilter] = useState("");
  const table = useReactTable({
    data: rows,
    columns,
    state: { sorting, globalFilter },
    onSortingChange: setSorting,
    initialState: { pagination: { pageSize } },
    globalFilterFn: "includesString",
    getColumnCanGlobalFilter: (column) => column.columnDef.enableGlobalFilter !== false,
    getCoreRowModel: getCoreRowModel(),
    getSortedRowModel: getSortedRowModel(),
    getFilteredRowModel: getFilteredRowModel(),
    getPaginationRowModel: getPaginationRowModel(),
  });
  if (!rows.length) return <p className="py-5 text-sm text-text-muted">{empty}</p>;
  const count = table.getFilteredRowModel().rows.length;
  return (
    <div className="flex min-h-0 min-w-0 flex-col gap-2">
      <div className="flex flex-wrap items-end gap-x-3 gap-y-1">
        <div className="w-full sm:max-w-sm">
          <Field label={`Filter by ${matches}`}>
            <Input
              type="search"
              value={globalFilter}
              onChange={(event) => setGlobalFilter(event.currentTarget.value)}
            />
          </Field>
        </div>
        <span role="status" className="pb-1 text-xs tabular-nums text-text-muted">
          {count} of {rows.length}
        </span>
      </div>
      <div className="min-h-0 overflow-auto rounded-lg border border-border bg-surface">
        <table aria-label={description} className="w-full border-collapse text-sm">
          <thead className="sticky top-0 bg-surface">
            {table.getHeaderGroups().map((group) => (
              <tr key={group.id}>
                {group.headers.map((header) => {
                  const sorted = header.column.getIsSorted();
                  return (
                    <th
                      key={header.id}
                      scope="col"
                      aria-sort={sorted ? (sorted === "asc" ? "ascending" : "descending") : "none"}
                      className={`border-b border-border px-2 font-medium first:pl-3.5 last:pr-3.5 sm:px-4 ${numeric?.includes(header.column.id) ? "text-right" : "text-left"}`}
                    >
                      <button
                        type="button"
                        className="min-h-10 cursor-pointer rounded-sm text-xs font-semibold whitespace-nowrap text-text-muted hover:text-text sm:text-sm"
                        onClick={header.column.getToggleSortingHandler()}
                      >
                        {String(header.column.columnDef.header ?? header.id)}
                        <span aria-hidden="true">
                          {sorted === "asc" ? " ↑" : sorted === "desc" ? " ↓" : " ↕"}
                        </span>
                      </button>
                    </th>
                  );
                })}
              </tr>
            ))}
          </thead>
          <tbody>
            {table.getRowModel().rows.map((row) => (
              <tr
                key={row.id}
                className="border-b border-border last:border-b-0 hover:bg-surface-hover"
              >
                {row.getVisibleCells().map((cell) => (
                  <td
                    key={cell.id}
                    className={`px-2 py-1.5 align-top first:pl-3.5 last:pr-3.5 sm:px-4 ${numeric?.includes(cell.column.id) ? "text-right tabular-nums" : ""}`}
                  >
                    {flexRender(cell.column.columnDef.cell, cell.getContext())}
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
        {count === 0 && <p className="px-3 py-4 text-sm text-text-muted">No matching records.</p>}
      </div>
      {table.getPageCount() > 1 && (
        <div className="flex items-center justify-end gap-2">
          <Button
            variant="ghost"
            refused={table.getCanPreviousPage() ? undefined : "First page"}
            onClick={() => table.previousPage()}
          >
            Previous
          </Button>
          <span className="text-xs text-text-muted">
            Page {table.getState().pagination.pageIndex + 1} of {table.getPageCount()}
          </span>
          <Button
            variant="ghost"
            refused={table.getCanNextPage() ? undefined : "Last page"}
            onClick={() => table.nextPage()}
          >
            Next
          </Button>
        </div>
      )}
    </div>
  );
}
