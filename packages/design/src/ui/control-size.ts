export const CONTROL_FACE = "h-9 md:h-7";

export const CONTROL_SQUARE = "size-9 md:size-7";

export const CONTROL_TARGET =
  "relative any-pointer-coarse:before:absolute any-pointer-coarse:before:top-1/2 any-pointer-coarse:before:left-1/2 any-pointer-coarse:before:size-full any-pointer-coarse:before:min-h-[min(44px,2.75rem)] any-pointer-coarse:before:min-w-[min(44px,2.75rem)] any-pointer-coarse:before:-translate-1/2";

export const CONTROL_GAP = "gap-2 md:any-pointer-coarse:gap-4";

export const CONTROL_ROW = `flex flex-nowrap items-center ${CONTROL_GAP}`;

export const CONTROL_FOCUS_RING =
  "focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus";

export const CONTROL_CLEARANCE = "any-pointer-coarse:gap-y-6";

export const CONTROL_WRAP = `flex flex-wrap items-center gap-2 md:any-pointer-coarse:gap-x-4 ${CONTROL_CLEARANCE}`;

export const CHOICE = `${CONTROL_TARGET} inline-flex min-h-9 max-w-full shrink-0 cursor-pointer select-none items-center gap-2 text-sm wrap-anywhere text-text md:min-h-7`;
