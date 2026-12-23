import { Button, Dialog, DialogClose, DialogPopup, DialogTitle } from "@legion/design/ui";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { useVirtualizer } from "@tanstack/react-virtual";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { TimelineData, TimelineLeadPage } from "../../../../shared/timeline";
import type { TimeWindow } from "../../../../shared/types";
import { api, scopeParams } from "../../lib/api";
import { useTimeWindow } from "../../lib/time-window";
import { Metric, RecordLink, ViewHeading } from "../../lib/view-ui";
import type { ViewProps } from "../../routes";
import {
  type Extent,
  markerColor,
  phaseColor,
  rowHeight,
  type Selection,
  TimelineCanvas,
} from "./canvas";
import { TimelineDetails } from "./details";
import { timelineRows } from "./rows";

const time = new Intl.DateTimeFormat(undefined, {
  hour: "2-digit",
  minute: "2-digit",
  hourCycle: "h23",
  timeZone: "UTC",
});
const dayTime = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  hourCycle: "h23",
  timeZone: "UTC",
});
const question = "What happened in this issue tree?";

function queryString({ rootKey, tree }: ViewProps, window: TimeWindow) {
  const query = scopeParams(rootKey, tree.relatedRoots);
  query.set("from", window.from);
  query.set("to", window.to);
  return query.toString();
}

function fitExtent(data: TimelineData, bounds: Extent): Extent {
  let first = Number.POSITIVE_INFINITY;
  let last = Number.NEGATIVE_INFINITY;
  for (const marker of data.markers) {
    first = Math.min(first, marker.at);
    last = Math.max(last, marker.at);
  }
  for (const session of data.sessions) {
    for (const [from, to] of session.spans) {
      first = Math.min(first, from);
      last = Math.max(last, to);
    }
  }
  if (!Number.isFinite(first)) return bounds;
  const padding = Math.max(120_000, (last - first) * 0.04);
  return [Math.max(bounds[0], first - padding), Math.min(bounds[1], last + padding)];
}

function LeadsDrawer({ query, close }: { query: string; close: () => void }) {
  const leads = useInfiniteQuery({
    queryKey: ["timeline-leads", query],
    initialPageParam: 0,
    getNextPageParam: (page: TimelineLeadPage) => page.next,
    queryFn: ({ signal, pageParam }) =>
      api<TimelineLeadPage>(`/api/timeline/leads?${query}&offset=${pageParam}`, { signal }),
  });
  const entries = leads.data?.pages.flatMap((page) => page.leads);
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) close();
      }}
    >
      <DialogPopup placement="right" className="flex flex-col gap-0 p-0">
        <div className="shrink-0 border-b border-border px-4 py-3">
          <div className="flex items-start justify-between gap-2">
            <DialogTitle>Text leads</DialogTitle>
            <DialogClose render={<Button variant="ghost">Close</Button>} />
          </div>
          <p className="text-sm text-text-muted">
            These sessions mentioned an issue. They are not counted as work on it.
          </p>
        </div>
        <div className="min-h-0 overflow-auto">
          {leads.isPending && (
            <p role="status" className="p-4 text-sm text-text-muted">
              Reading text mentions…
            </p>
          )}
          {leads.error && (
            <p role="alert" className="p-4 text-sm text-danger">
              {leads.error.message}
            </p>
          )}
          {entries?.length === 0 && (
            <p className="p-4 text-sm text-text-muted">No separate text leads in this period.</p>
          )}
          <ol className="divide-y divide-border">
            {entries?.map((lead) => (
              <li
                key={`${lead.host}/${lead.id}/${lead.issueKey}`}
                className="flex items-start justify-between gap-3 px-4 py-2 text-sm"
              >
                <div className="min-w-0">
                  <RecordLink
                    session={{ id: lead.id, host: lead.host, issue: lead.issueKey }}
                    external={lead.link}
                  >
                    {lead.label}
                  </RecordLink>
                  <div className="text-xs text-text-muted">
                    Mentioned <RecordLink issue={lead.issueKey}>{lead.issueKey}</RecordLink>
                  </div>
                </div>
                <span className="shrink-0 text-xs text-text-muted">{dayTime.format(lead.at)}</span>
              </li>
            ))}
          </ol>
          {leads.hasNextPage && (
            <div className="px-4 py-3">
              <Button variant="secondary" onClick={() => void leads.fetchNextPage()}>
                {leads.isFetchingNextPage ? "Reading…" : "Read more"}
              </Button>
            </div>
          )}
        </div>
      </DialogPopup>
    </Dialog>
  );
}

