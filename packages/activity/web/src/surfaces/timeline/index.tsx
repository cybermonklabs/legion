import { EmptyState, Row } from "@legion/design/compositions";
import { Status } from "@legion/design/forms";
import { Button } from "@legion/design/ui";
import { skipToken, useQuery } from "@tanstack/react-query";
import { type ColumnDef, flexRender, getCoreRowModel, useReactTable } from "@tanstack/react-table";
import { useWindowVirtualizer } from "@tanstack/react-virtual";
import {
  lazy,
  Suspense,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import type { Selection, Window } from "../../../../shared/contract";
import {
  activityResolutionMs,
  type IssueRow,
  rolesSchema,
  sessionsSchema,
  type Timeline,
  timelineSchema,
} from "../../../../shared/timeline";
import { isStaleGeneration, readActivity } from "../../api";
import { useActivityPages } from "../../pages";
import { CoverageNotice, LoadError } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { Inspector, sessionName, type Target } from "./inspector";
import { Lane, Ruler } from "./plot";
import {
  activeEffortLabel,
  classifiedWaitingLabel,
  countLabel,
  stamp,
  unknownTimeLabel,
  words,
  workCoverageLabel,
} from "./present";

const Minimap = lazy(() => import("./minimap"));
const timelinePath = "/api/timeline";
const rowHeight = 44;
const targetKey = (target: Target) =>
  JSON.stringify(
    target.kind === "issue"
      ? [target.issue.key]
      : target.kind === "role"
        ? [target.issue.key, target.role.role]
        : [target.issue.key, target.role.role, target.session.host, target.session.sessionId]
  );

interface RowData {
  id: string;
  target: Target;
}

function TimelineRows({
  first,
  issues,
  selection,
  reload,
}: {
  first: Timeline;
  issues: IssueRow[];
  selection: Selection;
  reload: () => void;
}) {
  const [issueKey, setIssue] = useState<string>();
  const [role, setRole] = useState<string>();
  const [inspector, setInspector] = useState<{
    target: Target;
    tab: "summary" | "events";
    serial: number;
  }>();
  const heading = useRef<HTMLHeadingElement>(null);
  const invoker = useRef<HTMLElement | null>(null);
  const tree = useRef<HTMLDivElement>(null);
  const [scrollMargin, setScrollMargin] = useState(0);
  const generation = first.receipt.generation;
  const roles = useQuery({
    queryKey: [timelinePath, "roles", selection, generation, issueKey],
    queryFn:
      issueKey === undefined
        ? skipToken
        : ({ signal }) =>
            readActivity(`${timelinePath}/roles`, rolesSchema, selection, signal, {
              issue: issueKey,
              generation,
            }),
  });
  const sessions = useActivityPages(
    `${timelinePath}/sessions`,
    sessionsSchema,
    selection,
    { issue: issueKey ?? "", role: role ?? "", generation },
    (page) => page.sessions,
    role !== undefined
  );

  const rows = useMemo(() => {
    const rows: RowData[] = [];
    function add(target: Target) {
      rows.push({ id: targetKey(target), target });
    }
    for (const issue of issues) {
      add({ kind: "issue", issue });
      if (issue.key !== issueKey) continue;
      for (const roleRow of roles.data?.roles ?? []) {
        add({ kind: "role", issue, role: roleRow });
        if (roleRow.role !== role) continue;
        for (const page of sessions.data?.pages ?? []) {
          for (const session of page.sessions.rows)
            add({ kind: "session", issue, role: roleRow, session });
        }
      }
    }
    return rows;
  }, [issues, issueKey, role, roles.data, sessions.data]);

  const open = useCallback((target: Target, tab: "summary" | "events", button: HTMLElement) => {
    invoker.current = button;
    setInspector((current) => ({ target, tab, serial: (current?.serial ?? 0) + 1 }));
  }, []);
  useLayoutEffect(() => {
    if (!inspector) return;
    const follow = matchMedia("(width < 860px)").matches;
    heading.current?.focus({ preventScroll: !follow });
  }, [inspector]);

  const ceiling = Math.max(1, ...first.density);
  const bucketMs = first.bucketMs;
  const activityFrom = first.receipt.window.from;
  const duration = Date.parse(first.receipt.window.to) - Date.parse(activityFrom);
  const columns = useMemo<ColumnDef<RowData>[]>(
    () => [
      {
        id: "item",
        header: "Issue / role / session",
        cell: ({
          row: {
            original: { target },
          },
        }) => {
          const { issue } = target;
          const label =
            target.kind === "issue"
              ? issue.key
              : target.kind === "role"
                ? words(target.role.role)
                : sessionName(target.session);
          const expanded =
            target.kind === "issue"
              ? issueKey === issue.key
              : target.kind === "role" && role === target.role.role;
          return (
            <div className="row-label" data-level={target.kind}>
              {target.kind !== "session" && (
                <button
                  className="fold"
                  type="button"
                  aria-expanded={expanded}
                  aria-label={`${expanded ? "Collapse" : "Expand"} ${label}${target.kind === "role" ? ` for ${issue.key}` : ""}`}
                  onClick={() => {
                    if (target.kind === "issue") {
                      setIssue(expanded ? undefined : issue.key);
                      setRole(undefined);
                    } else setRole(expanded ? undefined : target.role.role);
                  }}
                >
                  <svg viewBox="0 0 12 12" aria-hidden="true">
                    <path
                      d="m4 2 4 4-4 4"
                      fill="none"
                      stroke="currentColor"
                      strokeLinecap="round"
                      strokeLinejoin="round"
                    />
                  </svg>
                </button>
              )}
              <button
                className="row-title"
                type="button"
                aria-label={`Inspect ${label}`}
                title={target.kind === "issue" ? (issue.title ?? issue.key) : label}
                onClick={(event) => open(target, "summary", event.currentTarget)}
              >
                {target.kind === "issue" && issue.status && (
                  <Status value={{ domain: "issue", state: issue.status }} />
                )}
                <span className="row-key">{label}</span>
                {target.kind === "issue" && issue.title && (
                  <span className="row-description">{issue.title}</span>
                )}
                {target.kind === "session" && target.session.title && (
                  <span className="session-suffix">…{target.session.sessionId.slice(-6)}</span>
                )}
              </button>
            </div>
          );
        },
      },
      {
        id: "activity",
        header: "Activity (UTC)",
        cell: ({
          row: {
            original: { target },
          },
        }) => {
          const data =
            target.kind === "issue"
              ? target.issue
              : target.kind === "role"
                ? target.role
                : target.session;
          return (
            <Lane
              buckets={duration >= activityResolutionMs ? data.buckets : null}
              ceiling={ceiling}
              marks={target.kind === "issue" ? target.issue.marks : undefined}
              inspect={(button) => open(target, "events", button)}
              label={target.issue.key}
              bucketMs={bucketMs}
              duration={duration}
              activityFrom={activityFrom}
              activityThrough={data.activityThrough}
            />
          );
        },
      },
      {
        id: "effort",
        header: "Active effort",
        cell: ({
          row: {
            original: { target },
          },
        }) => {
          const data =
            target.kind === "issue"
              ? target.issue
              : target.kind === "role"
                ? target.role
                : target.session;
          const sessions = "sessions" in data ? data.sessions : undefined;
          const partial = data.partialWorkSessions;
          const incomplete = workCoverageLabel(partial, sessions, data.activityThrough);
          const unknown = unknownTimeLabel(data.timeByPart);
          return (
            <div className="row-effort">
              <span>{activeEffortLabel(data.timeByPart, partial)}</span>
              {unknown && <small className="row-work-coverage">{unknown}</small>}
              {incomplete ? (
                <small className="row-work-coverage" title={incomplete}>
                  <span className="sr-only">{incomplete}</span>
                  <span aria-hidden="true">
                    {sessions === undefined
                      ? countLabel(partial, "session")
                      : `${partial} of ${sessions}`}{" "}
                    incomplete
                  </span>
                </small>
              ) : sessions !== undefined ? (
                <small>{countLabel(sessions, "session")}</small>
              ) : null}
            </div>
          );
        },
      },
    ],
    [issueKey, role, activityFrom, ceiling, bucketMs, duration, open]
  );
  const table = useReactTable({
    data: rows,
    columns,
    getCoreRowModel: getCoreRowModel(),
    getRowId: (row) => row.id,
  });
  const visible = table.getRowModel().rows;
  const virtualizer = useWindowVirtualizer({
    count: visible.length,
    getItemKey: useCallback((index: number) => visible[index]?.id ?? index, [visible]),
    estimateSize: () => rowHeight,
    overscan: 8,
    scrollMargin,
  });
  useLayoutEffect(() => {
    if (!tree.current) return;
    const measure = () => {
      if (tree.current) setScrollMargin(tree.current.getBoundingClientRect().top + window.scrollY);
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(document.body);
    const parent = tree.current.parentElement;
    if (parent) observer.observe(parent);
    return () => observer.disconnect();
  }, []);
  const items = virtualizer.getVirtualItems();
  const selected = inspector && targetKey(inspector.target);
  const branchError =
    (role !== undefined && sessions.error) || (issueKey !== undefined && roles.error);
  const pending =
    (role !== undefined && sessions.isPending) || (issueKey !== undefined && roles.isPending);
  const stale = branchError && isStaleGeneration(branchError);
  const retryBranch = () => {
    if (stale) reload();
    else if (role !== undefined && sessions.error) {
      void (sessions.isFetchNextPageError ? sessions.fetchNextPage() : sessions.refetch());
    } else void roles.refetch();
  };
  return (
    <div className={`timeline-workspace${inspector ? " has-inspector" : ""}`}>
      <div className="timeline-grid">
        <div className="lane-head">
          {table.getFlatHeaders().map((header) =>
            header.column.id === "activity" ? (
              <div key={header.id}>
                <span className="sr-only">Activity (UTC)</span>
                <Ruler window={first.receipt.window} />
              </div>
            ) : (
              <div key={header.id}>
                {flexRender(header.column.columnDef.header, header.getContext())}
              </div>
            )
          )}
        </div>
        <div className="virtual-lanes" ref={tree} style={{ height: virtualizer.getTotalSize() }}>
          {items.map((item) => {
            const row = visible[item.index];
            if (!row) return null;
            return (
              <Row
                key={row.id}
                className="activity-lane"
                selected={row.id === selected}
                style={{ transform: `translateY(${item.start - scrollMargin}px)` }}
              >
                {row.getVisibleCells().map((cell) => (
                  <div className={`lane-cell cell-${cell.column.id}`} key={cell.id}>
                    {flexRender(cell.column.columnDef.cell, cell.getContext())}
                  </div>
                ))}
              </Row>
            );
          })}
        </div>
        {pending && (
          <p className="lane-message" role="status">
            {role !== undefined ? "Loading sessions…" : "Loading roles…"}
          </p>
        )}
        {branchError && (
          <LoadError
            error={branchError}
            reload={retryBranch}
            action={stale ? "Reload timeline" : "Retry"}
          />
        )}
        {issueKey && roles.data?.roles.length === 0 && (
          <p className="lane-message" role="status">
            No roles recorded for {issueKey}.
          </p>
        )}
        {role && sessions.data?.pages[0]?.sessions.rows.length === 0 && (
          <p className="lane-message" role="status">
            No sessions recorded for {words(role)}.
          </p>
        )}
        {role !== undefined && sessions.hasNextPage && !sessions.isFetchNextPageError && (
          <div className="lane-message">
            <Button
              pending={sessions.isFetchingNextPage}
              onClick={() => void sessions.fetchNextPage()}
            >
              Load more sessions
            </Button>
          </div>
        )}
      </div>
      {inspector && (
        <Inspector
          key={inspector.serial}
          target={inspector.target}
          selection={selection}
          receipt={first.receipt}
          reload={reload}
          initialTab={inspector.tab}
          headingRef={heading}
          close={() => {
            setInspector(undefined);
            if (invoker.current?.isConnected) invoker.current.focus();
            else tree.current?.closest("main")?.querySelector("h1")?.focus();
          }}
        />
      )}
    </div>
  );
}

function TimelineView({ selection, setSelection, onWindowRead }: SurfaceProps) {
  const query = useActivityPages(
    timelinePath,
    timelineSchema,
    selection,
    {},
    (page) => page.issues
  );
  const first = query.data?.pages[0];
  const availableWindow = first?.receipt.window;
  useEffect(() => {
    if (availableWindow) onWindowRead({ selection, window: availableWindow });
  }, [availableWindow, onWindowRead, selection]);
  const issues = useMemo(
    () => query.data?.pages.flatMap((page) => page.issues.rows) ?? [],
    [query.data]
  );
  const zoomScope = JSON.stringify(selection.scope);
  const [zoomState, setZoomState] = useState<{
    scope: string;
    full: Selection["window"];
    zoomed: Window;
  }>();
  const fitted =
    zoomState?.scope === zoomScope &&
    "from" in selection.window &&
    zoomState.zoomed.from === selection.window.from &&
    zoomState.zoomed.to === selection.window.to
      ? zoomState.full
      : undefined;
  const reload = () => void query.refetch();
  const stale = isStaleGeneration(query.error);
  const densityAvailable =
    first !== undefined &&
    Date.parse(first.receipt.window.to) - Date.parse(first.receipt.window.from) >=
      activityResolutionMs;
  const coverage =
    first &&
    workCoverageLabel(
      first.totals.partialWorkSessions,
      first.totals.sessions,
      first.totals.activityThrough
    );
  const unknown = first && unknownTimeLabel(first.totals.timeByPart);

  return (
    <main className="timeline">
      <header className="timeline-head">
        <div>
          <p className="eyebrow">Activity explorer</p>
          <h1 tabIndex={-1}>Timeline</h1>
          <p className="timeline-subtitle">
            {first?.receipt.label ?? "Issues, roles, and sessions"}
          </p>
        </div>
        {first && <CoverageNotice receipt={first.receipt} />}
      </header>
      {query.isPending && (
        <p className="loading" role="status">
          Loading timeline…
        </p>
      )}
      {query.error && (
        <LoadError
          error={query.error}
          action={stale ? "Reload timeline" : "Retry"}
          reload={() =>
            void (!stale && query.isFetchNextPageError ? query.fetchNextPage() : query.refetch())
          }
        />
      )}
      {first && (
        <>
          <div className="scope-summary">
            <span>{countLabel(first.totals.issues, "issue")}</span>
            <span>{countLabel(first.totals.sessions, "linked session")}</span>
            <span>
              Active effort:{" "}
              {activeEffortLabel(first.totals.timeByPart, first.totals.partialWorkSessions)}
              {coverage && <small className="work-coverage-note"> ({coverage})</small>}
              {unknown && <small className="work-coverage-note"> ({unknown})</small>}
            </span>
            <span>
              Classified waiting: {classifiedWaitingLabel(first.totals, first.receipt.coverage)}
            </span>
            <span className="window-caption">
              {stamp(first.receipt.window.from)} – {stamp(first.receipt.window.to)} UTC
            </span>
          </div>
          <section
            className="timeline-card"
            aria-label="Activity timeline"
            data-testid={issues.length === 0 ? undefined : "timeline-result"}
          >
            {issues.length === 0 ? (
              <div className="empty-timeline" data-testid="timeline-empty">
                <h2>No issues in this scope</h2>
                <EmptyState
                  label="Empty timeline"
                  message="No issues matched this scope and window in the available data."
                />
              </div>
            ) : (
              <>
                <div className="minimap">
                  <div className="map-heading">
                    <div>
                      <h2>Activity density</h2>
                      <p>
                        {densityAvailable
                          ? "Drag across the chart to zoom. The window above can also be set directly."
                          : "Choose a window of at least one minute to see activity density."}
                      </p>
                    </div>
                    {fitted && (
                      <Button
                        variant="secondary-compact"
                        onClick={() => setSelection({ ...selection, window: fitted })}
                      >
                        Fit full window
                      </Button>
                    )}
                  </div>
                  {densityAvailable && (
                    <Suspense fallback={<div className="minimap-plot" aria-hidden="true" />}>
                      <Minimap
                        window={first.receipt.window}
                        bucketMs={first.bucketMs}
                        density={first.density}
                        activityThrough={first.totals.activityThrough}
                        zoom={(window) => {
                          setZoomState({
                            scope: zoomScope,
                            full: fitted ?? selection.window,
                            zoomed: window,
                          });
                          setSelection({ ...selection, window });
                        }}
                      />
                    </Suspense>
                  )}
                </div>
                <TimelineRows
                  key={JSON.stringify([first.receipt.generation, selection])}
                  first={first}
                  issues={issues}
                  selection={selection}
                  reload={reload}
                />
                {query.hasNextPage && !query.isFetchNextPageError && (
                  <div className="lane-message">
                    <Button
                      pending={query.isFetchingNextPage}
                      onClick={() => void query.fetchNextPage()}
                    >
                      Load more issues
                    </Button>
                  </div>
                )}
                <div className="plot-legend">
                  {densityAvailable && (
                    <span className="density-legend">
                      Fewer <i /> <i /> <i /> More sessions with recorded activity
                    </span>
                  )}
                  {densityAvailable && (
                    <span>
                      <i className="activity-coverage-key" /> Incomplete activity coverage
                    </span>
                  )}
                  <span>
                    <i data-tone="alert" /> Compaction or failure
                  </span>
                  <span>
                    <i data-tone="delivery" /> Pull request
                  </span>
                  <span>
                    <i data-tone="other" /> Other event
                  </span>
                </div>
              </>
            )}
          </section>
        </>
      )}
    </main>
  );
}

export default {
  path: "/timeline",
  label: "Timeline",
  order: 10,
  Component: TimelineView,
} satisfies SurfaceDescriptor;
