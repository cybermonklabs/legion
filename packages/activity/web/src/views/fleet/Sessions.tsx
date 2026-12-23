import { Button, Field, Input } from "@legion/design/ui";
import {
  type ColumnDef,
  flexRender,
  getCoreRowModel,
  getFilteredRowModel,
  getSortedRowModel,
  type SortingState,
  useReactTable,
} from "@tanstack/react-table";
import { useState } from "react";
import type { FleetCall, FleetReading, FleetRow } from "../../../../shared/fleet";

const notRecorded = <span className="text-text-muted">Not recorded</span>;
const date = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
});
const toolLabels: Record<string, string> = {
  bash: "Shell command",
  read: "Read",
  write: "Write",
  edit: "Edit",
  grep: "Search",
  glob: "Find files",
  task: "Agent launch",
  wait: "Wait",
};
const titles = ["Session", "Host", "Started by", "Issue", "Last recorded activity"];
const sortKeys = ["title", "host", "starter", "issues", "activity"];

function starterName(row: FleetRow) {
  switch (row.starter.kind) {
    case "typed":
      return "Typed first message, no parent recorded";
    case "parent":
      return row.starter.title || `Session ${row.starter.id.slice(0, 6)}`;
    case "unknown":
      return "Unknown";
  }
}

function IssueLink({ tie, hours }: { tie: FleetRow["ties"][number]; hours: number }) {
  const window = hours <= 6 ? 6 : hours <= 24 ? 24 : hours <= 72 ? 72 : 168;
  return (
    <a
      className="w-fit whitespace-nowrap text-accent hover:underline"
      href={`/timeline?root=${encodeURIComponent(tie.issueKey)}&related=&hours=${window}`}
      title={tie.source}
    >
      {tie.issueKey}
      <span className="text-text-muted"> · {tie.level}</span>
    </a>
  );
}

function CallEvidence({ call, frontier }: { call: FleetCall | null; frontier?: number | null }) {
  if (!call) return <span className="text-xs text-text-muted">Last tool call not recorded</span>;
  const label = toolLabels[call.tool] ?? call.tool;
  const repeating = call.count > 1 && call.firstAt !== null;
  const freshness = frontier
    ? `Records imported up to ${date.format(frontier)}`
    : "Host import time not recorded";
  return (
    <details className="mt-1 text-xs text-text-muted">
      <summary className="cursor-pointer rounded">
        {repeating
          ? `${call.count} identical ${call.tool === "wait" ? "waits" : `calls to ${label}`} since ${date.format(call.firstAt ?? call.at)}`
          : `Last tool call: ${label}`}
        {repeating && call.detail === "{}" && (
          <>
            : <code>{call.detail}</code>
          </>
        )}
        {repeating && <span className="block">{freshness}</span>}
      </summary>
      <div className="space-y-1 border-l border-border pl-2 pt-1">
        <p>Last call · {date.format(call.at)}</p>
        {call.detail ? (
          <p className="wrap-anywhere">{call.detail}</p>
        ) : (
          <p>No displayable call description</p>
        )}
        {!repeating && <p>{freshness}</p>}
      </div>
    </details>
  );
}

