// What the Evals tab's sections below the target cards draw, and from what: their charts, each
// chart's model, the CI section's job lists' words and the height of their tables, and which evals
// each kind's section draws by name. Both the box each section shows from the tab's first chunk
// (`sectionBoxes.tsx`) and the section's own code, loaded after (`laterSections.tsx`), read them
// here, so the box is laid out as the section draws (dispatch://INFRA-2918). Pure.
import type { EvalKind } from "../../api/queries";
import type {
  EvalItemRow,
  EvalItemsResponse,
  EvalLayoutItem,
  EvalListItem,
  EvalListResponse,
} from "../../api/types";
import { targetLabel } from "../delivery/lib/target";
import { lastUtcDate } from "../delivery/lib/window";
import {
  type Category,
  type ChartModel,
  type ChartRenderer,
  type ChartSeries,
  type ChartSeriesSpec,
  type ChartStatistic,
  categoryChartModel,
  dayChartModel,
  type EvalRanges,
  type EvalSeriesValues,
  plural,
  type SeriesSpec,
  type SizedChart,
  sizedCategoryChart,
  sizedDayChart,
  targetOf,
} from "./chart-model";
import { CategoryBars, PerDayBars, PerDaySpread, PHASE_SEGMENTS } from "./chart-renderers";
import { type JobListId, SLOWEST_JOBS } from "./jobLists";
import { isLogged } from "./logged";
import { type Narrowing, narrowingOf } from "./narrowing";
import { TARGET_CARDS } from "./TargetCards";
import type { EvalsViewFacets } from "./useEvalsViews";

/** The sections below the target cards, each drawn by the code the tab loads after its first
 *  commit (`laterSections.tsx`) and, until then, by its box (`sectionBoxes.tsx`). */
export type LaterSectionId = "legion" | "ci" | "deploys" | "logged";

const MEDIAN: ChartStatistic = { id: "median", label: "Median" };
const P90: ChartStatistic = { id: "p90", label: "p90" };

/** The charts of `specs`, in order, whose evals `view` holds, each with its eval: the evals
 *  view's, or the layout's that a box is sized from. */
export function heldCharts<
  Spec extends { readonly slug: string },
  Item extends { readonly definition: { readonly slug: string } },
>(view: { readonly items: readonly Item[] }, specs: readonly Spec[]): { spec: Spec; item: Item }[] {
  return specs.flatMap((spec) => {
    const item = view.items.find((candidate) => candidate.definition.slug === spec.slug);
    return item === undefined ? [] : [{ item, spec }];
  });
}

/** An eval's series by name, each with the day its input began: all a Legion chart's bars read
 *  of an eval to know which roles it draws, which the evals view's item and the layout's both
 *  state. */
interface NamedSeries {
  readonly series:
    | readonly { readonly series: string; readonly data_since: string | null }[]
    | null;
}

// ---------------------------------------------------------------------------------------------
// The Legion measures

/** The issues a Legion number counts: every issue, the roots alone, or the children alone, each a
 *  cut every Legion series is stored in (metrics.Cuts). */
export type Cut = "all" | "roots" | "children";

export const CUTS: readonly { readonly value: Cut; readonly label: string }[] = [
  { value: "all", label: "All issues" },
  { value: "roots", label: "Roots" },
  { value: "children", label: "Children" },
];

/** A Legion series as `cut` stores it (metrics.CutSeries): the series itself for every issue,
 *  `<series>:roots` and `<series>:children` for the other two. */
export function inCut(series: string, cut: Cut): string {
  return cut === "all" ? series : `${series}:${cut}`;
}

const ISSUES_N: ChartStatistic = { id: "n", label: "Issues" };
const ROOTS_N: ChartStatistic = { id: "n", label: "Roots" };
const ISSUES: ChartStatistic = { id: "issues", label: "Issues" };

/** The roles a Legion issue's work falls to, each a bar of phase time and of idle time. */
const ROLES: readonly Category[] = [
  { name: "architect", label: "Architect" },
  { name: "planner", label: "Planner" },
  { name: "implementer", label: "Implementer" },
  { name: "tester", label: "Tester" },
  { name: "reviewer", label: "Reviewer" },
  { name: "merger", label: "Merger" },
];
/** Phase time's last bar: the hours no role's phase holds. */
const NO_ROLE: Category = { name: "no_role", label: "No role" };

