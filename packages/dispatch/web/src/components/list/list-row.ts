import { selectedCardBg, surfaceMutedHoverBg } from "../../theme/classes";
import { listFocusRing } from "../../theme/shell-classes";

export function listRow(chosen: boolean) {
  return {
    className: `group ${listFocusRing} ${chosen ? selectedCardBg : surfaceMutedHoverBg}`,
    "data-list-row": "",
  } as const;
}
