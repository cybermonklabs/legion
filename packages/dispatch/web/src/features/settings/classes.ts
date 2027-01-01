import { textPrimaryOnSurface } from "../../theme/classes";
import { inputClasses, textSecondaryOnSurface } from "../../theme/shell-classes";

export const settingsFieldLabel =
  "grid min-w-0 grid-cols-[minmax(0,1fr)] gap-1 text-xs font-semibold text-text-muted";
export const settingsMonoInput = `rounded-md px-3 py-2 font-mono text-ellipsis ${inputClasses(false)} ${textPrimaryOnSurface}`;
export const dialogGroupLegend = `text-xs font-semibold ${textSecondaryOnSurface}`;

export const NOT_OWNER_NAME = "Write the repository as owner/name.";

export const settingsSectionGap = "space-y-4";