/** A count of issues a day, as legion-splitting's filings and finished issues are. */
function issuesSeries(name: string, label: string): ChartSeriesSpec {
  return { name, spec: { headline: ["issues"], label, statistics: [ISSUES] } };
}

/** Where a chart's numbers link, by the issues each counts (plan D13): `series`' window figure of
 *  `statistic` and each day's, which count the issues of the eval's rows that `keep` keeps. */
export interface DayLinks {
  readonly series: string;
  readonly statistic: string;
  readonly keep?: (row: EvalItemRow) => boolean;
}

/** A Legion chart drawn a day at a time, each of its series in the chosen cut. */
export interface DayChart {
  readonly by: "day";
  readonly slug: string;
  readonly title: string;
  readonly kind: string;
  readonly renderer: ChartRenderer;
  readonly series: readonly ChartSeriesSpec[];
  /** The issues its headline and each day's row count. */
  readonly links?: DayLinks;
}

/** A Legion chart of one bar per role over the whole window, each role a series of the eval. */
export interface RoleChart {
  readonly by: "role";
  readonly slug: string;
  readonly title: string;
  readonly roles: readonly Category[];
  /** Phase time's bar of the hours no role's phase holds, drawn after `roles` and after a bar for
   *  each role the deployment defines whose step the eval holds hours of (`chartRoles`). */
  readonly noRole?: Category;
  readonly spec: SeriesSpec;
  /** The issues each bar counts: its window figure of `statistic`, and the rows `keep` keeps of
   *  the role's. */
  readonly links?: {
    readonly statistic: string;
    readonly keep: (role: string) => (row: EvalItemRow) => boolean;
  };
}

/**
 * The bars `chart` draws of `item` in `cut`, in the order metrics.barsOf folds them: its roles;
 * where it has a no-role bar (phase time), one bar for each role the deployment defines whose step
 * a finished issue of the cut worked, which is every other series of the eval in the cut that holds
 * a day row (`data_since`: the eval registers each such role's bar in every cut), by name and
 * labelled by it; then the no-role bar.
 */
export function chartRoles(chart: RoleChart, item: NamedSeries, cut: Cut): readonly Category[] {
  const { noRole, roles } = chart;
  if (noRole === undefined) return roles;
  const own = new Set([...roles, noRole].map(({ name }) => name));
  const steps = (item.series ?? []).flatMap((values) => {
    const at = values.series.indexOf(":");
    const role = at < 0 ? values.series : values.series.slice(0, at);
    const drawn =
      values.data_since !== null && !own.has(role) && inCut(role, cut) === values.series;
    return drawn ? [role] : [];
  });
  steps.sort();
  return [...roles, ...steps.map((name) => ({ label: name, name })), noRole];
}

/** The six Legion evals, in order (dispatch://INFRA-2918/artifact/plan-md, D7): work time and
 *  rework a day at a time, each day's row linking to the issues it counts; phase time one bar per
 *  role split into its segments, each bar linking to the issues holding hours on it; idle time one
 *  bar per role; slot wait; and the issues Legion sessions file and finish. */