function Legend() {
  const items = [
    ["Model turn", phaseColor.model, false],
    ["Tool call", phaseColor.tool, false],
    ["Waiting", phaseColor.waiting, false],
    ["Dispatch", markerColor.dispatch, true],
    ["Legion", markerColor.legion, true],
    ["GitHub", markerColor.github, true],
    ["Compaction", markerColor.compaction, true],
  ] as const;
  return (
    <ul
      aria-label="Timeline legend"
      className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-text-muted"
    >
      {items.map(([label, color, mark]) => (
        <li key={label} className="flex shrink-0 items-center gap-1.5">
          <span
            className={mark ? "size-2 rotate-45 rounded-xs" : "h-1.5 w-3 rounded-full"}
            style={{ background: color }}
            aria-hidden="true"
          />
          {label}
        </li>
      ))}
    </ul>
  );
}

function TimelineContent({
  data,
  tree,
  query,
  window,
}: Pick<ViewProps, "tree"> & { data: TimelineData; query: string; window: TimeWindow }) {
  const bounds = useMemo<Extent>(() => [Date.parse(window.from), Date.parse(window.to)], [window]);
  const fit = useMemo(() => fitExtent(data, bounds), [data, bounds]);
  const [selection, select] = useState<Selection | null>(() => {
    const params = new URLSearchParams(globalThis.location.search);
    const id = params.get("session");
    const host = params.get("host");
    if (!id) return null;
    return {
      session: data.sessions.find((item) => item.id === id && host === item.host) ?? {
        id,
        host: host ?? undefined,
        label: "Agent transcript",
        link: "",
      },
    };
  });
  const [showLeads, setShowLeads] = useState(false);
  const [manualRange, setRange] = useState<Extent | null>(null);
  const [collapsed, setCollapsed] = useState<Set<string>>(() => new Set());
  const [scroll, setScroll] = useState(0);
  const scrollRef = useRef<HTMLDivElement>(null);
  const lanes = useMemo(() => timelineRows(tree, data, collapsed), [tree, data, collapsed]);
  const virtual = useVirtualizer({
    count: lanes.length,
    getScrollElement: () => scrollRef.current,
    estimateSize: () => rowHeight,
    overscan: 4,
    getItemKey: (index) => lanes[index]?.id ?? index,
  });
  const sought = useRef(new URLSearchParams(globalThis.location.search).get("focus"));
  useEffect(() => {
    if (!sought.current) return;
    const index = lanes.findIndex((row) => "issue" in row && row.issue.key === sought.current);
    if (index >= 0) virtual.scrollToIndex(index, { align: "start" });
    sought.current = null;
  }, [lanes, virtual]);
  const range = manualRange ?? fit;
  const move = useCallback(
    (factor: number, center: number, shift: number) => {
      setRange((previous) => {
        const [from, to] = previous ?? fit;
        const oldSpan = to - from;
        const width = Math.min(bounds[1] - bounds[0], Math.max(60_000, oldSpan * factor));
        const start = Math.max(
          bounds[0],
          Math.min(bounds[1] - width, from + oldSpan * (center + shift) - width * center)
        );
        return [start, start + width];
      });
    },
    [bounds, fit]
  );
  const pan = useCallback((shift: number) => move(1, 0.5, shift), [move]);
  const zoom = useCallback((factor: number, center: number) => move(factor, center, 0), [move]);
  const toggle = (key: string) =>
    setCollapsed((previous) => {
      const next = new Set(previous);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  const virtualRows = virtual.getVirtualItems();
  const totalMarkers =
    data.markers.length + data.sessions.reduce((sum, session) => sum + session.markers.length, 0);
  const sessionCount = new Set(data.sessions.map(({ host, id }) => `${host}/${id}`)).size;
  return (
    <>
      <div className="flex flex-wrap items-end justify-between gap-x-4 gap-y-2">
        <ViewHeading question={question} readAt={data.readAt} />
        <div className="flex flex-wrap gap-3">
          <Metric value={tree.nodes.length} label="issues" />
          <Metric value={sessionCount} label="sessions" />
          <Metric value={totalMarkers} label="events" />
        </div>
        <Button variant="secondary" onClick={() => setShowLeads(true)}>
          Text mentions
        </Button>
      </div>
      <div className="mt-3 mb-2">
        <Legend />
      </div>
      <section
        aria-label="Timeline lanes"
        className="relative flex min-h-0 flex-1 flex-col overflow-hidden rounded-lg border border-border bg-surface [--timeline-label:9.25rem] sm:[--timeline-label:18rem]"
      >
        <div className="flex shrink-0 flex-wrap items-center justify-between gap-x-2 border-b border-border px-2 py-1 sm:px-3">
          <Button variant="ghost" onClick={() => setRange(bounds)}>
            Full window
          </Button>
          <div className="ml-auto flex items-center gap-0.5">
            <Button variant="ghost" aria-label="Pan earlier" onClick={() => pan(-0.33)}>
              ‹
            </Button>
            <Button variant="ghost" aria-label="Pan later" onClick={() => pan(0.33)}>
              ›
            </Button>
            <Button variant="ghost" aria-label="Zoom out" onClick={() => zoom(1.7, 0.5)}>
              −
            </Button>
            <Button variant="ghost" aria-label="Zoom in" onClick={() => zoom(1 / 1.7, 0.5)}>
              +
            </Button>
            <Button
              variant="ghost"
              aria-label="Fit activity in view"
              onClick={() => setRange(null)}
            >
              Fit
            </Button>
          </div>
        </div>
        <div className="flex h-7 shrink-0 items-center border-b border-border bg-bg text-xs text-text-muted">
          <div className="w-(--timeline-label) shrink-0 border-r border-border pl-2 sm:pl-3">
            Issue / session
          </div>
          <div className="relative mr-3 ml-1.5 flex flex-1 justify-between tabular-nums">
            <span title={dayTime.format(range[0])}>{time.format(range[0])} UTC</span>
            <span title={dayTime.format(range[1])}>{time.format(range[1])} UTC</span>
          </div>
        </div>
        <div className="relative min-h-0 flex-1">
          <div
            ref={scrollRef}
            className="absolute inset-0 overflow-auto [scrollbar-gutter:stable] [scrollbar-width:thin]"
            onScroll={(event) => setScroll(event.currentTarget.scrollTop)}
          >
            <ol
              className="relative"
              style={{ height: virtual.getTotalSize() }}
              aria-label="Issues and sessions"
            >
              {virtualRows.map((item) => {
                const row = lanes[item.index];
                if (!row) return null;
                const indent = Math.min(3, row.depth) * 8;
                return (
                  <li
                    key={item.key}
                    className={`absolute inset-x-0 top-0 flex items-stretch border-b border-border/60 ${"issue" in row ? "bg-bg/80" : "bg-surface"} ${tree.relatedRoots.includes(row.id) ? "border-t border-t-border-strong" : ""}`}
                    style={{ transform: `translateY(${item.start}px)`, height: item.size }}
                  >
                    <div
                      className="flex w-(--timeline-label) shrink-0 items-center gap-1 overflow-hidden border-r border-border text-xs sm:text-sm"
                      style={{ paddingLeft: indent + 4 }}
                    >
                      {"issue" in row ? (
                        <>
                          {row.sessionCount > 0 ? (
                            <button
                              type="button"
                              aria-label={`${collapsed.has(row.id) ? "Show" : "Hide"} ${row.issue.key} sessions`}
                              aria-expanded={!collapsed.has(row.id)}
                              onClick={() => toggle(row.id)}
                              className="grid h-full w-5 shrink-0 place-items-center rounded text-text-muted hover:bg-surface-hover"
                            >
                              <span aria-hidden="true">{collapsed.has(row.id) ? "▸" : "▾"}</span>
                            </button>
                          ) : (
                            <span className="w-5 shrink-0" aria-hidden="true" />
                          )}
                          <button
                            type="button"
                            title={row.issue.title}
                            onClick={() =>
                              select({
                                markers: row.markers,
                                title: `${row.issue.key} · ${row.issue.title}`,
                                issue: row.issue.key,
                                issueLink: import.meta.env.VITE_DISPATCH_URL
                                  ? new URL(
                                      `/issues/${encodeURIComponent(row.issue.key)}`,
                                      import.meta.env.VITE_DISPATCH_URL
                                    ).href
                                  : `dispatch://${row.issue.key}`,
                              })
                            }
                            className="flex h-full min-w-0 flex-1 items-center gap-2 pr-1 text-left hover:text-accent"
                          >
                            <strong className="shrink-0 font-semibold">{row.issue.key}</strong>
                            <span className="hidden truncate text-xs text-text-muted sm:inline">
                              {row.issue.title}
                            </span>
                          </button>
                        </>
                      ) : (
                        <>
                          {row.childCount > 0 && (
                            <button
                              type="button"
                              aria-label={`${row.childrenShown ? "Hide" : "Show"} ${row.childCount} child sessions of ${row.session.label}`}
                              aria-expanded={row.childrenShown}
                              onClick={() => toggle(row.id)}
                              className="flex h-full min-w-9 shrink-0 items-center justify-center gap-0.5 rounded border-r border-border/60 px-1 text-xs text-text-muted hover:bg-surface-hover"
                            >
                              <span aria-hidden="true">
                                {row.childrenShown ? "▾" : `▸ ${row.childCount}`}
                              </span>
                            </button>
                          )}
                          <button
                            type="button"
                            onClick={() => select({ session: row.session })}
                            className="flex h-full min-w-0 flex-1 items-center gap-2 px-1.5 text-left hover:bg-surface-hover"
                            title={row.session.label}
                          >
                            {row.childCount === 0 && (
                              <span
                                className="size-1.5 shrink-0 rounded-full bg-text-muted"
                                aria-hidden="true"
                              />
                            )}
                            <span className="truncate first-letter:uppercase">{row.label}</span>
                          </button>
                        </>
                      )}
                    </div>
                    <div aria-hidden="true" className="flex flex-1 justify-center">
                      <span className="h-full w-px bg-border/70" />
                    </div>
                  </li>
                );
              })}
            </ol>
          </div>
          <TimelineCanvas
            lanes={lanes}
            rows={virtualRows}
            range={range}
            scrollTop={scroll}
            scrollRef={scrollRef}
            onPan={pan}
            onZoom={zoom}
            onSelect={select}
          />
        </div>
      </section>
      <div className="mt-2 flex flex-wrap items-center justify-between gap-1 text-xs text-text-muted">
        <span>
          {totalMarkers === 0 && sessionCount === 0
            ? "No activity recorded in this period."
            : "Blank time has no recorded activity."}
        </span>
      </div>
      <TimelineDetails selection={selection} window={window} close={() => select(null)} />
      {showLeads && <LeadsDrawer query={query} close={() => setShowLeads(false)} />}
    </>
  );
}

export function Timeline(props: ViewProps) {
  const window = useTimeWindow();
  const query = queryString(props, window);
  const result = useQuery({
    queryKey: ["timeline", query],
    queryFn: ({ signal }) => api<TimelineData>(`/api/timeline?${query}`, { signal }),
  });
  if (result.isPending || result.error)
    return (
      <section className="grid gap-2">
        <ViewHeading question={question} />
        {result.error ? (
          <div className="flex items-start gap-3">
            <p role="alert" className="pt-2 text-sm text-danger">
              {result.error.message}
            </p>
            <Button
              variant="secondary"
              pending={result.isFetching}
              onClick={() => void result.refetch()}
            >
              Retry
            </Button>
          </div>
        ) : (
          <p role="status" className="text-sm text-text-muted">
            Reading activity…
          </p>
        )}
      </section>
    );
  return (
    <TimelineContent
      key={query}
      data={result.data}
      tree={result.data.tree}
      window={window}
      query={query}
    />
  );
}
