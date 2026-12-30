export const PANE_HEAD_SELECTOR = "[data-pane-head]";

export const STUCK_HEAD =
  "sticky top-(--pane-head-top,0px) z-10 transition-[top] duration-(--strip-slide,0s) data-pane-head-loose:relative data-pane-head-loose:top-0 [&_:not([data-anchored-panel]_*)]:scroll-mt-[calc(var(--pane-head,0px)*-1)] [&_:not([data-anchored-panel]_*)]:scroll-mb-(--pane-head)";

export const UNDER_STUCK_HEAD =
  "sticky top-[calc(var(--pane-head-top,0px)+var(--pane-head,0px))] z-[5] transition-[top] duration-(--strip-slide,0s)";

export const PANE_HEAD_ROOM =
  "[--pane-head-top:calc((var(--inbox-strip-height,0px)+var(--pane-head,0px))*var(--strip-away,0)*-1)] scroll-pt-[calc(var(--inbox-strip-height,0px)+var(--pane-head,0px))]";

function leavesNoRoom(head: number, scroller: HTMLElement): boolean {
  if (scroller.clientHeight === 0) return false;
  const strip = Number.parseFloat(getComputedStyle(scroller).paddingTop) || 0;
  return scroller.clientHeight - strip < head * 2;
}

export function keepHeadHeight(head: HTMLElement, onSize?: () => void): () => void {
  const scroller = head.closest<HTMLElement>("[data-inbox-pane-scroller]");
  const measure = () => {
    const { height } = head.getBoundingClientRect();
    const loose = scroller !== null && leavesNoRoom(height, scroller);
    head.toggleAttribute("data-pane-head-loose", loose);
    scroller?.style.setProperty("--pane-head", `${loose ? 0 : height}px`);
    onSize?.();
  };
  measure();
  if (typeof ResizeObserver === "undefined") return () => {};
  const sizes = new ResizeObserver(measure);
  sizes.observe(head);
  if (scroller !== null) sizes.observe(scroller);
  return () => sizes.disconnect();
}
