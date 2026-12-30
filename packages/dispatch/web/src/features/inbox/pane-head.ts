export const PANE_HEAD_SELECTOR = "[data-pane-head]";

export const STUCK_HEAD =
  "sticky top-(--pane-head-top,0px) z-10 transition-[top] duration-(--strip-slide,0s)";

export const UNDER_STUCK_HEAD =
  "sticky top-[calc(var(--pane-head-top,0px)+var(--pane-head,0px))] z-[5] transition-[top] duration-(--strip-slide,0s)";

export const PANE_HEAD_ROOM =
  "[--pane-head-top:calc((var(--inbox-strip-height,0px)+var(--pane-head,0px))*var(--strip-away,0)*-1)] scroll-pt-[calc(var(--inbox-strip-height,0px)+var(--pane-head,0px))]";

export function keepHeadHeight(head: HTMLElement, onSize?: () => void): () => void {
  const scroller = head.closest<HTMLElement>("[data-inbox-pane-scroller]");
  const measure = () => {
    scroller?.style.setProperty("--pane-head", `${head.getBoundingClientRect().height}px`);
    onSize?.();
  };
  measure();
  if (typeof ResizeObserver === "undefined") return () => {};
  const sizes = new ResizeObserver(measure);
  sizes.observe(head);
  return () => sizes.disconnect();
}
