import type { SyntheticEvent } from "react";

import { hasFocusVisibleRing } from "../../theme/classes";
import { issueControlHeight } from "./issue-control-look";

const badgeSelectFrame = "relative inline-flex min-h-11 shrink-0 items-center rounded-sm";

export const badgeSelectWrapper = `${badgeSelectFrame} max-w-full md:min-h-8 has-focus-visible:ring-2 ${hasFocusVisibleRing}`;
export const HEADER_TOUCH_ROOM = "any-pointer-coarse:my-2";
export const badgeSelectHeaderWrapper = `relative inline-flex min-h-6 min-w-0 max-w-full items-center rounded-sm has-focus-visible:ring-2 ${hasFocusVisibleRing} ${HEADER_TOUCH_ROOM}`;
export const badgeSelectBadge =
  "inline-flex items-center rounded-sm px-1.5 py-0.5 text-xs font-semibold";
export const badgeSelectTruncatedBadge =
  "inline-block max-w-full truncate rounded-sm px-1.5 py-0.5 align-middle text-xs font-semibold";
const badgeSelectPageFrame =
  "relative inline-flex min-h-11 min-w-0 max-w-full items-center rounded-sm";
export const badgeSelectPageWrapper = `${badgeSelectPageFrame} md:min-h-8 has-focus-visible:ring-2 ${hasFocusVisibleRing}`;
export const badgeSelectPageBadge = `${badgeSelectBadge} max-w-full [overflow-wrap:anywhere]`;
const badgeSelectTriggerFrame =
  "flex cursor-pointer items-center self-stretch rounded-sm outline-none disabled:cursor-not-allowed";
export const badgeSelectTrigger = `${badgeSelectTriggerFrame} md:max-xl:-my-1.5`;
export const badgeSelectPageTrigger = `${badgeSelectTrigger} min-w-0 max-w-full`;
export const badgeSelectHeaderTrigger = `ds-control ${badgeSelectTriggerFrame} ${issueControlHeight} min-w-0 max-w-full`;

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