export function Sessions({
  rows,
  quietOnly,
  hours,
  frontiers,
}: {
  rows: FleetRow[];
  quietOnly: boolean;
  hours: number;
  frontiers: FleetReading["frontiers"];
}) {
  const [filter, setFilter] = useState("");
  const [repeatingOnly, setRepeatingOnly] = useState(false);
  const frontierByHost = new Map(frontiers.map(({ host, at }) => [host, at]));
  const [sorting, setSorting] = useState<SortingState>([{ id: "activity", desc: true }]);
  const columns: ColumnDef<FleetRow>[] = [
    {
      id: "title",
      header: titles[0],
      accessorKey: "title",
      cell: ({ row: { original: row } }) => (
        <span title={`${row.title} (${row.id})`} className="line-clamp-2 break-words font-medium">
          {row.title}
        </span>
      ),
    },
    {
      id: "host",
      header: titles[1],
      accessorKey: "host",
      cell: ({ row: { original: row } }) => (
        <div className="min-w-0">
          <span
            title={row.node ? `${row.host} on ${row.node}` : row.host}
            className="block truncate"
          >
            {row.host}
          </span>
          <span className="text-xs text-text-muted">
            {row.kind === "box" ? "Box" : "Pod"}
            {row.reservation && ` · ${row.reservation.cpu} CPU · ${row.reservation.memory}`}
          </span>
        </div>
      ),
    },
    {
      id: "starter",
      header: titles[2],
      accessorFn: starterName,
      cell: ({ row: { original: row } }) => (
        <span
          title={
            row.starter.kind === "parent" ? `${starterName(row)} (${row.starter.id})` : undefined
          }
          className="line-clamp-2 break-words"
        >
          {starterName(row)}
        </span>
      ),
    },
    {
      id: "issues",
      header: titles[3],
      accessorFn: (row) =>
        row.ties
          .map(({ issueKey }) => issueKey)
          .sort()
          .join(" "),
      cell: ({ row: { original: row } }) =>
        row.ties.length ? (
          <div className="grid gap-1">
            {row.ties.slice(0, 2).map((tie) => (
              <IssueLink key={tie.issueKey} tie={tie} hours={hours} />
            ))}
            {row.ties.length > 2 && (
              <details>
                <summary className="cursor-pointer text-xs text-text-muted">
                  +{row.ties.length - 2} more
                </summary>
                <div className="mt-1 grid gap-1">
                  {row.ties.slice(2).map((tie) => (
                    <IssueLink key={tie.issueKey} tie={tie} hours={hours} />
                  ))}
                </div>
              </details>
            )}
          </div>
        ) : (
          notRecorded
        ),
    },
    {
      id: "activity",
      header: titles[4],
      accessorFn: (row) => row.lastActivity?.at,
      sortUndefined: "last",
      cell: ({ row: { original: row } }) => (
        <>
          {row.lastActivity ? (
            <div className={row.quiet ? "text-text" : "text-text-muted"}>
              {row.quiet
                ? "No activity recorded since "
                : `${toolLabels[row.lastActivity.label] ?? row.lastActivity.label} · `}
              <time
                className="whitespace-nowrap"
                dateTime={new Date(row.lastActivity.at).toISOString()}
              >
                {date.format(row.lastActivity.at)}
              </time>
              {row.activityCoverage === "current" && (
                <span className="block text-xs">Up to date to the last import</span>
              )}
              {row.activityCoverage === "unimported" && (
                <span className="block text-xs">Newer local transcript not yet imported</span>
              )}
            </div>
          ) : (
            notRecorded
          )}
          <CallEvidence
            call={row.lastCall}
            frontier={row.lastCall ? frontierByHost.get(row.lastCall.host) : undefined}
          />
        </>
      ),
    },
  ];
  const table = useReactTable({
    data: rows,
    columns,
    state: { sorting, globalFilter: filter },
    onSortingChange: setSorting,
    onGlobalFilterChange: setFilter,
    getRowId: (row) => row.id,
    getCoreRowModel: getCoreRowModel(),
    getSortedRowModel: getSortedRowModel(),
    getFilteredRowModel: getFilteredRowModel(),
    getColumnCanGlobalFilter: (column) => column.id === "title",
    globalFilterFn: ({ original: row }, _column, value: string) => {
      const words = value.trim().toLowerCase().split(/\s+/);
      const haystack = [
        row.id,
        row.title,
        row.host,
        row.node,
        row.kind,
        starterName(row),
        row.starter.kind === "parent" ? row.starter.id : "",
        row.ties.map(({ issueKey, level }) => `${issueKey} ${level}`).join(" "),
      ]
        .join(" ")
        .toLowerCase();
      return words.every((word) => haystack.includes(word));
    },
  });
  const shown = table
    .getRowModel()
    .rows.filter(
      ({ original }) =>
        (!quietOnly || original.quiet) && (!repeatingOnly || (original.lastCall?.count ?? 0) > 1)
    );
  const sort = sorting[0];
  return (
    <section aria-label="Running sessions" className="flex min-h-0 flex-1 flex-col gap-2">
      <div className="flex flex-wrap items-end gap-x-3 gap-y-2">
        <div className="min-w-48 flex-1 sm:max-w-sm">
          <Field label="Filter by session, host, starter or issue">
            <Input
              type="search"
              value={filter}
              onChange={(event) => setFilter(event.currentTarget.value)}
            />
          </Field>
        </div>
        <p aria-live="polite" className="text-xs tabular-nums text-text-muted">
          {shown.length} shown
        </p>
        <label className="flex cursor-pointer items-center gap-1.5 text-xs text-text-muted">
          <input
            type="checkbox"
            checked={repeatingOnly}
            onChange={(event) => setRepeatingOnly(event.currentTarget.checked)}
          />
          Repeating last call
        </label>
        <select
          aria-label="Sort sessions"
          className="ml-auto max-w-40 rounded-md border border-border bg-bg px-2 py-1 text-xs md:hidden"
          value={sort ? `${sort.id}:${sort.desc}` : "activity:true"}
          onChange={(event) => {
            const [id, desc] = event.currentTarget.value.split(":");
            if (id) setSorting([{ id, desc: desc === "true" }]);
          }}
        >
          {sortKeys.flatMap((key, index) =>
            [false, true].map((desc) => (
              <option key={`${key}:${desc}`} value={`${key}:${desc}`}>
                {titles[index]} {desc ? "↓" : "↑"}
              </option>
            ))
          )}
        </select>
      </div>
      <section
        className="fleet-scroll min-h-0 flex-1 overflow-auto rounded-lg border border-border bg-surface"
        aria-label="Session table, scroll for more rows"
      >
        <table className="fleet-table w-full table-fixed text-sm" aria-label="Running sessions">
          <thead className="sr-only bg-surface md:not-sr-only md:sticky md:top-0 md:z-10">
            {table.getHeaderGroups().map((group) => (
              <tr key={group.id}>
                {group.headers.map((header, index) => (
                  <th
                    key={header.id}
                    scope="col"
                    aria-sort={
                      header.column.getIsSorted() === "asc"
                        ? "ascending"
                        : header.column.getIsSorted() === "desc"
                          ? "descending"
                          : "none"
                    }
                    className={`${index === 0 ? "w-[24%]" : index === 4 ? "w-[23%]" : ""} border-b border-border px-2 py-1 text-left`}
                  >
                    <Button variant="ghost" onClick={header.column.getToggleSortingHandler()}>
                      {`${header.column.columnDef.header} ${header.column.getIsSorted() === "asc" ? "↑" : header.column.getIsSorted() === "desc" ? "↓" : "↕"}`}
                    </Button>
                  </th>
                ))}
              </tr>
            ))}
          </thead>
          <tbody>
            {shown.map((row) => (
              <tr key={row.id} className="border-b border-border last:border-b-0">
                {row.getVisibleCells().map((cell, index) => (
                  <td key={cell.id} className="min-w-0 px-3 py-2 align-top md:h-14">
                    {index > 0 && (
                      <span className="block text-xs text-text-muted md:hidden">
                        {titles[index]}
                      </span>
                    )}
                    {flexRender(cell.column.columnDef.cell, cell.getContext())}
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
        {!shown.length && (
          <p className="p-5 text-sm text-text-muted">
            {rows.length ? "No sessions match." : "No running sessions were confirmed."}
          </p>
        )}
      </section>
    </section>
  );
}
