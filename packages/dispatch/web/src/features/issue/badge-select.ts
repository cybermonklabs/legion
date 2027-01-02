import type { SyntheticEvent } from "react";

const badgeSelectFrame =
  "relative inline-flex min-h-11 max-w-full items-center rounded-md md:min-h-8";

export const badgeSelectWrapper = `${badgeSelectFrame} shrink-0`;
export const badgeSelectPageWrapper = `${badgeSelectFrame} min-w-0`;
export const HEADER_TOUCH_ROOM = "any-pointer-coarse:my-2";
const HEADER_MOUSE_ROOM =
  "max-xl:not-any-pointer-coarse:[&>button]:relative max-xl:not-any-pointer-coarse:[&>button]:before:absolute max-xl:not-any-pointer-coarse:[&>button]:before:inset-x-0 max-xl:not-any-pointer-coarse:[&>button]:before:-inset-y-2.5";
export const badgeSelectHeaderWrapper = `relative inline-flex min-h-6 min-w-0 max-w-full items-center rounded-sm ${HEADER_TOUCH_ROOM} ${HEADER_MOUSE_ROOM}`;
export const badgeSelectBadge =
  "inline-flex min-h-5 items-center rounded-md px-1 text-left text-xs font-semibold";
export const badgeSelectCutBadge = "min-h-5 content-center rounded-md px-1 text-xs font-semibold";
export const badgeSelectPageBadge = `${badgeSelectBadge} max-w-full [overflow-wrap:anywhere]`;

export function badgeReachHandlers(want?: () => void) {
  return {
    onFocus: want,
    onMouseDown: (event: SyntheticEvent) => event.stopPropagation(),
    onPointerDown: (event: SyntheticEvent) => event.stopPropagation(),
    onPointerEnter: want,
    onTouchStart: (event: SyntheticEvent) => {
      event.stopPropagation();
      want?.();
    },
  };
}
