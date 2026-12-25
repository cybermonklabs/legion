import { EmptyState } from "@legion/design/compositions";
import { Button } from "@legion/design/ui";
import { type ColumnDef, flexRender, getCoreRowModel, useReactTable } from "@tanstack/react-table";
import { useWindowVirtualizer } from "@tanstack/react-virtual";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import {
  type Fleet,
  type FleetRow,
  fleetSchema,
  rosterOrders,
} from "../../../../server/surfaces/fleet/contract";
import type { Scope, Selection } from "../../../../shared/contract";
import { isStaleGeneration } from "../../api";
import { useActivityPages } from "../../pages";
import { CoverageNotice, LoadError } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import {
  ActivityEvidence,
  Dash,
  HostData,
  hasRecord,
  LaunchEvidence,
  SessionEvidence,
  ToolEvidence,
  Utc,
  WindowBounds,
} from "./evidence";
import { LaunchTree } from "./tree";
import "./fleet.css";

function Roster({
  first,
  data,
  selection,
  reload,
}: {
  first: Fleet;
  data: FleetRow[];
  selection: Selection;
  reload: () => void;
}) {
  const [openId, setOpenId] = useState<string | null>(null);
  const columns = useMemo<ColumnDef<FleetRow>[]>(
    () => [
      {
        id: "activity",
        header: "Last record",
        cell: ({ row }) => <ActivityEvidence row={row.original} />,
      },
      {
        id: "session",
        header: "Session and placement",
        cell: ({ row }) => <SessionEvidence row={row.original} />,
      },
      {
        id: "tool",
        header: "Last recorded tool",
        cell: ({ row }) => <ToolEvidence row={row.original} since={first.repeatWindow.from} />,
      },
      { id: "launch", header: "Launch evidence" },
    ],
    [first.repeatWindow.from]
  );
  const table = useReactTable({
    data,
    columns,
    getRowId: ({ host, id }) => JSON.stringify([host, id]),
    getCoreRowModel: getCoreRowModel(),
  });
  const { rows } = table.getRowModel();
  const openIndex = openId === null ? -1 : rows.findIndex((row) => row.id === openId);
  const start = useRef<HTMLTableSectionElement>(null);
  const [scrollMargin, setScrollMargin] = useState(0);
  const virtual = useWindowVirtualizer({
    count: rows.length,
    getItemKey: useCallback((index: number) => rows[index]?.id ?? index, [rows]),
    estimateSize: () => 138,
    scrollMargin,
    overscan: 5,
  });

  useLayoutEffect(() => {
    const element = start.current;
    if (!element) return;
    const measure = () => setScrollMargin(element.getBoundingClientRect().top + window.scrollY);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(document.body);
    return () => observer.disconnect();
  }, []);

  const items = virtual.getVirtualItems();
  const above = (items[0]?.start ?? scrollMargin) - scrollMargin;
  const below = virtual.getTotalSize() - ((items.at(-1)?.end ?? scrollMargin) - scrollMargin);
  const spacer = (height: number) =>
    height > 0 && (
      <tr className="fleet-spacer">
        <td colSpan={4} style={{ height }} />
      </tr>
    );

  return (
    <table
      className="fleet-roster"
      aria-label="Live sessions"
      aria-rowcount={first.counts.sessions + first.counts.noSession + 1 + Number(openIndex >= 0)}
      data-tree-open={openIndex >= 0 || undefined}
      data-testid="fleet-result"
    >
      <thead>
        <tr className="fleet-column-head" aria-rowindex={1}>
          {table.getFlatHeaders().map((header) => (
            <th key={header.id} scope="col" className={`fleet-column-${header.column.id}`}>
              {flexRender(header.column.columnDef.header, header.getContext())}
            </th>
          ))}
        </tr>
      </thead>
      <tbody ref={start}>{spacer(above)}</tbody>
      {items.map((item) => {
        const row = rows[item.index];
        if (!row) return null;
        const open = openIndex === item.index;
        const rowIndex = item.index + 2 + Number(openIndex >= 0 && openIndex < item.index);
        return (
          <tbody key={item.key} data-index={item.index} ref={virtual.measureElement}>
            <tr className="fleet-row" aria-rowindex={rowIndex} data-open={open || undefined}>
              {row.getVisibleCells().map((cell) => (
                <td
                  key={cell.id}
                  className={`fleet-cell fleet-column-${cell.column.id}`}
                  // A cell with nothing to say is left out on the phone.
                  data-empty={
                    (!hasRecord(row.original) &&
                      (cell.column.id === "tool" ||
                        (cell.column.id === "launch" && !row.original.tree))) ||
                    undefined
                  }
                >
                  {cell.column.id === "tool" && (
                    <div aria-hidden="true" className="fleet-mobile-column">
                      Last recorded tool
                    </div>
                  )}
                  {cell.column.id === "launch" ? (
                    <>
                      <div aria-hidden="true" className="fleet-mobile-column">
                        Launch evidence
                      </div>
                      {hasRecord(row.original) ? (
                        <LaunchEvidence
                          parent={row.original.parent}
                          starter={row.original.starter}
                          firstEvent={row.original.firstEvent}
                          launchRead={row.original.launchRead}
                        />
                      ) : (
                        <Dash state="no-record" />
                      )}
                      {row.original.tree && (
                        <Button
                          variant="secondary-compact"
                          aria-expanded={open}
                          aria-label={`${open ? "Close" : "Open"} launch tree for ${row.original.title}`}
                          onClick={(event) => {
                            if (open) event.currentTarget.scrollIntoView({ block: "nearest" });
                            setOpenId(open ? null : row.id);
                          }}
                        >
                          {open ? "Close launch tree" : "Open launch tree"}
                        </Button>
                      )}
                    </>
                  ) : (
                    flexRender(cell.column.columnDef.cell, cell.getContext())
                  )}
                </td>
              ))}
            </tr>
            {open && (
              <tr className="fleet-detail-row" aria-rowindex={rowIndex + 1}>
                <td colSpan={4}>
                  <LaunchTree
                    tree={{
                      selection,
                      generation: first.receipt.generation,
                      checkpoint: first.checkpoint,
                      placement: row.original,
                      reload,
                    }}
                  />
                </td>
              </tr>
            )}
          </tbody>
        );
      })}
      <tbody>{spacer(below)}</tbody>
    </table>
  );
}

