import { createContext, type ReactNode, useContext, useEffect, useId } from "react";

import {
  badgeMed,
  diffAddedText,
  diffRemovedText,
  selectedCardBorder,
} from "../../../theme/classes";
import { textMutedOnSurface, textMutedOnSurfaceMuted } from "../../../theme/shell-classes";
import { ChangeLine, Chip, Parts, Spinner } from "../plan-card/plan-parts";
import { type DiffLine, type RowView, rowView } from "../plan-card/plan-rows";
import type { ChangePlan, PlanRow } from "../plan-card/run-api";
import { drewRows, type PagePlan, usePagePlan } from "./page-plan";
import { drawnRows, rowPlace } from "./plan-places";

const NO_EDITS = {};

const NO_ROWS: readonly PlanRow[] = [];

const Drawing = createContext(false);

export function PlanDrawingPage({ children }: { readonly children: ReactNode }): ReactNode {
  return <Drawing.Provider value={true}>{children}</Drawing.Provider>;
}

const BADGE = `inline-flex h-4 min-w-4 shrink-0 items-center justify-center rounded-full px-1 text-[0.625rem] font-semibold ${badgeMed.bg} ${badgeMed.text}`;

function PlanNumber({ row }: { readonly row: PlanRow }): ReactNode {
  if (row.state === "approved") {
    return (
      <span className={BADGE} data-testid="going-planned-making" title="Making this change">
        <Spinner />
      </span>
    );
  }
  return (
    <span className={BADGE} title={`Change ${row.row + 1} of the plan`}>
      {row.row + 1}
    </span>
  );
}

function useDrawn(rows: readonly PlanRow[]): void {
  const id = useId();
  const numbers = rows.map((row) => row.row);
  const named = numbers.join(",");
  useEffect(() => {
    drewRows(id, named === "" ? [] : named.split(",").map(Number));
  }, [id, named]);
  useEffect(() => () => drewRows(id, []), [id]);
}

function rowsHere(
  page: PagePlan | undefined,
  takes: (row: PlanRow) => boolean
): { readonly plan: ChangePlan | undefined; readonly rows: readonly PlanRow[] } {
  if (page === undefined) return { plan: undefined, rows: NO_ROWS };
  return { plan: page.plan, rows: drawnRows(page.plan, page.ticks).filter(takes) };
}

function ChangesOf({ plan, row }: { readonly plan: ChangePlan; readonly row: PlanRow }): ReactNode {
  const view = rowView(row, plan, NO_EDITS);
  const lines = view.changes.length === 0 ? [undefined] : view.changes;
  return (
    <span
      className={`inline-flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1 rounded-md border border-dashed px-2 py-0.5 ${selectedCardBorder}`}
      data-planned-row={row.row}
    >
      <span className="shrink-0 text-xs font-semibold">Planned</span>
      {lines.map((change, at) => (
        // biome-ignore lint/suspicious/noArrayIndexKey: a row's change lines are drawn once from the plan and never reorder
        <span className="inline-flex min-w-0 flex-wrap items-baseline gap-x-1" key={at}>
          {change === undefined ? <Parts parts={view.sentence} /> : <ChangeLine change={change} />}
        </span>
      ))}
      <PlanNumber row={row} />
    </span>
  );
}

function NewIssueOf({
  plan,
  row,
}: {
  readonly plan: ChangePlan;
  readonly row: PlanRow;
}): ReactNode {
  const view: RowView = rowView(row, plan, NO_EDITS);
  const title = view.newIssue?.title;
  return (
    <span
      className={`inline-flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1 rounded-md border border-dashed px-2 py-0.5 ${selectedCardBorder}`}
      data-plan-row={row.row}
      data-testid="going-planned-new"
    >
      <span className={`shrink-0 text-xs font-semibold ${diffAddedText}`}>new</span>
      {title === undefined ? (
        <Parts parts={view.sentence} />
      ) : (
        <span className="min-w-0 truncate">{title}</span>
      )}
      {view.chips.map((chip) => (
        <Chip change={chip} key={chip.field} />
      ))}
      <PlanNumber row={row} />
    </span>
  );
}

