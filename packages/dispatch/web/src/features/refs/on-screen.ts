/**
 * Which of the elements some work waits on the reader can see now: one IntersectionObserver for
 * the page, against the viewport (`root` null, so the clip of each scroller around an element
 * applies), watching each element for as long as something waits on it (`watchOnScreen`). Where
 * the browser reports no intersections, nothing reads as on screen.
 */

const watched = new Map<Element, number>();
const seen = new Set<Element>();
let observer: IntersectionObserver | undefined;

/** Watches `element` until the function it answers is called; each call answers its own. The
 *  observer goes with the last element it watched, so the next watch starts one afresh. */
export function watchOnScreen(element: Element): () => void {
  if (typeof IntersectionObserver !== "function") return () => undefined;
  observer ??= new IntersectionObserver((entries) => {
    for (const entry of entries) {
      if (!watched.has(entry.target)) continue;
      if (entry.isIntersecting) seen.add(entry.target);
      else seen.delete(entry.target);
    }
  });
  const count = watched.get(element) ?? 0;
  watched.set(element, count + 1);
  if (count === 0) observer.observe(element);
  let watching = true;
  return () => {
    if (!watching) return;
    watching = false;
    const left = (watched.get(element) ?? 1) - 1;
    if (left > 0) {
      watched.set(element, left);
      return;
    }
    watched.delete(element);
    seen.delete(element);
    observer?.unobserve(element);
    if (watched.size === 0) {
      observer?.disconnect();
      observer = undefined;
    }
  };
}

/** Whether the browser last reported `element`, while watched, on screen. */
export function isOnScreen(element: Element): boolean {
  return seen.has(element);
}