const orderLabels: Record<(typeof rosterOrders)[number], string> = {
  silence: "Furthest behind first",
  latest: "Newest record first",
};

function FleetView({
  selection,
  setSelection,
  onWindowRead,
  queryParameters,
  setQueryParameters,
}: SurfaceProps) {
  const { scope } = selection;
  const focused = scope.kind !== "all";
  const [lastFocus, setLastFocus] = useState<Exclude<Scope, { kind: "all" }> | null>(
    focused ? scope : null
  );
  useEffect(() => {
    if (scope.kind !== "all") setLastFocus(scope);
  }, [scope]);
  const focusScope = focused ? scope : lastFocus;
  const requested = queryParameters.get("order");
  const order = rosterOrders.find((value) => value === requested) ?? "silence";
  const query = useActivityPages(
    "/api/fleet",
    fleetSchema,
    selection,
    order === "silence" ? {} : { order },
    (page) => page.sessions
  );
  const first = query.data?.pages[0];
  const readWindow = first?.receipt.window;
  useEffect(() => {
    if (readWindow) onWindowRead({ selection, window: readWindow });
  }, [readWindow, onWindowRead, selection]);
  const data = useMemo(
    () => query.data?.pages.flatMap((page) => page.sessions.rows) ?? [],
    [query.data]
  );
  const stale = isStaleGeneration(query.error);
  const reload = () => void query.refetch();
  const dashRows = first
    ? first.counts.noSession +
      first.counts.noTranscript +
      first.counts.unlinked +
      first.counts.partial
    : 0;

  return (
    <main className="fleet-page">
      <header className="timeline-head fleet-head">
        <div>
          <h1>Live fleet</h1>
          <p className="fleet-muted">Running sessions and their last recorded activity.</p>
        </div>
        <fieldset className="fleet-scope">
          <legend className="sr-only">Fleet scope</legend>
          <Button
            variant={focused ? "primary" : "secondary"}
            aria-pressed={focused}
            refused={focusScope ? undefined : "Select an issue tree or project in Scope first."}
            onClick={() => {
              if (!focused && focusScope) setSelection({ ...selection, scope: focusScope });
            }}
          >
            {focusScope?.kind === "project" ? "Project scope" : "Tree scope"}
          </Button>
          <Button
            variant={focused ? "secondary" : "primary"}
            aria-pressed={!focused}
            onClick={() => {
              if (focused) setSelection({ ...selection, scope: { kind: "all" } });
            }}
          >
            All fleet
          </Button>
        </fieldset>
      </header>
      {query.isPending && (
        <p className="loading" role="status">
          Loading live sessions…
        </p>
      )}
      {query.error && !first && <LoadError error={query.error} reload={reload} />}
      {first && (
        <>
          <HostData hosts={first.hosts} observedAt={first.observedAt} />
          <div className="fleet-summary">
            <p
              data-sessions={first.counts.sessions}
              data-no-session={first.counts.noSession}
              data-no-transcript={first.counts.noTranscript}
              data-unlinked={first.counts.unlinked}
              data-roster={first.rosterState}
            >
              <strong>
                {first.counts.sessions} running{" "}
                {first.counts.sessions === 1 ? "session" : "sessions"}
              </strong>{" "}
              at <Utc at={first.observedAt} />
              {first.rosterState === "partial" && <> · part of the roster could not be read</>}
              {first.counts.noSession > 0 && (
                <>
                  {" "}
                  · {first.counts.noSession} {first.counts.noSession === 1 ? "pod" : "pods"} with no
                  live session
                </>
              )}
              {first.counts.noTranscript > 0 && (
                <> · {first.counts.noTranscript} with no imported transcript</>
              )}
              {first.counts.unlinked > 0 && (
                <> · {first.counts.unlinked} whose stored transcript cannot be linked</>
              )}
              {focused && <> · {first.receipt.label}</>}
            </p>
            {dashRows > 0 && (
              <p className="fleet-muted" data-dash-rows={dashRows}>
                A dash (—) marks a value the store does not hold for a session or this page could
                not read; {dashRows} {dashRows === 1 ? "row has" : "rows have"} one.
              </p>
            )}
            <CoverageNotice receipt={first.receipt} />
          </div>
          <details className="fleet-explainer">
            <summary>How to read this page</summary>
            <p>
              A session's last record is the newest one imported. An import can hold a file only up
              to an earlier time, so a session can have newer records than this page shows. Furthest
              behind first orders by how far a session's last record is behind its host's newest
              imported record.
            </p>
            <p>
              Tool repeats count earlier identical calls from{" "}
              <WindowBounds window={first.repeatWindow} />. The last call may be outside that
              window.
            </p>
            <p>
              A launch fact shows only when a record states it: the recorded parent, who started the
              session, and its first recorded event.
            </p>
          </details>
          <fieldset className="fleet-scope fleet-order">
            <legend>Order</legend>
            {rosterOrders.map((value) => (
              <Button
                key={value}
                variant={value === order ? "primary" : "secondary"}
                aria-pressed={value === order}
                onClick={() => {
                  if (value === order) return;
                  const next = new URLSearchParams(queryParameters);
                  if (value === "silence") next.delete("order");
                  else next.set("order", value);
                  setQueryParameters(next);
                }}
              >
                {orderLabels[value]}
              </Button>
            ))}
          </fieldset>
          {data.length === 0 ? (
            <EmptyState
              label="Empty fleet roster"
              message="No live sessions observed in this scope."
            />
          ) : (
            <Roster
              key={JSON.stringify([selection, order, first.receipt.generation])}
              first={first}
              data={data}
              selection={selection}
              reload={reload}
            />
          )}
          {query.error && (
            <LoadError
              error={query.error}
              action={stale ? "Reload fleet" : "Retry"}
              reload={() =>
                void (!stale && query.isFetchNextPageError
                  ? query.fetchNextPage()
                  : query.refetch())
              }
            />
          )}
          {query.hasNextPage && !query.isFetchNextPageError && (
            <div className="fleet-paging">
              <Button
                data-roster-more
                pending={query.isFetchingNextPage}
                onClick={() => void query.fetchNextPage()}
              >
                Load more sessions
              </Button>
            </div>
          )}
        </>
      )}
    </main>
  );
}

export default {
  path: "/fleet",
  label: "Live fleet",
  order: 30,
  queryParameters: [{ name: "order" }],
  Component: FleetView,
} satisfies SurfaceDescriptor;
