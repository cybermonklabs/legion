import { MODAL_LAYER } from "./layers";

export type DialogWidth = "sm" | "md" | "lg" | "2xl";
const WIDTHS: Record<DialogWidth, string> = {
  sm: "max-w-sm",
  md: "max-w-md",
  lg: "max-w-lg",
  "2xl": "max-w-2xl",
};
const SIDE_WIDTHS: Record<DialogWidth, string> = {
  sm: "md:max-w-sm",
  md: "md:max-w-md",
  lg: "md:max-w-lg",
  "2xl": "md:max-w-2xl",
};
const WIDE_WIDTHS: Record<DialogWidth, string> = {
  sm: "xl:max-w-sm",
  md: "xl:max-w-md",
  lg: "xl:max-w-lg",
  "2xl": "xl:max-w-2xl",
};

export type DialogPlacement =
  | "center"
  | "top"
  | "top-card"
  | "left"
  | "right"
  | "bottom"
  | "full"
  | "picture";
const PLACEMENTS: Record<
  DialogPlacement,
  { box: string; clear?: true; widths?: Readonly<Record<DialogWidth, string>> }
> = {
  center: {
    box: "max-h-dvh border p-4 left-1/2 top-1/2 w-[calc(100%_-_var(--spacing)*8)] -translate-x-1/2 -translate-y-1/2 rounded-lg shadow-lg",
    widths: WIDTHS,
  },
  top: {
    box: "max-h-dvh border p-4 inset-x-0 top-0 w-full shadow-2xl xl:right-auto xl:left-1/2 xl:top-20 xl:max-h-[calc(100dvh_-_var(--spacing)*24)] xl:w-[calc(100%_-_var(--spacing)*8)] xl:-translate-x-1/2 xl:rounded-lg",
    widths: WIDE_WIDTHS,
  },
  "top-card": {
    box: "max-h-[calc(100dvh_-_var(--spacing)*24)] border p-4 left-1/2 top-20 w-[calc(100%_-_var(--spacing)*8)] -translate-x-1/2 rounded-lg shadow-xl [@media(height<=500px)]:top-4 [@media(height<=500px)]:max-h-[calc(100dvh_-_var(--spacing)*8)]",
    widths: WIDTHS,
  },
  left: {
    box: "max-h-dvh border-r p-4 inset-y-0 left-0 w-full shadow-2xl",
    widths: SIDE_WIDTHS,
  },
  right: {
    box: "max-h-dvh border-l p-4 inset-y-0 right-0 w-full shadow-2xl",
    widths: SIDE_WIDTHS,
  },
  bottom: { box: "max-h-dvh border p-4 inset-x-0 bottom-0 rounded-t-lg shadow-lg" },
  full: { box: "inset-0 flex flex-col" },
  picture: {
    box: "inset-0 flex cursor-zoom-out items-center justify-center p-4",
    clear: true,
  },
};

export type DialogBackdrop = 40 | 50 | 80;
const BACKDROPS: Record<DialogBackdrop | "default", string> = {
  default: "bg-text/25 dark:bg-bg/50",
  40: "bg-backdrop/40",
  50: "bg-backdrop/50",
  80: "bg-backdrop/80",
};

export function dialogBackdropLook(backdrop: DialogBackdrop | undefined): string {
  return `fixed inset-0 ${MODAL_LAYER} ${BACKDROPS[backdrop ?? "default"]}`;
}

export const dialogTitleLook = "text-xl font-semibold [overflow-wrap:anywhere]";

export function dialogLook(
  placement: DialogPlacement = "center",
  width: DialogWidth = "md"
): string {
  const { box, clear, widths } = PLACEMENTS[placement];
  const surface = clear ? "" : "border-border bg-surface text-text";
  return `fixed ${MODAL_LAYER} ${box} ${widths?.[width] ?? ""} overflow-y-auto ${surface}`;
}
