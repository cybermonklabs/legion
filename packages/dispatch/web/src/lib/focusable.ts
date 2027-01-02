const FORM_FIELDS = ["button", "textarea", "input", "select"];

const IN_TAB_ORDER = ':not([tabindex="-1"])';

const TAB_STOP = `[tabindex]:not(:disabled)${IN_TAB_ORDER}`;

const SUMMARY = "details > summary:first-of-type";

export const FOCUSABLE = [
  `a[href]${IN_TAB_ORDER}`,
  `${SUMMARY}${IN_TAB_ORDER}`,
  ...FORM_FIELDS.map((tag) => `${tag}:not(:disabled)${IN_TAB_ORDER}`),
  TAB_STOP,
].join(", ");

export const ROW_CONTROL = [
  ...["a[href]", SUMMARY, ...FORM_FIELDS].map((tag) => `${tag}${IN_TAB_ORDER}`),
  TAB_STOP,
].join(", ");

export function focusableIn(container: Element): HTMLElement[] {
  return [...container.querySelectorAll<HTMLElement>(FOCUSABLE)].filter(
    (element) => element.closest("[hidden]") === null
  );
}

export function firstFocusableIn(
  container: Element,
  accept: (control: HTMLElement) => boolean
): HTMLElement | undefined {
  for (const element of container.querySelectorAll<HTMLElement>(FOCUSABLE)) {
    if (element.closest("[hidden]") === null && accept(element)) return element;
  }
  return undefined;
}

function rowControls(row: Element): Element[] {
  const inside = [...row.querySelectorAll(ROW_CONTROL)];
  return row.matches(ROW_CONTROL) ? [row, ...inside] : inside;
}

export function controlsLikeRow(row: Element, control: Element, from: Element): HTMLElement[] {
  const controls = focusableIn(row).filter(rendered);
  const first = controls[0];
  if (first === undefined) return [];
  const same = rowControls(row)[rowControls(from).indexOf(control)];
  const alike =
    same instanceof HTMLElement &&
    same !== first &&
    controls.includes(same) &&
    same.tagName === control.tagName &&
    same.getAttribute("role") === control.getAttribute("role");
  return alike ? [same, first] : [first];
}

export function rendered(element: Element): boolean {
  return element.closest("[hidden]") === null && element.getClientRects().length > 0;
}

export function present(region: Element): boolean {
  return region.isConnected && rendered(region);
}

export const HELD = '[aria-disabled="true"], :disabled';

export function heldControl(element: Element): Element | null {
  return element.isConnected ? element.closest(HELD) : null;
}

export function isHeld(element: Element): boolean {
  return heldControl(element) !== null;
}

export function focusNoScroll(target: HTMLElement): boolean {
  target.focus({ preventScroll: true });
  return document.activeElement === target;
}

export function focusOnMount(element: HTMLElement | null): void {
  element?.focus();
}

export function focusPanelOnPress(panel: HTMLElement | null, target: EventTarget): void {
  if (panel === null || panel.contains(document.activeElement)) return;
  if (target instanceof Node && panel.contains(target)) focusNoScroll(panel);
}

export function ownStopOf(region: HTMLElement): HTMLElement {
  if (!region.hasAttribute("tabindex")) region.tabIndex = -1;
  return region;
}

export function focusOwnStop(region: HTMLElement): void {
  focusNoScroll(ownStopOf(region));
}
