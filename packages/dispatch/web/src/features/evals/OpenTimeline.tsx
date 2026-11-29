// The merge timeline once the reader opens it (`TimelineSection`, which loads this module only
// then, so the Evals route's first paint loads none of its chart, facets, list or drill-down:
// dispatch://INFRA-2918).
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type {
  ColumnDef,
  ColumnFiltersState,
  OnChangeFn,
  SortingState,
} from "@tanstack/react-table";
import {
  type ReactNode,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import {
  growProjectTimelineView,
  PROJECT_TIMELINE_PAGE,
  type ProjectTimelineViewParams,
  projectTimelineViewQuery,
} from "../../api/queries";
import type {
  DeliverySessionGroup,
  ProjectTimelineMergeRow,
  ProjectTimelineResponse,
  ProjectTimelineRow,
  ProjectTimelineRunRow,
} from "../../api/types";
import { MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import { textParam, useAddressParams, useAddressUpdate } from "../../lib/page-address";
import {
  borderStrong,
  linkText,
  surfaceBg,
  surfaceMutedBg,
  switchOffBg,
  switchOnBg,
  switchThumbBg,
  textMutedOnCanvas,
  textMutedOnSurface,
  textPrimaryOnCanvas,
  textPrimaryOnSurface,
} from "../../theme/classes";
import { DeliveryControls } from "../delivery/DeliveryControls";
import { DrillDown } from "../delivery/DrillDown";
import { rowTime } from "../delivery/lib/applyDelta";
import { buildColorScale, COLOR_COUNT_KEYS, COLOR_FACET_OPTIONS } from "../delivery/lib/colorScale";
import {
  DEPLOYED_LABELS,
  type Filters,
  NO_ISSUE,
  ownEntry,
  PLACEHOLDER_LABELS,
  prCount,
  shortRepoLabel,
} from "../delivery/lib/facets";
import { parentAgentLabel } from "../delivery/lib/parentAgent";
import { COLUMN_FACETS, PRList, SORTABLE_COLUMNS, TimeCell } from "../delivery/PRList";
import { Timeline, type TimelineSelection } from "../delivery/Timeline";
import { type ChartMode, ChartModeToggle, SegmentedToggle } from "./EvalChart";
import { EvalTable } from "./EvalTable";
import type { BrushWindow } from "./evals-url";
import {
  type TimelineView,
  timelineQuery,
  useSettledSearch,
  useTimelineUrlState,
} from "./timeline-url";
import { isUnservedView, UnservedViews } from "./unserved";
import type { EvalsScope } from "./useEvalsViews";

/** No Parent agent value chosen: one array, so a render that chooses none hands the colour scale
 *  the same dependency. */
const NO_AGENTS: readonly string[] = [];
/** Every colour-by facet, in the order the Color merges by list offers them. */
const COLOR_FACETS = COLOR_FACET_OPTIONS.map((option) => option.value);
/** The list's sort in the address, `?sort=`, as the shared grammar spells one: the sorted columns
 *  in order, `-` for descending (`lib/page-address.ts`'s `tableAddressGrammar`), as the Delivery
 *  page wrote it beside its facet parameters. */
const SORT_PARAM = textParam();
/** The order the list opens in, newest merge first, which is left out of the address: `?sort=`
 *  is absent until the reader presses a header, and goes again when they come back to this. */
const DEFAULT_SORT: SortingState = [{ id: "merged", desc: true }];
const NO_ROWS: ProjectTimelineRow[] = [];
// An answer that holds none of these hands the parts that draw it the same empty one each render.
const NO_COMPONENTS: NonNullable<ProjectTimelineResponse["components"]> = {};
const NO_COUNTS: Readonly<Record<string, number>> = {};
const NO_GROUPS: readonly DeliverySessionGroup[] = [];
const NO_TITLES: NonNullable<ProjectTimelineResponse["session_titles"]> = {};
const NO_FACET_COUNTS: NonNullable<ProjectTimelineResponse["facet_counts"]> = {};

/** Where the open section stands: subscribed until its first snapshot, painted, growing while a
 *  growth's rows are out, or failed while its view is refused. */
export type TimelineState = "subscribed" | "painted" | "growing" | "failed";

const KIND_LABELS: Readonly<Record<ProjectTimelineRow["kind"], string>> = {
  merge: "Merge",
  deploy: "Deploy",
  failed_run: "Failed run",
};

function isMerge(row: ProjectTimelineRow): row is ProjectTimelineMergeRow {
  return row.kind === "merge";
}

function isRun(row: ProjectTimelineRow): row is ProjectTimelineRunRow {
  return row.kind !== "merge";
}

/** The drill-down a row opens: its pull request's, its deploy's, or its failed run's. */
function selectionOf(row: ProjectTimelineRow): TimelineSelection {
  if (isMerge(row)) return { kind: "pr", id: row.id };
  return { kind: row.kind === "deploy" ? "deploy" : "failure", id: row.id };
}

/** `?sort=`'s text as the sorted columns it names, leaving out every id that is no sortable
 *  column of the list (`SORTABLE_COLUMNS`), which the table could not draw a sort on; the list's
 *  opening order while it names none of them. Takes the text rather than the parameters so a
 *  caller can memoize on it: the object the router hands out is new on every write of the
 *  address, the text only on a new sort. */
function readSorting(sorted: string): SortingState {
  const columns = sorted
    .split(",")
    .map((part) => ({ id: part.replace(/^-/, ""), desc: part.startsWith("-") }))
    .filter(({ id }) => SORTABLE_COLUMNS.includes(id));
  return columns.length === 0 ? DEFAULT_SORT : columns;
}

function sortingText(sorting: SortingState): string {
  return sorting.map(({ id, desc }) => `${desc ? "-" : ""}${id}`).join(",");
}

/** The table mode's columns: one row per merge, deploy or failed run, each its time, kind, name
 *  (the pull request, or the run) linking to it, what it is, its repository, a merge's author and
 *  issue, and where it stands. */
function timelineColumns(allRepos: readonly string[]): ColumnDef<ProjectTimelineRow>[] {
  return [
    {
      accessorFn: (row) => {
        const at = rowTime(row);
        return at === null ? undefined : Date.parse(at);
      },
      cell: ({ getValue }) => {
        const at = getValue<number | undefined>();
        return at === undefined ? null : <TimeCell ms={at} />;
      },
      enableColumnFilter: false,
      header: "Time",
      id: "at",
      size: 128,
      sortUndefined: "last",
    },
    {
      accessorFn: (row) => KIND_LABELS[row.kind],
      enableColumnFilter: false,
      header: "Kind",
      id: "kind",
      size: 96,
    },
    {
      accessorFn: (row) =>
        isMerge(row) ? `${shortRepoLabel(allRepos, row.repo)}#${row.number}` : `Run #${row.id}`,
      cell: ({ getValue, row }) => (
        <a
          className={`hover:underline ${linkText}`}
          href={row.original.url}
          onClick={(event) => event.stopPropagation()}
          rel="noreferrer"
          target="_blank"
        >
          {getValue<string>()}
        </a>
      ),
      enableColumnFilter: false,
      header: "Name",
      id: "name",
      size: 120,
    },
    {
      accessorFn: (row) => {
        if (isMerge(row)) return row.title;
        if (row.kind === "deploy") return `Shipped ${(row.prs ?? []).length} PR(s)`;
        return `Failed: ${row.root_failing_job?.name ?? row.production?.conclusion ?? "failure"}`;
      },
      cell: ({ getValue }) => <span title={getValue<string>()}>{getValue<string>()}</span>,
      enableColumnFilter: false,
      header: "Title",
      id: "title",
      size: 320,
    },
    {
      accessorFn: (row) => row.repo,
      enableColumnFilter: false,
      header: "Repository",
      id: "repo",
      size: 160,
    },
    {
      accessorFn: (row) => (isMerge(row) ? row.author : undefined),
      enableColumnFilter: false,
      header: "Author",
      id: "author",
      size: 120,
      sortUndefined: "last",
    },
    {
      accessorFn: (row) => (isMerge(row) ? (row.issue ?? undefined) : undefined),
      cell: ({ row }) =>
        isMerge(row.original) ? (
          <span className={row.original.issue === null ? textMutedOnSurface : ""}>
            {row.original.issue ?? PLACEHOLDER_LABELS[NO_ISSUE]}
          </span>
        ) : null,
      enableColumnFilter: false,
      header: "Issue",
      id: "issue",
      size: 112,
      sortUndefined: "last",
    },
    {
      accessorFn: (row) => {
        if (isMerge(row)) return DEPLOYED_LABELS[row.deployed_status] ?? row.deployed_status;
        if (row.kind === "failed_run") return "failed";
        return row.production?.conclusion === "success"
          ? "deployed"
          : (row.conclusion ?? "running");
      },
      enableColumnFilter: false,
      header: "Status",
      id: "status",
      size: 104,
    },
  ];
}

/** The Swimlanes switch. */
function LanesSwitch({
  checked,
  onChange,
}: {
  checked: boolean;
  onChange: (checked: boolean) => void;
}): ReactNode {
  return (
    <label className="ml-4 flex cursor-pointer items-center gap-2">
      <button
        aria-checked={checked}
        className={`inline-flex h-5 w-9 shrink-0 items-center rounded-full transition-colors ${checked ? switchOnBg : switchOffBg}`}
        onClick={() => onChange(!checked)}
        role="switch"
        type="button"
      >
        <span
          className={`block h-4 w-4 rounded-full shadow-lg transition-transform ${switchThumbBg} ${checked ? "translate-x-4.5" : "translate-x-0.5"}`}
        />
      </button>
      <span className={textPrimaryOnCanvas}>Swimlanes</span>
    </label>
  );
}

/** Coloured by Parent agent: which values get their own colour and lane, busiest first. The rest
 *  share one Other colour and lane; with none chosen, the colours and lanes are the facet's usual.
 *  A value's count is of every pull request of the window, with no facet or search applied
 *  (`deliveryColorCounts` in Dispatch's `api/delivery.go`), so a facet or a search changes none.
 *  It is drawn only while `counted` holds, the timeline's word that the answer on screen is the
 *  one for the window the address names: while a new window's read is out the previous window's
 *  answer stays on screen, and its counts are that window's. A new facet's or search's read in
 *  the same window leaves them drawn, since its answer counts them the same. */
function OwnColourPicker({
  counted,
  counts,
  groups,
  selected,
  onChange,
}: {
  counted: boolean;
  counts: Readonly<Record<string, number>>;
  groups: readonly DeliverySessionGroup[];
  selected: readonly string[];
  onChange: (next: string[]) => void;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const options = Object.keys(counts)
    .filter((value) => !Object.hasOwn(PLACEHOLDER_LABELS, value))
    .sort((a, b) => (counts[b] ?? 0) - (counts[a] ?? 0));
  const state = selected.length === 0 ? "every value" : `${selected.length} chosen`;
  // A chosen agent comes from the address, so the counts are read by their own keys alone.
  const countOf = (value: string) => ownEntry(counts, value) ?? 0;
  return (
    <MultiSelect
      emptyMessage="No matches."
      label="Own colour and lane"
      onChange={onChange}
      onOpenChange={setOpen}
      open={open}
      optionDetail={counted ? (value) => String(countOf(value)) : undefined}
      optionDetailLabel={counted ? (value) => prCount(countOf(value)) : undefined}
      optionLabel={(value) => parentAgentLabel(value, groups)}
      options={[...new Set([...selected, ...options])]}
      searchLabel="Search parent agents…"
      selected={selected}
      size="compact"
      triggerAriaLabel={`Own colour and lane: ${state}`}
      triggerClassName={`flex items-center rounded border text-sm ${borderStrong} ${surfaceBg} ${textPrimaryOnSurface}`}
    >
      <span className="truncate">Own colour: {state}</span>
    </MultiSelect>
  );
}

/**
 * The open merge timeline (plan D8): the project-timeline view of the header's window, its facets
 * and its search, holding the PROJECT_TIMELINE_PAGE newest rows when it opens. Once the reader
 * reaches the end of the rows it holds, the one view grows by PROJECT_TIMELINE_PAGE rows, up to
 * the window's total, and Dispatch sends only the rows it lacked, so the rows on screen stay. The
 * facets in the shared controls (`DeliveryControls` and the list's header filters, decision 2),
 * colour-by, the lanes, the brush and the drill-down work on the rows it holds; the chart's table
 * mode holds one row per merge, deploy or failed run, and the list the merged pull requests. The
 * timeline takes no compare range (spec R7). While the server does not serve its view, or the
 * tab's (`unserved`), and it holds no row, it says so (`UnservedViews`).
 */
export function OpenTimeline({
  brush,
  onBrush,
  onState,
  project,
  scope,
  unserved,
}: {
  brush: BrushWindow | null;
  onBrush: (brush: BrushWindow | null) => void;
  onState: (state: TimelineState) => void;
  project: string;
  scope: EvalsScope;
  unserved: boolean;
}): ReactNode {
  const queryClient = useQueryClient();
  const titleId = useId();
  const [url, setUrl] = useTimelineUrlState();
  const [selection, setSelection] = useState<TimelineSelection | null>(null);
  const [chartMode, setChartMode] = useState<ChartMode>("graph");
  const search = useSettledSearch(url.filters);
  const filterQuery = timelineQuery(url.filters, search);
  const params = useMemo(
    (): ProjectTimelineViewParams => ({ project, query: filterQuery, window: scope.window }),
    [project, filterQuery, scope.window]
  );
  const query = useQuery(projectTimelineViewQuery(params));
  const data = query.data;
  // The view of `params` as Dispatch last answered it; a previous view's rows, kept on screen
  // while its snapshot is out, are not it.
  const answered = query.isPlaceholderData ? undefined : data;

  // The limit last asked of the view of `params` (`viewKey`): the view is growing while Dispatch
  // has not yet answered it.
  const viewKey = JSON.stringify(params);
  const [asked, setAsked] = useState<{ readonly key: string; readonly limit: number } | null>(null);
  const growing =
    answered !== undefined &&
    asked !== null &&
    asked.key === viewKey &&
    asked.limit > answered.limit;
  // Whether the end of the rows held is on screen.
  const [end, setEnd] = useState<HTMLElement | null>(null);
  const [atEnd, setAtEnd] = useState(false);
  useEffect(() => {
    // happy-dom has no IntersectionObserver; a test that scrolls installs one.
    if (end === null || typeof IntersectionObserver === "undefined") return;
    const observer = new IntersectionObserver((entries) => {
      for (const entry of entries) setAtEnd(entry.isIntersecting);
    });
    observer.observe(end);
    return () => observer.disconnect();
  }, [end]);
  useEffect(() => {
    if (!atEnd || answered === undefined || growing || answered.limit >= answered.total) return;
    const limit = Math.min(answered.limit + PROJECT_TIMELINE_PAGE, answered.total);
    if (growProjectTimelineView(queryClient, params, limit)) setAsked({ key: viewKey, limit });
  }, [atEnd, answered, growing, params, queryClient, viewKey]);

  const state = timelineState(query.isError, answered !== undefined, growing);
  useLayoutEffect(() => onState(state), [onState, state]);

  const items = data?.items ?? NO_ROWS;
  // The rows the brush spans, every row the view holds without one.
  const shown = useMemo(() => {
    if (brush === null) return items;
    const startMs = Date.parse(brush.start);
    const endMs = Date.parse(brush.end);
    return items.filter((row) => {
      const at = rowTime(row);
      if (at === null) return false;
      const ms = Date.parse(at);
      return ms >= startMs && ms <= endMs;
    });
  }, [items, brush]);
  const prs = useMemo(() => items.filter(isMerge), [items]);
  const runs = useMemo(() => items.filter(isRun), [items]);
  const shownPRs = useMemo(() => shown.filter(isMerge), [shown]);
  // The waiting line's population, whatever the brush: the pull requests still waiting at the
  // window's start, which Dispatch sends once the view reaches it, and every tracked merge held.
  const waitingMerges = useMemo(
    () => [...(data?.waiting ?? []), ...prs.filter((pr) => pr.deployed_status !== "not_tracked")],
    [data, prs]
  );
  const chosenAgents = url.view.colorBy === "parentAgent" ? url.view.agents : NO_AGENTS;
  const colorScale = useMemo(
    () =>
      buildColorScale(data?.color_counts?.[COLOR_COUNT_KEYS[url.view.colorBy]] ?? {}, chosenAgents),
    [data, url.view.colorBy, chosenAgents]
  );
  const allRepos = useMemo(() => Object.keys(data?.color_counts?.repo ?? {}), [data]);
  const columns = useMemo(() => timelineColumns(allRepos), [allRepos]);
  const drillDownSelection = useMemo((): TimelineSelection | null => {
    if (selection === null || selection.kind !== "pr") return selection;
    return prs.some((pr) => pr.id === selection.id) ? selection : null;
  }, [selection, prs]);
  const setView = (view: TimelineView) => setUrl({ ...url, view });
  const setFilters = (filters: Filters) => setUrl({ ...url, filters });

  // The five facets that are columns, as TanStack holds a column's filter, and back again: the
  // adapter is the timeline's, so the header's filter writes the timeline's own parameter
  // (`parentAgent` keeps its camelCase spelling, whatever the server's is) and the shared control
  // reads no query of its own. On what the five facets hold, written out as the address writes
  // them, rather than on `url.filters`: TanStack compares its filtered row model's dependencies by
  // reference and would re-filter the whole window for a write that left them as they were.
  const columnFilterKey = COLUMN_FACETS.map((key) => `${key}=${url.filters[key].join(",")}`).join(
    "&"
  );
  // biome-ignore lint/correctness/useExhaustiveDependencies: `columnFilterKey` stands in for `url.filters`, which is a new object on every write of the search
  const columnFilters = useMemo<ColumnFiltersState>(
    () =>
      COLUMN_FACETS.flatMap((key) =>
        url.filters[key].length === 0 ? [] : [{ id: key, value: [...url.filters[key]] }]
      ),
    [columnFilterKey]
  );
  const setColumnFilters: OnChangeFn<ColumnFiltersState> = (change) => {
    const next = typeof change === "function" ? change(columnFilters) : change;
    const picked = new Map(next.map((filter) => [filter.id, filter.value as string[]]));
    setFilters({
      ...url.filters,
      author: picked.get("author") ?? [],
      deployed: (picked.get("deployed") ?? []) as Filters["deployed"],
      issue: picked.get("issue") ?? [],
      parentAgent: picked.get("parentAgent") ?? [],
      rework: (picked.get("rework") ?? []) as Filters["rework"],
    });
  };
  // The list's sort, read from and written to the address (`?sort=`) as the Delivery page kept
  // it, on the parameter's text so a write of any other parameter keeps the same sort.
  const address = useAddressParams();
  const update = useAddressUpdate();
  const sortText = SORT_PARAM.read(address, "sort");
  const sorting = useMemo(() => readSorting(sortText), [sortText]);
  const setSorting: OnChangeFn<SortingState> = (change) => {
    const next = typeof change === "function" ? change(sorting) : change;
    // A third press on a header takes TanStack's sort off the column; this list has always
    // cycled between the two directions instead, so a sort it removed goes back to the
    // ascending one the column offers first.
    const kept = next.length > 0 ? next : sorting.map(({ id }) => ({ id, desc: false }));
    const text = sortingText(kept);
    update((query) => {
      SORT_PARAM.write(query, "sort", text === sortingText(DEFAULT_SORT) ? "" : text);
      return query;
    });
  };
  // The count is the answer's for the filter and the window the address names, so it is drawn
  // only while the answer on screen is that one (`counted`): not while a new filter's or a new
  // window's read is out and the previous answer stays on screen (`isPlaceholderData`), nor while
  // a search the reader is typing waits out its debounce before it is asked for. A value's count
  // in the Filter panel and in a List column's header filter is drawn under the same gate. A count
  // in the Own colour list and in the session-groups editor is of every pull request of the window,
  // with no facet or search applied (`deliveryColorCounts` and `sessionPRCounts` in Dispatch's
  // `api/delivery.go`), so it is drawn while the answer on screen is the one for the window the
  // address names (`windowCounted`): not while a new window's read is out, and on through a new
  // facet's or search's read, which answers it unchanged.
  const counted = answered !== undefined && search === url.filters.search.trim();
  const viewWindow = JSON.stringify(scope.window);
  const answeredWindow = useRef<string | null>(null);
  if (answered !== undefined) answeredWindow.current = viewWindow;
  const windowCounted = answeredWindow.current === viewWindow;
  const [colorListOpen, setColorListOpen] = useState(false);
  // A refused view is subscribed again from its newest rows, so no growth is left waiting.
  const retry = () => {
    setAsked(null);
    void query.refetch();
  };
  // The span the chart draws: the brush's, else the window's, the same object while neither moves,
  // so the chart sets its option again only when it does.
  const windowFrom = data?.window.from ?? "";
  const windowTo = data?.window.to ?? "";
  const span = useMemo(
    () => brush ?? { start: windowFrom, end: windowTo },
    [brush, windowFrom, windowTo]
  );
  const refused = (
    <QueryError error={query.error} message="Merge timeline: could not load." onRetry={retry} />
  );
  if (data === undefined && (unserved || isUnservedView(query.error))) {
    return <UnservedViews what="Merge timeline" />;
  }
  return (
    <div className="flex flex-col gap-3">
      {query.isError ? refused : null}
      {data === undefined && !query.isError ? (
        <p className={`text-sm ${textMutedOnCanvas}`} role="status">
          Merge timeline: loading…
        </p>
      ) : null}
      {data === undefined ? null : (
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <SegmentedToggle
            className="mr-4 "
            label="View"
            onChange={(mode) => setView({ ...url.view, mode })}
            options={[
              ["timeline", "Timeline"],
              ["list", "List"],
            ]}
            size="h-8 px-3 text-sm"
            value={url.view.mode}
          />
          <div className={`flex items-center gap-2 ${textMutedOnCanvas}`}>
            {/* The list is named for the field itself, so its words here are for the eye alone. A
              pick of the choice it shows writes nothing, as a select set to the value it holds
              fires nothing. */}
            <span aria-hidden="true">Color merges by</span>
            <MultiSelect
              emptyMessage="No choice matches that."
              label="Color merges by"
              mode="single"
              onOpenChange={setColorListOpen}
              onPick={(picked) => {
                const colorBy = COLOR_FACETS.find((facet) => facet === picked);
                if (colorBy !== undefined && colorBy !== url.view.colorBy) {
                  setView({ ...url.view, colorBy });
                }
              }}
              open={colorListOpen}
              optionLabel={(facet) =>
                COLOR_FACET_OPTIONS.find((option) => option.value === facet)?.label
              }
              options={COLOR_FACETS}
              searchLabel="Search color choices"
              size="compact"
              triggerClassName={`rounded border text-left ${surfaceMutedBg} ${borderStrong} ${textPrimaryOnCanvas}`}
              value={url.view.colorBy}
            />
          </div>
          {url.view.colorBy === "parentAgent" ? (
            <OwnColourPicker
              counted={windowCounted}
              counts={data.color_counts?.parent_agent ?? NO_COUNTS}
              groups={data.session_groups ?? NO_GROUPS}
              onChange={(agents) => setView({ ...url.view, agents })}
              selected={url.view.agents}
            />
          ) : null}
          {url.view.mode === "timeline" ? (
            <LanesSwitch
              checked={url.view.lanes}
              onChange={(lanes) => setView({ ...url.view, lanes })}
            />
          ) : null}
          <span className={`ml-4 ${textMutedOnCanvas}`}>
            {counted
              ? `${prCount(shownPRs.length)} in current filter/window`
              : "Counting PRs in current filter/window…"}
          </span>
        </div>
      )}
      <DeliveryControls
        columnsDrawn={url.view.mode === "list"}
        counted={counted}
        data={data}
        filters={url.filters}
        onFilters={setFilters}
        project={project}
        windowCounted={windowCounted}
      />
      {data === undefined ? null : (
        <div className="flex min-w-0 flex-col gap-4 xl:flex-row">
          <div className="flex min-w-0 flex-1 flex-col gap-2">
            {url.view.mode === "timeline" ? (
              <figure
                aria-labelledby={titleId}
                className="m-0 flex min-w-0 flex-col gap-1"
                data-chart="timeline"
                data-chart-kind="timeline"
              >
                <div className="flex flex-wrap items-center gap-2">
                  <figcaption className={`mr-auto text-xs ${textMutedOnSurface}`} id={titleId}>
                    Merges, deploys and failed runs
                  </figcaption>
                  <ChartModeToggle mode={chartMode} onChange={setChartMode} />
                </div>
                {chartMode === "graph" ? (
                  <div className="flex h-[75dvh] min-h-[28rem] min-w-0 flex-col">
                    <Timeline
                      chosen={chosenAgents}
                      colorBy={url.view.colorBy}
                      colorScale={colorScale}
                      components={data.components ?? NO_COMPONENTS}
                      filters={url.filters}
                      lanes={url.view.lanes}
                      onBrush={onBrush}
                      onSelect={setSelection}
                      prs={shownPRs}
                      runs={runs}
                      sessionGroups={data.session_groups ?? NO_GROUPS}
                      waiting={waitingMerges}
                      window={span}
                    />
                  </div>
                ) : (
                  <EvalTable
                    cells="text"
                    columns={columns}
                    empty="No rows in the current filter/window."
                    getRowId={(row) => String(row.id)}
                    label="Merge timeline rows"
                    layoutKey="evals-timeline"
                    noun={{ many: "rows", one: "row" }}
                    rows={shown}
                    scrollTestId="timeline-table-scroll"
                    select={{
                      onSelect: (row) => setSelection(selectionOf(row)),
                      selectedId: selection === null ? undefined : String(selection.id),
                    }}
                  />
                )}
              </figure>
            ) : (
              <PRList
                allRepos={allRepos}
                colorBy={url.view.colorBy}
                colorScale={colorScale}
                columnFilters={columnFilters}
                counted={counted}
                facetCounts={data.facet_counts ?? NO_FACET_COUNTS}
                issueTitles={data.issue_titles ?? NO_TITLES}
                onColumnFiltersChange={setColumnFilters}
                onSelect={(id) => setSelection({ kind: "pr", id })}
                onSelectRun={(id) => setSelection({ kind: "deploy", id })}
                onSortingChange={setSorting}
                prs={shownPRs}
                selectedId={selection?.kind === "pr" ? selection.id : undefined}
                sessionGroups={data.session_groups ?? NO_GROUPS}
                sorting={sorting}
              />
            )}
            <p
              className={`text-xs ${textMutedOnCanvas}`}
              data-timeline-end
              ref={setEnd}
              role="status"
            >
              {endLine(data.total, items.length, growing)}
            </p>
          </div>
          <DrillDown
            components={data.components ?? NO_COMPONENTS}
            onClose={() => setSelection(null)}
            project={project}
            prs={prs}
            runs={runs}
            selection={drillDownSelection}
            sessionGroups={data.session_groups ?? NO_GROUPS}
            sessionTitles={data.session_titles ?? NO_TITLES}
          />
        </div>
      )}
    </div>
  );
}

/** Where the open section stands: failed while its view is refused, subscribed until its first
 *  snapshot has `answered`, growing while a growth's rows are out, else painted. */
function timelineState(failed: boolean, answered: boolean, growing: boolean): TimelineState {
  if (failed) return "failed";
  if (!answered) return "subscribed";
  return growing ? "growing" : "painted";
}

/** The line under the rows: that the window holds none, that every row of its `total` is held,
 *  or how many of the newest are, and how the older ones come. */
function endLine(total: number, held: number, growing: boolean): string {
  if (total === 0) return "No merge, deploy or failed run in the window.";
  if (held >= total) return `All ${total} rows of the window loaded.`;
  return `The newest ${held} of ${total} rows loaded${growing ? "; loading older rows…" : "; older rows load as you scroll."}`;
}