export const LEGION_CHARTS: readonly (DayChart | RoleChart)[] = [
  {
    by: "day",
    kind: "spread",
    // An issue with no first worker event has no work time and is in no figure of it.
    links: { keep: (row) => row.cols?.started_at != null, series: "hours", statistic: "n" },
    renderer: PerDaySpread,
    series: [
      {
        name: "hours",
        spec: {
          headline: ["median", "p90", "n"],
          label: "Work time",
          noun: "issues",
          statistics: [MEDIAN, P90, ISSUES_N],
        },
      },
    ],
    slug: "legion-work-time",
    title: "Work time",
  },
  {
    by: "role",
    // A bar counts the issues holding hours on it.
    links: {
      keep: (role) => (row) => Number(row.cols?.[`bar_${role}`] ?? 0) > 0,
      statistic: "issues",
    },
    noRole: NO_ROLE,
    roles: ROLES,
    slug: "legion-phase-time",
    spec: {
      headline: [],
      label: "Phase time",
      statistics: [
        { id: "hours", label: "Hours" },
        ISSUES,
        { id: "median_per_issue", label: "Median per issue" },
        ...PHASE_SEGMENTS,
      ],
    },
    title: "Phase time by role",
  },
  {
    by: "role",
    roles: ROLES,
    slug: "legion-idle-time",
    spec: {
      headline: [],
      label: "Idle time",
      statistics: [{ id: "hours", label: "Idle hours" }, MEDIAN, P90, ISSUES_N],
    },
    title: "Idle time by role",
  },
  {
    by: "day",
    kind: "spread",
    renderer: PerDaySpread,
    series: [
      {
        name: "hours",
        spec: {
          headline: ["median", "p90", "n"],
          label: "Slot wait",
          noun: "issues",
          statistics: [MEDIAN, P90, { id: "hours", label: "Hours" }, ISSUES_N],
        },
      },
    ],
    slug: "legion-slot-wait",
    title: "Slot wait",
  },
  {
    by: "day",
    kind: "bars",
    links: { series: "review_rounds", statistic: "n" },
    renderer: PerDayBars,
    series: [
      {
        name: "review_rounds",
        spec: {
          headline: ["median", "n"],
          label: "Review rounds",
          statistics: [MEDIAN, P90, ISSUES_N],
        },
      },
      {
        name: "sent_back",
        spec: {
          headline: ["share", "sent_back"],
          label: "Sent back",
          statistics: [
            { id: "share", label: "Share" },
            { id: "sent_back", label: "Issues sent back" },
            ISSUES_N,
          ],
        },
      },
      {
        name: "hours_after_first_review",
        spec: {
          headline: ["median"],
          label: "After the first review",
          statistics: [MEDIAN, P90, { id: "hours", label: "Hours" }, ISSUES_N],
        },
      },
    ],
    slug: "legion-rework",
    title: "Rework",
  },
  {
    by: "day",
    kind: "bars",
    renderer: PerDayBars,
    series: [
      issuesSeries("filed:in_tree_at_design", "Filed in the tree at design"),
      issuesSeries("filed:in_tree_later", "Filed in the tree later"),
      issuesSeries("filed:out_of_tree", "Filed out of the tree"),
      issuesSeries("filed:by_the_controller", "Filed by the controller"),
      issuesSeries("finished", "Finished"),
      {
        name: "roots",
        spec: {
          headline: ["issues", "children_per_root"],
          label: "Roots finished",
          statistics: [
            { id: "issues", label: "Roots" },
            { id: "children", label: "Children" },
            { id: "children_per_root", label: "Children per root" },
          ],
        },
      },
      {
        name: "hours_with_children",
        spec: {
          headline: ["median"],
          label: "Root work time with children",
          statistics: [MEDIAN, P90, ROOTS_N],
        },
      },
      {
        name: "hours_without_children",
        spec: {
          headline: ["median"],
          label: "Root work time without children",
          statistics: [MEDIAN, P90, ROOTS_N],
        },
      },
    ],
    slug: "legion-splitting",
    title: "Splitting and follow-ups",
  },
];

/** The renderer of a Legion chart: its own a day at a time, one bar per role by role. */
export function legionRenderer(chart: DayChart | RoleChart): ChartRenderer {
  return chart.by === "day" ? chart.renderer : CategoryBars;
}

/** A Legion chart's series a day at a time, each in `cut`. */
function legionDaySeries(chart: DayChart, cut: Cut): ChartSeriesSpec[] {
  return chart.series.map((series) => ({ ...series, name: inCut(series.name, cut) }));
}

/** A Legion chart's bars by role, each role's series in `cut` (`chartRoles`). */
function legionCategories(chart: RoleChart, item: NamedSeries, cut: Cut): Category[] {
  return chartRoles(chart, item, cut).map((role) => ({ ...role, name: inCut(role.name, cut) }));
}

/** A Legion chart's model of `item` over `answer`'s ranges, each of its series in `cut`; with
 *  `days` off, its series read without their days (`chartSeries`). */
export function legionChartModel(
  chart: DayChart | RoleChart,
  item: EvalListItem,
  answer: EvalRanges,
  cut: Cut,
  nowMs: number,
  days: boolean
): ChartModel | null {
  return chart.by === "day"
    ? dayChartModel(
        answer,
        item,
        { kind: chart.kind, name: chart.slug, title: chart.title },
        legionDaySeries(chart, cut),
        nowMs,
        days
      )
    : categoryChartModel(
        answer,
        item,
        {
          axis: { label: "Role", many: "roles", one: "role" },
          kind: "roles",
          name: chart.slug,
          series: inCut("roles", cut),
          title: chart.title,
        },
        legionCategories(chart, item, cut),
        chart.spec,
        nowMs
      );
}

