const CLIPS = /auto|clip|hidden|scroll/;

interface Span {
  readonly bottom: number;
  readonly top: number;
}

export function shownSpan(box: Element): Span {
  const top = box.getBoundingClientRect().top + box.clientTop;
  return { bottom: top + box.clientHeight, top };
}

export function scrollToShow(box: Element, span: Span, shown: Span): void {
  let by = 0;
  if (span.top < shown.top) by = span.top - shown.top;
  else if (span.bottom > shown.bottom) by = span.bottom - shown.bottom;
  if (by !== 0) box.scrollTop += by;
}

export function stuckSide(child: Element): "bottom" | "top" | null {
  const { bottom, position, top } = getComputedStyle(child);
  if (position !== "sticky") return null;
  if (top !== "auto" && top !== "") return "top";
  return bottom !== "auto" && bottom !== "" ? "bottom" : null;
}

export function uncoveredSpan(panel: Element, control: Element): Span {
  let { bottom, top } = shownSpan(panel);
  const parts = [...panel.children];
  for (let box = control.parentElement; box !== null && box !== panel; box = box.parentElement) {
    if (box.parentElement !== panel) parts.push(...(box.parentElement?.children ?? []));
  }
  for (const child of parts) {
    if (child.contains(control)) continue;
    const side = stuckSide(child);
    if (side === null) continue;
    const box = child.getBoundingClientRect();
    if (side === "top") top = Math.max(top, box.bottom);
    else bottom = Math.min(bottom, box.top);
  }
  return { bottom, top };
}

export function nearestClip(from: Element, stop: Element | null = null): HTMLElement | null {
  for (let box = from.parentElement; box !== null && box !== stop; box = box.parentElement) {
    if (CLIPS.test(getComputedStyle(box).overflowY)) return box;
  }
  return null;
}

export function showRow(row: Element): void {
  const panel = nearestClip(row);
  if (panel !== null) scrollPanelToShow(panel, row);
}

export function scrollPanelToShow(panel: HTMLElement, control: Element): void {
  let { bottom, top } = control.getBoundingClientRect();
  for (let box = nearestClip(control, panel); box !== null; box = nearestClip(box, panel)) {
    const cut = shownSpan(box);
    top = Math.max(top, cut.top);
    bottom = Math.min(bottom, cut.bottom);
  }
  if (top > bottom) return;
  scrollToShow(panel, { bottom, top }, uncoveredSpan(panel, control));
}
