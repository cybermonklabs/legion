import type { ComponentPropsWithRef } from "react";
import { BAR_FACE, type BarSize } from "./control-size";
import { usePaletteMark } from "./PaletteScope";

export type SearchFieldProps = Omit<
  ComponentPropsWithRef<"input">,
  | "aria-disabled"
  | "aria-label"
  | "aria-labelledby"
  | "children"
  | "className"
  | "disabled"
  | "size"
  | "style"
  | "type"
> & {
  readonly "aria-disabled"?: never;
  readonly "aria-labelledby"?: never;
  readonly label: string;
  readonly beside?: boolean;
  readonly size?: BarSize;
};

export function SearchField({
  label,
  beside = false,
  size = "comfortable",
  ...props
}: SearchFieldProps) {
  return (
    <input
      {...props}
      {...usePaletteMark()}
      aria-label={label}
      className={`block min-w-0 rounded-lg border border-border-strong bg-surface-recessed text-sm text-ellipsis focus:border-focus data-palette:text-text data-palette:placeholder:text-empty-state data-palette:focus:border-accent ${BAR_FACE[size]} ${beside ? "flex-1" : "w-full"}`}
      data-design-focus=""
      type="search"
    />
  );
}
