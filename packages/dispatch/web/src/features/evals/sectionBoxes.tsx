// The box each of the Evals tab's sections below the target cards shows before its own code has
// loaded (dispatch://INFRA-2918), and the parts the section draws once it has: the tab's first
// chunk holds this module, and the tab loads the sections' code (`laterSections.tsx`) only after
// its first commit. INFRA-979's ruling (A) ends the tab's first paint once each section below the
// first screen shows its header and a box of the size it has when drawn
// (dispatch://INFRA-2918/comment/75af800e-9db9-47d9-9c4d-427b0cff36c0). The box is one element
// with no part in it (dispatch://INFRA-2918/comment/d51cf341-db7f-4034-a87c-a870771801f3), of the
// height the section's parts take at the tab's width (`sectionSizes.ts`), read from what the
// section's views answer, each chart sized from its eval's series alone with no chart model (the
// `*Sizing` functions: `sizedDayChart`, `sizedCategoryChart`), its words' lines counted as the
// section wraps them
// (dispatch://INFRA-2918/comment/507a422f-1677-45c9-aa32-4be4ed45b6d1). So the section draws in
// its box's place at the box's height.
import { type UseQueryResult, useQueries } from "@tanstack/react-query";
import { memo, type ReactNode, useId, useMemo } from "react";

import { type EvalKind, itemsViewQuery } from "../../api/queries";
import type { EvalItemRow, EvalItemsResponse, EvalLayoutItem, EvalListItem } from "../../api/types";
import { DisclosureToggle } from "../../components/DisclosureToggle";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  textMutedOnSurface,
  textPrimaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { fieldClass } from "../delivery/WindowControl";
import type { BoxView } from "./boxViews";
import { type EvalRanges, everyEvalSizing, NO_DATA } from "./chart-model";
import { JOB_LISTS, type JobListId, jobListView } from "./jobLists";
import {
  CI_CHARTS,
  CUTS,
  type Cut,
  ciChartSizing,
  DEPLOY_CHARTS,
  deployChartSizing,
  deployNarrowing,
  evalFacts,
  type HeldEval,
  heldCharts,
  JOB_LIST_TITLES,
  jobListEmpty,
  jobListLoading,
  jobListNote,
  jobListRefused,
  jobTableHeight,
  type LaterSectionId,
  LEGION_CHARTS,
  legionChartSizing,
  legionHeadlineCount,
  loggedEvals,
  unnamedEvals,
} from "./sectionCharts";
import { useHoldBox } from "./sectionDraw";
import { useSectionLayout } from "./sectionLayout";
import {
  type BoxLayout,
  type BoxSource,
  CUT_PICKER_REM,
  ciGap,
  ciTileHeight,
  deployTileHeight,
  evalTileHeight,
  gridHeight,
  jobListHeight,
  legionTileHeight,
  sectionGap,
  sectionNoDataHeight,
  TOGGLE_REM,
  tileOnce,
  traceSection,
} from "./sectionSizes";
import { stackHeight } from "./textLayout";
import type { EvalsScope } from "./useEvalsViews";

// ---------------------------------------------------------------------------------------------
// The parts a section draws

/** A section's charts, each in its box (`TILE`), side by side where the section is wide enough. */
export function TileGrid({ children }: { children: ReactNode }): ReactNode {
  return (
    <div className="@container">
      <div className="grid grid-cols-1 gap-2 @min-[42rem]:grid-cols-2">{children}</div>
    </div>
  );
}

/** What a section with no chart to draw says. */
export function SectionNoData(): ReactNode {
  return <p className={`text-sm ${textMutedOnCanvas}`}>{NO_DATA}</p>;
}

/** What a chart's box draws where its eval holds none of the series the chart draws: its title,
 *  "no data", and what its series says of its input (`note`, marked `data-note`). */
export function NoData({
  note = null,
  title,
}: {
  note?: string | null;
  title: ReactNode;
}): ReactNode {
  return (
    <>
      <span className={`text-xs ${textMutedOnSurface}`}>{title}</span>
      <p className={`text-sm ${textMutedOnSurface}`}>{NO_DATA}</p>
      {note === null ? null : (
        <span className={`text-xs ${textMutedOnSurface}`} data-note="data">
          {note}
        </span>
      )}
    </>
  );
}

/** The Legion measures' pick of the issues every number counts (`Cut`), as tall as its box says
 *  (`CUT_PICKER_REM`) whatever its field's height. */
