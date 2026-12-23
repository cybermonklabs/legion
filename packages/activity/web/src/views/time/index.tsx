import { Tab, TabList, TabPanel, Tabs } from "@legion/design/ui";
import type { ColumnDef } from "@tanstack/react-table";
import type { TimeResponse } from "../../../../server/views/time";
import type { Seconds, SessionTimeRow, SplitRow } from "../../../../server/views/time-model";
import { useTimeWindow } from "../../lib/time-window";
import { RecordLink, ViewHeading } from "../../lib/view-ui";
import type { ViewProps } from "../../routes";
import {
  ActivityTable,
  dispatchHref,
  titleCase,
  useActivityView,
  ViewState,
} from "../status-since/presentation";

const number = new Intl.NumberFormat("en", { maximumFractionDigits: 1 });
const whole = new Intl.NumberFormat("en");
const calendar = new Intl.DateTimeFormat("en", { month: "short", day: "numeric", timeZone: "UTC" });
const numeric = ["workingSeconds", "waitingSeconds", "inheritedSeconds", "missingSeconds"];

function hours(seconds: number) {
  return seconds > 0 && seconds < 360 ? "<0.1" : number.format(seconds / 3600);
}

function timeColumns<
  Row extends Pick<Seconds, "workingSeconds" | "waitingSeconds">,
>(): ColumnDef<Row>[] {
  return [
    {
      id: "workingSeconds",
      header: "Working (h)",
      accessorFn: (r) => Number(r.workingSeconds),
      enableGlobalFilter: false,
      cell: ({ getValue }) => hours(Number(getValue())),
    },
    {
      id: "waitingSeconds",
      header: "Waiting (h)",
      accessorFn: (r) => Number(r.waitingSeconds),
      enableGlobalFilter: false,
      cell: ({ getValue }) => hours(Number(getValue())),
    },
  ];
}

interface IssueHours extends Seconds {
  issue: string;
  title: string;
  inheritedSeconds: number;
}
interface Breakdown extends Seconds {
  issue: string;
  role: string;
  day: string;
}

const detailColumns: ColumnDef<Breakdown>[] = [
  {
    accessorKey: "issue",
    header: "Issue",
    cell: ({ row }) => (
      <RecordLink issue={row.original.issue} external={dispatchHref(row.original.issue)}>
        {row.original.issue}
      </RecordLink>
    ),
  },
  { id: "role", header: "Role", accessorFn: (r) => titleCase(r.role) },
  {
    id: "day",
    accessorFn: (row) => `${calendar.format(new Date(row.day))} ${row.day}`,
    sortingFn: (a, b) => a.original.day.localeCompare(b.original.day),
    header: "UTC day",
    cell: ({ row }) => calendar.format(new Date(row.original.day)),
  },
  ...timeColumns<Breakdown>(),
  {
    accessorKey: "missingSeconds",
    header: "Unclassified (h)",
    enableGlobalFilter: false,
    cell: ({ getValue }) => hours(Number(getValue())),
  },
];

const sessionColumns: ColumnDef<SessionTimeRow>[] = [
  {
    accessorKey: "sessionId",
    header: "Session",
    cell: ({ row: { original: r } }) => (
      <RecordLink session={{ id: r.sessionId, host: r.host }}>{r.sessionId.slice(0, 6)}</RecordLink>
    ),
  },
  { accessorKey: "host", header: "Host" },
  { id: "role", accessorFn: (row) => titleCase(row.role), header: "Role" },
  ...timeColumns<SessionTimeRow>(),
];

function fold(target: Seconds, row: Seconds) {
  target.workingSeconds += Number(row.workingSeconds);
  target.waitingSeconds += Number(row.waitingSeconds);
  target.missingSeconds += Number(row.missingSeconds);
}

