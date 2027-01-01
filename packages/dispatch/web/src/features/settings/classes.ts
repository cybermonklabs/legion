import { textPrimaryOnSurface } from "../../theme/classes";
import { inputClasses, textSecondaryOnSurface } from "../../theme/shell-classes";

export const settingsFieldLabel =
  "grid min-w-0 grid-cols-[minmax(0,1fr)] gap-1 text-xs font-semibold text-text-muted";
export const settingsMonoInput = `rounded-md px-3 py-2 font-mono text-ellipsis ${inputClasses(false)} ${textPrimaryOnSurface}`;
export const settingsListTrigger = `rounded-md px-3 py-[9px] text-left leading-[normal] disabled:cursor-not-allowed disabled:opacity-50 ${inputClasses(false)} ${textPrimaryOnSurface}`;
export const settingsFormListTrigger =
  "ds-press h-9 rounded-md border border-border-strong bg-bg px-2 text-left text-sm font-normal text-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus disabled:cursor-not-allowed disabled:opacity-50 md:h-7";
export const settingsListText = "[text-box:trim-both_text]";
export const dialogGroupLegend = `text-xs font-semibold ${textSecondaryOnSurface}`;

export const NOT_OWNER_NAME = "Write the repository as owner/name.";

export const settingsSectionGap = "space-y-4";
