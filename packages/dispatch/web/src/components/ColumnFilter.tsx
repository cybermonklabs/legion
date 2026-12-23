import type { Column } from "@tanstack/react-table";
import type { ReactNode } from "react";
import { surfaceMutedHoverBg, tableFilterActive, textMutedOnCanvas } from "../theme/classes";
import { borderDefault, surfaceBg } from "../theme/shell-classes";
import { FUNNEL_PATH } from "./bar-look";
import { CONTROL, type ControlSize, glyphTarget } from "./control-names";
import type { RowNoun } from "./DataTable";
import { MultiSelect } from "./MultiSelect";
import { PanelTrigger } from "./PanelTrigger";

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
  readonly counted?: boolean | ((value: string) => boolean);
  readonly noun: RowNoun;
  readonly open: boolean;
  readonly onOpenChange: (open: boolean) => void;
  readonly size?: ControlSize;
  readonly unloaded: readonly string[];
  readonly waits?: string;
}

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
  const named = `Filter ${name}${waits === undefined ? "" : ` ${waits}`}`;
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
        title={named}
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
  const options = [...new Set([...counts.keys(), ...picks, ...(meta?.always ?? [])])].sort(
    (a, b) =>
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
      triggerAriaLabel={picks.length === 0 ? named : `${named}: ${picks.length} picked`}
      triggerClassName={filterTrigger(picks.length > 0, size)}
    >
      <FunnelIcon />
    </MultiSelect>
  );
}