export function CutPicker({
  cut,
  onChange,
}: {
  cut: Cut;
  onChange: (cut: Cut) => void;
}): ReactNode {
  const id = useId();
  return (
    <div
      className={`flex items-center gap-2 text-sm ${textMutedOnCanvas}`}
      style={{ height: `${CUT_PICKER_REM}rem` }}
    >
      <label htmlFor={id}>Legion issues</label>
      <select
        className={fieldClass}
        id={id}
        onChange={(event) => onChange(event.target.value as Cut)}
        value={cut}
      >
        {CUTS.map(({ label, value }) => (
          <option key={value} value={value}>
            {label}
          </option>
        ))}
      </select>
    </div>
  );
}

/** A delivery chart's method under it, closed until the reader opens it (`children`, what it
 *  holds open), its button's height while closed (`TOGGLE_REM`); marked `data-method` with the
 *  eval's slug. */
export function MethodToggle({
  children,
  expanded,
  onToggle,
  slug,
}: {
  children?: ReactNode;
  expanded: boolean;
  onToggle: () => void;
  slug: string;
}): ReactNode {
  return (
    <div
      className="flex flex-col text-xs"
      data-method={slug}
      style={expanded ? undefined : { height: `${TOGGLE_REM}rem` }}
    >
      <DisclosureToggle
        expanded={expanded}
        label="Method"
        onToggle={onToggle}
        textClassName={textSecondaryOnSurface}
      />
      {children}
    </div>
  );
}

/** A logged eval's rows under its box's facts, closed until the reader opens them (`children`,
 *  what it holds open), its button's height while closed (`TOGGLE_REM`); marked
 *  `data-eval-rows` with the eval's slug. */
export function RowsToggle({
  children,
  expanded,
  onToggle,
  slug,
}: {
  children?: ReactNode;
  expanded: boolean;
  onToggle: () => void;
  slug: string;
}): ReactNode {
  return (
    <div
      className="flex min-w-0 flex-col gap-1"
      data-eval-rows={slug}
      style={expanded ? undefined : { height: `${TOGGLE_REM}rem` }}
    >
      <DisclosureToggle
        expanded={expanded}
        label="Rows"
        onToggle={onToggle}
        textClassName={textMutedOnSurface}
      />
      {children}
    </div>
  );
}

/** An eval's unit and target under its chart (`evalFacts`), marked `data-eval-facts`. */
export function EvalFacts({ item }: { item: EvalListItem }): ReactNode {
  return (
    <div className={`text-[11px] ${textMutedOnSurface}`} data-eval-facts>
      {evalFacts(item)}
    </div>
  );
}

/** What a CI job list draws of its items view: its heading and words, then its table, or what it
 *  says while the view is out, refused, or answers no job. Marked `data-job-list` with its id. */
export function JobListContent({
  id,
  items,
  table,
  windowTo,
}: {
  id: JobListId;
  items: UseQueryResult<EvalItemsResponse>;
  table: (answer: EvalItemsResponse, rows: EvalItemRow[]) => ReactNode;
  windowTo: string;
}): ReactNode {
  const title = JOB_LIST_TITLES[id];
  return (
    <section aria-label={title} className="flex flex-col gap-1" data-job-list={id}>
      <h3 className={`text-sm font-semibold ${textPrimaryOnCanvas}`}>{title}</h3>
      <p className={`text-xs ${textMutedOnCanvas}`}>{jobListNote(id, items.data, windowTo)}</p>
      {jobListBody(id, items, table)}
    </section>
  );
}

/** A job list's body under its words: its refused read with a retry, the line while it reads, the
 *  line of a list that holds no job, or its table (`table`) in a box of the height its rows give
 *  (`jobTableHeight`), which the table fills rather than its rows setting it. */
function jobListBody(
  id: JobListId,
  items: UseQueryResult<EvalItemsResponse>,
  table: (answer: EvalItemsResponse, rows: EvalItemRow[]) => ReactNode
): ReactNode {
  if (items.isError) {
    return (
      <QueryError
        error={items.error}
        message={jobListRefused(id)}
        onRetry={() => void items.refetch()}
      />
    );
  }
  if (items.data === undefined) {
    return (
      <p className={`text-xs ${textMutedOnCanvas}`} role="status">
        {jobListLoading(id)}
      </p>
    );
  }
  const rows = items.data.items ?? [];
  if (rows.length === 0) {
    return <p className={`text-xs ${textMutedOnCanvas}`}>{jobListEmpty(id, items.data)}</p>;
  }
  return (
    <div className="grid grid-rows-[minmax(0,1fr)]" style={{ height: jobTableHeight(rows.length) }}>
      {table(items.data, rows)}
    </div>
  );
}

// ---------------------------------------------------------------------------------------------
// Each section's parts, each the height it draws at, each chart sized from its eval's series
// alone (`SizedChart`, no chart model) and each tile once for the same inputs (`tileOnce`)

