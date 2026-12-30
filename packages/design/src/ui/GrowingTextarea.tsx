import type { ComponentPropsWithRef } from "react";
import { usePaletteMark } from "./PaletteScope";

const GROWS = "block field-sizing-content max-h-[var(--growing-limit,40dvh)] w-full resize-none";

const LOOK = {
  outline:
    "min-h-[min(var(--growing-start,2.75rem),var(--growing-limit,40dvh))]! any-pointer-coarse:min-h-[max(2.75rem,min(var(--growing-start,2.75rem),var(--growing-limit,40dvh)))]! rounded-lg border border-border-strong bg-surface-recessed px-3 py-2 text-sm font-normal text-text focus:border-focus aria-invalid:border-danger data-palette:placeholder:text-empty-state max-xl:text-[1rem]",
  container:
    "min-w-0 bg-transparent py-px [font:inherit] placeholder:truncate placeholder:text-empty-state focus-visible:outline-hidden",
} as const;

export type GrowingTextareaProps = Omit<
  ComponentPropsWithRef<"textarea">,
  "aria-label" | "children" | "className" | "disabled" | "id" | "rows" | "style"
> &
  (
    | { readonly id: string; readonly label?: undefined }
    | { readonly id?: string; readonly label: string }
  ) & {
    readonly focusShownBy?: keyof typeof LOOK;
  };

export function GrowingTextarea({
  focusShownBy = "outline",
  label,
  ...props
}: GrowingTextareaProps) {
  return (
    <textarea
      {...props}
      {...usePaletteMark()}
      aria-label={label}
      className={`${GROWS} ${LOOK[focusShownBy]}`}
      data-design-focus={focusShownBy === "outline" ? "" : undefined}
      rows={1}
    />
  );
}
