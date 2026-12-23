import { Button, Popover, PopoverPopup, PopoverTrigger } from "@legion/design/ui";
import type { ColumnDef } from "@tanstack/react-table";
import type { WhenDoneResponse } from "../../../../server/views/when-done";
import type { OpenIssueDuration } from "../../../../server/views/when-done-model";
import type { ViewProps } from "../../routes";
import {
  ActivityTable,
  dispatchHref,
  displayDate,
  duration,
  SourcesRead,
  sourceLink,
  titleCase,
  useActivityView,
  ViewState,
} from "../status-since/presentation";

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
          <a href={dispatchHref(r.key)} className={`${sourceLink} block max-w-xl`}>
            <span className="line-clamp-2 font-medium">{r.title || r.key}</span>
          </a>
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
  const range = data?.treeRangeMs;
  const ceiling = Math.max(1, ...(data?.issues.map((r) => r.rangeMs?.[1] ?? 0) ?? []));
  const tooFewToEstimate =
    data?.issues.filter((r) => r.remainingSampleCount < data.minimumSamples).length ?? 0;
  return (
    <section
      className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto sm:gap-4"
      aria-labelledby="when-done-heading"
    >
      <h1 id="when-done-heading" className="text-xl font-semibold sm:text-2xl">
        When will this tree be done?
      </h1>
      {data ? (
        <>
          <div>
            <p className="text-2xl leading-tight font-semibold tabular-nums sm:text-3xl">
              {data.issues.length === 0 ? (
                "No open issues"
              ) : range ? (
                <>
                  Estimate:{" "}
                  {Math.floor(range[0] / 86_400_000) === Math.floor(range[1] / 86_400_000)
                    ? `during ${displayDate.format(range[0])}`
                    : displayDate.formatRange(range[0], range[1])}
                </>
              ) : (
                "Too few similar issues to estimate"
              )}
            </p>
            {data.issues.length > 0 && (
              <p className="mt-1 text-sm text-text-muted">
                {data.issues.length} open {data.issues.length === 1 ? "issue" : "issues"}
                {tooFewToEstimate > 0 && (
                  <> · {tooFewToEstimate} without enough history for a date</>
                )}
              </p>
            )}
          </div>
          <SourcesRead at={data.readAt} />
          {data.issues.length > 0 && (
            <div className="flex min-h-0 flex-col border-t border-border pt-3">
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
                      We use done issues of the same project and type with a recorded first claim.
                      The range is the 25th to the 75th percentile. A dash means fewer than{" "}
                      {data.minimumSamples} cases.
                    </p>
                    <p className="mt-2">
                      For the tree date, we draw a past duration for each open issue and take the
                      last finish. For claimed issues, we use cases that lasted longer than the
                      issue has been open since its claim. The estimate does not include waits
                      before claim or model dependencies between issues.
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
              />
            </div>
          )}
        </>
      ) : (
        <ViewState error={query.error} />
      )}
    </section>
  );
}
