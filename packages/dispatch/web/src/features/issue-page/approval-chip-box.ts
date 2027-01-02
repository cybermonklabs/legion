import type { FocusLoss } from "./focus-keeper";
import { usableControl } from "./usable-control";

const APPROVAL_CHIP = "[data-approval-artifact]";

export const CHIP_ACTIONS = ":scope > button, :scope > span > button";

export const ACTION_WORDS = {
  approve: /^Approve( v\d+)?$/,
  "request-changes": /^Request changes$/,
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

export function focusedApprovalAction(
  action: keyof typeof ACTION_WORDS,
  top: Element | null
): HTMLButtonElement | null {
  const active = document.activeElement;
  if (top === null || !(active instanceof HTMLElement) || !top.contains(active)) return null;
  const found = chipBox(active, top);
  if (found === null) return null;
  const { box, chip } = found;
  const actions = [...box.querySelectorAll<HTMLButtonElement>(CHIP_ACTIONS)].filter(
    (button) => button !== chip
  );
  if (active !== chip && !actions.includes(active as HTMLButtonElement)) return null;
  const button = actions.find((each) => ACTION_WORDS[action].test(each.textContent ?? ""));
  return button !== undefined && usableControl(button) ? button : null;
}
