import { canHoldFocus, FOCUS_ATTRIBUTES } from "./focus-keeper";
import { DETAILS_ATTRIBUTE } from "./margin-slot";

const BUSY = '[aria-disabled="true"]';

const ARIA_HIDDEN = '[aria-hidden="true"]';

export const USABLE_CONTROL_ATTRIBUTES = [
  ...FOCUS_ATTRIBUTES,
  "aria-disabled",
  "aria-hidden",
  "class",
  "style",
] as const;

function ariaHiddenBelow(control: Element, bound: Element | null): boolean {
  for (
    let node: Element | null = control;
    node !== null && node !== bound;
    node = node.parentElement
  ) {
    if (node.matches(ARIA_HIDDEN)) return true;
  }
  return false;
}

export function usableControl(control: Element | null, within?: Element | null): boolean {
  if (control === null || control.matches(BUSY)) return false;
  const details = control.closest(`aside[${DETAILS_ATTRIBUTE}]`);
  const bound = within ?? details;
  if (bound?.hasAttribute("hidden") === true) {
    return canHoldFocus(control, bound) && !ariaHiddenBelow(control, bound);
  }
  if (!canHoldFocus(control) || ariaHiddenBelow(control, details)) return false;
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

/** A row's own first control that takes a press: `firstUsableIn` without links, which leave the
 *  page, so a reach into the Parent row opens its editor rather than following the parent. */
export function firstUsableControlIn(container: ParentNode | null): HTMLElement | undefined {
  return firstUsable(
    ...(container?.querySelectorAll<HTMLElement>("input, textarea, select, button") ?? [])
  );
}
