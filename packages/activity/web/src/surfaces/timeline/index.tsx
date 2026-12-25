import { EmptyState, Row } from "@legion/design/compositions";
import { Status } from "@legion/design/forms";
import { Button, Dialog, DialogPopup } from "@legion/design/ui";
import {
  type InfiniteData,
  type QueryClient,
  skipToken,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { type ColumnDef, flexRender, getCoreRowModel, useReactTable } from "@tanstack/react-table";
import { useWindowVirtualizer } from "@tanstack/react-virtual";
import {
  type ComponentProps,
  lazy,
  memo,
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
  type IssueHours,
  rolesSchema,
  type Sessions,
  sessionsSchema,
  type Timeline,
  timelinePageSchema,
} from "../../../../shared/timeline";
import {
  decodeTimelineLink,
  timelineLinkParameterNames,
  timelinePagePath,
} from "../../../../shared/timeline-link";
import { isStaleGeneration, readActivity } from "../../api";
import { activityPageOptions, useActivityPages } from "../../pages";
import { CoverageNotice, LoadError } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import {
  type Group,
  groupParam,
  Inspector,
  sessionName,
  type Target,
  targetData,
} from "./inspector";
import { Lane, Ruler } from "./plot";
import {
  ActiveEffort,
  cellCount,
  cellHours,
  classifiedWaitingLabel,
  countLabel,
  roundedHoursTitle,
  rowEffortLabel,
  stamp,
  timelineCoverage,
  unknownTimeLabel,
  words,
  workCoverageLabel,
} from "./present";

/** The chart's code, a separate chunk of about 500 KB. */
export const minimapChunk = { load: () => import("./minimap") };
type MinimapModule = typeof import("./minimap");

/** What the page shows where the chart would be, when its code does not load. */
function ChartUnavailable(_: ComponentProps<MinimapModule["default"]>) {
  return (
    <p className="minimap-plot chart-unavailable" role="note">
      The activity chart could not load. Reload the page to try again.
    </p>
  );
}

/** The chart's code, or a note when it does not load: a failed chunk must not clear the page. */
export function loadChart(): Promise<Pick<MinimapModule, "default">> {
  return minimapChunk.load().catch(() => ({ default: ChartUnavailable }));
}
const Minimap = lazy(loadChart);
const timelinePath = "/api/timeline";
const rowHeight = 44;

function targetKey(target: Target) {
  const { kind, key } = target.group;
  return JSON.stringify(
    target.kind === "group"
      ? [kind, key]
      : target.kind === "role"
        ? [kind, key, target.role.role]
        : [kind, key, target.role.role, target.session.host, target.session.sessionId]
  );
}

interface RowData {
  id: string;
  target: Target;
}

type Open = (
  target: Target,
  tab: "summary" | "events",
  button: HTMLElement,
  markerWindow?: Window
) => void;

// A lane draws many marks, so it is drawn again only when its own inputs change.
const TargetLane = memo(function TargetLane({
  target,
  ceiling,
  bucketMs,
  duration,
  activityFrom,
  to,
  open,
}: {
  target: Target;
  ceiling: number;
  bucketMs: number;
  duration: number;
  activityFrom: string;
  to: number;
  open: Open;
}) {
  const { group } = target;
  const data = targetData(target);
  const from = Date.parse(activityFrom);
  return (
    <Lane
      buckets={duration >= activityResolutionMs ? data.buckets : null}
      ceiling={ceiling}
      marks={target.kind === "group" && group.kind === "issue" ? group.row.marks : undefined}
      inspect={(button, range) =>
        open(
          target,
          "events",
          button,
          range && {
            from: new Date(from + range.first * bucketMs).toISOString(),
            to: new Date(Math.min(to, from + (range.last + 1) * bucketMs)).toISOString(),
          }
        )
      }
      label={group.key}
      bucketMs={bucketMs}
      duration={duration}
      activityFrom={activityFrom}
      activityThrough={data.activityThrough}
    />
  );
});

function timelineRolesKey(selection: Selection, generation: string, group?: Group) {
  return [timelinePath, "roles", selection, generation, group?.kind, group?.key] as const;
}

function timelineSessionOptions(
  selection: Selection,
  generation: string,
  group: Group | undefined,
  role: string | undefined
) {
  return activityPageOptions(
    `${timelinePath}/sessions`,
    sessionsSchema,
    selection,
    {
      ...(group && { [groupParam(group)]: group.key }),
      role: role ?? "",
      generation,
    },
    (page) => page.sessions,
    role !== undefined
  );
}

type InitialBranch = {
  group: Group;
  role?: string;
  inspector?: { target: Target; tab: "summary" | "transcript"; serial: number };
};

function TimelineRows({
  first,
  groups,
  selection,
  reload,
  ask,
  initial,
}: {
  first: Timeline;
  groups: Group[];
  selection: Selection;
  reload: () => void;
  ask: SurfaceProps["ask"];
  initial?: InitialBranch;
}) {
  const [expandedGroup, setExpandedGroup] = useState(initial?.group);
  const [role, setRole] = useState(initial?.role);
  const [inspector, setInspector] = useState<
    | {
        target: Target;
        tab: "summary" | "events" | "transcript";
        serial: number;
        markerWindow?: Window;
      }
    | undefined
  >(initial?.inspector);
  const heading = useRef<HTMLHeadingElement>(null);
  const invoker = useRef<HTMLElement | null>(null);
  const tree = useRef<HTMLDivElement>(null);
  const [scrollMargin, setScrollMargin] = useState(0);
  const [phone, setPhone] = useState(() => matchMedia("(width < 860px)").matches);
  useLayoutEffect(() => {
    const query = matchMedia("(width < 860px)");
    const update = () => setPhone(query.matches);
    query.addEventListener("change", update);
    update();
    return () => query.removeEventListener("change", update);
  }, []);
  const generation = first.receipt.generation;
  const groupKind = groups[0]?.kind;
  const roles = useQuery({
    queryKey: timelineRolesKey(selection, generation, expandedGroup),
    queryFn:
      expandedGroup === undefined
        ? skipToken
        : ({ signal }) =>
            readActivity(`${timelinePath}/roles`, rolesSchema, selection, signal, {
              [groupParam(expandedGroup)]: expandedGroup.key,
              generation,
            }),
  });
  const sessions = useInfiniteQuery(
    timelineSessionOptions(selection, generation, expandedGroup, role)
  );

  // Each level keeps its row objects while another level changes, so a lane whose data did not
  // change is not drawn again when a row expands.
  const groupRows = useMemo(
    () =>
      groups.map((group): RowData => {
        const target: Target = { kind: "group", group };
        return { id: targetKey(target), target };
      }),
    [groups]
  );
  const roleRows = useMemo(() => {
    const group =
      expandedGroup &&
      groups.find(({ kind, key }) => kind === expandedGroup.kind && key === expandedGroup.key);
    if (group === undefined) return [];
    return (roles.data?.roles ?? []).map((roleRow): RowData => {
      const target: Target = { kind: "role", group, role: roleRow };
      return { id: targetKey(target), target };
    });
  }, [groups, expandedGroup, roles.data]);
  const sessionRows = useMemo(() => {
    const parent = roleRows.find(
      ({ target }) => target.kind === "role" && target.role.role === role
    );
    if (parent?.target.kind !== "role") return [];
    const { group, role: roleRow } = parent.target;
    return (sessions.data?.pages ?? []).flatMap(({ sessions: page }) =>
      page.rows.map((session): RowData => {
        const target: Target = { kind: "session", group, role: roleRow, session };
        return { id: targetKey(target), target };
      })
    );
  }, [roleRows, role, sessions.data]);
  const rows = useMemo(() => {
    const rows: RowData[] = [];
    for (const row of groupRows) {
      rows.push(row);
      const { group } = row.target;
      if (!expandedGroup || group.kind !== expandedGroup.kind || group.key !== expandedGroup.key)
        continue;
      for (const roleRow of roleRows) {
        rows.push(roleRow);
        if (roleRow.target.kind === "role" && roleRow.target.role.role === role)
          rows.push(...sessionRows);
      }
    }
    return rows;
  }, [groupRows, roleRows, sessionRows, expandedGroup, role]);

  const open = useCallback(
    (target: Target, tab: "summary" | "events", button: HTMLElement, markerWindow?: Window) => {
      invoker.current = button;
      setInspector((current) => ({
        target,
        tab,
        markerWindow,
        serial: (current?.serial ?? 0) + 1,
      }));
    },
    []
  );
  useLayoutEffect(() => {
    if (inspector && !phone) heading.current?.focus({ preventScroll: true });
  }, [inspector, phone]);

  const ceiling = Math.max(1, ...first.density);
  const bucketMs = first.bucketMs;
  const activityFrom = first.receipt.window.from;
  const from = Date.parse(activityFrom);
  const to = Date.parse(first.receipt.window.to);
  const duration = to - from;
  const columns = useMemo<ColumnDef<RowData>[]>(
    () => [
      {
        id: "item",
        header:
          groupKind === "experiment" ? "Experiment / role / session" : "Issue / role / session",
        cell: ({
          row: {
            original: { target },
          },
        }) => {
          const { group } = target;
          const issue = target.kind === "group" && group.kind === "issue" ? group.row : null;
          const label =
            target.kind === "group"
              ? group.key
              : target.kind === "role"
                ? words(target.role.role)
                : sessionName(target.session);
          const expanded =
            target.kind === "group"
              ? expandedGroup !== undefined &&
                group.kind === expandedGroup.kind &&
                group.key === expandedGroup.key
              : target.kind === "role" && role === target.role.role;
          // An issue key is never cut. An experiment ID can be long, so it ends in an ellipsis
          // when it does not fit; the button's title and the inspector keep the whole ID.
          const level = target.kind === "group" ? group.kind : target.kind;
          return (
            <div className="row-label" data-level={level}>
              {target.kind !== "session" && (
                <button
                  className="fold"
                  type="button"
                  aria-expanded={expanded}
                  aria-label={`${expanded ? "Collapse" : "Expand"} ${label}${target.kind === "role" ? ` for ${group.key}` : ""}`}
                  onClick={() => {
                    if (target.kind === "group") {
                      setExpandedGroup(expanded ? undefined : group);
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
                title={issue?.title ?? label}
                onClick={(event) => open(target, "summary", event.currentTarget)}
              >
                {issue?.status && <Status value={{ domain: "issue", state: issue.status }} />}
                <span className="row-key">{label}</span>
                {issue?.title && <span className="row-description">{issue.title}</span>}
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
        }) => (
          <TargetLane
            target={target}
            ceiling={ceiling}
            bucketMs={bucketMs}
            duration={duration}
            activityFrom={activityFrom}
            to={to}
            open={open}
          />
        ),
      },
      {
        id: "effort",
        header: () => (
          <span title="Rows are sorted by active effort in this window, highest first">
            Active effort <span aria-hidden="true">↓</span>
          </span>
        ),
        cell: ({
          row: {
            original: { target },
          },
        }) => {
          const data = targetData(target);
          const parts = data.timeByPart;
          const sessions = "sessions" in data ? data.sessions : undefined;
          const partial = data.partialWorkSessions;
          const incomplete = workCoverageLabel(partial, sessions);
          const unknown = unknownTimeLabel(parts);
          // Each line shows a short form that fits the column in full. Its title and the
          // screen-reader text keep the full words; the phone also hides the trailing word.
          return (
            <div className="row-effort">
              <span
                className="row-effort-hours"
                title={parts ? roundedHoursTitle(parts.work) : undefined}
              >
                {rowEffortLabel(parts, partial)}
              </span>
              {parts && unknown && (
                <small className="row-work-coverage" title={unknown}>
                  <span className="sr-only">{unknown}</span>
                  <span aria-hidden="true">
                    {cellHours(parts.unknown)}
                    <span className="coverage-word"> unknown</span>
                  </span>
                </small>
              )}
              {incomplete ? (
                <small className="row-work-coverage" title={incomplete}>
                  <span className="sr-only">{incomplete}</span>
                  <span aria-hidden="true">
                    {cellCount(partial, sessions ?? 1)}
                    <span className="coverage-word"> incomplete</span>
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
    [expandedGroup, role, groupKind, ceiling, bucketMs, activityFrom, to, duration, open]
  );
  const table = useReactTable({
    data: rows,
    columns,
    getCoreRowModel: getCoreRowModel(),
    getRowId: (row) => row.id,
  });
  const visible = table.getRowModel().rows;
  const issueHours = roles.data?.issueHours;
  const lanes = useMemo(() => {
    const result: (
      | { id: string; row: (typeof visible)[number] }
      | { id: string; issueHours: IssueHours }
    )[] = visible.map((row) => ({ id: row.id, row }));
    if (expandedGroup?.kind === "issue" && issueHours) {
      const { key } = expandedGroup;
      const last = visible.findLastIndex(
        ({ original: { target } }) => target.group.kind === "issue" && target.group.key === key
      );
      if (last >= 0)
        result.splice(last + 1, 0, { id: JSON.stringify(["issue-hours", key]), issueHours });
    }
    return result;
  }, [expandedGroup, issueHours, visible]);
  const virtualizer = useWindowVirtualizer({
    count: lanes.length,
    getItemKey: useCallback((index: number) => lanes[index]?.id ?? index, [lanes]),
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
    (role !== undefined && sessions.error) || (expandedGroup !== undefined && roles.error);
  const pending =
    (role !== undefined && sessions.isPending) || (expandedGroup !== undefined && roles.isPending);
  const stale = branchError && isStaleGeneration(branchError);
  const retryBranch = () => {
    if (stale) reload();
    else if (role !== undefined && sessions.error) {
      void (sessions.isFetchNextPageError ? sessions.fetchNextPage() : sessions.refetch());
    } else void roles.refetch();
  };
  const restoreFocus = () =>
    invoker.current?.isConnected
      ? invoker.current
      : tree.current?.closest("main")?.querySelector<HTMLElement>("h1");
  const panel = inspector && (
    <Inspector
      key={inspector.serial}
      target={inspector.target}
      selection={selection}
      receipt={first.receipt}
      reload={reload}
      ask={ask}
      initialTab={inspector.tab}
      markerWindow={inspector.markerWindow}
      headingRef={heading}
      phone={phone}
      close={() => {
        setInspector(undefined);
        restoreFocus()?.focus({ preventScroll: true });
      }}
    />
  );
  return (
    <div className={`timeline-workspace${inspector && !phone ? " has-inspector" : ""}`}>
      <div className="timeline-grid">
        <div className="lane-order">
          <p>
            {groupKind === "experiment" ? "Experiments" : "Issues"} are sorted by active effort in
            this window, highest first.
          </p>
          {groupKind === "issue" && (
            <span className="mark-legend">
              <span>
                <i data-tone="alert" /> Compaction or failure
              </span>
              <span>
                <i data-tone="delivery" /> Pull request
              </span>
            </span>
          )}
        </div>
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
            const lane = lanes[item.index];
            if (!lane) return null;
            if ("issueHours" in lane) {
              const { own, subagents, sharedSessionMs } = lane.issueHours;
              return (
                <div
                  key={lane.id}
                  ref={virtualizer.measureElement}
                  data-index={item.index}
                  className="absolute inset-x-0 top-0"
                  style={{ transform: `translateY(${item.start - scrollMargin}px)` }}
                >
                  <section aria-label="Issue hours" className="grid gap-1 px-3 py-2 text-sm">
                    <p>
                      The issue's own agents:{" "}
                      {own === null
                        ? "unknown"
                        : `${cellHours(own.activeMs)} in ${countLabel(own.sessions, "session")}`}
                      . Their subagents:{" "}
                      {subagents === null
                        ? "unknown"
                        : `${cellHours(subagents.activeMs)} in ${countLabel(subagents.sessions, "session")}`}
                      .
                    </p>
                    {sharedSessionMs > 0 && (
                      <p>
                        {cellHours(sharedSessionMs)} are in sessions that also belong to another
                        issue.
                      </p>
                    )}
                  </section>
                </div>
              );
            }
            const { row } = lane;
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
        {expandedGroup && roles.data?.roles.length === 0 && (
          <p className="lane-message" role="status">
            No roles recorded for {expandedGroup.key}.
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
      {phone ? (
        <Dialog
          open={inspector !== undefined}
          onOpenChange={(visible) => {
            if (!visible) setInspector(undefined);
          }}
          restoreFocusTo={restoreFocus}
        >
          <DialogPopup
            placement="bottom"
            className="activity-inspector-dialog"
            initialFocus={heading}
          >
            {panel}
          </DialogPopup>
        </Dialog>
      ) : (
        panel
      )}
    </div>
  );
}

async function readInitialBranch(
  client: QueryClient,
  group: Group,
  selection: Selection,
  generation: string,
  role: string | null,
  session: { host: string; id: string } | null,
  tab: "summary" | "transcript",
  signal: AbortSignal
): Promise<InitialBranch | null> {
  const params = { [groupParam(group)]: group.key, generation };
  const rolePage = await readActivity(
    `${timelinePath}/roles`,
    rolesSchema,
    selection,
    signal,
    params
  );
  const roles = rolePage.roles;
  const preferred = roles.find((candidate) => candidate.role === role);
  if (!session) {
    client.setQueryData(timelineRolesKey(selection, generation, group), rolePage);
    return { group, role: preferred?.role };
  }
  const candidates = preferred
    ? [preferred, ...roles.filter((candidate) => candidate !== preferred)]
    : roles;
  for (const candidate of candidates) {
    const options = timelineSessionOptions(selection, generation, group, candidate.role);
    const pages: Sessions[] = [];
    const pageParams: (typeof options.initialPageParam)[] = [];
    let cursor: string | null = null;
    do {
      const page: Sessions = await readActivity(
        `${timelinePath}/sessions`,
        sessionsSchema,
        selection,
        signal,
        {
          ...params,
          role: candidate.role,
          ...(cursor === null ? {} : { cursor }),
        }
      );
      pages.push(page);
      pageParams.push(cursor === null ? null : { cursor, generation });
      const match = page.sessions.rows.find(
        ({ host, sessionId }) => host === session.host && sessionId === session.id
      );
      if (match) {
        signal.throwIfAborted();
        client.setQueryData(timelineRolesKey(selection, generation, group), rolePage);
        client.setQueryData<InfiniteData<Sessions, typeof options.initialPageParam>>(
          options.queryKey,
          (cached) =>
            cached && cached.pages.length >= pages.length ? cached : { pages, pageParams }
        );
        const target: Target = { kind: "session", group, role: candidate, session: match };
        return { group, role: candidate.role, inspector: { target, tab, serial: 0 } };
      }
      cursor = page.sessions.next;
    } while (cursor !== null);
  }
  return null;
}

function TimelineView({
  selection,
  setSelection,
  onWindowRead,
  queryParameters,
  ask,
}: SurfaceProps) {
  const client = useQueryClient();
  const query = useActivityPages(
    timelinePath,
    timelinePageSchema,
    selection,
    {},
    (page) => page.experiments ?? page.issues
  );
  // The chart's chunk loads while the data is on its way, not after it: on a cold page the two
  // would otherwise follow one another.
  useEffect(() => {
    void minimapChunk.load().catch(() => undefined);
  }, []);
  // The first page has the totals and the density; later pages have only rows.
  const head = query.data?.pages[0];
  const first = head && "totals" in head ? head : undefined;
  const coverageRef = useRef<HTMLDetailsElement>(null);
  const coverage = first && timelineCoverage(first.receipt, first.totals);
  const openCoverage = () => {
    const panel = coverageRef.current;
    if (!panel) return;
    panel.open = true;
    panel.querySelector("summary")?.focus();
  };
  const availableWindow = first?.receipt.window;
  useEffect(() => {
    if (availableWindow) onWindowRead({ selection, window: availableWindow });
  }, [availableWindow, onWindowRead, selection]);
  const groups = useMemo(
    () =>
      query.data?.pages.flatMap((page): Group[] =>
        page.experiments
          ? page.experiments.rows.map((row) => ({ kind: "experiment", key: row.id, row }))
          : page.issues.rows.map((row) => ({ kind: "issue", key: row.key, row }))
      ) ?? [],
    [query.data]
  );
  const target = decodeTimelineLink(queryParameters);
  const groupId = target?.group ?? null;
  const role = target?.role ?? null;
  const host = target?.host ?? null;
  const sessionId = target?.session ?? null;
  const tab = target?.tab ?? "transcript";
  const deepLink = target !== null;
  const group = deepLink ? groups.find(({ key }) => key === groupId) : undefined;
  const {
    fetchNextPage,
    hasNextPage,
    isFetching,
    isFetchNextPageError,
    refetch: refetchOverview,
  } = query;
  useEffect(() => {
    if (deepLink && !group && hasNextPage && !isFetching && !isFetchNextPageError)
      void fetchNextPage();
  }, [deepLink, group, hasNextPage, isFetching, isFetchNextPageError, fetchNextPage]);
  const generation = first?.receipt.generation;
  const lookup = useQuery({
    queryKey: [
      timelinePath,
      "initial branch",
      selection,
      generation,
      groupId,
      role,
      host,
      sessionId,
      tab,
    ],
    queryFn:
      group && generation && (host || role)
        ? ({ signal }) =>
            readInitialBranch(
              client,
              group,
              selection,
              generation,
              role,
              host && sessionId ? { host, id: sessionId } : null,
              tab,
              signal
            )
        : skipToken,
  });
  const { error: lookupError, refetch: refetchLookup } = lookup;
  const staleLink = isStaleGeneration(lookupError);
  const linkAddress = JSON.stringify([selection, groupId, role, host, sessionId, tab]);
  const recovery = useRef({ address: linkAddress, attempted: false });
  const refreshLink = useCallback(async () => {
    const attempt = recovery.current;
    const refreshed = await refetchOverview();
    if (
      recovery.current === attempt &&
      refreshed.isSuccess &&
      refreshed.data.pages[0]?.receipt.generation === generation
    )
      await refetchLookup();
  }, [refetchOverview, refetchLookup, generation]);
  useEffect(() => {
    if (recovery.current.address !== linkAddress)
      recovery.current = { address: linkAddress, attempted: false };
    if (staleLink && !recovery.current.attempted) {
      recovery.current.attempted = true;
      void refreshLink();
    }
  }, [linkAddress, staleLink, refreshLink]);
  const initial = group && (role || host ? (lookup.data ?? undefined) : { group });
  const openingLink =
    (deepLink && !group && hasNextPage && !isFetchNextPageError) ||
    (group &&
      (role || host) &&
      (lookup.isPending || (lookupError && (lookup.isFetching || (staleLink && isFetching)))));
  const experimentScope = selection.scope.kind === "experiments";
  const groupNoun = experimentScope ? "experiment" : "issue";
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
  const legacyNotConfigured =
    experimentScope &&
    first?.receipt.coverage.some(
      ({ source, host }) => source === "legacy trial membership" && host === null
    );
  const selectionIncomplete =
    first &&
    (legacyNotConfigured ||
      first.totals.partialWorkSessions > 0 ||
      first.totals.activityThrough === null ||
      Date.parse(first.totals.activityThrough) < Date.parse(first.receipt.window.to) ||
      first.receipt.coverage.some(
        ({ source, state }) =>
          state !== "complete" &&
          (source === "read model" ||
            source === "activity buckets" ||
            source === "experiment membership" ||
            source === "legacy trial membership")
      ));

  return (
    <main className="timeline">
      <header className="timeline-head">
        <div>
          <p className="eyebrow">Activity explorer</p>
          <h1 tabIndex={-1}>Timeline</h1>
          <p className="timeline-subtitle">
            {first?.receipt.label ??
              (experimentScope
                ? "Experiments, roles, and sessions"
                : "Issues, roles, and sessions")}
          </p>
        </div>
        {coverage && (
          <CoverageNotice
            id="timeline-coverage"
            panelRef={coverageRef}
            receipt={coverage.receipt}
            selectionIncomplete={selectionIncomplete}
            notices={coverage.notices}
          />
        )}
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
            <span>
              {countLabel(
                experimentScope ? (first.totals.experiments ?? 0) : first.totals.issues,
                groupNoun
              )}
            </span>
            <span>{countLabel(first.totals.sessions, "linked session")}</span>
            <ActiveEffort
              receipt={first.receipt}
              totals={first.totals}
              coverageId="timeline-coverage"
              onOpenCoverage={openCoverage}
            />
            <span>Classified waiting: {classifiedWaitingLabel(first.totals)}</span>
            <span className="window-caption">
              {stamp(first.receipt.window.from)} – {stamp(first.receipt.window.to)} UTC
            </span>
          </div>
          {coverage?.alarm && (
            <p className="timeline-work-warning" role="alert">
              {coverage.alarm}
            </p>
          )}
          <section
            className="timeline-card"
            aria-label="Activity timeline"
            data-testid={groups.length === 0 ? undefined : "timeline-result"}
          >
            {groups.length === 0 ? (
              <div className="empty-timeline" data-testid="timeline-empty">
                <h2>No {groupNoun}s in this scope</h2>
                <EmptyState
                  label="Empty timeline"
                  message={
                    legacyNotConfigured
                      ? "No experiments matched in the available data. This service does not read legacy trials."
                      : `No ${groupNoun}s matched this scope and window in the available data.`
                  }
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
                {!openingLink && lookupError && (
                  <LoadError
                    error={lookupError}
                    action={staleLink ? "Reload timeline" : "Retry"}
                    reload={() => void (staleLink ? refreshLink() : refetchLookup())}
                  />
                )}
                {openingLink ? (
                  <p role="status" className="lane-message">
                    Opening Timeline link…
                  </p>
                ) : (
                  <TimelineRows
                    key={JSON.stringify([
                      first.receipt.generation,
                      selection,
                      queryParameters.toString(),
                      initial?.group.key,
                    ])}
                    first={first}
                    groups={groups}
                    selection={selection}
                    reload={reload}
                    ask={ask}
                    initial={initial}
                  />
                )}
                {query.hasNextPage && !query.isFetchNextPageError && (
                  <div className="lane-message">
                    <Button
                      pending={query.isFetchingNextPage}
                      onClick={() => void query.fetchNextPage()}
                    >
                      {`Load more ${groupNoun}s`}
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
  path: timelinePagePath,
  label: "Timeline",
  order: 10,
  queryParameters: timelineLinkParameterNames.map((name) => ({
    name,
    resetOnScopeChange: true as const,
  })),
  Component: TimelineView,
} satisfies SurfaceDescriptor;
