import { EmptyState, Row } from "@legion/design/compositions";
import { Status } from "@legion/design/forms";
import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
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
  finishedIssueStatus,
  type IssueHours,
  type Roles,
  rolesSchema,
  type Sessions,
  sessionsSchema,
  subagentsSchema,
  type Timeline,
  timelineCompactionsParam,
  timelineFinishedParam,
  timelinePageSchema,
} from "../../../../shared/timeline";
import { isStaleGeneration, readActivity } from "../../api";
import { detailOfTarget, detailParameter } from "../../detail/address";
import { openDetail } from "../../detail/open";
import { useActivityPages } from "../../pages";
import { CoverageNotice, LoadError } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { type Group, groupParam, sessionName, type Target, targetData } from "./inspector";
import { type BucketRange, Lane, Ruler } from "./plot";
import {
  cellHours,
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
const subagentsPath = `${timelinePath}/subagents`;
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

const roleTones: readonly (readonly [RegExp, string])[] = [
  [/^(plan|architect)/i, "var(--color-page-quiet)"],
  [/^implement/i, "var(--color-page-question)"],
  [/^test/i, "var(--color-page-statement)"],
  [/^review/i, "var(--color-page-child)"],
  [/^accept/i, "var(--color-page-passed)"],
  [/^merg/i, "var(--color-page-lens)"],
];

function roleTone(role: string) {
  return roleTones.find(([pattern]) => pattern.test(role))?.[1];
}

// A lane draws many marks, so it is drawn again only when its own inputs change.
const TargetLane = memo(function TargetLane({
  target,
  ceiling,
  bucketMs,
  duration,
  activityFrom,
  to,
  now,
  membershipReason,
  selection,
  generation,
  open,
}: {
  target: Target;
  ceiling: number;
  bucketMs: number;
  duration: number;
  activityFrom: string;
  to: number;
  now: boolean;
  membershipReason: string | undefined;
  selection: Selection;
  generation: string;
  open: Open;
}) {
  const { group } = target;
  const data = targetData(target);
  const from = Date.parse(activityFrom);
  const session = target.kind === "session" ? target.session : undefined;
  const subagentParams = session && {
    [groupParam(group)]: group.key,
    host: session.host,
    session: session.sessionId,
    generation,
  };
  const subagents = useQuery({
    queryKey: [subagentsPath, selection, subagentParams],
    queryFn: ({ signal }) =>
      readActivity(subagentsPath, subagentsSchema, selection, signal, subagentParams ?? {}),
    enabled: subagentParams !== undefined,
    retry: false,
  });
  const density = duration >= activityResolutionMs ? data.buckets : null;
  const sessions = "sessions" in data ? data.sessions : undefined;
  const unknown =
    target.kind === "group" && sessions === 0 && membershipReason ? membershipReason : undefined;
  const inspect = (button: HTMLButtonElement, range?: BucketRange) =>
    open(
      target,
      "events",
      button,
      range && {
        from: new Date(from + range.first * bucketMs).toISOString(),
        to: new Date(Math.min(to, from + (range.last + 1) * bucketMs)).toISOString(),
      }
    );
  const subagentBuckets = subagents.data?.buckets ?? null;
  return (
    <Lane
      buckets={density}
      ceiling={ceiling}
      marks={target.kind === "group" && group.kind === "issue" ? group.row.marks : undefined}
      inspect={
        group.kind === "issue" && (target.kind === "group" || session?.compactions !== undefined)
          ? inspect
          : undefined
      }
      label={session ? sessionName(session) : group.key}
      bucketMs={bucketMs}
      duration={duration}
      activityFrom={activityFrom}
      activityThrough={data.activityThrough}
      now={now}
      tone={target.kind === "group" ? undefined : roleTone(target.role.role)}
      unknown={unknown}
      atLeast={target.kind === "group" && unknown === undefined && membershipReason !== undefined}
      agent={
        session && {
          from: Date.parse(session.startedAt) - from,
          to: Date.parse(session.endedAt) - from,
          subagents: subagentBuckets,
          subagentsReason: subagents.isPending
            ? "still loading"
            : subagents.error
              ? subagents.error.message
              : subagents.data?.reason,
          subagentCeiling: Math.max(4, ...(subagentBuckets ?? [])),
          compactions: session.compactions ?? [],
        }
      }
    />
  );
});

function TimelineRows({
  first,
  groups: openGroups,
  selection,
  reload,
  coverageKey,
  now,
  more,
  address,
}: {
  first: Timeline;
  groups: Group[];
  selection: Selection;
  reload: () => void;
  coverageKey: string | null;
  now: boolean;
  more: { hasNext: boolean; pending: boolean; load: () => void };
  /** The session the page's address names; the page opens it once it finds it. */
  address: SessionAddress | null;
}) {
  const finishedCount = first.finishedIssues ?? 0;
  const [finishedOpen, setFinishedOpen] = useState(false);
  const finished = useActivityPages(
    timelinePath,
    timelinePageSchema,
    selection,
    { [timelineFinishedParam]: "1", generation: first.receipt.generation },
    (page) => page.issues,
    finishedOpen && finishedCount > 0
  );
  const finishedGroups = useMemo(
    () =>
      (finishedOpen ? (finished.data?.pages ?? []) : []).flatMap((page): Group[] =>
        page.issues.rows.map((row) => ({ kind: "issue", key: row.key, row }))
      ),
    [finishedOpen, finished.data]
  );
  const groups = useMemo(() => [...openGroups, ...finishedGroups], [openGroups, finishedGroups]);
  const [expandedGroup, setExpandedGroup] = useState<Group>();
  const [role, setRole] = useState<string>();
  const tree = useRef<HTMLDivElement>(null);
  const [scrollMargin, setScrollMargin] = useState(0);
  const generation = first.receipt.generation;
  const membershipReason =
    first.receipt.coverage.find(
      ({ source, state }) => source === "session membership proof" && state !== "complete"
    )?.detail ?? sessionMembershipGapReason(first.receipt);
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
  const addressFinished =
    address !== null &&
    finishedCount > 0 &&
    !more.hasNext &&
    !openGroups.some((group) => group.kind === "issue" && group.key === address.issue);
  const moreFinished =
    addressFinished &&
    (finished.isPending || (finished.hasNextPage && !finished.isFetchNextPageError));
  useEffect(() => {
    if (addressFinished) setFinishedOpen(true);
  }, [addressFinished]);
  useEffect(() => {
    if (!addressFinished || addressGroup !== undefined || !finishedOpen) return;
    if (finished.hasNextPage && !finished.isFetchNextPageError && !finished.isFetching)
      void finished.fetchNextPage();
  }, [addressFinished, addressGroup, finishedOpen, finished]);
  const missing =
    key !== null &&
    (settled?.key === key
      ? !settled.found
      : addressGroup === undefined && !more.hasNext && !moreFinished);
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
        // A detail the URL already names stays: the address only opens one when none is open.
        if (new URLSearchParams(location.search).has(detailParameter)) return;
        openDetail(
          detailOfTarget({
            kind: "session",
            group: addressGroup,
            role: found.role,
            session: found.session,
          })
        );
      },
      () => {
        if (!controller.signal.aborted) setSettled({ key, found: false });
      }
    );
    return () => controller.abort();
  }, [address, addressGroup, key, settled, selection, generation]);

  const open = useCallback(
    (target: Target, tab: "summary" | "events", button: HTMLElement, markerWindow?: Window) => {
      openDetail(detailOfTarget(target), { opener: button, tab, markerWindow });
      // A session the page's address names is found once; the detail has its own address.
      if (target.kind === "session" && target.group.kind === "issue")
        setSettled({
          key: addressKey({
            issue: target.group.key,
            host: target.session.host,
            session: target.session.sessionId,
          }),
          found: true,
        });
    },
    []
  );

  const ceiling = useMemo(() => Math.max(1, ...groups.flatMap(({ row }) => row.buckets)), [groups]);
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
            now={now}
            membershipReason={membershipReason}
            selection={selection}
            generation={generation}
            open={open}
          />
        ),
      },
      {
        id: "effort",
        header: () => (
          <span title="The hours agents worked in this window, highest first">
            Agent hours <span aria-hidden="true">↓</span>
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
          // One number on one line. What is unknown, and how many sessions it covers, are in
          // the cell's title and in the row's detail, not in three stacked lines.
          const lines = [
            parts && unknown ? `${cellHours(parts.unknown)} unknown` : null,
            sessions === undefined ? null : (incomplete ?? countLabel(sessions, "session")),
          ].filter((line) => line !== null);
          return (
            <div className="row-effort">
              <span
                className="row-effort-hours"
                title={[parts ? roundedHoursTitle(parts.work) : undefined, ...lines]
                  .filter((line) => line !== null && line !== undefined && line !== "")
                  .join(" · ")}
              >
                {rowEffortLabel(parts, partial)}
              </span>
              <span className="sr-only">{lines.join(". ")}</span>
              {sessions === 0 && membershipReason && (
                <button
                  type="button"
                  className="text-link row-session-coverage"
                  aria-label={`Sessions unknown for ${targetLabel(target)}`}
                  aria-description={membershipReason}
                  onClick={(event) => open(target, "summary", event.currentTarget)}
                >
                  Sessions unknown
                </button>
              )}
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
      now,
      selection,
      generation,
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
  const finishedKeys = useMemo(
    () => new Set(finishedGroups.map(({ key }) => key)),
    [finishedGroups]
  );
  const lanes = useMemo(() => {
    const result: (
      | { id: string; row: (typeof visible)[number] }
      | { id: string; moreRoles: { shown: number; total: number } }
      | { id: string; issueHours: IssueHours }
      | { id: string; moreGroups: "open" | "finished" }
      | { id: string; finished: number }
    )[] = visible.map((row) => ({ id: row.id, row }));
    if (expandedGroup) {
      const { kind, key } = expandedGroup;
      const last = visible.findLastIndex(
        ({ original: { target } }) => target.group.kind === kind && target.group.key === key
      );
      if (last >= 0)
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
    }
    const firstFinished = result.findIndex(
      (lane) =>
        "row" in lane &&
        lane.row.original.target.kind === "group" &&
        finishedKeys.has(lane.row.original.target.group.key)
    );
    result.splice(
      firstFinished < 0 ? result.length : firstFinished,
      0,
      ...(more.hasNext ? [{ id: '["more-open"]', moreGroups: "open" as const }] : []),
      ...(finishedCount > 0 ? [{ id: '["finished"]', finished: finishedCount }] : [])
    );
    if (finishedOpen && finished.hasNextPage && !finished.isFetchNextPageError)
      result.push({ id: '["more-finished"]', moreGroups: "finished" });
    return result;
  }, [
    expandedGroup,
    issueHours,
    roleTotal,
    shownRoles,
    visible,
    finishedKeys,
    more.hasNext,
    finishedCount,
    finishedOpen,
    finished.hasNextPage,
    finished.isFetchNextPageError,
  ]);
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
  return (
    <div className="timeline-workspace">
      <div className="timeline-grid">
        <div className="lane-order">
          {address && missing && (
            <p role="status">
              {`This page did not find the session in its address among ${address.issue}'s sessions. The session may be outside this window, or its issue on a later page.`}
            </p>
          )}
          <span className="mark-legend">
            <span>
              <i className="legend-count" /> Agents at once
              {` (full height ${ceiling})`}
            </span>
            {groupKind === "issue" && (
              <>
                <span>
                  <i data-tone="alert" /> Compaction or failure
                </span>
                <span>
                  <i data-tone="delivery" /> Pull request
                </span>
              </>
            )}
            {coverageKey && (
              <span>
                <i className="activity-coverage-key" /> {coverageKey}
              </span>
            )}
          </span>
        </div>
        <div className="lane-head">
          {table.getFlatHeaders().map((header) =>
            header.column.id === "activity" ? (
              <div key={header.id}>
                <span className="sr-only">Activity (UTC), newest on the left</span>
                <Ruler window={first.receipt.window} now={now} />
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
            if ("finished" in lane) {
              return (
                <div
                  key={lane.id}
                  ref={virtualizer.measureElement}
                  data-index={item.index}
                  className="absolute inset-x-0 top-0"
                  style={{ transform: `translateY(${item.start - scrollMargin}px)` }}
                >
                  <div className="finished-row">
                    <button
                      className="fold"
                      type="button"
                      aria-expanded={finishedOpen}
                      aria-label={`${finishedOpen ? "Collapse" : "Expand"} ${countLabel(lane.finished, "finished issue")}`}
                      onClick={() => setFinishedOpen(!finishedOpen)}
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
                    <Status value={{ domain: "issue", state: finishedIssueStatus }} />
                    <span className="row-key">{countLabel(lane.finished, "finished issue")}</span>
                    <span className="row-description">Status done, in this scope</span>
                    {finishedOpen && finished.isPending && (
                      <span role="status" className="row-description">
                        Loading…
                      </span>
                    )}
                  </div>
                  {finishedOpen && finished.error && (
                    <LoadError
                      error={finished.error}
                      reload={() =>
                        isStaleGeneration(finished.error)
                          ? reload()
                          : void (finished.isFetchNextPageError
                              ? finished.fetchNextPage()
                              : finished.refetch())
                      }
                      action={isStaleGeneration(finished.error) ? "Reload timeline" : "Retry"}
                    />
                  )}
                </div>
              );
            }
            if ("moreGroups" in lane) {
              const open = lane.moreGroups === "open";
              return (
                <div
                  key={lane.id}
                  ref={virtualizer.measureElement}
                  data-index={item.index}
                  className="absolute inset-x-0 top-0"
                  style={{ transform: `translateY(${item.start - scrollMargin}px)` }}
                >
                  <div className="lane-message">
                    <Button
                      pending={open ? more.pending : finished.isFetchingNextPage}
                      onClick={open ? more.load : () => void finished.fetchNextPage()}
                    >
                      {open
                        ? `Load more ${groupKind === "experiment" ? "experiments" : "open issues"}`
                        : "Load more finished issues"}
                    </Button>
                  </div>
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

function TimelineView({ selection, setSelection, onWindowRead, queryParameters }: SurfaceProps) {
  // The address's fields as one string, so a new query object with the same fields keeps the
  // session the page is finding.
  const addressText = addressFields.map((name) => queryParameters.get(name) ?? "").join("\n");
  const address = useMemo(() => {
    const [issue, host, session] = addressText.split("\n");
    return issue && session ? { issue, host: host || null, session } : null;
  }, [addressText]);
  const experimentScope = selection.scope.kind === "experiments";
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
            {/* One line of facts: what the scope holds, and the window it holds them in. Every
                reason a figure is short sits in the coverage button beside it, not here. */}
            <span>
              {groupCountUnknown
                ? `${words(groupNoun)} count unknown`
                : countLabel(groupCount, groupNoun)}
            </span>
            <span>
              {sessionCountUnknown
                ? "Sessions unknown"
                : countLabel(first.totals.sessions, "session")}
            </span>
            <span className="window-caption">
              <time dateTime={first.receipt.window.from}>{stamp(first.receipt.window.from)}</time>
              {" to "}
              <time dateTime={first.receipt.window.to}>{stamp(first.receipt.window.to)}</time> UTC
              {windowIsClipped(selection.window, first.receipt.window) && (
                <span> · shorter than asked</span>
              )}
            </span>
            {(sessionCoverage.length > 0 || compactionCoverageIncomplete || issueNote) && (
              <button
                type="button"
                className="text-link work-coverage-link"
                aria-controls="timeline-coverage"
                onClick={openCoverage}
              >
                What is missing
              </button>
            )}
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
                      {!densityAvailable && <p>A window of at least one minute has a density.</p>}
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
                  coverageKey={
                    densityAvailable
                      ? (notMeasuredAfterLabel(
                          first.totals.activityThrough,
                          first.receipt.window.to
                        ) ?? "Incomplete coverage")
                      : null
                  }
                  now={"hours" in selection.window}
                  more={{
                    hasNext: moreGroups,
                    pending: query.isFetchingNextPage,
                    load: () => void query.fetchNextPage(),
                  }}
                  address={address}
                />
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
