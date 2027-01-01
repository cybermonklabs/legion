import { textPrimaryOnSurface } from "../../theme/classes";
import { inputClasses, textSecondaryOnSurface } from "../../theme/shell-classes";

export const settingsMonoInput = `rounded-md px-3 py-2 font-mono text-ellipsis ${inputClasses(false)} ${textPrimaryOnSurface}`;
export const settingsListTrigger = `rounded-md px-3 py-[9px] text-left leading-[normal] disabled:cursor-not-allowed disabled:opacity-50 ${inputClasses(false)} ${textPrimaryOnSurface}`;
export const dialogGroupLegend = `text-xs font-semibold ${textSecondaryOnSurface}`;

export const NOT_OWNER_NAME = "Write the repository as owner/name.";

export const settingsSectionGap = "space-y-4";
