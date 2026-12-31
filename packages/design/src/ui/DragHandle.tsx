import type { ComponentPropsWithRef } from "react";
import { CONTROL_TARGET } from "./control-size";
import { Icon } from "./Icon";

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
  readonly label: string;
};

export function DragHandle({ children, label, ...props }: DragHandleProps) {
  return (
    <button
      {...props}
      aria-label={label}
      className={`${CONTROL_TARGET} inline-flex min-h-7 min-w-7 shrink-0 cursor-grab items-center gap-1 rounded-md text-sm text-text-muted active:cursor-grabbing`}
      data-design-focus=""
      draggable
      type="button"
    >
      <Icon name="grip" />
      {children === undefined ? null : (
        <span className="font-semibold tabular-nums">{children}</span>
      )}
    </button>
  );
}