function Drawn({
  children,
  testId,
}: {
  readonly children: ReactNode;
  readonly testId: string;
}): ReactNode {
  return (
    <span
      className={`mt-0.5 flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-1 text-xs ${textMutedOnSurface}`}
      data-testid={testId}
    >
      {children}
    </span>
  );
}

export function PlannedChanges({
  item,
  newIssues = true,
}: {
  readonly item: string;
  readonly newIssues?: boolean;
}): ReactNode {
  const page = usePagePlan();
  const drawing = useContext(Drawing);
  const { plan, rows } = rowsHere(drawing ? page : undefined, (row) => {
    const place = rowPlace(row);
    if (place === undefined) return false;
    if (place.kind === "item") return place.item === item;
    return newIssues && place.kind === "new" && place.under === item;
  });
  useDrawn(rows);
  if (plan === undefined || rows.length === 0) return null;
  return (
    <Drawn testId="going-planned">
      {rows.map((row) =>
        row.class === "create_plain" ? (
          <NewIssueOf key={row.row} plan={plan} row={row} />
        ) : (
          <ChangesOf key={row.row} plan={plan} row={row} />
        )
      )}
    </Drawn>
  );
}

export function PlannedNewIssues({
  parent,
  project,
}: {
  readonly parent?: string;
  readonly project?: string;
}): ReactNode {
  const page = usePagePlan();
  const drawing = useContext(Drawing);
  const { plan, rows } = rowsHere(drawing ? page : undefined, (row) => {
    const place = rowPlace(row);
    if (place === undefined) return false;
    if (place.kind === "project") return project !== undefined && place.project === project;
    return place.kind === "new" && parent !== undefined && place.under === parent;
  });
  useDrawn(rows);
  if (plan === undefined || rows.length === 0) return null;
  return (
    <Drawn testId="going-planned-project">
      {rows.map((row) => (
        <NewIssueOf key={row.row} plan={plan} row={row} />
      ))}
    </Drawn>
  );
}

function DiffRows({ lines }: { readonly lines: readonly DiffLine[] }): ReactNode {
  return lines.map((line, at) => (
    <span
      className={`block font-mono ${line.kind === "added" ? diffAddedText : line.kind === "removed" ? diffRemovedText : textMutedOnSurfaceMuted}`}
      // biome-ignore lint/suspicious/noArrayIndexKey: diff lines are drawn once from the edit and never reorder
      key={at}
    >
      {line.text}
    </span>
  ));
}

export function PlannedDocument({ artifact }: { readonly artifact: string }): ReactNode {
  const page = usePagePlan();
  const drawing = useContext(Drawing);
  const { plan, rows } = rowsHere(drawing ? page : undefined, (row) => {
    const place = rowPlace(row);
    return place !== undefined && place.kind === "document" && place.artifact === artifact;
  });
  useDrawn(rows);
  if (plan === undefined || rows.length === 0) return null;
  return (
    <div
      className={`flex flex-col gap-2 rounded-lg border border-dashed p-3 text-sm ${selectedCardBorder}`}
      data-testid="going-planned-document"
    >
      <span className="text-xs font-semibold">Planned</span>
      {rows.map((row) => {
        const view = rowView(row, plan, NO_EDITS);
        return (
          <div className="flex min-w-0 flex-col gap-1" data-plan-row={row.row} key={row.row}>
            <span className="flex flex-wrap items-baseline gap-2">
              <Parts parts={view.sentence} />
              <PlanNumber row={row} />
            </span>
            {view.summary === undefined ? null : <p className="min-w-0">{view.summary}</p>}
            {view.diff.length === 0 ? null : (
              <details className="text-xs">
                <summary className={textMutedOnSurface}>The full change</summary>
                <DiffRows lines={view.diff} />
              </details>
            )}
          </div>
        );
      })}
    </div>
  );
}