/** What a box sizes a Legion chart of `item`, an eval of the layout, by (`SizedChart`): the series
 *  `legionChartModel` draws, read with no chart model. */
export function legionChartSizing(
  chart: DayChart | RoleChart,
  item: EvalLayoutItem,
  answer: EvalRanges,
  cut: Cut
): SizedChart | null {
  const head = { name: chart.slug, title: chart.title };
  return chart.by === "day"
    ? sizedDayChart(answer, item, head, legionDaySeries(chart, cut))
    : sizedCategoryChart(answer, item, head, legionCategories(chart, item, cut), chart.spec);
}

/** The count a Legion chart's headline links to the issues of (`legionHeadline`), read from
 *  `item`, the evals view's or the layout's, with no chart model: its links' series' window figure
 *  of their statistic, 0 where it states none; null for a chart by role, one with no such link,
 *  or one whose eval holds no series of its links. */
export function legionHeadlineCount(
  chart: DayChart | RoleChart,
  item: {
    readonly series:
      | readonly { readonly series: string; readonly window: EvalSeriesValues["window"] }[]
      | null;
  },
  cut: Cut
): number | null {
  if (chart.by === "role" || chart.links === undefined) return null;
  const { series, statistic } = chart.links;
  const values = item.series?.find((candidate) => candidate.series === inCut(series, cut));
  if (values === undefined) return null;
  const stated = chart.series
    .find((one) => one.name === series)
    ?.spec.statistics.some(({ id }) => id === statistic);
  return stated === true ? (values.window?.[statistic] ?? 0) : 0;
}

/** What a Legion chart drawn as `model` in `cut` links under it (plan D13): the series of its
 *  links, its window's count of the issues they open, and the links; null for a chart that draws
 *  no such link, one by role or one whose model holds no series of its links. */
export function legionHeadline(
  chart: DayChart | RoleChart,
  model: ChartModel,
  cut: Cut
): { readonly count: number; readonly links: DayLinks; readonly series: ChartSeries } | null {
  if (chart.by === "role" || chart.links === undefined) return null;
  const links = chart.links;
  const name = inCut(links.series, cut);
  const series = model.series.find((candidate) => candidate.name === name);
  if (series === undefined) return null;
  return { count: series.window.values[links.statistic]?.value ?? 0, links, series };
}

// ---------------------------------------------------------------------------------------------
// CI health

/** What a CI eval's timing states of each day and of the window (measures.FoldTiming), in its
 *  table's columns; the figures beside the chart are all of them. */
const TIMING: readonly ChartStatistic[] = [
  MEDIAN,
  P90,
  { id: "n", label: "Runs" },
  { id: "success_rate", label: "Success" },
  { id: "success", label: "Succeeded" },
  { id: "failure", label: "Failed" },
  { id: "cancelled", label: "Cancelled" },
];

/** The four CI evals, in order, each drawn as a timing chart of its `minutes` series. */
export const CI_CHARTS: readonly { readonly slug: string; readonly title: string }[] = [
  { slug: "pr-ci", title: "PR CI" },
  { slug: "staging-e2e", title: "Staging end-to-end gate" },
  { slug: "staging-deploy", title: "Deploy to staging" },
  { slug: "production-deploy", title: "Deploy to production" },
];

/** A CI eval's one series, its `minutes`, drawn as a timing titled `title`. */
function ciSeries(title: string): ChartSeriesSpec[] {
  return [
    {
      name: "minutes",
      spec: {
        headline: TIMING.map(({ id }) => id),
        label: title,
        noun: "runs",
        statistics: TIMING,
      },
    },
  ];
}

/** A CI eval's timing chart of `item` over `answer`'s ranges, titled `title`; with `days` off,
 *  its series read without its days (`chartSeries`). */
export function ciChartModel(
  item: EvalListItem,
  answer: EvalRanges,
  title: string,
  nowMs: number,
  days: boolean
): ChartModel | null {
  return dayChartModel(
    answer,
    item,
    { kind: "timing", name: item.definition.slug, title },
    ciSeries(title),
    nowMs,
    days
  );
}

