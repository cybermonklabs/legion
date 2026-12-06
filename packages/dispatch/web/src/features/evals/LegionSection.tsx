import { type ReactNode, useMemo, useState } from "react";

import type { EvalListItem, EvalListResponse } from "../../api/types";
import { DAY_MS, lastUtcDate, utcDate } from "../delivery/lib/window";
import type { ChartModel, ChartSeries } from "./chart-model";
import { EvalChart, type RowLink, TILE } from "./EvalChart";
import { IssuesLink, readIssueKeys } from "./issue-links";
import { CutPicker, NoData, SectionNoData, TileGrid } from "./sectionBoxes";
import {
  type Cut,
  chartRoles,
  type DayChart,
  heldCharts,
  inCut,
  LEGION_CHARTS,
  legionChartModel,
  legionHeadline,
  legionRenderer,
  type RoleChart,
} from "./sectionCharts";
import type { EvalsViewState } from "./useEvalsViews";

/** The UTC day after `day` (YYYY-MM-DD), at its midnight: where a day's issues end. */
function nextMidnight(day: string): string {
  return `${new Date(Date.parse(`${day}T00:00:00Z`) + DAY_MS).toISOString().slice(0, 10)}T00:00:00Z`;
}

/** What one Legion chart reads and links by: the project, the repositories every number folds,
 *  the cut, and the answer whose window its links name. */
interface ChartScope {
  readonly answer: EvalListResponse;
  readonly cut: Cut;
  readonly project: string;
  readonly repos: readonly string[];
}

/** The words a group link names its issues by in the issue table: the chart, the days, the cut. */
function groupWords(title: string, days: string, cut: Cut): string {
  return `${title}, ${days}${cut === "all" ? "" : `, ${cut}`}`;
}

/** Each place's value of `statistic` in `series`, 0 where it holds none, by its place: the
 *  issues a row's or the headline's link counts. */
function countsOf(series: ChartSeries, statistic: string): Map<string, number> {
  return new Map(series.points.map((point) => [point.x, point.values[statistic]?.value ?? 0]));
}

/** A chart's model in the scope's cut, and its links: the headline's and each table row's. */
function useLegionChart(
  chart: DayChart | RoleChart,
  item: EvalListItem,
  scope: ChartScope
): { model: ChartModel | null; headline: ReactNode; rowLink: RowLink | undefined } {
  const { answer, cut, project, repos } = scope;
  // The model reads only the answer's ranges, and the links only its window, which a delta of
  // another eval keeps.
  const { compare, window: range } = answer;
  const model = useMemo(
    () => legionChartModel(chart, item, { compare, window: range }, cut, Date.now(), true),
    [chart, compare, cut, item, range]
  );
  const window = `${utcDate(range.from)} to ${lastUtcDate(range.to)}`;
  return useMemo(() => {
    const none = { headline: null, model, rowLink: undefined };
    if (model === null) return none;
    if (chart.by === "role") {
      const roleLinks = chart.links;
      const series = model.series[0];
      if (roleLinks === undefined || series === undefined) return none;
      const roles = chartRoles(chart, item, cut);
      const counts = countsOf(series, roleLinks.statistic);
      return {
        headline: null,
        model,
        rowLink: {
          cell: (x: string) => {
            const role = roles.find((candidate) => inCut(candidate.name, cut) === x);
            if (role === undefined) return null;
            return (
              <IssuesLink
                count={counts.get(x) ?? 0}
                label={groupWords(`${chart.title}: ${role.label}`, window, cut)}
                project={project}
                read={() =>
                  readIssueKeys(
                    project,
                    chart.slug,
                    { from: range.from, repo: repos, series: x, to: range.to },
                    roleLinks.keep(role.name)
                  )
                }
              />
            );
          },
          header: "Open",
        },
      };
    }
    const linked = legionHeadline(chart, model, cut);
    if (linked === null) return none;
    const { count, links, series } = linked;
    const counts = countsOf(series, links.statistic);
    const read = (from: string, to: string) => () =>
      readIssueKeys(
        project,
        chart.slug,
        { from, repo: repos, series: series.name, to },
        links.keep
      );
    return {
      headline: (
        <IssuesLink
          count={count}
          label={groupWords(chart.title, window, cut)}
          project={project}
          read={read(range.from, range.to)}
        />
      ),
      model,
      rowLink: {
        cell: (day: string) => (
          <IssuesLink
            count={counts.get(day) ?? 0}
            label={groupWords(chart.title, day, cut)}
            project={project}
            read={read(`${day}T00:00:00Z`, nextMidnight(day))}
          />
        ),
        header: "Open",
      },
    };
  }, [chart, cut, item, model, project, range, repos, window]);
}

/** One Legion eval's chart, in a box of its own naming the eval (`data-eval`): "no data" where
 *  the view holds none of its series, and its headline's link to the issues it counts under it. */
function LegionChart({
  chart,
  item,
  scope,
}: {
  chart: DayChart | RoleChart;
  item: EvalListItem;
  scope: ChartScope;
}): ReactNode {
  const { headline, model, rowLink } = useLegionChart(chart, item, scope);
  return (
    <article aria-label={chart.title} className={TILE} data-eval={chart.slug}>
      {model === null ? (
        <NoData title={chart.title} />
      ) : (
        <EvalChart
          model={model}
          opensPanel={chart.slug}
          renderer={legionRenderer(chart)}
          rowLink={rowLink}
        />
      )}
      {headline === null ? null : <div>{headline}</div>}
    </article>
  );
}

/**
 * The Legion measures (dispatch://INFRA-2918/artifact/plan-md, D7, D13): the six Legion evals of
 * the Legion view, each an `EvalChart`, over the issues of one cut (every issue, the roots, or the
 * children), which the reader picks. Work time's and rework's tables hold one row per UTC day of
 * the window. Each number that counts a group of issues links to the issue table on exactly those
 * issues (`IssuesLink`): work time's and rework's window figures and each of their days, and each
 * bar of phase time. The tab lists no issue itself (spec R8).
 */
export function LegionSection({
  project,
  repos,
  views,
}: {
  project: string;
  /** The repositories every number folds, which the links read the rows of. */
  repos: readonly string[];
  views: readonly EvalsViewState[];
}): ReactNode {
  const [cut, setCut] = useState<Cut>("all");
  const view = views.find((candidate) => candidate.kind === "legion");
  const answer = view?.answer;
  if (view === undefined || answer === undefined) return null;
  const scope: ChartScope = { answer, cut, project, repos };
  const drawn = heldCharts(view, LEGION_CHARTS);
  return (
    <div className="flex flex-col gap-2">
      <CutPicker cut={cut} onChange={setCut} />
      {drawn.length === 0 ? (
        <SectionNoData />
      ) : (
        <TileGrid>
          {drawn.map(({ item, spec }) => (
            <LegionChart chart={spec} item={item} key={spec.slug} scope={scope} />
          ))}
        </TileGrid>
      )}
    </div>
  );
}
