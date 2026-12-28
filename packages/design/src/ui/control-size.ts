export const CONTROL_FACE = "h-9 md:h-7";

export const CONTROL_SQUARE = "size-9 md:size-7";

export const CONTROL_TARGET =
  "relative any-pointer-coarse:before:absolute any-pointer-coarse:before:top-1/2 any-pointer-coarse:before:left-1/2 any-pointer-coarse:before:size-full any-pointer-coarse:before:min-h-11 any-pointer-coarse:before:min-w-11 any-pointer-coarse:before:-translate-1/2";

export const CONTROL_ROW = "flex flex-nowrap items-center gap-2 md:any-pointer-coarse:gap-4";

export const CHOICE = `${CONTROL_TARGET} ${CONTROL_FACE} inline-flex shrink-0 cursor-pointer select-none items-center gap-2 whitespace-nowrap text-sm text-text`;

export type ControlSize = "comfortable" | "compact" | "toolbar";

export const toolbarHeight = "xl:h-8.5 xl:min-h-0";

export const controlSidePadding: Record<ControlSize, string> = {
  comfortable: "px-3",
  compact: "px-2",
  toolbar: "px-2",
};

export const controlPadding: Record<ControlSize, string> = {
  comfortable: `min-h-11 ${controlSidePadding.comfortable} py-2`,
  compact: `min-h-11 ${controlSidePadding.compact} py-1 md:min-h-8`,
  toolbar: `min-h-11 ${controlSidePadding.toolbar} py-1 ${toolbarHeight}`,
};
