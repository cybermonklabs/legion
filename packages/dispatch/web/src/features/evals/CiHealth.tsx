import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { type ReactNode, useEffect, useMemo } from "react";

import { itemsViewQuery } from "../../api/queries";
import type { EvalItemRow, EvalListItem, EvalListResponse } from "../../api/types";
import { dangerText, linkText } from "../../theme/classes";
import { formatDuration, formatRate } from "../delivery/lib/format";
import { formatAge } from "../delivery/lib/freshness";
import { Timing } from "./chart-renderers";
import { EvalChart } from "./EvalChart";
import { EvalTable } from "./EvalTable";
import { releaseJobList } from "./firstPaint";
import { JOB_LISTS, type JobListId, jobListView } from "./jobLists";
import { JobListContent, NoData, SectionNoData, TILE, TileGrid } from "./sectionBoxes";
import {
  CI_CHARTS,
  ciChartBegun,
  ciChartModel,
  heldCharts,
  JOB_LIST_TITLES,
  jobListEmpty,
} from "./sectionCharts";
import { useHoldBox } from "./sectionDraw";
import { useDrawnMark } from "./useDrawnMark";
import type { EvalsScope, EvalsViewState } from "./useEvalsViews";

/** A number a job row's column holds, null where it holds none. */
function numberOf(row: EvalItemRow, column: string): number | null {
  const value = row.cols?.[column];
  return typeof value === "number" ? value : null;
}

/** A text a job row's column holds, "" where it holds none. */
function textOf(row: EvalItemRow, column: string): string {
  const value = row.cols?.[column];
  return typeof value === "string" ? value : "";
}

/** The slowest jobs' columns: each job's figures over the window (measures.FoldTiming). */
const SLOWEST_COLUMNS: ColumnDef<EvalItemRow>[] = [
  {
    accessorFn: (row) => row.row_key,
    enableColumnFilter: false,
    header: "Job",
    id: "job",
  },
  {
    accessorFn: (row) => numberOf(row, "median_minutes") ?? undefined,
    cell: ({ row }) => formatDuration(numberOf(row.original, "median_minutes")),
    enableColumnFilter: false,
    header: "Median",
    id: "median",
    sortUndefined: "last",
  },
  {
    accessorFn: (row) => numberOf(row, "p90_minutes") ?? undefined,
    cell: ({ row }) => formatDuration(numberOf(row.original, "p90_minutes")),
    enableColumnFilter: false,
    header: "p90",
    id: "p90",
    sortUndefined: "last",
  },
  {
    accessorFn: (row) => numberOf(row, "n") ?? undefined,
    enableColumnFilter: false,
    header: "Results",
    id: "n",
  },
  {
    accessorFn: (row) => numberOf(row, "success_rate") ?? undefined,
    cell: ({ row }) => formatRate(numberOf(row.original, "success_rate")),
    enableColumnFilter: false,
    header: "Success",
    id: "success_rate",
    sortUndefined: "last",
  },
];

/** The failed jobs' columns, as the Pipeline page's list had them: each job's name and the
 *  repository whose workflow ran it (a row is keyed by both, `<repo>/<name>`, since two
 *  repositories' workflows can name a job alike), its failures, the results they are of, their
 *  share, and its latest failure, linking to its run. */
function failedColumns(nowMs: number): ColumnDef<EvalItemRow>[] {
  return [
    {
      accessorFn: (row) => textOf(row, "name"),
      enableColumnFilter: false,
      header: "Job",
      id: "job",
    },
    {
      accessorFn: (row) => textOf(row, "repo"),
      enableColumnFilter: false,
      header: "Repository",
      id: "repo",
    },
    {
      accessorFn: (row) => numberOf(row, "failures") ?? undefined,
      cell: ({ row }) => (
        <span className={`font-semibold ${dangerText}`}>{numberOf(row.original, "failures")}</span>
      ),
      enableColumnFilter: false,
      header: "Failures",
      id: "failures",
    },
    {
      accessorFn: (row) => numberOf(row, "results") ?? undefined,
      enableColumnFilter: false,
      header: "Of runs",
      id: "results",
    },
    {
      accessorFn: (row) => {
        const failures = numberOf(row, "failures");
        const results = numberOf(row, "results");
        return failures === null || !results ? undefined : failures / results;
      },
      cell: ({ getValue }) => {
        const share = getValue<number | undefined>();
        return formatRate(share ?? null);
      },
      enableColumnFilter: false,
      header: "Failure share",
      id: "share",
      sortUndefined: "last",
    },
    {
      accessorFn: (row) => textOf(row, "last_failed_at"),
      cell: ({ row }) => {
        const at = textOf(row.original, "last_failed_at");
        return (
          <a
            className={`hover:underline ${linkText}`}
            href={textOf(row.original, "last_run_url") || row.original.href}
            rel="noreferrer"
            target="_blank"
          >
            {at === "" ? "" : formatAge(Math.max(0, (nowMs - Date.parse(at)) / 1000))}
          </a>
        );
      },
      enableColumnFilter: false,
      header: "Last failure",
      id: "last_failed_at",
    },
  ];
}

