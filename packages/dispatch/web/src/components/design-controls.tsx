import { CARD_HEAD_LOOK } from "@legion/design/ui";
import { dsGhostHoverOnHead, dsGhostRefused, tableFilterActive } from "../theme/classes";
import { focusVisibleRing } from "../theme/shell-classes";

export const dsHeight = "h-7 pointer-coarse:h-9";
export const dsMinHeight = "min-h-7 pointer-coarse:min-h-9";

const ghostControlFace = `ds-control ${CARD_HEAD_LOOK} outline-none focus-visible:ring-2 ${focusVisibleRing}`;
const ghostControlBox = `${ghostControlFace} ${dsGhostHoverOnHead}`;

export const dsGhostControl = `${ghostControlBox} ${dsGhostRefused}`;
export const dsGhostControlOn = `${ghostControlFace} ${tableFilterActive} ${dsGhostRefused}`;
export const dsPageGhostControl = `${ghostControlBox} refused:cursor-not-allowed refused:text-page-quiet`;

export const dsControlBox = `ds-control inline-flex ${dsHeight} items-center rounded-md px-3 text-sm`;

export const foldLine = "flex items-center any-pointer-coarse:min-h-11";