function summarize(rows: readonly SplitRow[], tree: ViewProps["tree"]) {
  const titles = new Map(tree.nodes.map(({ key, title }) => [key, title]));
  const issues = new Map<string, IssueHours>();
  const groups = new Map<string, Breakdown>();
  for (const row of rows) {
    if (!row.issue || row.attribution === "shared" || row.attribution === "unattributed") continue;
    const issue = issues.get(row.issue) ?? {
      issue: row.issue,
      title: titles.get(row.issue) ?? "",
      workingSeconds: 0,
      waitingSeconds: 0,
      missingSeconds: 0,
      inheritedSeconds: 0,
    };
    issues.set(row.issue, issue);
    if (row.attribution === "inherited") {
      issue.inheritedSeconds += Number(row.workingSeconds) + Number(row.waitingSeconds);
      continue;
    }
    fold(issue, row);
    const key = JSON.stringify([row.issue, row.role, row.day]);
    const detail = groups.get(key) ?? {
      issue: row.issue,
      role: row.role,
      day: row.day,
      workingSeconds: 0,
      waitingSeconds: 0,
      missingSeconds: 0,
    };
    fold(detail, row);
    groups.set(key, detail);
  }
  return { issues: [...issues.values()], detail: [...groups.values()] };
}

function issueColumns(maximum: number): ColumnDef<IssueHours>[] {
  return [
    {
      id: "issue",
      header: "Issue",
      accessorFn: (r) => `${r.issue} ${r.title}`,
      cell: ({ row: { original: r } }) => (
        <>
          <RecordLink issue={r.issue} external={dispatchHref(r.issue)}>
            {r.issue}
          </RecordLink>
          <span className="hidden max-w-sm text-xs text-text-muted sm:line-clamp-1">{r.title}</span>
          {maximum > 0 && (
            <span
              aria-hidden="true"
              className="mt-1 flex h-1.5 max-w-32 overflow-hidden rounded-full bg-border"
            >
              <span
                className="bg-text"
                style={{ width: `${(r.workingSeconds / maximum) * 100}%` }}
              />
              <span
                className="bg-text-muted"
                style={{ width: `${(r.waitingSeconds / maximum) * 100}%` }}
              />
            </span>
          )}
        </>
      ),
    },
    ...timeColumns<IssueHours>(),
    {
      accessorKey: "inheritedSeconds",
      header: "Inherited (h)",
      enableGlobalFilter: false,
      cell: ({ getValue }) => hours(Number(getValue())),
    },
  ];
}

interface ContextHours extends Seconds {
  label: string;
}
const contextColumns: ColumnDef<ContextHours>[] = [
  { accessorKey: "label", header: "Attribution" },
  ...timeColumns<ContextHours>(),
  {
    accessorKey: "missingSeconds",
    header: "Unclassified (h)",
    enableGlobalFilter: false,
    cell: ({ getValue }) => hours(Number(getValue())),
  },
];

function Exclusions({ coverage }: { coverage: TimeResponse["coverage"] }) {
  if (coverage.excludedSessions === 0) return null;
  const excluded = coverage.hosts.filter((host) => !host.complete);
  return (
    <aside
      className="rounded-lg border border-border bg-surface px-3 py-2 text-sm"
      aria-label="Excluded hosts"
    >
      <p className="font-medium">{whole.format(coverage.excludedSessions)} sessions left out</p>
      <ul className="mt-1 max-h-24 overflow-y-auto text-xs text-text-muted">
        {excluded.map((host) => (
          <li key={host.host} className="flex flex-wrap gap-x-2">
            <span>{host.host}</span>
            <span>
              {excluded.length > 1 && `· ${whole.format(host.sessions)} in this tree `}·{" "}
              {host.pending
                ? `${whole.format(host.pending)} pending on host`
                : "no completed host snapshot yet"}
            </span>
          </li>
        ))}
      </ul>
    </aside>
  );
}

