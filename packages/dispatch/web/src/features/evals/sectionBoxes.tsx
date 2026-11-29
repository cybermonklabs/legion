// The box each of the Evals tab's sections below the target cards shows before its own code has
// loaded (dispatch://INFRA-2918), and the parts of that box the section draws in the same
// place once it has: the tab's first chunk holds this module, and the tab loads the sections' code
// (`laterSections.tsx`) only after its first commit. INFRA-979's ruling (A) ends the tab's first
// paint once each section below the first screen shows its header and a box of the size it has
// when drawn (dispatch://INFRA-2918/comment/75af800e-9db9-47d9-9c4d-427b0cff36c0): each box is
// laid out from what the section's views answer, as the section draws it, through the same parts
// (`EvalChart`, its renderers' frames, and the parts below), with each chart's series read without
// their days (`chartSeries`'s `days`) and each CI job list's table a box of the height its row
// count gives (`jobTableHeight`), so the section draws into it at the same size. A box draws only
// what sets that size: each chart's frame and each job list's table box hold nothing (no mark, no
// legend swatch, no title of a mark, no table), and what a frame's or a line's size depends on (a
// title, a figure, a legend entry's words, a control) stands whole.
import { type UseQueryResult, useQuery } from "@tanstack/react-query";
import { memo, type ReactNode, useId, useMemo } from "react";

import { type EvalKind, itemsViewQuery } from "../../api/queries";
import type { EvalItemRow, EvalItemsResponse, EvalListItem } from "../../api/types";
import { DisclosureToggle } from "../../components/DisclosureToggle";
import { QueryError } from "../../components/QueryError";
import {
  textMutedOnCanvas,
  textMutedOnSurface,
  textPrimaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/classes";
import { fieldClass } from "../delivery/WindowControl";
import { evalName, everyEvalModel } from "./chart-model";
import { PerDayLine, Timing } from "./chart-renderers";
import { EvalChart, TILE } from "./EvalChart";
import { EvalTitle } from "./EvalPanel";
import { IssuesLink } from "./issue-links";
import { JOB_LISTS, type JobListId, jobListView } from "./jobLists";
import { NarrowedChart, narrowingOf } from "./narrowing";
import {
  CI_CHARTS,
  CUTS,
  type Cut,
  ciChartBegun,
  ciChartModel,
  type DayChart,
  DEPLOY_CHARTS,
  type DeployChart,
  deployChartModel,
  evalFacts,
  type HeldEval,
  heldCharts,
  JOB_LIST_TITLES,
  jobListEmpty,
  jobListNote,
  jobTableHeight,
  type LaterSectionId,
  LEGION_CHARTS,
  legionChartModel,
  legionHeadline,
  legionRenderer,
  loggedEvals,
  type RoleChart,
  unnamedEvals,
} from "./sectionCharts";
import { ChartsDrawn, useHoldBox } from "./sectionDraw";
import type { EvalsScope, EvalsViewFacets, EvalsViewState } from "./useEvalsViews";

// ---------------------------------------------------------------------------------------------
// The parts a section and its box both draw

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
  return <p className={`text-sm ${textMutedOnCanvas}`}>no data</p>;
}

/** What a chart's box draws where its eval holds none of the series the chart draws: its title,
 *  "no data", and what its series says of its input (`note`, marked `data-note` but in a box). */
export function NoData({
  box = false,
  note = null,
  title,
}: {
  box?: boolean;
  note?: string | null;
  title: ReactNode;
}): ReactNode {
  return (
    <>
      <span className={`text-xs ${textMutedOnSurface}`}>{title}</span>
      <p className={`text-sm ${textMutedOnSurface}`}>no data</p>
      {note === null ? null : (
        <span className={`text-xs ${textMutedOnSurface}`} data-note={box ? undefined : "data"}>
          {note}
        </span>
      )}
    </>
  );
}

