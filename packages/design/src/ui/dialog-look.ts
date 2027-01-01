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

// A placement's classes less its width, shadow and rounding: its position and height bound alone,
// for a popup whose caller draws its own surface and width.
const SURFACE_OR_WIDTH = /^(?:xl:)?(?:w-|shadow|rounded)/;

export function dialogFrameLook(placement: DialogPlacement = "center"): string {
  const frame = PLACEMENTS[placement].split(" ").filter((token) => !SURFACE_OR_WIDTH.test(token));
  return `fixed ${MODAL_LAYER} ${frame.join(" ")} overflow-y-auto`;
}