/** The grid of the evals `drawn` (`EvalBoxes`), `rows` where each has its rows' button. */
function evalGrid(
  layout: BoxLayout,
  drawn: readonly HeldEval<EvalRanges, EvalLayoutItem>[],
  rows: boolean
): number {
  return gridHeight(
    layout,
    layout.width,
    drawn.map(
      ({ answer, item }) =>
        (inner: number) =>
          tileOnce(item, ["eval", rows, answer.window, answer.compare, layout, inner], () =>
            evalTileHeight(layout, item, everyEvalSizing(answer, item), rows, inner)
          )
    )
  );
}

/** A section's grid of charts (`TileGrid`), each box's height that of `tiles` at the width its
 *  parts get, or what the section says where it has no chart to draw (`SectionNoData`). */
function chartGrid(layout: BoxLayout, tiles: readonly ((inner: number) => number)[]): number {
  return tiles.length === 0 ? sectionNoDataHeight(layout) : gridHeight(layout, layout.width, tiles);
}

/** The grid of `kind`'s computed evals no section draws by name (`UnnamedEvals`), none where it
 *  holds none. */
function unnamedPart(layout: BoxLayout, kind: EvalKind, views: readonly BoxView[]): number[] {
  const drawn = unnamedEvals(kind, views);
  return drawn.length === 0 ? [] : [evalGrid(layout, drawn, false)];
}

/** The Legion measures' parts (`LegionSection`): its pick of the issues, every issue at first,
 *  over its charts, then its computed evals no chart names. */
function legionParts(layout: BoxLayout, views: readonly BoxView[]): number[] {
  const view = views.find((candidate) => candidate.kind === "legion");
  const answer = view?.answer;
  const own: number[] = [];
  if (view !== undefined && answer !== undefined) {
    const drawn = heldCharts(view, LEGION_CHARTS);
    own.push(
      stackHeight(
        [
          CUT_PICKER_REM * layout.rem,
          chartGrid(
            layout,
            drawn.map(
              ({ item, spec }) =>
                (inner: number) =>
                  tileOnce(
                    item,
                    ["legion", spec, answer.window, answer.compare, layout, inner],
                    () =>
                      legionTileHeight(
                        layout,
                        spec,
                        legionChartSizing(spec, item, answer, "all"),
                        legionHeadlineCount(spec, item, "all"),
                        inner
                      )
                  )
            )
          ),
        ],
        sectionGap(layout)
      )
    );
  }
  return [...own, ...unnamedPart(layout, "legion", views)];
}

/** CI health's parts (`CiHealth`): its timing charts over its job lists, `lists` the job lists'
 *  items views, then its computed evals no chart names. */
function ciParts(
  layout: BoxLayout,
  views: readonly BoxView[],
  lists: readonly UseQueryResult<EvalItemsResponse>[]
): number[] {
  const view = views.find((candidate) => candidate.kind === "ci");
  const answer = view?.answer;
  const own: number[] = [];
  if (view !== undefined && answer !== undefined) {
    const drawn = heldCharts(view, CI_CHARTS);
    own.push(
      stackHeight(
        [
          chartGrid(
            layout,
            drawn.map(
              ({ item, spec }) =>
                (inner: number) =>
                  tileOnce(
                    item,
                    ["ci", spec.title, answer.window, answer.compare, layout, inner],
                    () =>
                      ciTileHeight(
                        layout,
                        item,
                        ciChartSizing(item, answer, spec.title),
                        spec.title,
                        inner
                      )
                  )
            )
          ),
          ...JOB_LISTS.flatMap((id, index) => {
            const items = lists[index];
            return items === undefined
              ? []
              : [jobListHeight(layout, id, items, answer.window.to, layout.width)];
          }),
        ],
        ciGap(layout)
      )
    );
  }
  return [...own, ...unnamedPart(layout, "ci", views)];
}

/** Deploys and lead time's parts (`DeploysSection`): its charts, then its computed evals no chart
 *  names. */
function deploysParts(layout: BoxLayout, views: readonly BoxView[]): number[] {
  const view = views.find((candidate) => candidate.kind === "delivery");
  const answer = view?.answer;
  const own: number[] = [];
  if (view !== undefined && answer !== undefined) {
    const drawn = heldCharts(view, DEPLOY_CHARTS);
    own.push(
      chartGrid(
        layout,
        drawn.map(({ item, spec }) => {
          const narrowing = deployNarrowing(view.facets, spec, item);
          // What it says of the facets is its own object at each draw: its words key it.
          const facets = narrowing === null ? null : JSON.stringify(narrowing);
          return (inner: number) =>
            tileOnce(
              item,
              ["deploy", spec, answer.window, answer.compare, layout, inner, facets],
              () =>
                deployTileHeight(
                  layout,
                  spec,
                  deployChartSizing(spec, item, answer),
                  narrowing,
                  inner
                )
            );
        })
      )
    );
  }
  return [...own, ...unnamedPart(layout, "delivery", views)];
}

