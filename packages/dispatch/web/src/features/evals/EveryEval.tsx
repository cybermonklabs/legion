import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { lazy, memo, type ReactNode, Suspense, useMemo, useState } from "react";

import { type EvalKind, evalDetailQuery } from "../../api/queries";
import type { EvalListItem, EvalListResponse } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { evalName, everyEvalModel } from "./chart-model";
import { PerDayLine } from "./chart-renderers";
import { declaredCharts } from "./charts/kind";
import { EvalChart } from "./EvalChart";
import { EvalTitle } from "./EvalPanel";
import { isLogged } from "./logged";
import { EvalFacts, NoData, RowsToggle, SectionNoData, TILE, TileGrid } from "./sectionBoxes";
import { type HeldEval, loggedEvals, unnamedEvals } from "./sectionCharts";
import { useChartsDrawn } from "./sectionDraw";
import type { EvalsScope, EvalsViewState } from "./useEvalsViews";

// What a box draws only once its eval declares charts and its section draws them, or once the
// reader opens its rows, each loaded then, so the Evals route's first paint loads neither: the
// declared charts' kinds and the rows (dispatch://INFRA-2918, T33).
const DeclaredEval = lazy(() =>
  import("./DeclaredEval").then((module) => ({ default: module.DeclaredEval }))
);
const EvalRows = lazy(() => import("./EvalRows").then((module) => ({ default: module.EvalRows })));

/** How many of a logged eval's rows its box lists a page. */
const LOGGED_ROWS = 10;

/** What draws one eval's box. */
interface EvalBoxProps {
  answer: EvalListResponse;
  item: EvalListItem;
  landed: boolean;
  rows: boolean;
  scope: EvalsScope;
}

/**
 * One eval no section draws by name, in a box naming it (`data-eval`): its per-day line, each
 * listed series a line of its leading statistic, under EvalChart's Graph | Table and Compare; its
 * unit and its target; and, where `rows`, the rows behind it (the items view) under a toggle,
 * closed until the reader opens them, as a computed eval's rows open in its panel, so the first
 * paint opens no items view (plan D25 step 4). An eval whose list item counts declared charts
 * (`declared_charts`) reads its detail, which holds them, once the views it is drawn from have
 * landed (`landed`) and its section draws its charts (`useChartsDrawn`), and draws them in place
 * of the line (`DeclaredEval`, plan D10, D25 step 3); one that declares none reads no detail. The
 * detail is read at the version the evals view answers, so a register write that declares charts
 * reads it again (D11a), the box drawing what the version before declared until the new detail
 * lands. Of its view's answer it reads the window and the compare range alone (`EvalBox`).
 */
function EvalBoxOf({ answer, item, landed, rows, scope }: EvalBoxProps): ReactNode {
  const { slug, version } = item.definition;
  const declares = item.declared_charts > 0;
  const drawn = useChartsDrawn();
  const detail = useQuery({
    ...evalDetailQuery(scope.project, slug, version),
    enabled: declares && landed && drawn,
    placeholderData: keepPreviousData,
    // A version's charts never change (a write of them writes a new version), as `DeclaredEval`,
    // which reads the same detail, holds too.
    staleTime: Number.POSITIVE_INFINITY,
  });
  const [rowsOpen, setRowsOpen] = useState(false);
  const { compare, window } = answer;
  const model = useMemo(
    () => everyEvalModel({ compare, window }, item, Date.now()),
    [compare, item, window]
  );
  const name = evalName(item);
  // The eval's per-day line, or "no data" where it lists no series.
  const line =
    model === null ? (
      <NoData title={<EvalTitle slug={slug} title={name} />} />
    ) : (
      <EvalChart model={model} opensPanel={slug} renderer={PerDayLine} />
    );
  return (
    <article aria-label={name} className={TILE} data-eval={slug}>
      {declares && declaredCharts(detail.data).length > 0 ? (
        // The line stands while the declared charts' code loads.
        <Suspense fallback={line}>
          <DeclaredEval answer={answer} item={item} scope={scope} />
        </Suspense>
      ) : (
        line
      )}
      {detail.isError ? (
        <QueryError
          error={detail.error}
          message="Could not read whether this eval declares its own charts."
          onRetry={() => void detail.refetch()}
        />
      ) : null}
      <EvalFacts item={item} />
      {rows ? (
        <RowsToggle expanded={rowsOpen} onToggle={() => setRowsOpen(!rowsOpen)} slug={slug}>
          {rowsOpen ? (
            <Suspense fallback={null}>
              <EvalRows
                label={`Rows of ${name}`}
                limit={LOGGED_ROWS}
                logged={isLogged(item)}
                scope={scope}
                slug={slug}
              />
            </Suspense>
          ) : null}
        </RowsToggle>
      ) : null}
    </article>
  );
}

