import type { ComponentPropsWithRef } from "react";
import { CONTROL_SQUARE, CONTROL_TARGET } from "./control-size";
import { Icon } from "./Icon";
import { usePaletteMark } from "./PaletteScope";

export type DragHandleProps = Omit<
  ComponentPropsWithRef<"button">,
  | "aria-label"
  | "aria-labelledby"
  | "children"
  | "className"
  | "disabled"
  | "draggable"
  | "style"
  | "type"
> & {
  readonly children?: string;
  readonly draggable?: boolean;
  readonly label: string;
};

export function DragHandle({ children, draggable = true, label, ...props }: DragHandleProps) {
  const palette = usePaletteMark();
  const size =
    children === undefined ? `${CONTROL_SQUARE} justify-center` : "min-h-7 min-w-7 gap-1";
  return (
    <button
      {...props}
      {...palette}
      aria-label={label}
      className={`${CONTROL_TARGET} inline-flex shrink-0 cursor-grab items-center rounded-md text-sm text-text-muted active:cursor-grabbing ${size} ${draggable ? "" : "touch-none"}`}
      data-design-focus=""
      draggable={draggable}
      type="button"
    >
      <Icon name="grip" />
      {children === undefined ? null : (
        <span className="font-semibold tabular-nums">{children}</span>
      )}
    </button>
  );
}
