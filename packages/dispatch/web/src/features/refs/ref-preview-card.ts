export const REF_PREVIEW_CARD_ID = "ref-preview";

export function refPreviewCardContains(node: EventTarget | null): boolean {
  return node instanceof Element && node.closest(`#${REF_PREVIEW_CARD_ID}`) !== null;
}

export function refPreviewOpenedIn(root: Element): boolean {
  return root.querySelector(`[aria-describedby~="${REF_PREVIEW_CARD_ID}"]`) !== null;
}

export const NO_HOVER_PREVIEW_ATTRIBUTE = "data-no-hover-preview";

export function hoverPreviewsOff(trigger: Element): boolean {
  return trigger.closest(`[${NO_HOVER_PREVIEW_ATTRIBUTE}]`) !== null;
}