/** What a box sizes a CI eval's timing chart by (`SizedChart`), read with no chart model. */
export function ciChartSizing(
  item: EvalLayoutItem,
  answer: EvalRanges,
  title: string
): SizedChart | null {
  return sizedDayChart(answer, item, { name: item.definition.slug, title }, ciSeries(title));
}

/** Whether a CI eval's `minutes` series has any input yet (a `data_since`): one with none draws
 *  "no data" with no figure, since the deploy source names no job of the eval's, or the job it
 *  names has not run (spec R18). */
export function ciChartBegun(item: NamedSeries): boolean {
  return (item.series ?? []).some(
    (series) => series.series === "minutes" && series.data_since !== null
  );
}

/** Each CI job list's heading. */
export const JOB_LIST_TITLES: Readonly<Record<JobListId, string>> = {
  "failing-jobs": "PR CI: jobs that failed in the last 24 hours",
  "slowest-jobs": "PR CI: slowest jobs",
};

/** The floor the slowest-jobs answer ranked by, as the list names it ("30 timed results"): the
 *  fewest timed results a job needs in the window to be ranked (`min_n`: pr-ci's job series'
 *  min_n, which a person may set); null before the answer lands, or where it names none. */
function slowestFloor(answer: EvalItemsResponse | undefined): string | null {
  const floor = answer?.min_n ?? null;
  if (floor === null) return null;
  return plural(floor, "timed result");
}

/** The words over CI job list `id`, read from its answer (`answer`): the slowest jobs' how it
 *  ranks and the floor its answer ranked by; the failed jobs' which day they failed by, the last
 *  of the CI view's window (`windowTo`). */
export function jobListNote(
  id: JobListId,
  answer: EvalItemsResponse | undefined,
  windowTo: string
): string {
  if (id === "failing-jobs")
    return `Every job that failed in the 24 hours before the window ends (${lastUtcDate(windowTo)}, UTC) but the roll-up job the settings name, most failures first; a failure is often the pull request's own change.`;
  const ranked = `The ${SLOWEST_JOBS} slowest by their median over the window`;
  const floor = slowestFloor(answer);
  return floor === null
    ? `${ranked}.`
    : `${ranked}; a job needs ${floor} in the window to be ranked.`;
}

/** What CI job list `id` says where its answer lists no job: for the slowest jobs, the floor no
 *  job reached. */
export function jobListEmpty(id: JobListId, answer: EvalItemsResponse): string {
  if (id === "failing-jobs") return "No job failed in the 24 hours.";
  const floor = slowestFloor(answer);
  return floor === null
    ? "No job is ranked in the window yet."
    : `No job has ${floor} in the window yet.`;
}

/** What CI job list `id` says where Dispatch refused its items view, beside its Retry. */
export function jobListRefused(id: JobListId): string {
  return `${JOB_LIST_TITLES[id]}: could not load.`;
}

/** What CI job list `id` says while its items view is out. */
export function jobListLoading(id: JobListId): string {
  return `${JOB_LIST_TITLES[id]}: loading\u2026`;
}

/** A CI job list table's box's border, its header row (a line of `text-xs` between its cell's
 *  padding, over its rule) and each of its rows (`h-7`), in CSS pixels, as `DataTable` lays a
 *  table of the Evals tab out (`EvalTable`). */
const JOB_TABLE_BORDER = 2;
const JOB_TABLE_HEADER = 33;
const JOB_TABLE_ROW = 28;

/** The height of a CI job list's table of `rows` rows, in CSS pixels: the height its box holds,
 *  drawn or not (`JobListContent`), so the CI section's box is the size its job lists' row counts
 *  say before the table's code has run. A row that wraps scrolls inside it. */
export function jobTableHeight(rows: number): number {
  return JOB_TABLE_BORDER + JOB_TABLE_HEADER + JOB_TABLE_ROW * rows;
}

// ---------------------------------------------------------------------------------------------
// Deploys and lead time

/** A lead time's `minutes`, a day at a time and over the window: its median, p90, longest and
 *  how many pull requests it times. */
const LEAD_TIME: SeriesSpec = {
  headline: ["median", "p90", "n"],
  label: "Minutes",
  noun: "PRs",
  statistics: [MEDIAN, P90, { id: "max", label: "Longest" }, { id: "n", label: "PRs" }],
};

/** One chart of the section: the eval it draws, its renderer, and the series it draws with what
 *  its table holds of it. */
