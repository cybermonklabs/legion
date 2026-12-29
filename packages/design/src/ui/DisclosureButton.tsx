import type { ComponentPropsWithRef, ReactNode } from "react";
import { CONTROL_TARGET } from "./control-size";
import { usePaletteMark } from "./PaletteScope";

export type DisclosureButtonProps = Omit<
  ComponentPropsWithRef<"button">,
  "aria-expanded" | "children" | "className" | "disabled" | "style" | "type"
> & {
  readonly children: ReactNode;
  readonly dense?: boolean;
  readonly open: boolean;
  readonly tone?: "quiet" | "inherit";
};

export function DisclosureButton({
  children,
  dense = false,
  open,
  tone = "quiet",
  ...props
}: DisclosureButtonProps) {
  const palette = usePaletteMark();
  return (
    <button
      {...props}
      {...palette}
      aria-expanded={open}
      className={`group inline-flex min-w-0 max-w-full shrink-0 cursor-pointer select-none items-center gap-2 ${dense ? `${CONTROL_TARGET} min-h-7` : "min-h-11"} ${tone === "quiet" ? "text-sm text-empty-state" : ""}`}
      data-design-focus=""
      type="button"
    >
      <svg
        {...palette}
        aria-hidden="true"
        className={`size-2.5 shrink-0 text-text-disabled group-hover:text-text-muted ${open ? "rotate-90" : ""}`}
        fill="currentColor"
        viewBox="0 0 10 10"
      >
        <path d="M2 1l6 4-6 4z" />
      </svg>
      {children}
    </button>
  );
}
