import type { ComponentPropsWithRef } from "react";
import { usePaletteMark } from "./PaletteScope";

export type GrowingTextareaProps = Omit<
  ComponentPropsWithRef<"textarea">,
  "aria-label" | "children" | "className" | "disabled" | "id" | "rows" | "style"
> &
  (
    | { readonly id: string; readonly label?: undefined }
    | { readonly id?: undefined; readonly label: string }
  );

export function GrowingTextarea({ label, ...props }: GrowingTextareaProps) {
  return (
    <textarea
      {...props}
      {...usePaletteMark()}
      aria-label={label}
      className="block field-sizing-content max-h-[var(--growing-limit,40dvh)] min-h-11 w-full resize-none rounded-lg border border-border-strong bg-surface-recessed px-3 py-2 text-sm font-normal text-text focus:border-focus aria-invalid:border-danger data-palette:placeholder:text-empty-state max-xl:text-[1rem]"
      data-design-focus=""
      rows={1}
    />
  );
}
