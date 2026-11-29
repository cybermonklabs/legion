import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo, useState } from "react";

import { evalDetailQuery } from "../../api/queries";
import type { EvalListItem, EvalListResponse } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { textMutedOnSurface, textPrimaryOnSurface } from "../../theme/classes";
import { EvalChart } from "./EvalChart";
import { NarrowedChart, narrowingOf } from "./narrowing";
import { MethodToggle, NoData, SectionNoData, TILE, TileGrid } from "./sectionBoxes";
import { DEPLOY_CHARTS, type DeployChart, deployChartModel, heldCharts } from "./sectionCharts";
import type { EvalsViewFacets, EvalsViewState } from "./useEvalsViews";

/** The eval's method under its chart (plan D12): closed on the first paint, so the tab reads no
 *  detail then; opened, the eval's detail read at the version the view answers (`doc_text`, word
 *  for word), read again when a register write moves the version (D11a). */
function Method({ project, item }: { project: string; item: EvalListItem }): ReactNode {
  const [open, setOpen] = useState(false);
  const detail = useQuery({
    ...evalDetailQuery(project, item.definition.slug, item.definition.version),
    enabled: open,
  });
  return (
    <MethodToggle expanded={open} onToggle={() => setOpen(!open)} slug={item.definition.slug}>
      {!open ? null : detail.isError ? (
        <QueryError
          error={detail.error}
          message="Could not read the method."
          onRetry={() => void detail.refetch()}
        />
      ) : detail.data === undefined ? (
        <p className={textMutedOnSurface} role="status">
          Reading the method…
        </p>
      ) : detail.data.doc_text === null ? (
        <p className={textMutedOnSurface}>No method is written for this eval.</p>
      ) : (
        <p className={`whitespace-pre-wrap ${textPrimaryOnSurface}`} data-method-text>
          {detail.data.doc_text}
        </p>
      )}
    </MethodToggle>
  );
}

/** One delivery eval's chart, in a box naming the eval (`data-eval`), "no data" where the view
 *  holds no row of its series, what it says of the facets set (`narrowingOf`), and its method
 *  under it. */
function DeployChartBox({
  answer,
  chart,
  facets,
  item,
  project,
}: {
  answer: EvalListResponse;
  chart: DeployChart;
  facets: EvalsViewFacets | undefined;
  item: EvalListItem;
  project: string;
}): ReactNode {
  // The model reads only the answer's ranges, which a delta of another eval keeps.
  const { compare, window } = answer;
  const model = useMemo(
    () => deployChartModel(chart, item, { compare, window }, Date.now(), true),
    [chart, compare, item, window]
  );
  const narrowing = narrowingOf(
    facets,
    chart.slug,
    item.series?.find((series) => series.series === chart.series)
  );
  return (
    <article aria-label={chart.title} className={TILE} data-eval={chart.slug}>
      <NarrowedChart narrowing={narrowing}>
        {model === null ? (
          <NoData title={chart.title} />
        ) : (
          <EvalChart model={model} opensPanel={chart.slug} renderer={chart.renderer} />
        )}
      </NarrowedChart>
      <Method item={item} project={project} />
    </article>
  );
}

/**
 * Deploys and lead time (dispatch://INFRA-2918/artifact/plan-md, D7, D12; spec R15): the ten
 * delivery charts of the delivery view, the view the target cards read, in order, each an
 * `EvalChart` with the default-repository note beside a figure that counts such rows, and its
 * eval's method under it. An eval the view does not hold draws no chart. While a facet or the
 * search is set, the five pull-request charts draw the narrowed view's values and name the facets
 * applied, under a loading mark while the values are still the unnarrowed view's, and the deploy,
 * run and failure charts read "window and repository only" (plan D3).
 */
export function DeploysSection({
  project,
  views,
}: {
  project: string;
  views: readonly EvalsViewState[];
}): ReactNode {
  const view = views.find((candidate) => candidate.kind === "delivery");
  const answer = view?.answer;
  if (view === undefined || answer === undefined) return null;
  const drawn = heldCharts(view, DEPLOY_CHARTS);
  if (drawn.length === 0) return <SectionNoData />;
  return (
    <TileGrid>
      {drawn.map(({ item, spec }) => (
        <DeployChartBox
          answer={answer}
          chart={spec}
          facets={view.facets}
          item={item}
          key={spec.slug}
          project={project}
        />
      ))}
    </TileGrid>
  );
}
