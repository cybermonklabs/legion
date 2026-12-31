import type { ComponentPropsWithRef } from "react";
import { CONTROL_TARGET } from "./control-size";
import { pressOnce } from "./press-once";

export type FieldChipProps = Omit<
  ComponentPropsWithRef<"button">,
  "aria-disabled" | "aria-pressed" | "children" | "className" | "disabled" | "style" | "type"
> & {
  readonly field: string;
  readonly label: string;
};

export function FieldChip({ field, label, onKeyDown, ...props }: FieldChipProps) {
  return (
    <button
      {...props}
      className={`${CONTROL_TARGET} inline-flex min-h-11 max-w-full cursor-pointer items-center gap-1 rounded-full bg-surface-muted-strong px-3 py-1 text-left text-xs font-medium wrap-anywhere text-ink-secondary hover:text-ink-primary sm:min-h-7 sm:px-2`}
      data-design-focus=""
      onKeyDown={pressOnce(onKeyDown)}
      type="button"
    >
      <span className="shrink-0 font-normal">{field}</span>
      <span>{label}</span>
    </button>
  );
}
