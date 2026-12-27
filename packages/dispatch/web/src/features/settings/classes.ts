import { controlPadding } from "../../components/control-names";
import { textPrimaryOnSurface } from "../../theme/classes";
import {
  inputClasses,
  primaryButtonBg,
  primaryButtonHoverBg,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";

export const settingsFieldLabel = `grid min-w-0 grid-cols-[minmax(0,1fr)] gap-1 text-sm font-medium ${textSecondaryOnCanvas}`;
export const settingsMonoInput = `${controlPadding.comfortable} rounded-md font-mono text-ellipsis ${inputClasses(false)} ${textPrimaryOnSurface}`;
export const settingsListTrigger = `${controlPadding.comfortable} rounded-md text-left leading-[normal] disabled:cursor-not-allowed disabled:opacity-50 ${inputClasses(false)} ${textPrimaryOnSurface}`;
export const settingsListText = "[text-box:trim-both_text]";
export const settingsSubmitButton = `${controlPadding.comfortable} rounded-md font-medium refused:cursor-not-allowed refused:opacity-50 ${primaryButtonBg} ${primaryButtonHoverBg}`;

export const NOT_OWNER_NAME = "Write the repository as owner/name.";

export const settingsSectionGap = "space-y-4";
