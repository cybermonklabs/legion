import {
  Button,
  Popover,
  PopoverPopup,
  PopoverTrigger,
  Tab,
  TabList,
  TabPanel,
  Tabs,
} from "@legion/design/ui";
import type { ColumnDef } from "@tanstack/react-table";
import type { WhenDoneResponse } from "../../../../server/views/when-done";
import type { OpenIssueDuration } from "../../../../server/views/when-done-model";
import { Metric, RecordLink, ViewHeading } from "../../lib/view-ui";
import type { ViewProps } from "../../routes";
import {
  ActivityTable,
  dateTime,
  dispatchHref,
  displayDate,
  duration,
  titleCase,
  useActivityView,
  ViewState,
} from "../status-since/presentation";
import { BurnUp } from "./burn-up";
import { DependencyPanel } from "./dependencies";

function HistoryRange({ range, ceiling }: { range: [number, number] | null; ceiling: number }) {
  if (!range)
    return (
      <abbr className="no-underline" title="Too few similar issues to estimate">
        —
      </abbr>
    );
  const [low, high] = range;
  return (
    <div className="w-24 tabular-nums sm:w-32">
      {duration(low)}–{duration(high)}
      <div className="relative mt-1 h-1 w-full rounded-full bg-border" aria-hidden="true">
        <span
          className="absolute h-1 min-w-1 rounded-full bg-text-muted"
          style={{ left: `${(100 * low) / ceiling}%`, width: `${(100 * (high - low)) / ceiling}%` }}
        />
      </div>
    </div>
  );
}

function historyColumns(ceiling: number): ColumnDef<OpenIssueDuration>[] {
  return [
    {
      id: "issue",
      accessorFn: (r) => `${r.key} ${r.title} ${r.issueType} ${titleCase(r.status)}`,
      header: "Open issue",
      cell: ({ row: { original: r } }) => (
        <>
          <RecordLink issue={r.key} external={dispatchHref(r.key)} ask>
            <span className="line-clamp-2">{r.title || r.key}</span>
          </RecordLink>
          <small className="text-xs text-text-muted">
            {r.key} · {titleCase(r.status)}
          </small>
        </>
      ),
    },
    {
      id: "range",
      accessorFn: (r) => r.rangeMs?.[0] ?? undefined,
      sortUndefined: "last",
      enableGlobalFilter: false,
      header: "Past range",
      cell: ({ row }) => <HistoryRange range={row.original.rangeMs} ceiling={ceiling} />,
    },
    {
      accessorKey: "sampleCount",
      header: "Cases",
      enableGlobalFilter: false,
      cell: ({ row }) => row.original.sampleCount,
    },
  ];
}

export function WhenDoneView(props: ViewProps) {
  const query = useActivityView<WhenDoneResponse>("when-done", props);
  const data = query.data;
  const throughput = data?.throughput;
  const throughputRange = throughput?.rangeMs;
  const modelRange = data?.treeRangeMs;
  const pace = throughput?.basis === "project" ? "Project pace" : "Tree pace";
  const ceiling = Math.max(1, ...(data?.issues.map((r) => r.rangeMs?.[1] ?? 0) ?? []));
  const periodFormat = throughput?.periodMs === 3_600_000 ? dateTime : displayDate;
  return (
    <section
      className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto sm:gap-4"
      aria-labelledby="when-done-heading"
    >
      <ViewHeading
        id="when-done-heading"
        question="When will this tree be done?"
        readAt={data?.readAt}
      />
      {data ? (
        <>
          <div>
            <p className="text-2xl leading-tight font-semibold tabular-nums sm:text-3xl">
              {data.issues.length === 0 ? (
                "No open issues"
              ) : throughputRange ? (
                <>
                  {periodFormat.formatRange(throughputRange[0], throughputRange[1])}{" "}
                  <span className="text-xs font-medium text-text-muted">50th–85th percentile</span>
                </>
              ) : modelRange ? (
                <>Estimate: {displayDate.formatRange(modelRange[0], modelRange[1])}</>
              ) : throughput && !throughput.matchesScope ? (
                "Issue history is incomplete"
              ) : (
                "Too few completions to estimate"
              )}
            </p>
            {data.issues.length > 0 && (
              <p className="mt-1 text-sm text-text-muted">
                <Metric
                  value={data.issues.length}
                  label={data.issues.length === 1 ? "open issue" : "open issues"}
                />
                {" · "}
                {throughputRange
                  ? `${pace} from ${throughput?.completions} completions`
                  : modelRange
                    ? "Based on similar issues"
                    : throughput?.matchesScope
                      ? `${throughput.completions} past completions`
                      : "Some issue states are missing from the recorded history"}
              </p>
            )}
            {data.issues.length > 0 && (
              <p className="mt-1 text-sm text-text-muted">
                {data.dependencies.blockedCount > 0
                  ? `${data.dependencies.blockedCount} open issues wait on ${data.dependencies.prerequisiteCount} open prerequisites.`
                  : "No recorded open blockers."}
                {throughputRange && " The throughput forecast ignores dependency order."}
              </p>
            )}
          </div>
          {throughput?.matchesScope && <BurnUp points={throughput.chart} />}
          {data.issues.length > 0 && (
            <Tabs
              defaultValue={data.dependencies.waiting.length ? "dependencies" : "durations"}
              className="flex min-h-0 flex-1 flex-col"
            >
              <TabList aria-label="Completion details" className="shrink-0">
                <Tab value="dependencies">Open dependencies</Tab>
                <Tab value="durations">Past durations</Tab>
              </TabList>
              <TabPanel value="dependencies" className="flex min-h-0 flex-1 flex-col pt-2">
                <DependencyPanel result={data.dependencies} tree={props.tree} />
              </TabPanel>
              <TabPanel value="durations" className="flex min-h-0 flex-1 flex-col pt-2">
                <div className="mb-2 flex flex-wrap items-center justify-between gap-x-2">
                  <p className="text-sm text-text-muted">
                    Middle half of past times from first claim to done.
                  </p>
                  <Popover>
                    <PopoverTrigger
                      render={<Button variant="secondary-compact">How we estimate</Button>}
                    />
                    <PopoverPopup className="max-w-80 text-sm">
                      <p>
                        We redraw the number of issues finished per period until the current open
                        issues are done. The first date is when half the trials finished; the second
                        is when 85% did. The pace comes from this tree, or up to 14 days of project
                        records if the tree has fewer than {data.minimumSamples} completions. We
                        count only complete periods after records begin. The estimate assumes the
                        pace holds and no new issues are added.
                      </p>
                      <p className="mt-2">
                        We use done issues of the same project and type with a recorded first claim.
                        The range is the 25th to the 75th percentile. A dash means fewer than{" "}
                        {data.minimumSamples} cases.
                      </p>
                      <p className="mt-2">
                        The similar-issue estimate draws a duration for each open issue and takes
                        the last finish. For claimed issues it uses cases that lasted longer than
                        the time since first claim. It does not include waits before claim or
                        dependencies between issues.
                      </p>
                    </PopoverPopup>
                  </Popover>
                </div>
                <ActivityTable
                  rows={data.issues}
                  columns={historyColumns(ceiling)}
                  description="Open issues and historical completion times"
                  matches="issue, type or state"
                  empty="No open issues."
                  initialSorting={[{ id: "issue", desc: false }]}
                  numeric={["sampleCount"]}
                  pageSize={4}
                />
              </TabPanel>
            </Tabs>
          )}
        </>
      ) : (
        <ViewState error={query.error} retry={() => void query.refetch()} />
      )}
    </section>
  );
}
