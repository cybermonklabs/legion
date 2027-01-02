import { HIDDEN_BY_PAGE } from "../../lib/aria-hidden";
import { canHoldFocus, FOCUS_ATTRIBUTES } from "./focus-keeper";
import { DETAILS_ATTRIBUTE } from "./margin-slot";

const BUSY = '[aria-disabled="true"]';

export const USABLE_CONTROL_ATTRIBUTES = [
  ...FOCUS_ATTRIBUTES,
  "aria-disabled",
  "aria-hidden",
  "class",
  "style",
] as const;

function hiddenBelow(control: Element, bound: Element | null): boolean {
  for (
    let node: Element | null = control;
    node !== null && node !== bound;
    node = node.parentElement
  ) {
    if (node.matches(HIDDEN_BY_PAGE)) return true;
  }
  return false;
}

export function usableControl(control: Element | null): boolean {
  if (control === null || control.matches(BUSY)) return false;
  const details = control.closest(`aside[${DETAILS_ATTRIBUTE}]`);
  if (details?.hasAttribute("hidden") === true) {
    return canHoldFocus(control, details) && !hiddenBelow(control, details);
  }
  if (!canHoldFocus(control) || hiddenBelow(control, details)) return false;
  return (
    typeof control.checkVisibility !== "function" ||
    control.checkVisibility({ checkVisibilityCSS: true, visibilityProperty: true })
  );
}

export function firstUsable(
  ...candidates: (HTMLElement | null | undefined)[]
): HTMLElement | undefined {
  return candidates.find(
    (candidate): candidate is HTMLElement => candidate != null && usableControl(candidate)
  );
}

export function firstUsableIn(container: ParentNode | null): HTMLElement | undefined {
  return firstUsable(
    ...(container?.querySelectorAll<HTMLElement>("input, textarea, select, button, a[href]") ?? [])
  );
}
