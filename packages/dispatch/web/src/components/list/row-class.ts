import { selectedCardBg, surfaceMutedHoverBg } from "../../theme/classes";
import { listFocusRing } from "../../theme/shell-classes";

const ROLES =
  "[--color-ink-muted:var(--color-ink-muted-strong)]";

export function listRowClass(chosen: boolean): string {
  return `group ${listFocusRing} ${ROLES} ${chosen ? selectedCardBg : "[&:hover]:bg-surface-muted"}`;
}
