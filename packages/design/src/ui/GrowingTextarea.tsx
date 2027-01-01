import type { ComponentPropsWithRef } from "react";
import { usePaletteMark } from "./PaletteScope";

const GROWS =
  "block field-sizing-content max-h-[var(--growing-limit,40dvh)] min-h-[max(var(--growing-floor,0px),min(max(var(--growing-start,var(--growing-least)),calc(var(--growing-start-lines,1)*1lh+var(--growing-frame))),var(--growing-limit,40dvh)))] w-full resize-none";

const LOOK = {
  outline:
    "[--growing-frame:calc(1rem+2px)] [--growing-least:2.75rem] any-pointer-coarse:[--growing-floor:2.75rem] rounded-lg border border-border-strong bg-surface-recessed px-3 py-2 text-sm font-normal text-text focus:border-focus aria-invalid:border-danger data-palette:placeholder:text-empty-state max-xl:text-[1rem]",
  container:
    "[--growing-frame:calc(2*var(--growing-pad,1px))] [--growing-least:0px] min-w-0 bg-transparent py-[var(--growing-pad,1px)] [font:inherit] placeholder:truncate placeholder:text-empty-state focus-visible:outline-hidden forced-colors:focus-visible:outline-offset-[var(--growing-focus-offset,2px)]",
} as const;

export type GrowingTextareaProps = Omit<
  ComponentPropsWithRef<"textarea">,
  "aria-label" | "children" | "className" | "disabled" | "id" | "rows" | "style"
> &
  (
    | { readonly id: string; readonly label?: undefined }
    | { readonly id?: undefined; readonly label: string }
  ) & {
    readonly focusShownBy?: keyof typeof LOOK;
  };

export function GrowingTextarea({
  focusShownBy = "outline",
  label,
  ...props
}: GrowingTextareaProps) {
  const outlined = focusShownBy === "outline" ? "" : undefined;
  return (
    <textarea
      {...props}
      {...usePaletteMark()}
      aria-label={label}
      className={`${GROWS} ${LOOK[focusShownBy]}`}
      data-design-focus={outlined}
      data-growing-textarea={outlined}
      rows={1}
    />
  );
}