export function TimeView(props: ViewProps) {
  const window = useTimeWindow();
  const query = useActivityView<TimeResponse>("time", props, { from: window.from, to: window.to });
  const data = query.data;
  const grouped = data ? summarize(data.rows, props.tree) : null;
  const maximum =
    grouped?.issues.reduce(
      (max, row) => Math.max(max, row.workingSeconds + row.waitingSeconds),
      0
    ) ?? 0;
  const other: ContextHours[] = data?.other
    ? [
        { label: "Inherited", ...data.other.inherited },
        { label: "Shared across issues", ...data.other.shared },
        { label: "Unattributed", ...data.other.unattributed },
      ]
    : [];
  return (
    <section
      className="flex min-h-0 flex-1 flex-col gap-2 overflow-y-auto sm:gap-3"
      aria-labelledby="time-heading"
    >
      <ViewHeading id="time-heading" question="Where did agents’ time go?" readAt={data?.readAt} />
      {!data ? (
        <ViewState error={query.error} retry={() => void query.refetch()} />
      ) : (
        <>
          {data.coverage.eligibleSessions === 0 && (
            <p className="font-medium">
              {data.coverage.hosts.length
                ? "Agent-hours withheld: no host in this tree is complete yet."
                : "No sessions in this window were found in the recorded issue map."}
            </p>
          )}
          {data.direct && (
            <div className="flex flex-wrap gap-x-6 gap-y-1">
              <p>
                <strong className="text-2xl tabular-nums">
                  {hours(data.direct.workingSeconds)}
                </strong>{" "}
                <span className="text-sm text-text-muted">working agent-hours</span>
              </p>
              <p>
                <strong className="text-2xl tabular-nums">
                  {hours(data.direct.waitingSeconds)}
                </strong>{" "}
                <span className="text-sm text-text-muted">waiting agent-hours</span>
              </p>
            </div>
          )}
          <p className="text-xs text-text-muted">
            Agent-hours count each session separately. Only hosts with no pending sessions and a
            completed snapshot are included.
          </p>
          <Exclusions coverage={data.coverage} />
          {data.splitError && (
            <div
              className="rounded-lg border border-danger bg-surface px-3 py-2 text-sm"
              role="status"
            >
              <p className="font-medium">
                Time split not available: the event store’s split view is failing.
              </p>
              <p className="mt-1 text-xs text-text-muted">Error stage: reading the event store.</p>
              {data.splitError.detail && (
                <details className="mt-1 text-xs text-text-muted">
                  <summary className="cursor-pointer">Technical details</summary>
                  <p>{data.splitError.detail}</p>
                </details>
              )}
            </div>
          )}
          {data.splitError && data.coverage.eligibleSessions > 0 && (
            <div className="flex min-h-0 flex-col gap-2 border-t border-border pt-2">
              <h2 className="font-semibold">Session time, not issue time</h2>
              <ActivityTable
                rows={data.sessionRows}
                columns={sessionColumns}
                description="Session fallback in agent-hours"
                matches="session, host or role"
                empty={
                  data.sessionError
                    ? `Session time unavailable (${data.sessionError.stage} read failed).`
                    : "No working or waiting intervals were recorded for the eligible sessions."
                }
                initialSorting={[{ id: "workingSeconds", desc: true }]}
                numeric={numeric}
              />
            </div>
          )}
          {!data.splitError && !data.direct && data.coverage.eligibleSessions > 0 && (
            <p className="text-sm text-text-muted">
              The split view returned no time rows for the eligible sessions.
            </p>
          )}
          {data.direct && grouped && (
            <Tabs defaultValue="issues" className="flex min-h-0 flex-1 flex-col">
              <TabList aria-label="Agent-hour detail" className="shrink-0">
                <Tab value="issues">By issue</Tab>
                <Tab value="detail">Role and day</Tab>
                <Tab value="other">Other time</Tab>
              </TabList>
              <TabPanel value="issues" className="flex min-h-0 flex-1 flex-col pt-2">
                <ActivityTable
                  rows={grouped.issues}
                  columns={issueColumns(maximum)}
                  description="Agent-hours by issue"
                  matches="issue"
                  empty="No issue time was recorded."
                  initialSorting={[{ id: "workingSeconds", desc: true }]}
                  numeric={numeric}
                />
              </TabPanel>
              <TabPanel value="detail" className="flex min-h-0 flex-1 flex-col pt-2">
                <ActivityTable
                  rows={grouped.detail}
                  columns={detailColumns}
                  description="Direct agent-hours by issue, role and UTC day"
                  matches="issue, role or day"
                  empty="No visit or claim time was recorded."
                  initialSorting={[{ id: "day", desc: true }]}
                  numeric={numeric}
                />
              </TabPanel>
              <TabPanel value="other" className="flex min-h-0 flex-1 flex-col gap-2 pt-2">
                <p className="text-xs text-text-muted">
                  Inherited, shared and unattributed time is not added to issue totals. Shared and
                  unattributed time is shown once.
                </p>
                <ActivityTable
                  rows={other}
                  columns={contextColumns}
                  description="Agent-hours outside issue totals"
                  matches="attribution"
                  empty="No other time was recorded."
                  initialSorting={[{ id: "workingSeconds", desc: true }]}
                  numeric={numeric}
                />
              </TabPanel>
            </Tabs>
          )}
        </>
      )}
    </section>
  );
}
