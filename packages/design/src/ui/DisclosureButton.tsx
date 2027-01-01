import type { ComponentPropsWithRef, ReactNode } from "react";
import { CONTROL_TARGET } from "./control-size";
import { ICONS } from "./icons";
import { usePaletteMark } from "./PaletteScope";
import { pressOnce } from "./press-once";

export type DisclosureButtonProps = Omit<
  ComponentPropsWithRef<"button">,
  "aria-expanded" | "children" | "className" | "disabled" | "style" | "type"
> & {
  readonly children: ReactNode;
  readonly open: boolean;
} & (
    | { readonly dense?: boolean; readonly size?: never }
    | { readonly dense?: never; readonly size: "page" }
  );

export function DisclosureButton({
  children,
  dense = false,
  onKeyDown,
  open,
  size,
  ...props
}: DisclosureButtonProps) {
  const palette = usePaletteMark();
  const small = dense || size === "page";
  const height = size === "page" ? "min-h-9 md:min-h-7" : "min-h-7";
  return (
    <button
      {...props}
      {...palette}
      aria-expanded={open}
      className={`group inline-flex min-w-0 max-w-full shrink-0 cursor-pointer select-none items-center gap-2 text-left ${small ? `${CONTROL_TARGET} isolate ${height} any-pointer-coarse:before:-z-1` : "min-h-11 text-sm text-disclosure"}`}
      data-design-dense={small ? "" : undefined}
      data-design-focus=""
      onKeyDown={pressOnce(onKeyDown)}
      type="button"
    >
      <svg
        {...palette}
        aria-hidden="true"
        className={`size-2.5 shrink-0 ${small ? "" : "text-text-disabled group-hover:text-text-muted"} ${open ? "rotate-90" : ""}`}
        fill="currentColor"
        viewBox="3 3 10 10"
      >
        <path d={ICONS["triangle-right"][0]} />
      </svg>
      {children}
    </button>
  );
}
