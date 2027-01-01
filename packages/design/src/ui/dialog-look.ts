import { MODAL_LAYER } from "./layers";

export type DialogPlacement = "center" | "top" | "top-card" | "left" | "right" | "bottom";
const PLACEMENTS: Record<DialogPlacement, string> = {
  center:
    "max-h-dvh left-1/2 top-1/2 w-[calc(100%_-_var(--spacing)*8)] -translate-x-1/2 -translate-y-1/2 rounded-lg shadow-lg",
  top: "max-h-dvh inset-x-0 top-0 w-full shadow-2xl xl:right-auto xl:left-1/2 xl:top-20 xl:max-h-[calc(100dvh_-_var(--spacing)*24)] xl:w-[calc(100%_-_var(--spacing)*8)] xl:-translate-x-1/2 xl:rounded-lg",
  "top-card":
    "max-h-[calc(100dvh_-_var(--spacing)*24)] left-1/2 top-20 w-[calc(100%_-_var(--spacing)*8)] -translate-x-1/2 rounded-lg shadow-xl",
  left: "max-h-dvh inset-y-0 left-0 w-full shadow-lg",
  right: "max-h-dvh inset-y-0 right-0 w-full shadow-lg",
  bottom: "max-h-dvh inset-x-0 bottom-0 rounded-t-lg shadow-lg",
};

// Each placement's position alone, for a popup whose caller draws its surface and width.
const FRAMES: Record<DialogPlacement, string> = {
  center: "left-1/2 top-1/2 -translate-x-1/2 -translate-y-1/2",
  top: "inset-x-0 top-0",
  "top-card": "left-1/2 top-20 -translate-x-1/2",
  left: "inset-y-0 left-0",
  right: "inset-y-0 right-0",
  bottom: "inset-x-0 bottom-0",
};

export type DialogWidth = "sm" | "md" | "lg";
const WIDTHS: Record<DialogWidth, string> = {
  sm: "max-w-sm",
  md: "max-w-md",
  lg: "max-w-lg",
};
const WIDE_WIDTHS: Record<DialogWidth, string> = {
  sm: "xl:max-w-sm",
  md: "xl:max-w-md",
  lg: "xl:max-w-lg",
};

function widthOf(placement: DialogPlacement, width: DialogWidth) {
  if (placement === "bottom") return "";
  return (placement === "top" ? WIDE_WIDTHS : WIDTHS)[width];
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
  width: DialogWidth = "md"
): string {
  return `fixed ${MODAL_LAYER} ${PLACEMENTS[placement]} ${widthOf(placement, width)} overflow-y-auto border border-border bg-surface p-4 text-text`;
}

export function dialogFrameLook(placement: DialogPlacement = "center"): string {
  return `fixed ${MODAL_LAYER} max-h-dvh ${FRAMES[placement]} overflow-y-auto`;
}
