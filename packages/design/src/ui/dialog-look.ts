import { MODAL_LAYER } from "./layers";

export type DialogPlacement =
  | "center"
  | "top"
  | "under-bar"
  | "top-card"
  | "left"
  | "right"
  | "bottom"
  | "full";
const PLACEMENTS: Record<DialogPlacement, string> = {
  center:
    "max-h-dvh border left-1/2 top-1/2 w-[calc(100%_-_var(--spacing)*8)] -translate-x-1/2 -translate-y-1/2 rounded-lg shadow-lg",
  top: "max-h-dvh border inset-x-0 top-0 w-full shadow-2xl xl:right-auto xl:left-1/2 xl:top-20 xl:max-h-[calc(100dvh_-_var(--spacing)*24)] xl:w-[calc(100%_-_var(--spacing)*8)] xl:-translate-x-1/2 xl:rounded-lg",
  "under-bar":
    "max-h-[calc(100dvh_-_var(--spacing)*12)] border inset-x-0 top-12 w-full rounded-b-lg shadow-2xl xl:right-auto xl:left-1/2 xl:top-20 xl:max-h-[calc(100dvh_-_var(--spacing)*24)] xl:w-[calc(100%_-_var(--spacing)*8)] xl:-translate-x-1/2 xl:rounded-lg",
  "top-card":
    "max-h-[calc(100dvh_-_var(--spacing)*24)] border left-1/2 top-20 w-[calc(100%_-_var(--spacing)*8)] -translate-x-1/2 rounded-lg shadow-xl",
  left: "max-h-dvh border-r inset-y-0 left-0 w-full shadow-2xl",
  right: "max-h-dvh border-l inset-y-0 right-0 w-full shadow-2xl",
  bottom: "max-h-dvh border inset-x-0 bottom-0 rounded-t-lg shadow-lg",
  full: "inset-0",
};

export type DialogWidth = "xs" | "sm" | "md" | "lg" | "2xl";
const WIDTHS: Record<DialogWidth, string> = {
  xs: "max-w-xs",
  sm: "max-w-sm",
  md: "max-w-md",
  lg: "max-w-lg",
  "2xl": "max-w-2xl",
};
const WIDE_WIDTHS: Record<DialogWidth, string> = {
  xs: "xl:max-w-xs",
  sm: "xl:max-w-sm",
  md: "xl:max-w-md",
  lg: "xl:max-w-lg",
  "2xl": "xl:max-w-2xl",
};
const SIDE_WIDTHS: Record<DialogWidth, string> = {
  xs: "max-w-[min(var(--spacing)*80,100%_-_var(--spacing)*8)]",
  sm: "md:max-w-sm",
  md: "md:max-w-md",
  lg: "md:max-w-lg",
  "2xl": "md:max-w-2xl",
};

function widthOf(placement: DialogPlacement, width: DialogWidth) {
  if (placement === "bottom" || placement === "full") return "";
  if (placement === "left" || placement === "right") return SIDE_WIDTHS[width];
  return (placement === "top" || placement === "under-bar" ? WIDE_WIDTHS : WIDTHS)[width];
}

export type DialogBackdrop = 40 | 50;
const BACKDROPS: Record<DialogBackdrop | "default", string> = {
  default: "bg-text/25 dark:bg-bg/50",
  40: "bg-backdrop/40",
  50: "bg-backdrop/50",
};

export function dialogBackdropLook(backdrop: DialogBackdrop | undefined): string {
  return `fixed inset-0 ${MODAL_LAYER} ${BACKDROPS[backdrop ?? "default"]}`;
}

export function dialogLook(
  placement: DialogPlacement = "center",
  width: DialogWidth = "md",
  surface = true
): string {
  return `fixed ${MODAL_LAYER} ${PLACEMENTS[placement]} ${widthOf(placement, width)} overflow-y-auto p-4 ${surface ? "border-border bg-surface text-text" : ""}`;
}
