export const CONTROL_FACE = "h-9 md:h-7";

export const CONTROL_SQUARE = "size-9 md:size-7";

const TOUCH_ROOM =
  "any-pointer-coarse:before:absolute any-pointer-coarse:before:top-1/2 any-pointer-coarse:before:left-1/2 any-pointer-coarse:before:size-full any-pointer-coarse:before:min-h-[min(44px,2.75rem)] any-pointer-coarse:before:min-w-[min(44px,2.75rem)] any-pointer-coarse:before:-translate-1/2";

export const CONTROL_TARGET = `relative ${TOUCH_ROOM}`;

export const TOUCH_TARGET = `any-pointer-coarse:relative ${TOUCH_ROOM}`;

export const JOINED_TARGET =
  "any-pointer-coarse:relative any-pointer-coarse:min-w-11 any-pointer-coarse:before:absolute any-pointer-coarse:before:inset-x-0 any-pointer-coarse:before:top-1/2 any-pointer-coarse:before:h-full any-pointer-coarse:before:min-h-[min(44px,2.75rem)] any-pointer-coarse:before:-translate-y-1/2";

export const APP_HEIGHT_FLOOR_OFF = "min-h-0!";

export const APP_FLOOR_OFF = `${APP_HEIGHT_FLOOR_OFF} min-w-0!`;

export type BarSize = "comfortable" | "compact" | "toolbar";

export const BAR_FACE: Readonly<Record<BarSize, string>> = {
  comfortable: "min-h-11 px-3 py-2",
  compact: "min-h-11 px-2 py-1 md:min-h-8",
  toolbar: "min-h-11 px-2 py-1 xl:h-8.5 xl:min-h-0",
};

export const CHOSEN_EDGE = "forced-colors:border-3 forced-colors:border-[Highlight]";

export const CONTROL_GAP = "gap-2 md:any-pointer-coarse:gap-4";

export const NAVIGATION_GAP = `${CONTROL_GAP} not-any-pointer-coarse:gap-1`;

export const CONTROL_ROW = `flex flex-nowrap items-center ${CONTROL_GAP}`;

export const CONTROL_CLEARANCE = "any-pointer-coarse:gap-y-6";

export const MD_CLEARANCE_FOR_28 = "md:any-pointer-coarse:gap-y-4";

export const XL_CLEARANCE_FOR_28 = "xl:any-pointer-coarse:gap-y-4";

export const XL_CLEARANCE_FOR_32 = "xl:any-pointer-coarse:gap-y-3";

export const CONTROL_WRAP = `flex flex-wrap items-center gap-2 md:any-pointer-coarse:gap-x-4 ${CONTROL_CLEARANCE}`;

export const CHOICE_ROW = "flex flex-wrap items-center gap-x-4 gap-y-2";

const CHOICE_BOX = `${CONTROL_TARGET} min-h-9 max-w-full shrink-0 cursor-pointer select-none gap-2 text-sm wrap-anywhere text-text md:min-h-7 any-pointer-coarse:min-h-11`;

export const CHOICE = `inline-flex items-center ${CHOICE_BOX}`;

export const SWITCH_CHOICE = `inline-grid grid-cols-[auto_minmax(0,1fr)] content-center items-baseline ${CHOICE_BOX}`;
