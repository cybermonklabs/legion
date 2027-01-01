import type { FocusLoss } from "./focus-keeper";

const APPROVAL_CHIP = "[data-approval-artifact]";

export const CHIP_ACTIONS = ":scope > button, :scope > span > button";

export const ACTION_WORDS = {
  approve: /^(Approve( v\d+)?|Approving…)$/,
  "request-changes": /^(Request changes|Submitting…)$/,
} as const;

export function chipBox(
  from: HTMLElement | null,
  top: Element
): { readonly box: HTMLElement; readonly chip: HTMLElement } | null {
  for (let box = from; box !== null && box !== top; box = box.parentElement) {
    const chip = box.querySelector<HTMLElement>(`:scope > ${APPROVAL_CHIP}`);
    if (chip !== null) {
      return { box, chip };
    }
  }
  return null;
}

export function chipOfLostAction({ place, root }: FocusLoss): HTMLElement | null {
  return chipBox(place, root)?.chip ?? null;
}