/** The Legion measures' pick of the issues every number counts (`Cut`). */
export function CutPicker({
  cut,
  onChange,
}: {
  cut: Cut;
  onChange: (cut: Cut) => void;
}): ReactNode {
  const id = useId();
  return (
    <div className={`flex items-center gap-2 text-sm ${textMutedOnCanvas}`}>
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
 *  holds open); marked `data-method` with the eval's slug, but in a box. */
export function MethodToggle({
  children,
  expanded,
  onToggle,
  slug,
}: {
  children?: ReactNode;
  expanded: boolean;
  onToggle: () => void;
  slug?: string;
}): ReactNode {
  return (
    <div className="flex flex-col text-xs" data-method={slug}>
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
 *  what it holds open); marked `data-eval-rows` with the eval's slug, but in a box. */
export function RowsToggle({
  children,
  expanded,
  onToggle,
  slug,
}: {
  children?: ReactNode;
  expanded: boolean;
  onToggle: () => void;
  slug?: string;
}): ReactNode {
  return (
    <div className="flex min-w-0 flex-col gap-1" data-eval-rows={slug}>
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

/** An eval's unit and target under its chart (`evalFacts`), marked `data-eval-facts` but in a
 *  box. */
export function EvalFacts({ box = false, item }: { box?: boolean; item: EvalListItem }): ReactNode {
  return (
    <div className={`text-[11px] ${textMutedOnSurface}`} data-eval-facts={box ? undefined : true}>
      {evalFacts(item)}
    </div>
  );
}

/** What a CI job list draws of its items view: its heading and words, then its table, or what it
 *  says while the view is out, refused, or answers no job. Its table (`table`, drawn from the
 *  answer and its rows) stands in a box of the height its row count gives (`jobTableHeight`),
 *  drawn or not: a box draws none. The list as the section draws it is marked `data-job-list`
 *  with its id; a box's is not, since its table is not drawn. */
export function JobListContent({
  id,
  items,
  table,
  windowTo,
}: {
  id: JobListId;
  items: UseQueryResult<EvalItemsResponse>;
  table?: (answer: EvalItemsResponse, rows: EvalItemRow[]) => ReactNode;
  windowTo: string;
}): ReactNode {
  const title = JOB_LIST_TITLES[id];
  return (
    <section
      aria-label={title}
      className="flex flex-col gap-1"
      data-job-list={table === undefined ? undefined : id}
    >
      <h3 className={`text-sm font-semibold ${textPrimaryOnCanvas}`}>{title}</h3>
      <p className={`text-xs ${textMutedOnCanvas}`}>{jobListNote(id, items.data, windowTo)}</p>
      {jobListBody(id, title, items, table)}
    </section>
  );
}

/** A job list's body under its words: its refused read with a retry, the line while it reads, the
 *  line of a list that holds no job, or its table (`table`) in a box of the height its rows give,
 *  which holds nothing where no table is drawn (a section's box). */
function jobListBody(
  id: JobListId,
  title: string,
  items: UseQueryResult<EvalItemsResponse>,
  table: ((answer: EvalItemsResponse, rows: EvalItemRow[]) => ReactNode) | undefined
): ReactNode {
  if (items.isError) {
    return (
      <QueryError
        error={items.error}
        message={`${title}: could not load.`}
        onRetry={() => void items.refetch()}
      />
    );
  }
  if (items.data === undefined) {
    return (
      <p className={`text-xs ${textMutedOnCanvas}`} role="status">
        {title}: loading…
      </p>
    );
  }
  const rows = items.data.items ?? [];
  if (rows.length === 0) {
    return <p className={`text-xs ${textMutedOnCanvas}`}>{jobListEmpty(id, items.data)}</p>;
  }
  return (
    // The table's box fills the height, rather than its rows setting it.
    <div className="grid grid-rows-[minmax(0,1fr)]" style={{ height: jobTableHeight(rows.length) }}>
      {table?.(items.data, rows)}
    </div>
  );
}

// ---------------------------------------------------------------------------------------------
// The boxes

/** What no box's link reads: a box is inert, so its links open nothing. */
const readNothing = (): Promise<string[]> => Promise.resolve([]);

/** What no box's control does. */
const doNothing = (): void => {};

/** Whether two draws of one eval's box read the same: the same eval, and the same window and
 *  compare range of its view's answer, which stay the same objects across a delta that moves
 *  neither. */
function sameEval(before: HeldEval, after: HeldEval): boolean {
  return (
    before.item === after.item &&
    before.answer.window === after.answer.window &&
    before.answer.compare === after.answer.compare
  );
}

/** The box of one Legion chart (`LegionChart`), with every number's cut every issue. */
const LegionChartBox = memo(
  function LegionChartBox({
    answer,
    chart,
    item,
    project,
  }: HeldEval & { chart: DayChart | RoleChart; project: string }): ReactNode {
    const { compare, window } = answer;
    const model = useMemo(
      () => legionChartModel(chart, item, { compare, window }, "all", Date.now(), false),
      [chart, compare, item, window]
    );
    const headline = model === null ? null : legionHeadline(chart, model, "all");
    return (
      <article className={TILE} data-eval={chart.slug}>
        {model === null ? (
          <NoData box title={chart.title} />
        ) : (
          <EvalChart model={model} opensPanel={chart.slug} renderer={legionRenderer(chart)} />
        )}
        {headline === null ? null : (
          <div>
            <IssuesLink
              count={headline.count}
              label={chart.title}
              project={project}
              read={readNothing}
            />
          </div>
        )}
      </article>
    );
  },
  (before, after) =>
    sameEval(before, after) && before.chart === after.chart && before.project === after.project
);

/** The Legion measures' box (`LegionSection`). */
function LegionBox({
  project,
  views,
}: {
  project: string;
  views: readonly EvalsViewState[];
}): ReactNode {
  const view = views.find((candidate) => candidate.kind === "legion");
  const answer = view?.answer;
  if (view === undefined || answer === undefined) return null;
  const drawn = heldCharts(view, LEGION_CHARTS);
  return (
    <div className="flex flex-col gap-2">
      <CutPicker cut="all" onChange={doNothing} />
      {drawn.length === 0 ? (
        <SectionNoData />
      ) : (
        <TileGrid>
          {drawn.map(({ item, spec }) => (
            <LegionChartBox
              answer={answer}
              chart={spec}
              item={item}
              key={spec.slug}
              project={project}
            />
          ))}
        </TileGrid>
      )}
    </div>
  );
}

/** The box of one CI eval's timing chart (`CiChart`). */
const CiChartBox = memo(
  function CiChartBox({ answer, item, title }: HeldEval & { title: string }): ReactNode {
    const { compare, window } = answer;
    const model = useMemo(
      () => ciChartModel(item, { compare, window }, title, Date.now(), false),
      [compare, item, title, window]
    );
    return (
      <article className={TILE} data-eval={item.definition.slug}>
        {model === null || !ciChartBegun(item) ? (
          <NoData box note={model?.series[0]?.dataNote ?? null} title={title} />
        ) : (
          <EvalChart model={model} opensPanel={item.definition.slug} renderer={Timing} />
        )}
      </article>
    );
  },
  (before, after) => sameEval(before, after) && before.title === after.title
);

/** The box of one CI job list (`JobList`): it reads the list's items view, whose row count sets
 *  its size, and holds the section's box back until that view has answered. The route's hold of
 *  the view (`holdFirstPaint`) stays until the list the section draws takes it over. */
function JobListBox({
  id,
  scope,
  windowTo,
}: {
  id: JobListId;
  scope: EvalsScope;
  windowTo: string;
}): ReactNode {
  const items = useQuery(itemsViewQuery(jobListView(id, scope)));
  useHoldBox(items.data === undefined && !items.isError);
  return <JobListContent id={id} items={items} windowTo={windowTo} />;
}

/** CI health's box (`CiHealth`). */
function CiBox({
  scope,
  views,
}: {
  scope: EvalsScope;
  views: readonly EvalsViewState[];
}): ReactNode {
  const view = views.find((candidate) => candidate.kind === "ci");
  const answer = view?.answer;
  if (view === undefined || answer === undefined) return null;
  const drawn = heldCharts(view, CI_CHARTS);
  return (
    <div className="flex flex-col gap-3">
      {drawn.length === 0 ? (
        <SectionNoData />
      ) : (
        <TileGrid>
          {drawn.map(({ item, spec }) => (
            <CiChartBox answer={answer} item={item} key={item.id} title={spec.title} />
          ))}
        </TileGrid>
      )}
      {JOB_LISTS.map((id) => (
        <JobListBox id={id} key={id} scope={scope} windowTo={answer.window.to} />
      ))}
    </div>
  );
}

/** The box of one delivery chart (`DeployChartBox`), with what it says of the facets set. */
const DeployChartFrame = memo(
  function DeployChartFrame({
    answer,
    chart,
    facets,
    item,
  }: HeldEval & { chart: DeployChart; facets: EvalsViewFacets | undefined }): ReactNode {
    const { compare, window } = answer;
    const model = useMemo(
      () => deployChartModel(chart, item, { compare, window }, Date.now(), false),
      [chart, compare, item, window]
    );
    const narrowing = narrowingOf(
      facets,
      chart.slug,
      item.series?.find((series) => series.series === chart.series)
    );
    return (
      <article className={TILE} data-eval={chart.slug}>
        <NarrowedChart narrowing={narrowing}>
          {model === null ? (
            <NoData box title={chart.title} />
          ) : (
            <EvalChart model={model} opensPanel={chart.slug} renderer={chart.renderer} />
          )}
        </NarrowedChart>
        <MethodToggle expanded={false} onToggle={doNothing} />
      </article>
    );
  },
  (before, after) =>
    sameEval(before, after) &&
    before.chart === after.chart &&
    before.facets?.loading === after.facets?.loading &&
    before.facets?.set === after.facets?.set
);

/** Deploys and lead time's box (`DeploysSection`). */
function DeploysBox({ views }: { views: readonly EvalsViewState[] }): ReactNode {
  const view = views.find((candidate) => candidate.kind === "delivery");
  const answer = view?.answer;
  if (view === undefined || answer === undefined) return null;
  const drawn = heldCharts(view, DEPLOY_CHARTS);
  if (drawn.length === 0) return <SectionNoData />;
  return (
    <TileGrid>
      {drawn.map(({ item, spec }) => (
        <DeployChartFrame
          answer={answer}
          chart={spec}
          facets={view.facets}
          item={item}
          key={spec.slug}
        />
      ))}
    </TileGrid>
  );
}

/** The box of one eval no section draws by name (`EvalBox`): its per-day line, as an eval that
 *  declares charts draws until its section draws them, its facts and, where `rows`, its rows'
 *  toggle. */
const EvalFrame = memo(
  function EvalFrame({ answer, item, rows }: HeldEval & { rows: boolean }): ReactNode {
    const { compare, window } = answer;
    const model = useMemo(
      () => everyEvalModel({ compare, window }, item, Date.now(), false),
      [compare, item, window]
    );
    const slug = item.definition.slug;
    return (
      <article className={TILE} data-eval={slug}>
        {model === null ? (
          <NoData box title={<EvalTitle slug={slug} title={evalName(item)} />} />
        ) : (
          <EvalChart model={model} opensPanel={slug} renderer={PerDayLine} />
        )}
        <EvalFacts box item={item} />
        {rows ? <RowsToggle expanded={false} onToggle={doNothing} /> : null}
      </article>
    );
  },
  (before, after) => sameEval(before, after) && before.rows === after.rows
);

/** The boxes of `drawn`, each eval's (`EvalBoxes`). */
function EvalFrames({ drawn, rows }: { drawn: readonly HeldEval[]; rows: boolean }): ReactNode {
  return (
    <TileGrid>
      {drawn.map(({ answer, item }) => (
        <EvalFrame answer={answer} item={item} key={item.id} rows={rows} />
      ))}
    </TileGrid>
  );
}

/** The box of `kind`'s computed evals no section draws by name (`UnnamedEvals`). */
function UnnamedBox({
  kind,
  views,
}: {
  kind: EvalKind;
  views: readonly EvalsViewState[];
}): ReactNode {
  const drawn = unnamedEvals(kind, views);
  return drawn.length === 0 ? null : <EvalFrames drawn={drawn} rows={false} />;
}

/** The Logged section's box (`LoggedEvals`). */
function LoggedBox({ views }: { views: readonly EvalsViewState[] }): ReactNode {
  const drawn = loggedEvals(views);
  if (drawn.length > 0) return <EvalFrames drawn={drawn} rows />;
  return views.every((view) => view.status === "painted") ? <SectionNoData /> : null;
}

/**
 * The box of section `id` below the target cards, laid out from its views as its code
 * (`LaterSectionContent`) draws it, with no chart's marks: what the section shows from the tab's
 * first chunk while that code has not loaded, or the plan has not drawn its charts yet
 * (`LaterSection`, EvalsTab.tsx). It is inert and hidden from assistive technology, since it reads
 * nothing out and none of its controls work; the section's code draws them in its place, at the
 * same size.
 */
export const SectionBox = memo(function SectionBox({
  id,
  project,
  scope,
  views,
}: {
  id: LaterSectionId;
  project: string;
  scope: EvalsScope;
  views: readonly EvalsViewState[];
}): ReactNode {
  const box = (() => {
    switch (id) {
      case "legion":
        return (
          <>
            <LegionBox project={project} views={views} />
            <UnnamedBox kind="legion" views={views} />
          </>
        );
      case "ci":
        return (
          <>
            <CiBox scope={scope} views={views} />
            <UnnamedBox kind="ci" views={views} />
          </>
        );
      case "deploys":
        return (
          <>
            <DeploysBox views={views} />
            <UnnamedBox kind="delivery" views={views} />
          </>
        );
      case "logged":
        return <LoggedBox views={views} />;
    }
  })();
  // `contents`: the wrapper lays out no box of its own, so the box's parts lie in the section as
  // the section's own do.
  return (
    <ChartsDrawn.Provider value={false}>
      <div aria-hidden className="contents" inert>
        {box}
      </div>
    </ChartsDrawn.Provider>
  );
});
