import type { Column } from "@tanstack/react-table";
import type { ReactNode } from "react";
import { surfaceMutedHoverBg, tableFilterActive, textMutedOnCanvas } from "../theme/classes";
import { borderDefault, surfaceBg } from "../theme/shell-classes";
import { FUNNEL_PATH } from "./bar-look";
import { CONTROL, type ControlSize, glyphTarget } from "./control-names";
import type { RowNoun } from "./DataTable";
import { fold, MultiSelect } from "./MultiSelect";
import { PanelTrigger } from "./PanelTrigger";
import { RangeFilter } from "./RangeFilter";

function FunnelIcon(): ReactNode {
  return (
    <svg aria-hidden="true" className="size-3.5" fill="currentColor" viewBox="0 0 16 16">
      <title>Filter</title>
      <path d={FUNNEL_PATH} />
    </svg>
  );
}

const filterTrigger = (active: boolean, size: ControlSize) =>
  `${glyphTarget[size]} rounded p-1 ${active ? tableFilterActive : `${textMutedOnCanvas} ${surfaceMutedHoverBg}`}`;

export interface ColumnFilterProps<TData> {
  readonly column: Column<TData, unknown>;
  readonly counts: ReadonlyMap<string, number>;
  /** Which values `counts` has counted for the rows the reader's narrowing lists: every value
   *  (`true`, and a filter given none), no value (`false`), or each value the function answers
   *  true for. A value is not counted while `counts` is the previous answer's, kept on screen
   *  while the read for a new narrowing is out, or while a read that the value's count counts
   *  has not answered. A value that is not counted draws no count beside it, never a 0 that
   *  would say no row holds it; every other value draws its count. */
  readonly counted?: boolean | ((value: string) => boolean);
  readonly noun: RowNoun;
  readonly open: boolean;
  readonly onOpenChange: (open: boolean) => void;
  readonly size?: ControlSize;
  /** The values whose rows are not loaded yet: each says `load` rather than count them as
   *  none, as Status does for Done before the closed issues are read. */
  readonly unloaded: readonly string[];
  /** When the filter applies, where the table's rows are still loading (`DataTable`'s `waits`):
   *  words its trigger adds to its name, as `Filter Assignee once every issue is in`. */
  readonly waits?: string;
}

/**
 * The one filter a table's header holds: the funnel that opens either a search over the column's
 * values or, for a column of free text, a box to type what it must contain; or, for a column of
 * moments, the date range filter (`RangeFilter`). Which of them it is comes from the column's
 * `meta`, so a column says once how it filters and every table filters it the same way.
 */
export function ColumnFilter<TData>({
  column,
  counted = true,
  counts,
  noun,
  open,
  onOpenChange,
  size = "comfortable",
  unloaded,
  waits,
}: ColumnFilterProps<TData>): ReactNode {
  const meta = column.columnDef.meta;
  const name = String(column.columnDef.header);
  const filterName = `Filter ${name}${waits === undefined ? "" : ` ${waits}`}`;
  if (meta?.range)
    return (
      <RangeFilter
        column={column}
        onOpenChange={onOpenChange}
        open={open}
        triggerClass={(active) => filterTrigger(active, size)}
        waits={waits}
      />
    );

  if (meta?.text) {
    const value = (column.getFilterValue() as string | undefined) ?? "";
    return (
      <PanelTrigger
        align="right"
        appearance={{ className: filterTrigger(value !== "", size), kind: "class" }}
        control={CONTROL.columnFilter}
        label={<FunnelIcon />}
        onOpenChange={onOpenChange}
        open={open}
        title={filterName}
      >
        {() => (
          <input
            aria-label={`Filter ${name}`}
            className={`m-1 rounded-md border px-2 py-1 text-sm ${borderDefault} ${surfaceBg}`}
            // biome-ignore lint/a11y/noAutofocus: the panel opens to type a filter
            autoFocus
            onChange={(event) => column.setFilterValue(event.target.value || undefined)}
            placeholder={`${name} contains…`}
            value={value}
          />
        )}
      </PanelTrigger>
    );
  }
  const picks = (column.getFilterValue() as string[] | undefined) ?? [];
  const order = meta?.order;
  // `MultiSelect` ticks and unpicks a value by its `fold`, so a pick in another case than an
  // option's own (`?status=Done`, `?label=Legion` for the project's `legion`) is that option,
  // drawn once: ticked, and one press unpicks it. Only a pick no option names is drawn as an
  // option of its own, once whatever cases the address spells it in.
  const offered = [...new Set([...counts.keys(), ...(meta?.always ?? [])])];
  const named = new Set(offered.map(fold));
  const outside = picks.filter((pick) => {
    const folded = fold(pick);
    if (named.has(folded)) return false;
    named.add(folded);
    return true;
  });
  const options = [...offered, ...outside].sort((a, b) =>
    order === undefined
      ? (counts.get(b) ?? 0) - (counts.get(a) ?? 0)
      : order.indexOf(a) - order.indexOf(b)
  );
  const show = meta?.show ?? ((value: string) => value);
  const countOf = (value: string) => counts.get(value) ?? 0;
  const isCounted = typeof counted === "function" ? counted : () => counted;
  const detail =
    counted === false
      ? undefined
      : (value: string) =>
          !isCounted(value)
            ? undefined
            : unloaded.includes(value)
              ? "load"
              : String(countOf(value));
  const detailLabel =
    counted === false
      ? undefined
      : (value: string) =>
          !isCounted(value)
            ? undefined
            : unloaded.includes(value)
              ? "not loaded"
              : `${countOf(value)} ${countOf(value) === 1 ? noun.one : noun.many}`;
  return (
    <MultiSelect
      // The funnel is the sign that it opens a panel, as it is on the text filter's `PanelTrigger`
      // above: the header's one filter keeps one look, with no chevron after it.
      chevron={false}
      control={CONTROL.columnFilter}
      emptyMessage="No matching value."
      label={name}
      onChange={(next) => column.setFilterValue(next.length === 0 ? undefined : next)}
      onOpenChange={onOpenChange}
      open={open}
      optionDetail={detail}
      optionDetailLabel={detailLabel}
      optionLabel={show}
      options={options}
      searchLabel={`Search ${name}`}
      selected={picks}
      triggerAriaLabel={picks.length === 0 ? filterName : `${filterName}: ${picks.length} picked`}
      triggerClassName={filterTrigger(picks.length > 0, size)}
    >
      <FunnelIcon />
    </MultiSelect>
  );
}
