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
    | { readonly dense?: boolean; readonly row?: never; readonly size?: never }
    | { readonly dense?: never; readonly row?: never; readonly size: "foot" | "page" }
    | { readonly dense?: never; readonly row: true; readonly size?: never }
  );

const WORDS = "inline-flex max-w-full shrink-0 cursor-pointer select-none";
const SMALL = `${WORDS} ${CONTROL_TARGET} isolate any-pointer-coarse:before:-z-1`;
const PAGE_TEXT = "text-sm font-medium";

const LOOKS = {
  dense: `${SMALL} min-h-7`,
  foot: `${SMALL} min-h-7 max-md:min-w-11 max-md:gap-1 ${PAGE_TEXT}`,
  page: `${SMALL} min-h-9 ${PAGE_TEXT} md:min-h-7`,
  row: "flex h-9 w-full px-4 outline-none hover:bg-surface-hover focus-visible:ring-2 focus-visible:ring-focus focus-visible:ring-inset max-md:px-3 pointer-coarse:h-11",
  tall: `${WORDS} min-h-11 text-sm text-disclosure`,
};

export function DisclosureButton({
  children,
  dense = false,
  onKeyDown,
  open,
  row,
  size,
  ...props
}: DisclosureButtonProps) {
  const palette = usePaletteMark();
  const look = row ? "row" : (size ?? (dense ? "dense" : "tall"));
  const small = look !== "row" && look !== "tall";
  return (
    <button
      {...props}
      {...palette}
      aria-expanded={open}
      className={`group min-w-0 items-center gap-2 text-left ${LOOKS[look]}`}
      data-design-dense={small ? "" : undefined}
      data-design-focus=""
      onKeyDown={pressOnce(onKeyDown)}
      type="button"
    >
      {look === "row" ? null : (
        <svg
          {...palette}
          aria-hidden="true"
          className={`size-2.5 shrink-0 ${small ? "" : "text-text-disabled group-hover:text-text-muted"} ${open ? "rotate-90" : ""}`}
          fill="currentColor"
          viewBox="3 3 10 10"
        >
          <path d={ICONS["triangle-right"][0]} />
        </svg>
      )}
      {children}
    </button>
  );
}
