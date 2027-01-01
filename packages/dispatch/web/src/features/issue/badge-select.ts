import type { SyntheticEvent } from "react";

import { hasFocusVisibleRing } from "../../theme/classes";

const badgeSelectFrame = "relative inline-flex min-h-11 shrink-0 items-center rounded-md";

export const badgeSelectWrapper = `${badgeSelectFrame} max-w-full md:min-h-8 has-focus-visible:ring-2 ${hasFocusVisibleRing}`;
export const HEADER_TOUCH_ROOM = "any-pointer-coarse:my-2";
export const badgeSelectHeaderWrapper = `relative inline-flex min-h-6 min-w-0 max-w-full items-center rounded-sm has-focus-visible:ring-2 ${hasFocusVisibleRing} ${HEADER_TOUCH_ROOM}`;
export const badgeSelectBadge =
  "inline-flex min-h-5 items-center rounded-md px-1 text-left text-xs font-semibold";
export const badgeSelectTruncatedBadge =
  "inline-block min-h-5 max-w-full content-center truncate rounded-md px-1 align-middle text-xs font-semibold";
const badgeSelectPageFrame =
  "relative inline-flex min-h-11 min-w-0 max-w-full items-center rounded-md";
export const badgeSelectPageWrapper = `${badgeSelectPageFrame} md:min-h-8 has-focus-visible:ring-2 ${hasFocusVisibleRing}`;
export const badgeSelectPageBadge = `${badgeSelectBadge} max-w-full [overflow-wrap:anywhere]`;
const badgeSelectTriggerFrame =
  "flex cursor-pointer items-center self-stretch rounded-md outline-none disabled:cursor-not-allowed";
export const badgeSelectTrigger = `${badgeSelectTriggerFrame} ds-press md:min-h-8! xl:any-pointer-coarse:min-w-11`;
export const badgeSelectPageTrigger = `${badgeSelectTrigger} min-w-0 max-w-full`;
export const badgeSelectHeaderTrigger = `${badgeSelectTriggerFrame} min-w-0 max-w-full max-xl:-my-2.5`;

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