export interface DeployChart {
  readonly slug: string;
  readonly title: string;
  readonly kind: string;
  readonly renderer: ChartRenderer;
  readonly series: string;
  readonly spec: SeriesSpec;
}

/** The ten delivery charts, in order (dispatch://INFRA-2918/artifact/plan-md, D7): the deploys,
 *  the four lead times, the rework share, and the three failure measures, each of which reads
 *  "no data" where its window figures are null, never 0. Each draws its eval's listed series as
 *  the delivery view answers it. */
export const DEPLOY_CHARTS: readonly DeployChart[] = [
  {
    kind: "bars",
    renderer: PerDayBars,
    series: "deploys",
    slug: "deploy-frequency",
    spec: {
      headline: ["per_day", "deploys", "with_prs"],
      label: "Deploys",
      statistics: [
        { id: "per_day", label: "Deploys a day" },
        { id: "deploys", label: "Deploys" },
        { id: "with_prs", label: "With PRs" },
        { id: "with_prs_per_day", label: "With PRs a day" },
      ],
    },
    title: "Deploy frequency",
  },
  {
    kind: "bars",
    renderer: PerDayBars,
    series: "runs",
    slug: "deploy-run-success",
    spec: {
      headline: ["rate", "reached_production", "concluded"],
      label: "Deploy runs",
      statistics: [
        { id: "rate", label: "Success" },
        { id: "reached_production", label: "Reached production" },
        { id: "concluded", label: "Concluded" },
        { id: "cancelled", label: "Cancelled" },
      ],
    },
    title: "Deploy runs reaching production",
  },
  {
    kind: "spread",
    renderer: PerDaySpread,
    series: "minutes",
    slug: "merge-to-production",
    spec: LEAD_TIME,
    title: "Merge \u2192 production",
  },
  {
    kind: "spread",
    renderer: PerDaySpread,
    series: "minutes",
    slug: "first-commit-to-production",
    spec: LEAD_TIME,
    title: "First commit \u2192 production",
  },
  {
    kind: "spread",
    renderer: PerDaySpread,
    series: "minutes",
    slug: "open-to-production",
    spec: LEAD_TIME,
    title: "PR open \u2192 production",
  },
  {
    kind: "spread",
    renderer: PerDaySpread,
    series: "minutes",
    slug: "pr-open-to-merge",
    spec: LEAD_TIME,
    title: "PR open \u2192 merge",
  },
  {
    kind: "bars",
    renderer: PerDayBars,
    series: "prs",
    slug: "rework-share",
    spec: { headline: ["rate"], label: "PRs", statistics: [{ id: "rate", label: "Rework share" }] },
    title: "Rework share",
  },
  {
    kind: "bars",
    renderer: PerDayBars,
    series: "per_deploy",
    slug: "change-fail-rate",
    spec: {
      headline: ["rate", "confirmed", "total"],
      label: "Per deploy",
      statistics: [
        { id: "rate", label: "Failure rate" },
        { id: "confirmed", label: "Confirmed" },
        { id: "pending", label: "Pending" },
        { id: "rejected", label: "Rejected" },
        { id: "total", label: "Deploys" },
      ],
    },
    title: "Change failure rate",
  },
  {
    kind: "bars",
    renderer: PerDayBars,
    series: "minutes",
    slug: "failed-deploy-recovery",
    spec: {
      headline: ["median", "not_restored"],
      label: "Minutes",
      statistics: [MEDIAN, { id: "not_restored", label: "Not restored" }],
    },
    title: "Failed deploy recovery",
  },
  {
    kind: "bars",
    renderer: PerDayBars,
    series: "deploys",
    slug: "deployment-rework-rate",
    spec: {
      headline: ["rate", "restoring", "total"],
      label: "Deploys",
      statistics: [
        { id: "rate", label: "Rework rate" },
        { id: "restoring", label: "Restoring deploys" },
        { id: "total", label: "Deploys" },
      ],
    },
    title: "Deployment rework rate",
  },
];

/** A delivery chart's model of `item` over `answer`'s ranges; with `days` off, its series read
 *  without its days (`chartSeries`). */