/** One CI eval's timing chart, in a box naming the eval (`data-eval`), "no data" with no figure
 *  where its `minutes` series holds no day row at all (`ciChartBegun`), which the box says as
 *  every chart says it (spec R18). A series whose input has begun draws its figures, each "no
 *  data" where the window holds none. */
function CiChart({
  answer,
  item,
  title,
}: {
  answer: EvalListResponse;
  item: EvalListItem;
  title: string;
}): ReactNode {
  const slug = item.definition.slug;
  // The model reads only the answer's ranges, which a delta of another eval keeps.
  const { compare, window } = answer;
  const model = useMemo(
    () => ciChartModel(item, { compare, window }, title, Date.now(), true),
    [compare, item, title, window]
  );
  return (
    <article aria-label={title} className={TILE} data-eval={slug}>
      {model === null || !ciChartBegun(item) ? (
        <NoData note={model?.series[0]?.dataNote ?? null} title={title} />
      ) : (
        <EvalChart model={model} opensPanel={slug} renderer={Timing} />
      )}
    </article>
  );
}

/** One of pr-ci's job lists, read through its items view (plan D9): its heading and words, then
 *  its table, or what it says while the view is out, refused, or answers no job
 *  (`JobListContent`). The commit in which it first draws its answer or its refusal is marked
 *  `dispatch:evals-job-list:<id>` on the page's performance timeline (`useDrawnMark`); until then
 *  it holds the section's box back (`useHoldBox`), since its answer sets its size. The Evals
 *  tab's route opened its view as it matched (`holdFirstPaint`); once the list's own observer
 *  holds it, the list lets go of the route's hold (`releaseJobList`), from an effect, which runs
 *  after the query's own. */
function JobList({
  columns,
  id,
  scope,
  windowTo,
}: {
  columns: ColumnDef<EvalItemRow>[];
  id: JobListId;
  scope: EvalsScope;
  windowTo: string;
}): ReactNode {
  const queryClient = useQueryClient();
  const items = useQuery(itemsViewQuery(jobListView(id, scope.project, scope.window, scope.repos)));
  useEffect(() => releaseJobList(queryClient, id), [queryClient, id]);
  const answered = items.data !== undefined || items.isError;
  useHoldBox(!answered);
  useDrawnMark(`dispatch:evals-job-list:${id}`, answered);
  return (
    <JobListContent
      id={id}
      items={items}
      table={(answer, rows) => (
        <EvalTable
          columns={columns}
          empty={jobListEmpty(id, answer)}
          getRowId={(row) => row.row_key}
          label={JOB_LIST_TITLES[id]}
          layoutKey={`evals-jobs:${id}`}
          noun={{ many: "jobs", one: "job" }}
          rows={rows}
          scrollTestId={`${id}-scroll`}
        />
      )}
      windowTo={windowTo}
    />
  );
}

/**
 * CI health (dispatch://INFRA-2918/artifact/plan-md, D7, D9; spec R15): the four CI evals of the
 * CI view, each a timing chart (each day's median and p90 with its runs, and how often it
 * succeeded), with the default-repository note beside a figure that counts such rows; then pr-ci's
 * slowest jobs (the items view, `sort=median`, ranked over the window by the floor of timed
 * results its answer names) and the jobs that failed in the 24 hours before the window ends
 * (`sort=failures`), each a table of the one table core, as the Pipeline page listed them.
 */
export function CiHealth({
  scope,
  views,
}: {
  scope: EvalsScope;
  views: readonly EvalsViewState[];
}): ReactNode {
  const view = views.find((candidate) => candidate.kind === "ci");
  const answer = view?.answer;
  const failed = useMemo(() => failedColumns(Date.now()), []);
  if (view === undefined || answer === undefined) return null;
  const drawn = heldCharts(view, CI_CHARTS);
  return (
    <div className="flex flex-col gap-3">
      {drawn.length === 0 ? (
        <SectionNoData />
      ) : (
        <TileGrid>
          {drawn.map(({ item, spec }) => (
            <CiChart answer={answer} item={item} key={item.id} title={spec.title} />
          ))}
        </TileGrid>
      )}
      {JOB_LISTS.map((id) => (
        <JobList
          columns={id === "slowest-jobs" ? SLOWEST_COLUMNS : failed}
          id={id}
          key={id}
          scope={scope}
          windowTo={answer.window.to}
        />
      ))}
    </div>
  );
}
