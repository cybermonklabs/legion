// INFRA-6758's approved control size: a face 36 px tall below 768 px and 28 px from 768 px up, and
// whenever any pointer is coarse a target of at least 44 × 44 px around the face, drawn by the
// control's `::before`, so the face keeps its height. Adjacent controls stand
// max(8 px, target − face) apart, so no two targets overlap.

export const CONTROL_FACE = "h-9 md:h-7";

export const CONTROL_SQUARE = "size-9 md:size-7";

export const CONTROL_TARGET =
  "relative any-pointer-coarse:before:absolute any-pointer-coarse:before:top-1/2 any-pointer-coarse:before:left-1/2 any-pointer-coarse:before:size-full any-pointer-coarse:before:min-h-11 any-pointer-coarse:before:min-w-11 any-pointer-coarse:before:-translate-1/2";

/** A row of controls: one line, each control at its own size, in its own place. */
export const CONTROL_ROW = "flex flex-nowrap items-center gap-2 md:any-pointer-coarse:gap-4";

/** A checkbox, radio or switch with its label: one target, the face's height. */
export const CHOICE = `${CONTROL_TARGET} ${CONTROL_FACE} inline-flex shrink-0 cursor-pointer select-none items-center gap-2 whitespace-nowrap text-sm text-text`;
