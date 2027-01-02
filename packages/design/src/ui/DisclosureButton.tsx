import type { ComponentPropsWithRef, ReactNode } from "react";
import { CONTROL_TARGET } from "./control-size";
import { usePaletteMark } from "./PaletteScope";
import { pressOnce } from "./press-once";

export type DisclosureButtonProps = Omit<
  ComponentPropsWithRef<"button">,
  "aria-expanded" | "children" | "className" | "disabled" | "style" | "type"
> & {
  readonly children: ReactNode;
  readonly dense?: boolean;
  readonly open: boolean;
  readonly row?: boolean;
};

const ROW =
  "flex h-9 w-full px-4 outline-none hover:bg-surface-hover focus-visible:ring-2 focus-visible:ring-focus focus-visible:ring-inset max-md:px-3 pointer-coarse:h-11";

function look(dense: boolean, row: boolean): string {
  if (row) return ROW;
  return `inline-flex max-w-full shrink-0 cursor-pointer select-none ${dense ? `${CONTROL_TARGET} isolate min-h-7 any-pointer-coarse:before:-z-1` : "min-h-11 text-sm text-disclosure"}`;
}

export function DisclosureButton({
  children,
  dense = false,
  onKeyDown,
  open,
  row = false,
  ...props
}: DisclosureButtonProps) {
  const palette = usePaletteMark();
  return (
    <button
      {...props}
      {...palette}
      aria-expanded={open}
      className={`group min-w-0 items-center gap-2 text-left ${look(dense, row)}`}
      data-design-dense={dense ? "" : undefined}
      data-design-focus=""
      onKeyDown={pressOnce(onKeyDown)}
      type="button"
    >
      {row ? null : (
        <svg
          {...palette}
          aria-hidden="true"
          className={`size-2.5 shrink-0 ${dense ? "" : "text-text-disabled group-hover:text-text-muted"} ${open ? "rotate-90" : ""}`}
          fill="currentColor"
          viewBox="0 0 10 10"
        >
          <path d="M2 1l6 4-6 4z" />
        </svg>
      )}
      {children}
    </button>
  );
}
