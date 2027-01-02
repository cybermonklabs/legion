import { Field, Input } from "@legion/design/ui";
import type { Column } from "@tanstack/react-table";
import type { ReactNode } from "react";
import { CONTROL, type ControlSize } from "./control-names";
import type { RowNoun } from "./DataTable";
import { MultiSelect } from "./MultiSelect";
import { PanelTrigger } from "./PanelTrigger";
import { RangeFilter } from "./RangeFilter";

export interface ColumnFilterProps<TData> {
  readonly column: Column<TData, unknown>;
  readonly counts: ReadonlyMap<string, number>;
  readonly counted?: boolean | ((value: string) => boolean);
  readonly noun: RowNoun;
  readonly open: boolean;
  readonly onOpenChange: (open: boolean) => void;
  readonly size?: ControlSize;
  readonly unloaded: readonly string[];
  readonly loading?: string;
  readonly waits?: string;
}

export function ColumnFilter<TData>({
  column,
  counted = true,
  counts,
  loading,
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
  if (meta?.range) {
    return (
      <RangeFilter
        column={column}
        label={named}
        onOpenChange={onOpenChange}
        open={open}
        size={size}
      />
    );
  }
  if (meta?.text) {
    const value = (column.getFilterValue() as string | undefined) ?? "";
    return (
      <PanelTrigger
        align="right"
        childrenAtOnce
        appearance={{ kind: "bar", look: { icon: "funnel", tinted: value !== "" } }}
        control={CONTROL.columnFilter}
        label={named}
        onOpenChange={onOpenChange}
        open={open}
        size={size}
      >
        {() => (
          <div className="p-1">
            <Field label={`Filter ${name}`} labelHidden>
              <Input
                onChange={(event) => column.setFilterValue(event.target.value || undefined)}
                placeholder={`${name} contains…`}
                value={value}
              />
            </Field>
          </div>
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
      control={CONTROL.columnFilter}
      emptyMessage="No matching value."
      label={name}
      loadingMessage={loading}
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
      triggerGlyph={{ icon: "funnel", size, tinted: picks.length > 0 }}
    />
  );
}
