import type { ComponentPropsWithRef, ReactNode } from "react";
import { heldEnter } from "./held-enter";
import { usePaletteMark } from "./PaletteScope";
import { useTooltipsOn } from "./TooltipsOff";

export type SortDirection = "ascending" | "descending";

const ARROW: Readonly<Record<SortDirection, string>> = { ascending: "▲", descending: "▼" };

const ALIGN = { end: "justify-end text-right", start: "text-left" } as const;

export type SortButtonProps = Omit<
  ComponentPropsWithRef<"button">,
  "children" | "className" | "disabled" | "style" | "type"
> & {
  readonly align?: keyof typeof ALIGN;
  readonly children: ReactNode;
  readonly sorted: SortDirection | undefined;
  readonly wrap?: boolean;
};

export function SortButton({
  align = "start",
  children,
  onKeyDown,
  sorted,
  title,
  wrap = false,
  ...props
}: SortButtonProps) {
  const palette = usePaletteMark();
  const tooltips = useTooltipsOn();
  const arrow =
    wrap && sorted === undefined ? null : (
      <span {...palette} className="shrink-0 text-empty-state">
        {sorted === undefined ? null : ARROW[sorted]}
      </span>
    );
  return (
    <button
      {...props}
      {...palette}
      className={`relative flex min-h-7 min-w-0 cursor-pointer items-center gap-1 text-xs font-semibold text-text-muted any-pointer-coarse:before:absolute any-pointer-coarse:before:inset-x-0 any-pointer-coarse:before:top-1/2 any-pointer-coarse:before:h-full any-pointer-coarse:before:min-h-11 any-pointer-coarse:before:-translate-y-1/2 ${ALIGN[align]}`}
      data-design-focus=""
      onKeyDown={(event) => {
        onKeyDown?.(event);
        if (heldEnter(event)) event.preventDefault();
      }}
      title={tooltips ? title : undefined}
      type="button"
    >
      {align === "end" ? arrow : null}
      <span className={wrap ? "min-w-0" : "min-w-0 truncate"}>{children}</span>
      {align === "end" ? null : arrow}
    </button>
  );
}