/** The Logged section's parts (`LoggedEvals`): its evals with their rows' buttons, or "no data"
 *  once every view has answered none. */
function loggedParts(layout: BoxLayout, views: readonly BoxView[]): number[] {
  const drawn = loggedEvals(views);
  if (drawn.length > 0) return [evalGrid(layout, drawn, true)];
  return views.every((view) => view.status === "painted") ? [sectionNoDataHeight(layout)] : [];
}

/** The kind of eval each section but Logged reads: its box's view (`legionParts`, `ciParts`,
 *  `deploysParts`). */
const READS = { ci: "ci", deploys: "delivery", legion: "legion" } as const satisfies Record<
  Exclude<LaterSectionId, "logged">,
  EvalKind
>;

/** The views section `id`'s box reads. A section but Logged reads the view of its own kind. The
 *  Logged section reads the evals of every view that holds one (`loggedEvals`); where none does it
 *  reads every view's state, to say "no data" (`loggedParts`). */
function viewsReadBy(id: LaterSectionId, views: readonly BoxView[]): readonly BoxView[] {
  if (id !== "logged") return views.filter((view) => view.kind === READS[id]);
  const held = views.filter((view) => view.items.length > 0);
  return held.length > 0 ? held : views;
}

/** Where the box of section `id` was sized from, for `traceSection`: `layout` when every view it
 *  reads came from the layout view, `evals` when every one came from the evals view (or it reads
 *  none), `mixed` otherwise. */
function sourceOf(id: LaterSectionId, views: readonly BoxView[]): BoxSource {
  const read = viewsReadBy(id, views);
  const [first] = read;
  if (first === undefined) return "evals";
  return read.every((view) => view.source === first.source) ? first.source : "mixed";
}

/** The box itself: one element as tall as `parts` one under another `gap-2` apart, as a section
 *  lays them out; nothing where the section draws nothing. */
function BoxOf({
  id,
  layout,
  parts,
}: {
  id: LaterSectionId;
  layout: BoxLayout;
  parts: readonly number[];
}): ReactNode {
  if (parts.length === 0) return null;
  return (
    <div
      aria-hidden
      data-section-box={id}
      inert
      style={{ height: stackHeight(parts, sectionGap(layout)) }}
    />
  );
}

/** CI health's box, which reads its job lists' items views, whose answers set its height, and
 *  holds the section's box back until each has answered. The route's hold of the views
 *  (`holdFirstPaint`) stays until the lists the section draws take them over. */
function CiBox({
  layout,
  scope,
  views,
}: {
  layout: BoxLayout | null;
  scope: EvalsScope;
  views: readonly BoxView[];
}): ReactNode {
  const answered = views.some((view) => view.kind === "ci" && view.answer !== undefined);
  // The same queries while the views' answer and the scope stand, as each section's
  // (`useEvalsViews`): no observer is told its options anew at a render of the tab.
  const queries = useMemo(
    () => (answered ? JOB_LISTS.map((id) => itemsViewQuery(jobListView(id, scope))) : []),
    [answered, scope]
  );
  const lists = useQueries({ queries });
  useHoldBox(lists.some((items) => items.data === undefined && !items.isError));
  if (layout === null) return null;
  traceSection("ci", () => sourceOf("ci", views));
  return <BoxOf id="ci" layout={layout} parts={ciParts(layout, views, lists)} />;
}

/**
 * The box of section `id` below the target cards: what the section shows from the tab's first
 * chunk while its code has not loaded, or the plan has not drawn its charts yet (`LaterSection`,
 * EvalsTab.tsx). One element of the height the section's parts take for its views at the tab's
 * width (`BoxOf`), inert and hidden from assistive technology, since it reads nothing out; the
 * section's code draws its parts in its place, at the same height. It holds the section's box back
 * until the tab's column has been read (`useSectionLayout`), which it is before the first paint.
 */
export const SectionBox = memo(function SectionBox({
  id,
  scope,
  views,
}: {
  id: LaterSectionId;
  scope: EvalsScope;
  views: readonly BoxView[];
}): ReactNode {
  const layout = useSectionLayout();
  useHoldBox(layout === null);
  if (id === "ci") return <CiBox layout={layout} scope={scope} views={views} />;
  if (layout === null) return null;
  traceSection(id, () => sourceOf(id, views));
  const parts =
    id === "legion"
      ? legionParts(layout, views)
      : id === "deploys"
        ? deploysParts(layout, views)
        : loggedParts(layout, views);
  return <BoxOf id={id} layout={layout} parts={parts} />;
});