/** An eval's box, drawn again only when its eval, its view's window or compare range, whether its
 *  views have landed, whether it lists rows or the scope moved: a frame of another of the Logged
 *  section's views, or a delta of another eval of its own, draws it not at all. Its view's answer
 *  is otherwise not compared: the box reads its window and compare range alone. */
const EvalBox = memo(
  EvalBoxOf,
  (before: EvalBoxProps, after: EvalBoxProps) =>
    before.item === after.item &&
    before.answer.window === after.answer.window &&
    before.answer.compare === after.answer.compare &&
    before.landed === after.landed &&
    before.rows === after.rows &&
    before.scope === after.scope
);

/** Evals each drawn in a box of its own, side by side where the section is wide enough, each
 *  reading its declared charts once the views they are drawn from have landed (`landed`), which
 *  only a box of an eval that declares charts is told. */
function EvalBoxes({
  drawn,
  landed,
  rows,
  scope,
}: {
  drawn: readonly HeldEval[];
  landed: boolean;
  rows: boolean;
  scope: EvalsScope;
}): ReactNode {
  return (
    <TileGrid>
      {drawn.map(({ answer, item }) => (
        <EvalBox
          answer={answer}
          item={item}
          key={item.id}
          landed={landed && item.declared_charts > 0}
          rows={rows}
          scope={scope}
        />
      ))}
    </TileGrid>
  );
}

/**
 * The computed evals of `kind`'s view that no section draws by name, such as one a later
 * catalogue adds (plan D7, spec R19), drawn at the end of that kind's section (`unnamedEvals`),
 * each as the Logged section draws an eval but for its rows, which its panel holds.
 */
export function UnnamedEvals({
  kind,
  scope,
  views,
}: {
  kind: EvalKind;
  scope: EvalsScope;
  views: readonly EvalsViewState[];
}): ReactNode {
  const drawn = unnamedEvals(kind, views);
  // The kind's view has landed its first page, so its boxes read their declared charts now.
  return drawn.length === 0 ? null : <EvalBoxes drawn={drawn} landed rows={false} scope={scope} />;
}

/**
 * The Logged section, last on the tab, after the merge timeline (plan D7; spec R2, R19): every
 * eval its views keep (`keepLogged`), whatever its kind, in the order the list read answers them,
 * by slug (`loggedEvals`), each with its per-day line, its table and its rows, the rows closed
 * until the reader opens them, so an eval an agent or a job logs shows with no code of its own.
 * Each view's evals draw as that view lands, and an eval that declares charts reads them once
 * every view has landed or been refused: the first paint reads no eval's detail. "no data" once
 * every view has answered and none holds such an eval.
 */
export function LoggedEvals({
  scope,
  views,
}: {
  scope: EvalsScope;
  views: readonly EvalsViewState[];
}): ReactNode {
  const drawn = loggedEvals(views);
  const landed = views.every((view) => view.status !== "subscribed");
  if (drawn.length > 0) return <EvalBoxes drawn={drawn} landed={landed} rows scope={scope} />;
  return views.every((view) => view.status === "painted") ? <SectionNoData /> : null;
}
