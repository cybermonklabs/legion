import { primaryButton, textPrimaryOnSurface } from "../../theme/classes";
import {
  inputClasses,
  primaryButtonBg,
  primaryButtonHoverBg,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";

export const settingsFieldLabel = `grid min-w-0 grid-cols-[minmax(0,1fr)] gap-1 text-sm font-medium ${textSecondaryOnCanvas}`;
export const settingsMonoInput = `rounded-md px-3 py-2 font-mono text-ellipsis ${inputClasses(false)} ${textPrimaryOnSurface}`;
export const settingsListTrigger = `rounded-md px-3 py-[9px] text-left leading-[normal] disabled:cursor-not-allowed disabled:opacity-50 ${inputClasses(false)} ${textPrimaryOnSurface}`;
export const settingsListText = "[text-box:trim-both_text]";
export const settingsSubmitButton = `min-h-11 rounded-md px-4 py-2 font-medium refused:cursor-not-allowed refused:opacity-50 md:min-h-9 ${primaryButtonBg} ${primaryButtonHoverBg}`;
export const dialogSubmitButton = `min-h-11 ${primaryButton}`;
export const dialogGroupLegend = `text-xs font-semibold ${textSecondaryOnSurface}`;

export const NOT_OWNER_NAME = "Write the repository as owner/name.";

export const settingsSectionGap = "space-y-4";
