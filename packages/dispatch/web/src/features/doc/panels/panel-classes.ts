import { badgeMed, pageFailedText, pageLabelChip, pagePaperBg } from "../../../theme/classes";
import { dangerText, pageLineBorder, pageMutedText } from "../../../theme/shell-classes";

export const CONTROL_ON_PAGE = `${pageLineBorder} ${pagePaperBg} ${pageMutedText}`;

export const countChipClass = (tooltips: boolean): string =>
  tooltips ? `${badgeMed.bg} ${badgeMed.text}` : pageLabelChip;

/** Inside `NoTooltips`, refusals use the issue page's failed red. */
export const failedTextClass = (tooltips: boolean): string =>
  tooltips ? dangerText : pageFailedText;
