import { EmptyState, Row } from "@legion/design/compositions";
import { Status } from "@legion/design/forms";
import { Button, Dialog, DialogPopup } from "@legion/design/ui";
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
import {
  type Coverage,
  type Selection,
  sessionCutCoverageSources,
  sessionsBeingAddedSource,
  spanMembershipSource,
  type Window,
} from "../../../../shared/contract";
import { issueCoverageGap, issueSnapshotsSource } from "../../../../shared/issue-coverage";
import {
  sessionMembershipGapReason,
  sessionMembershipGaps,
} from "../../../../shared/session-membership";
import {
  activityResolutionMs,
  type IssueHours,
  type Roles,
  rolesSchema,
  type Sessions,
  sessionsSchema,
  type Timeline,
  timelineCompactionsParam,
  timelinePageSchema,
} from "../../../../shared/timeline";
import { isStaleGeneration, readActivity } from "../../api";
import { useActivityPages } from "../../pages";
import { CoverageNotice, LoadError } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { isExperimentScope } from "../experiment/item-query";
import { ExperimentProofFacts } from "../experiment/proof-facts";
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
  notMeasuredAfterLabel,
  roundedHoursTitle,
  rowEffortLabel,
  stamp,
  timelineCoverage,
  unknownTimeLabel,
  words,
  workCoverageLabel,
} from "./present";

/** The note beside the issue count that says why no receipt proves the selection's issues. */
const issueNoteId = "timeline-issue-note";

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

/**
 * The session an address opens: the `issue`, `host` and `session` of the page's query. `host` is
 * null when the query names none, as a link from records that do not say where the session ran:
 * the page then finds the session by its id among the issue's sessions.
 */
export type SessionAddress = { issue: string; host: string | null; session: string };
const addressFields = ["issue", "host", "session"] as const;

function addressKey(address: SessionAddress) {
  return addressFields.map((name) => address[name] ?? "").join("\n");
}

/**
 * The role row and session row an address names, read page by page from the issue's roles and
 * each role's sessions; null when the issue has no such session in the window.
 */
async function findSession(
  selection: Selection,
  generation: string,
  address: SessionAddress,
  signal: AbortSignal
) {
  const issue = address.issue;
  let roleCursor: string | null = null;
  do {
    const roles: Roles = await readActivity(
      `${timelinePath}/roles`,
      rolesSchema,
      selection,
      signal,
      {
        issue,
        generation,
        ...(roleCursor ? { cursor: roleCursor } : {}),
      }
    );
    for (const role of roles.roles.rows) {
      let cursor: string | null = null;
      do {
        const page: Sessions = await readActivity(
          `${timelinePath}/sessions`,
          sessionsSchema,
          selection,
          signal,
          { issue, role: role.role, generation, ...(cursor ? { cursor } : {}) }
        );
        const session = page.sessions.rows.find(
          (row) =>
            row.sessionId === address.session &&
            (address.host === null || row.host === address.host)
        );
        if (session) return { role, session };
        cursor = page.sessions.next;
      } while (cursor);
    }
    roleCursor = roles.roles.next;
  } while (roleCursor);
  return null;
}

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