export function deployChartModel(
  chart: DeployChart,
  item: EvalListItem,
  answer: EvalRanges,
  nowMs: number,
  days: boolean
): ChartModel | null {
  return dayChartModel(
    answer,
    item,
    { kind: chart.kind, name: chart.slug, title: chart.title },
    [{ name: chart.series, spec: chart.spec }],
    nowMs,
    days
  );
}

/** What a box sizes a delivery chart of `item` by (`SizedChart`), read with no chart model. */
export function deployChartSizing(
  chart: DeployChart,
  item: EvalLayoutItem,
  answer: EvalRanges
): SizedChart | null {
  return sizedDayChart(answer, item, { name: chart.slug, title: chart.title }, [
    { name: chart.series, spec: chart.spec },
  ]);
}

/** What delivery chart `chart` of `item` says of the facets (`narrowingOf`), from the series the
 *  chart draws. */
export function deployNarrowing(
  facets: EvalsViewFacets | undefined,
  chart: DeployChart,
  item: {
    readonly series:
      | readonly { readonly series: string; readonly narrowed: string[] | null }[]
      | null;
  }
): Narrowing | null {
  return narrowingOf(
    facets,
    chart.slug,
    item.series?.find((series) => series.series === chart.series)
  );
}

// ---------------------------------------------------------------------------------------------
// Every other eval

/** The evals each kind's section draws by name: its own charts, and the target cards of its kind.
 *  No section draws an experiment by name; the Logged section draws every one. */
const NAMED: Readonly<Record<EvalKind, ReadonlySet<string>>> = {
  ci: new Set(CI_CHARTS.map((chart) => chart.slug)),
  delivery: new Set(
    [...TARGET_CARDS.filter((card) => card.kind === "delivery"), ...DEPLOY_CHARTS].map(
      (chart) => chart.slug
    )
  ),
  experiment: new Set(),
  legion: new Set(
    [...TARGET_CARDS.filter((card) => card.kind === "legion"), ...LEGION_CHARTS].map(
      (chart) => chart.slug
    )
  ),
};

/** One eval drawn in a box of its own, with the answer of the view that holds it: of the evals
 *  view, its list page, and of the layout a box is sized from, the ranges it answered. */
export interface HeldEval<Answer extends EvalRanges = EvalListResponse, Item = EvalListItem> {
  readonly answer: Answer;
  readonly item: Item;
}

/** What the evals a section draws are read from: a view's kind, its answer once it has one, and
 *  its evals. */
interface HeldView<Answer extends EvalRanges, Item> {
  readonly kind: EvalKind;
  readonly answer: Answer | undefined;
  readonly items: readonly Item[];
}

/** The computed evals of `kind`'s view no section draws by name, which that kind's section draws
 *  after its own charts (plan D7, spec R19); none before the view answers. */
export function unnamedEvals<
  Answer extends EvalRanges,
  Item extends { readonly definition: { readonly slug: string; readonly source: string } },
>(kind: EvalKind, views: readonly HeldView<Answer, Item>[]): HeldEval<Answer, Item>[] {
  const view = views.find((candidate) => candidate.kind === kind);
  const answer = view?.answer;
  if (view === undefined || answer === undefined) return [];
  return view.items.flatMap((item) =>
    isLogged(item) || NAMED[kind].has(item.definition.slug) ? [] : [{ answer, item }]
  );
}

/** Every eval the Logged section's views keep, of the views that have answered, in the order the
 *  list read answers a project's evals: by slug, byte by byte (collate "C"). */
export function loggedEvals<
  Answer extends EvalRanges,
  Item extends { readonly definition: { readonly slug: string } },
>(views: readonly HeldView<Answer, Item>[]): HeldEval<Answer, Item>[] {
  return views
    .flatMap(({ answer, items }) =>
      answer === undefined ? [] : items.map((item) => ({ answer, item }))
    )
    .sort((a, b) =>
      a.item.definition.slug < b.item.definition.slug
        ? -1
        : a.item.definition.slug > b.item.definition.slug
          ? 1
          : 0
    );
}

/** What an eval's box says of it under its chart: its unit, and its target or that it has none. */
export function evalFacts(item: {
  readonly definition: { readonly unit: string };
  readonly verdict: EvalListItem["verdict"];
}): string {
  const { unit } = item.definition;
  const target = targetOf(item.verdict);
  return `${unit === "" ? "" : `in ${unit} \u00b7 `}${target === null ? "no target" : `target ${targetLabel(target)}`}`;
}
