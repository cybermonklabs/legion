import { Chip, Icon } from "@legion/design/ui";
import type { Column } from "@tanstack/react-table";
import type { ReactElement } from "react";
import { Link } from "react-router-dom";

import { focusVisibleRing, linkHoverText, linkText } from "../theme/shell-classes";
import { CONTROL, type ControlSize, glyphTarget } from "./control-names";

export interface FilterChipLink {
  readonly label: string;
  readonly to: string;
}

export interface FilterChip {
  readonly key?: string;
  readonly label: string;
  readonly link?: FilterChipLink;
  readonly text?: string;
  readonly remove: () => void;
}

export function filterChips(
  chips: readonly FilterChip[],
  size: ControlSize = "comfortable"
): ReactElement[] {
  return chips.map(({ key, label, link, remove, text }) => {
    const chip = (
      <Chip
        aria-label={`Remove ${label} filter`}
        data-control={CONTROL.chip}
        key={key ?? label}
        label={text ?? label}
        onClick={remove}
        removable
        selected
        size={size}
        title={text ?? label}
      />
    );
    if (link === undefined) return chip;
    return (
      <span className="flex max-w-full items-center" key={key ?? label}>
        <span className="flex min-w-0">{chip}</span>
        <Link
          aria-label={link.label}
          className={`inline-flex shrink-0 items-center justify-center rounded-md px-1 outline-none focus-visible:ring-2 ${glyphTarget[size]} ${focusVisibleRing} ${linkText} ${linkHoverText}`}
          title={link.label}
          to={link.to}
        >
          <Icon name="arrow-up-right" />
        </Link>
      </span>
    );
  });
}

export function columnFilterPicks(value: unknown): string[] {
  if (Array.isArray(value)) return value.map(String);
  return value === undefined || value === null || value === "" ? [] : [String(value)];
}

export function columnFilterChip<TData>(
  column: Column<TData, unknown>,
  picks: readonly string[],
  remove: () => void = () => column.setFilterValue(undefined)
): FilterChip {
  const show = column.columnDef.meta?.show ?? ((value: string) => value);
  return {
    key: `column:${column.id}`,
    label: `${String(column.columnDef.header)}: ${picks.map(show).join(", ")}`,
    remove,
  };
}

export function columnFilterChips<TData>(columns: readonly Column<TData, unknown>[]): FilterChip[] {
  return columns.flatMap((column) => {
    const picks = columnFilterPicks(column.getFilterValue());
    return picks.length === 0 ? [] : [columnFilterChip(column, picks)];
  });
}