function targetLabel(target: Target) {
  if (target.kind === "group") return target.group.key;
  if (target.kind === "role") return words(target.role.role);
  return sessionName(target.session);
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

function TimelineRows({
  first,
  groups,
  selection,
  reload,
  ask,
  address,
  setAddress,
  moreGroups,
}: {
  first: Timeline;
  groups: Group[];
  selection: Selection;
  reload: () => void;
  ask: SurfaceProps["ask"];
  /** The session the page's address names; the page opens it once it finds it. */
  address: SessionAddress | null;
  /** Writes the open session in the page's address, or removes it when none is open. */
  setAddress: (address: SessionAddress | null) => void;
  /** The page is still loading later pages of the groups. */
  moreGroups: boolean;
}) {
  const [expandedGroup, setExpandedGroup] = useState<Group>();
  const [role, setRole] = useState<string>();
  const [inspector, setInspector] = useState<{
    target: Target;
    tab: "summary" | "events";
    serial: number;
    markerWindow?: Window;
  }>();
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
  const membershipReason = sessionMembershipGapReason(first.receipt);
  const groupKind = groups[0]?.kind;
  const roles = useActivityPages(
    `${timelinePath}/roles`,
    rolesSchema,
    selection,
    {
      ...(expandedGroup && { [groupParam(expandedGroup)]: expandedGroup.key }),
      generation,
    },
    (page) => page.roles,
    expandedGroup !== undefined
  );
  const sessions = useActivityPages(
    `${timelinePath}/sessions`,
    sessionsSchema,
    selection,
    {
      ...(expandedGroup && { [groupParam(expandedGroup)]: expandedGroup.key }),
      role: role ?? "",
      generation,
    },
    (page) => page.sessions,
    role !== undefined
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
    return (roles.data?.pages ?? []).flatMap(({ roles: page }) =>
      page.rows.map((roleRow): RowData => {
        const target: Target = { kind: "role", group, role: roleRow };
        return { id: targetKey(target), target };
      })
    );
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

  // The session the address names: found among its issue's roles and sessions, then opened with
  // its issue and role expanded, once for each address. The page loads later pages of the issues
  // until the issue shows, and the effect after the rows loads later pages of its roles and
  // sessions until the session's row shows.
  const [settled, setSettled] = useState<{ key: string; found: boolean }>();
  const [reveal, setReveal] = useState<{ role: string; host: string; session: string }>();
  const key = address && addressKey(address);
  const addressGroup =
    address && groups.find((group) => group.kind === "issue" && group.key === address.issue);
  const missing =
    key !== null &&
    (settled?.key === key ? !settled.found : addressGroup === undefined && !moreGroups);
  useEffect(() => {
    if (!address || !addressGroup || key === null || settled?.key === key) return;
    const controller = new AbortController();
    findSession(selection, generation, address, controller.signal).then(
      (found) => {
        setSettled({ key, found: found !== null });
        if (!found) return;
        setExpandedGroup(addressGroup);
        setRole(found.role.role);
        setReveal({
          role: found.role.role,
          host: found.session.host,
          session: found.session.sessionId,
        });
        setInspector((current) => ({
          target: {
            kind: "session",
            group: addressGroup,
            role: found.role,
            session: found.session,
          },
          tab: "summary",
          serial: (current?.serial ?? 0) + 1,
        }));
      },
      () => {
        if (!controller.signal.aborted) setSettled({ key, found: false });
      }
    );
    return () => controller.abort();
  }, [address, addressGroup, key, settled, selection, generation]);
  // The lanes keep one `open` for the page's life, so it reads the address through a reference.
  const addressing = useRef({ address, setAddress });
  useLayoutEffect(() => {
    addressing.current = { address, setAddress };
  });

  const open = useCallback(
    (target: Target, tab: "summary" | "events", button: HTMLElement, markerWindow?: Window) => {
      invoker.current = button;
      setInspector((current) => ({
        target,
        tab,
        markerWindow,
        serial: (current?.serial ?? 0) + 1,
      }));
      // An open session of an issue is in the page's address, so the address opens it again.
      const { address: current, setAddress: write } = addressing.current;
      const next: SessionAddress | null =
        target.kind === "session" && target.group.kind === "issue"
          ? {
              issue: target.group.key,
              host: target.session.host,
              session: target.session.sessionId,
            }
          : null;
      if (next) {
        setSettled({ key: addressKey(next), found: true });
        if (!current || addressKey(current) !== addressKey(next)) write(next);
      } else if (current) write(null);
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
          const label = targetLabel(target);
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
                {target.kind === "session" && target.session.cutCoverage && (
                  <span className="session-suffix" title={target.session.cutCoverage.detail}>
                    {target.session.cutCoverage.state}
                  </span>
                )}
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
              {sessions === 0 && membershipReason ? (
                <button
                  type="button"
                  className="text-link row-session-coverage"
                  aria-label={`Sessions unknown for ${targetLabel(target)}`}
                  aria-description={membershipReason}
                  onClick={(event) => open(target, "summary", event.currentTarget)}
                >
                  Sessions unknown
                </button>
              ) : incomplete ? (
                <small className="row-work-coverage" title={incomplete}>
                  <span className="sr-only">{incomplete}</span>
                  <span aria-hidden="true">
                    {cellCount(partial, sessions ?? 1)}
                    <span className="coverage-word"> incomplete</span>
                  </span>
                </small>
              ) : sessions !== undefined ? (
                <small className="row-session-count">{countLabel(sessions, "session")}</small>
              ) : null}
            </div>
          );
        },
      },
    ],
    [
      expandedGroup,
      role,
      groupKind,
      ceiling,
      bucketMs,
      activityFrom,
      to,
      duration,
      open,
      membershipReason,
    ]
  );
  const table = useReactTable({
    data: rows,
    columns,
    getCoreRowModel: getCoreRowModel(),
    getRowId: (row) => row.id,
  });
  const visible = table.getRowModel().rows;
  const firstRoles = roles.data?.pages[0];
  const issueHours = firstRoles?.issueHours;
  const unverifiedIssueHoursReason =
    (firstRoles && sessionMembershipGapReason(firstRoles.receipt)) ??
    "Activity could not verify the work recorded for these sessions.";
  const roleTotal =
    roles.hasNextPage && !roles.isFetchNextPageError ? roles.data?.pages[0]?.total : undefined;
  const shownRoles = roleRows.length;
  const lanes = useMemo(() => {
    const result: (
      | { id: string; row: (typeof visible)[number] }
      | { id: string; moreRoles: { shown: number; total: number } }
      | { id: string; issueHours: IssueHours }
    )[] = visible.map((row) => ({ id: row.id, row }));
    if (!expandedGroup) return result;
    const { kind, key } = expandedGroup;
    const last = visible.findLastIndex(
      ({ original: { target } }) => target.group.kind === kind && target.group.key === key
    );
    if (last < 0) return result;
    result.splice(
      last + 1,
      0,
      ...(roleTotal === undefined
        ? []
        : [
            {
              id: JSON.stringify(["more-roles", kind, key]),
              moreRoles: { shown: shownRoles, total: roleTotal },
            },
          ]),
      ...(kind === "issue" && issueHours
        ? [{ id: JSON.stringify(["issue-hours", key]), issueHours }]
        : [])
    );
    return result;
  }, [expandedGroup, issueHours, roleTotal, shownRoles, visible]);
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
  // The addressed session's row: later pages of its role's and its own level load until it
  // shows, then the tree scrolls to it. A page that cannot load ends the search.
  useEffect(() => {
    if (!reveal) return;
    if (roles.isFetching) return;
    if (
      !roleRows.some(({ target }) => target.kind === "role" && target.role.role === reveal.role)
    ) {
      if (roles.hasNextPage && !roles.isFetchNextPageError) void roles.fetchNextPage();
      else setReveal(undefined);
      return;
    }
    if (sessions.isFetching) return;
    const index = lanes.findIndex(
      (lane) =>
        "row" in lane &&
        lane.row.original.target.kind === "session" &&
        lane.row.original.target.session.host === reveal.host &&
        lane.row.original.target.session.sessionId === reveal.session
    );
    if (index < 0) {
      if (sessions.hasNextPage && !sessions.isFetchNextPageError) void sessions.fetchNextPage();
      else setReveal(undefined);
      return;
    }
    virtualizer.scrollToIndex(index, { align: "center" });
    setReveal(undefined);
  }, [reveal, roles, sessions, roleRows, lanes, virtualizer]);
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
    } else void (roles.isFetchNextPageError ? roles.fetchNextPage() : roles.refetch());
  };
  const restoreFocus = () =>
    invoker.current?.isConnected
      ? invoker.current
      : tree.current?.ownerDocument.querySelector<HTMLElement>("h1");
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
        if (address) setAddress(null);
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
          {address && missing && (
            <p role="status">
              {`This page did not find the session in its address among ${address.issue}'s sessions. The session may be outside this window, or its issue on a later page.`}
            </p>
          )}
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
              const { own, subagents, ownReason, subagentsReason, sharedSessionMs } =
                lane.issueHours;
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
                      .
                      {own === null && (
                        <span className="work-coverage-note">
                          {" "}
                          {ownReason ?? unverifiedIssueHoursReason}
                        </span>
                      )}
                    </p>
                    <p>
                      Their subagents:{" "}
                      {subagents === null
                        ? "unknown"
                        : `${cellHours(subagents.activeMs)} in ${countLabel(subagents.sessions, "session")}`}
                      .
                      {subagents === null && (
                        <span className="work-coverage-note">
                          {" "}
                          {subagentsReason ?? unverifiedIssueHoursReason}
                        </span>
                      )}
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
            if ("moreRoles" in lane) {
              const { shown, total } = lane.moreRoles;
              return (
                <div
                  key={lane.id}
                  ref={virtualizer.measureElement}
                  data-index={item.index}
                  className="absolute inset-x-0 top-0"
                  style={{ transform: `translateY(${item.start - scrollMargin}px)` }}
                >
                  <div className="lane-message flex flex-wrap items-center gap-3">
                    <p>{`Showing ${shown.toLocaleString()} of ${countLabel(total, "role")}`}</p>
                    <Button
                      pending={roles.isFetchingNextPage}
                      onClick={() => void roles.fetchNextPage()}
                    >
                      Load more roles
                    </Button>
                  </div>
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
        {expandedGroup && roles.data?.pages[0]?.roles.rows.length === 0 && (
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

function windowIsClipped(requested: Selection["window"], served: Window) {
  const from = Date.parse(served.from);
  const to = Date.parse(served.to);
  return "hours" in requested
    ? to - from < requested.hours * 3_600_000
    : from > Date.parse(requested.from) || to < Date.parse(requested.to);
}

function TimelineView({
  selection,
  setSelection,
  onWindowRead,
  ask,
  queryParameters,
  setQueryParameters,
}: SurfaceProps) {
  // The address's fields as one string, so a new query object with the same fields keeps the
  // session the page is finding.
  const addressText = addressFields.map((name) => queryParameters.get(name) ?? "").join("\n");
  const address = useMemo(() => {
    const [issue, host, session] = addressText.split("\n");
    return issue && session ? { issue, host: host || null, session } : null;
  }, [addressText]);
  const experimentScope = isExperimentScope(selection.scope);
  const query = useActivityPages(
    timelinePath,
    timelinePageSchema,
    selection,
    experimentScope ? {} : { [timelineCompactionsParam]: "1" },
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
  const groupNoun = experimentScope ? "experiment" : "issue";
  // An addressed issue on a later page of the issues: the page loads pages until it shows.
  const moreGroups = query.hasNextPage && !query.isFetchNextPageError;
  const addressedGroupShown =
    address === null ||
    groups.some((group) => group.kind === "issue" && group.key === address.issue);
  useEffect(() => {
    if (!addressedGroupShown && moreGroups && !query.isFetching) void query.fetchNextPage();
  }, [addressedGroupShown, moreGroups, query]);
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
  const readScope = first?.receipt.scope.kind;
  const incompleteSources =
    first?.receipt.coverage.filter(({ state }) => state !== "complete") ?? [];
  const sessionCoverage = incompleteSources.filter(({ source }) =>
    sessionCutCoverageSources.includes(source)
  );
  const membershipGaps = first ? sessionMembershipGaps(first.receipt) : [];
  const snapshotGap =
    readScope === "experiments"
      ? undefined
      : incompleteSources.find(({ source }) => source === "issue snapshots");
  const pendingMembers = incompleteSources.find(
    ({ source }) => source === sessionsBeingAddedSource
  );
  const groupGap =
    (readScope === "roots" ? snapshotGap : undefined) ??
    membershipGaps[0] ??
    snapshotGap ??
    (readScope === "experiments" ? pendingMembers : undefined);
  const groupCount = experimentScope
    ? (first?.totals.experiments ?? 0)
    : (first?.totals.issues ?? 0);
  // Only a complete issue-snapshot receipt proves the issue count, so a 0 without one is unknown.
  const issueGap =
    first && readScope !== "experiments" ? issueCoverageGap(first.receipt) : undefined;
  const issueCoverageUnproved =
    groupCount === 0 && groupGap === undefined && issueGap !== undefined;
  const groupCountUnknown = groupCount === 0 && (groupGap !== undefined || issueCoverageUnproved);
  // The linked sessions are those of the selection's issues, so a receipt that proves no issue
  // proves no session either: an absent one is a gap of the session count too.
  const unprovedSnapshots: Coverage | undefined =
    snapshotGap === undefined && issueGap !== undefined
      ? {
          source: issueSnapshotsSource,
          host: null,
          through: null,
          state: "unknown",
          detail: issueGap,
        }
      : undefined;
  const sessionCountIncomplete = Boolean(groupGap || pendingMembers || unprovedSnapshots);
  const sessionReadGap = sessionCoverage.find(({ state }) => state === "unknown");
  const membershipReason =
    first?.totals.sessions === 0 ? sessionMembershipGapReason(first.receipt) : undefined;
  const sessionCountUnknown =
    first?.totals.sessions === 0 &&
    (sessionCountIncomplete || sessionReadGap !== undefined || membershipReason !== undefined);
  const additionalSessionGap =
    pendingMembers ??
    (membershipGaps.length === 0
      ? (snapshotGap ?? unprovedSnapshots ?? sessionReadGap)
      : undefined);
  const sessionGaps = additionalSessionGap
    ? [...membershipGaps, additionalSessionGap]
    : membershipGaps;
  // The reason no receipt proves the selection's issues (`issueGap`) stands once, in a note beside
  // the issue count: the one that names the issue snapshots, or its own. The figures of the same
  // issues and their sessions keep their "recorded" or "unknown" word and point to that note.
  const issueNoteAt =
    issueGap === undefined
      ? undefined
      : snapshotGap === undefined
        ? "issue"
        : readScope === "roots" && !groupCountUnknown
          ? "tree"
          : groupGap === snapshotGap
            ? "group"
            : "own";
  const issueNote = issueNoteAt === undefined ? undefined : issueNoteId;
  // An unknown session count points to the issue note instead of repeating the same reason.
  const sessionNotes =
    issueNote === undefined
      ? sessionGaps
      : sessionGaps.filter(({ source }) => source !== issueSnapshotsSource);
  const compactionCoverageIncomplete =
    sessionCountIncomplete ||
    sessionCoverage.length > 0 ||
    incompleteSources.some(
      ({ source }) => source === "transcripts" || source === "issue snapshots"
    );
  const selectionIncomplete =
    first &&
    (sessionCoverage.length > 0 ||
      first.totals.partialWorkSessions > 0 ||
      first.totals.activityThrough === null ||
      Date.parse(first.totals.activityThrough) < Date.parse(first.receipt.window.to) ||
      incompleteSources.some(
        ({ source }) =>
          source === "read model" ||
          source === "activity buckets" ||
          source === "experiment membership" ||
          source === "legacy trial membership" ||
          source === spanMembershipSource ||
          source === sessionsBeingAddedSource
      ));

  return (
    <main className="timeline">
      {experimentScope && <ExperimentProofFacts selection={selection} />}
      {coverage && (
        <header className="timeline-head">
          {/* With no issue-snapshot receipt, the gap the counts state is a row of the panel too,
              so the coverage links beside those counts open its reason. */}
          <CoverageNotice
            id="timeline-coverage"
            panelRef={coverageRef}
            receipt={
              unprovedSnapshots
                ? {
                    ...coverage.receipt,
                    coverage: [...coverage.receipt.coverage, unprovedSnapshots],
                  }
                : coverage.receipt
            }
            selectionIncomplete={selectionIncomplete}
            notices={coverage.notices}
          />
        </header>
      )}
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
              {groupCountUnknown
                ? `${words(groupNoun)} count unknown`
                : countLabel(groupCount, groupNoun)}
              {!groupCountUnknown && (groupGap || issueGap) && " recorded"}
              {issueNoteAt === "issue" && (
                <small className="work-coverage-note" id={issueNoteId}>
                  {" · "}
                  {issueGap}
                </small>
              )}
              {/* An issue tree's note gives the receipt's own reason when it has one; an unknown
                  count states that reason in the note after it. */}
              {readScope === "roots" && !(snapshotGap && groupCountUnknown) && (
                <small
                  className="work-coverage-note"
                  id={issueNoteAt === "tree" ? issueNoteId : undefined}
                >
                  {" · "}
                  {snapshotGap
                    ? (snapshotGap.detail ?? "Coverage is incomplete.")
                    : "This tree can omit issues whose parents Activity cannot establish from the public history it reads."}
                </small>
              )}
              {groupGap &&
                (groupCountUnknown || readScope !== "roots" || groupGap !== snapshotGap) && (
                  <small
                    className="work-coverage-note"
                    id={issueNoteAt === "group" ? issueNoteId : undefined}
                  >
                    {" · "}
                    {words(groupGap.source)}.{" "}
                    {groupCountUnknown || issueNoteAt === "group"
                      ? (groupGap.detail ?? "Coverage is incomplete.")
                      : "Coverage is incomplete."}
                  </small>
                )}
              {issueNoteAt === "own" && (
                <small className="work-coverage-note" id={issueNoteId}>
                  {" · "}
                  {words(issueSnapshotsSource)}. {issueGap}
                </small>
              )}
            </span>
            <span aria-describedby={sessionCountUnknown ? issueNote : undefined}>
              {sessionCountUnknown
                ? "Session count unknown"
                : countLabel(first.totals.sessions, "linked session")}
              {!sessionCountUnknown && sessionCountIncomplete && " recorded"}
              {sessionCountUnknown &&
                sessionNotes.map(({ source, detail }) => (
                  <small className="work-coverage-note" key={source}>
                    {" · "}
                    {words(source)}. {detail ?? "Coverage is incomplete."}
                  </small>
                ))}
              {sessionCountUnknown && sessionGaps.length === 0 && membershipReason && (
                <small className="work-coverage-note"> · {membershipReason}</small>
              )}
            </span>
            {/* The compactions are those of the selection's sessions, so a 0 beside an unknown
                session count, or one no issue receipt proves, is unknown, never a recorded 0. It
                points to the note beside the issue count, as Active effort and Classified waiting
                do. */}
            {first.recordedCompactions !== undefined && (
              <output aria-describedby={sessionCountUnknown ? undefined : issueNote}>
                {(sessionCountUnknown || issueGap !== undefined) && first.recordedCompactions === 0
                  ? "Compaction count unknown"
                  : countLabel(first.recordedCompactions, "recorded compaction")}
              </output>
            )}
            {first.recordedCompactions !== undefined && compactionCoverageIncomplete && (
              <button
                type="button"
                className="text-link work-coverage-link"
                aria-controls="timeline-coverage"
                onClick={openCoverage}
              >
                Compaction coverage is incomplete
              </button>
            )}
            {sessionCountUnknown ? (
              <span>Active effort: Unknown</span>
            ) : (
              <ActiveEffort
                receipt={first.receipt}
                totals={first.totals}
                issueNoteId={issueNote}
                coverageId="timeline-coverage"
                onOpenCoverage={openCoverage}
              />
            )}
            <span aria-describedby={sessionCountUnknown ? undefined : issueNote}>
              Classified waiting:{" "}
              {sessionCountUnknown
                ? "Unknown"
                : classifiedWaitingLabel(first.totals, issueGap !== undefined)}
            </span>
            {sessionCoverage.length > 0 && (
              <button
                type="button"
                className="text-link work-coverage-link"
                aria-controls="timeline-coverage"
                onClick={openCoverage}
              >
                Session coverage
              </button>
            )}
            <span className="window-caption">
              From{" "}
              <time dateTime={first.receipt.window.from}>{stamp(first.receipt.window.from)}</time>
              {" to "}
              <time dateTime={first.receipt.window.to}>{stamp(first.receipt.window.to)}</time> UTC
              {windowIsClipped(selection.window, first.receipt.window) && (
                <span> · The available window is shorter than requested.</span>
              )}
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
                {groupCountUnknown ? (
                  <h2>{words(groupNoun)} list incomplete</h2>
                ) : (
                  <>
                    <h2>No {groupNoun}s in this scope</h2>
                    <EmptyState
                      label="Empty timeline"
                      message={`No ${groupNoun}s matched this scope and window in the available data.`}
                    />
                  </>
                )}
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
                  groups={groups}
                  selection={selection}
                  reload={reload}
                  ask={ask}
                  address={address}
                  setAddress={(next) =>
                    setQueryParameters(
                      new URLSearchParams(
                        next
                          ? {
                              issue: next.issue,
                              ...(next.host === null ? {} : { host: next.host }),
                              session: next.session,
                            }
                          : {}
                      )
                    )
                  }
                  moreGroups={moreGroups}
                />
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
                      <i className="activity-coverage-key" />{" "}
                      {notMeasuredAfterLabel(
                        first.totals.activityThrough,
                        first.receipt.window.to
                      ) ?? "Incomplete activity coverage"}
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
  path: "/timeline",
  label: "Timeline",
  order: 10,
  // A session's address: its issue, host and id open its inspector; with no host, its issue and id.
  queryParameters: addressFields.map((name) => ({ name, resetOnScopeChange: true as const })),
  Component: TimelineView,
} satisfies SurfaceDescriptor;
