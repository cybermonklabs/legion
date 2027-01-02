import { MODAL_LAYER } from "./layers";

export type DialogWidth = "2xs" | "xs" | "sm" | "md" | "lg" | "2xl";
const WIDTHS: Record<DialogWidth, string> = {
  "2xs": "max-w-60",
  xs: "max-w-xs",
  sm: "max-w-sm",
  md: "max-w-md",
  lg: "max-w-lg",
  "2xl": "max-w-2xl",
};
const SIDE_WIDTHS: Record<DialogWidth, string> = {
  "2xs": "max-w-[min(var(--spacing)*60,100%_-_var(--spacing)*8)]",
  xs: "max-w-[min(var(--spacing)*80,100%_-_var(--spacing)*8)]",
  sm: "md:max-w-sm",
  md: "md:max-w-md",
  lg: "md:max-w-lg",
  "2xl": "md:max-w-2xl",
};
const WIDE_WIDTHS: Record<DialogWidth, string> = {
  "2xs": "xl:max-w-60",
  xs: "xl:max-w-xs",
  sm: "xl:max-w-sm",
  md: "xl:max-w-md",
  lg: "xl:max-w-lg",
  "2xl": "xl:max-w-2xl",
};

const TOP_WHEN_WIDE =
  "xl:right-auto xl:left-1/2 xl:top-20 xl:max-h-[calc(100dvh_-_var(--spacing)*20_-_max(var(--spacing)*4,var(--dialog-foot,0px)))] xl:w-[calc(100%_-_var(--spacing)*8)] xl:-translate-x-1/2 xl:rounded-lg";

export type DialogPlacement =
  | "center"
  | "top"
  | "under-bar"
  | "top-card"
  | "left"
  | "right"
  | "bottom"
  | "full"
  | "picture";
const PLACEMENTS: Record<
  DialogPlacement,
  { box: string; clear?: true; padding?: string; widths?: Readonly<Record<DialogWidth, string>> }
> = {
  center: {
    box: "max-h-[calc(100dvh_-_var(--dialog-foot,0px))] border left-1/2 top-[calc((100%_-_var(--dialog-foot,0px))/2)] w-[calc(100%_-_var(--spacing)*8)] -translate-x-1/2 -translate-y-1/2 rounded-lg shadow-lg",
    widths: WIDTHS,
  },
  top: {
    box: `max-h-[calc(100dvh_-_var(--dialog-foot,0px))] border inset-x-0 top-0 w-full shadow-2xl ${TOP_WHEN_WIDE}`,
    widths: WIDE_WIDTHS,
  },
  "under-bar": {
    box: `max-h-[calc(100dvh_-_var(--spacing)*12_-_var(--dialog-foot,0px))] border inset-x-0 top-12 w-full rounded-b-lg shadow-2xl ${TOP_WHEN_WIDE}`,
    widths: WIDE_WIDTHS,
  },
  "top-card": {
    box: "max-h-[calc(100dvh_-_var(--spacing)*20_-_max(var(--spacing)*4,var(--dialog-foot,0px)))] border left-1/2 top-20 w-[calc(100%_-_var(--spacing)*8)] -translate-x-1/2 rounded-lg shadow-xl [@media(height<=500px)]:top-4 [@media(height<=500px)]:max-h-[calc(100dvh_-_var(--spacing)*4_-_max(var(--spacing)*4,var(--dialog-foot,0px)))]",
    widths: WIDTHS,
  },
  left: {
    box: "max-h-dvh border-r inset-y-0 left-0 w-full shadow-2xl",
    widths: SIDE_WIDTHS,
  },
  right: {
    box: "max-h-dvh border-l inset-y-0 right-0 w-full shadow-2xl",
    widths: SIDE_WIDTHS,
  },
  bottom: { box: "max-h-dvh border inset-x-0 top-14 bottom-0 rounded-t-lg shadow-lg" },
  full: { box: "inset-0 flex flex-col", padding: "" },
  picture: {
    box: "inset-0 flex cursor-zoom-out items-center justify-center",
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

export interface DialogLook {
  padded?: boolean | undefined;
  placement?: DialogPlacement | undefined;
  width?: DialogWidth | undefined;
}

export function dialogLook({
  padded = true,
  placement = "center",
  width = "md",
}: DialogLook): string {
  const { box, clear, padding = "p-4", widths } = PLACEMENTS[placement];
  const surface = clear ? "" : "border-border bg-surface text-text";
  return `fixed ${MODAL_LAYER} ${box} ${widths?.[width] ?? ""} overflow-y-auto ${surface} ${padded ? padding : ""}`;
}
