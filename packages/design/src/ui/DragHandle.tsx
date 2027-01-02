import type { ComponentPropsWithRef } from "react";
import { CONTROL_FACE, CONTROL_TARGET } from "./control-size";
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
  return (
    <button
      {...props}
      {...palette}
      aria-label={label}
      className={`${CONTROL_TARGET} ${CONTROL_FACE} inline-flex min-w-9 shrink-0 cursor-grab items-center justify-center gap-1 rounded-md text-sm text-text-muted active:cursor-grabbing md:min-w-7 ${draggable ? "" : "touch-none"}`}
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
