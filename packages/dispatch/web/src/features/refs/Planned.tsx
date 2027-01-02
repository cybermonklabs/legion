import { createContext, type ReactNode, useContext, useEffect, useId } from "react";

import { occurrenceKeys } from "../../lib/occurrence-keys";
import { badgeMed, diffAddedText, selectedCardBorder } from "../../theme/classes";
import { textMutedOnSurface } from "../../theme/shell-classes";
import { drewRows, type PagePlan, usePagePlan } from "../search/page/page-plan";
import { drawnRows, rowPlace } from "../search/page/plan-places";
import { ChangeLine, Chip, DocumentChange, Parts, Spinner } from "../search/plan-card/plan-parts";
import { type RowView, rowView } from "../search/plan-card/plan-rows";
import type { PlanRow } from "../search/plan-card/run-api";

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
): readonly PlanRow[] {
  return page === undefined ? NO_ROWS : drawnRows(page.plan, page.ticks).filter(takes);
}

function viewOf(row: PlanRow, page: PagePlan): RowView {
  return rowView(row, page.plan, page.edits, page.values);
}

function ChangesOf({ page, row }: { readonly page: PagePlan; readonly row: PlanRow }): ReactNode {
  const view = viewOf(row, page);
  const lines = view.changes.length === 0 ? [undefined] : view.changes;
  const keys = occurrenceKeys(lines, (change) => change?.field ?? "");
  return (
    <span
      className={`inline-flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1 rounded-md border border-dashed px-2 py-1 ${selectedCardBorder}`}
      data-planned-row={row.row}
    >
      <span className="shrink-0 text-xs font-semibold">Planned</span>
      {lines.map((change, at) => (
        <span className="inline-flex min-w-0 flex-wrap items-baseline gap-x-1" key={keys[at]}>
          {change === undefined ? <Parts parts={view.sentence} /> : <ChangeLine change={change} />}
        </span>
      ))}
      <PlanNumber row={row} />
    </span>
  );
}

function NewIssueOf({ page, row }: { readonly page: PagePlan; readonly row: PlanRow }): ReactNode {
  const view = viewOf(row, page);
  const title = view.newIssue?.title;
  return (
    <span
      className={`inline-flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1 rounded-md border border-dashed px-2 py-1 ${selectedCardBorder}`}
      data-plan-row={row.row}
      data-testid="going-planned-new"
    >
      <span className={`shrink-0 text-xs font-semibold ${diffAddedText}`}>Planned</span>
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
      className={`mt-1 flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-1 text-xs ${textMutedOnSurface}`}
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
  const rows = rowsHere(drawing ? page : undefined, (row) => {
    const place = rowPlace(row, page?.edits[row.row]);
    if (place === undefined) return false;
    if (place.kind === "item") return place.item === item;
    return newIssues && place.kind === "new" && place.under === item;
  });
  useDrawn(rows);
  if (page === undefined || rows.length === 0) return null;
  return (
    <Drawn testId="going-planned">
      {rows.map((row) =>
        row.class === "create_plain" ? (
          <NewIssueOf key={row.row} page={page} row={row} />
        ) : (
          <ChangesOf key={row.row} page={page} row={row} />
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
  const rows = rowsHere(drawing ? page : undefined, (row) => {
    const place = rowPlace(row, page?.edits[row.row]);
    if (place === undefined) return false;
    if (place.kind === "project") return project !== undefined && place.project === project;
    return place.kind === "new" && parent !== undefined && place.under === parent;
  });
  useDrawn(rows);
  if (page === undefined || rows.length === 0) return null;
  return (
    <Drawn testId="going-planned-project">
      {rows.map((row) => (
        <NewIssueOf key={row.row} page={page} row={row} />
      ))}
    </Drawn>
  );
}

export function PlannedDocument({ artifact }: { readonly artifact: string }): ReactNode {
  const page = usePagePlan();
  const drawing = useContext(Drawing);
  const rows = rowsHere(drawing ? page : undefined, (row) => {
    const place = rowPlace(row, page?.edits[row.row]);
    return place !== undefined && place.kind === "document" && place.artifact === artifact;
  });
  useDrawn(rows);
  if (page === undefined || rows.length === 0) return null;
  return (
    <div
      className={`flex flex-col gap-2 rounded-lg border border-dashed p-3 text-sm ${selectedCardBorder}`}
      data-testid="going-planned-document"
    >
      <span className="text-xs font-semibold">Planned</span>
      {rows.map((row) => {
        const view = viewOf(row, page);
        return (
          <div className="flex min-w-0 flex-col gap-1" data-plan-row={row.row} key={row.row}>
            <span className="flex flex-wrap items-baseline gap-2">
              <Parts parts={view.sentence} />
              <PlanNumber row={row} />
            </span>
            <DocumentChange view={view} />
          </div>
        );
      })}
    </div>
  );
}
