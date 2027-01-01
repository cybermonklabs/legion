import { Button, ChoiceChips, Field, Input } from "@legion/design/ui";
import type { Column } from "@tanstack/react-table";
import { type ReactNode, useState } from "react";
import { rangeDays, rangeValue } from "../lib/closed-window";
import { textMutedOnCanvas } from "../theme/classes";
import { CONTROL, type ControlSize } from "./control-names";
import { PanelTrigger } from "./PanelTrigger";

const NO_WINDOW = "";

const PRESETS = [
  { label: "1 day", value: "1d" },
  { label: "7 days", value: "7d" },
  { label: "28 days", value: "28d" },
  { label: "90 days", value: "90d" },
  { label: "All", value: NO_WINDOW },
];

export function rangeWords(value: string): string {
  const days = /^(\d+)d$/.exec(value)?.[1];
  if (days !== undefined) return days === "1" ? "Last 1 day" : `Last ${days} days`;
  const range = rangeDays(value);
  if (range === undefined) return value;
  if (range.from === "") return `To ${range.to}`;
  if (range.to === "") return `From ${range.from}`;
  return `${range.from} to ${range.to}`;
}

function RangePanel({
  name,
  onPick,
  value,
}: {
  name: string;
  onPick: (next: string | undefined) => void;
  value: string;
}): ReactNode {
  const shown = rangeDays(value);
  const [from, setFrom] = useState(shown?.from ?? "");
  const [to, setTo] = useState(shown?.to ?? "");
  return (
    <>
      <span className={`text-xs ${textMutedOnCanvas}`}>{name} in the last</span>
      <ChoiceChips
        choices={PRESETS}
        label={`${name} in the last`}
        onChange={(next) => onPick(next === NO_WINDOW ? undefined : next)}
        value={value}
      />
      <form
        className="flex w-full flex-col gap-2"
        onSubmit={(event) => {
          event.preventDefault();
          const next = rangeValue(from, to);
          if (next !== undefined) onPick(next);
        }}
      >
        <span className={`text-xs ${textMutedOnCanvas}`}>Or first and last day (UTC)</span>
        <Field label={`${name} from`}>
          <Input
            max={to === "" ? undefined : to}
            onChange={(event) => setFrom(event.target.value)}
            type="date"
            value={from}
          />
        </Field>
        <Field label={`${name} to`}>
          <Input
            min={from === "" ? undefined : from}
            onChange={(event) => setTo(event.target.value)}
            type="date"
            value={to}
          />
        </Field>
        <span className="flex">
          <Button type="submit" variant="secondary">
            Apply
          </Button>
        </span>
      </form>
    </>
  );
}

export function RangeFilter<TData>({
  column,
  label,
  onOpenChange,
  open,
  size,
}: {
  column: Column<TData, unknown>;
  label: string;
  onOpenChange: (open: boolean) => void;
  open: boolean;
  size: ControlSize;
}): ReactNode {
  const value = (column.getFilterValue() as string | undefined) ?? NO_WINDOW;
  return (
    <PanelTrigger
      align="right"
      appearance={{
        kind: "bar",
        look: { icon: "calendar", tinted: value !== NO_WINDOW },
      }}
      control={CONTROL.columnFilter}
      label={label}
      onOpenChange={onOpenChange}
      open={open}
      size={size}
      stacked
    >
      {(close) => (
        <RangePanel
          name={String(column.columnDef.header)}
          onPick={(next) => {
            column.setFilterValue(next);
            close();
          }}
          value={value}
        />
      )}
    </PanelTrigger>
  );
}
