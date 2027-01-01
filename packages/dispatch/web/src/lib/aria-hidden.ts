import { hiddenByModal } from "@legion/design/ui";

const ARIA_HIDDEN = '[aria-hidden="true"]';

export function ariaHiddenByPage(element: Element, bound: Element | null = null): boolean {
  for (
    let part: Element | null = element;
    part !== null && part !== bound;
    part = part.parentElement
  ) {
    if (part.matches(ARIA_HIDDEN) && !hiddenByModal(part)) return true;
  }
  return false;
}
