import { badgeLow, hoverToDangerText } from "../../theme/classes";
import { secondaryButtonText } from "../../theme/shell-classes";

export const sessionChipClassName = `flex items-center gap-2 rounded-full px-3 py-1 text-sm ${badgeLow.bg} ${badgeLow.text}`;

export const sessionRemoveButtonClassName = `font-medium ${secondaryButtonText} ${hoverToDangerText} refused:cursor-not-allowed refused:opacity-50`;
