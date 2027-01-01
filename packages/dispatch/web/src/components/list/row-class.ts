import { selectedCardBg, surfaceMutedHoverBg } from "../../theme/classes";
import { listFocusRing } from "../../theme/shell-classes";

export function listRowClass(chosen: boolean): string {
  return `group ${listFocusRing} ${chosen ? selectedCardBg : surfaceMutedHoverBg}`;
}
