/**
 * Which of the elements some work waits on the reader can see now: one IntersectionObserver for
 * the page, against the viewport (`root` null, so the clip of each scroller around an element
 * applies), watching each element for as long as something waits on it (`watchOnScreen`). Where
 * the browser reports no intersections, nothing reads as on screen.
 */

/** How long what the screen last said of an element holds after its last watch ends. A body that
 *  streams asks again with each frame, and its new watch would otherwise know nothing of the
 *  screen until the observer's next report. */
const KEEP_MS = 1_000;

const watched = new Map<Element, number>();
const seen = new WeakSet<Element>();
/** When each element's last watch ended. */
const left = new WeakMap<Element, number>();
let observer: IntersectionObserver | undefined;

/** Watches `element` until the function it answers is called; each call answers its own. */
export function watchOnScreen(element: Element): () => void {
  if (typeof IntersectionObserver !== "function") return () => undefined;
  observer ??= new IntersectionObserver((entries) => {
    for (const entry of entries) {
      if (!watched.has(entry.target)) continue;
      if (entry.isIntersecting) seen.add(entry.target);
      else seen.delete(entry.target);
    }
  });
  const since = left.get(element);
  left.delete(element);
  if (since !== undefined && Date.now() - since > KEEP_MS) seen.delete(element);
  const count = watched.get(element) ?? 0;
  watched.set(element, count + 1);
  if (count === 0) observer.observe(element);
  let watching = true;
  return () => {
    if (!watching) return;
    watching = false;
    const still = (watched.get(element) ?? 1) - 1;
    if (still > 0) {
      watched.set(element, still);
      return;
    }
    watched.delete(element);
    left.set(element, Date.now());
    observer?.unobserve(element);
    if (watched.size === 0) {
      observer?.disconnect();
      observer = undefined;
    }
  };
}

/** Whether `element` is watched, the browser last reported it on screen, and it is drawn: a view
 *  laid over the page but hidden intersects the screen all the same. A browser that shipped
 *  `checkVisibility()` before `visibilityProperty` knows that option only as `checkVisibilityCSS`. */
export function isOnScreen(element: Element): boolean {
  if (!watched.has(element) || !seen.has(element)) return false;
  if (typeof element.checkVisibility === "function") {
    return element.checkVisibility({ checkVisibilityCSS: true, visibilityProperty: true });
  }
  const { visibility } = getComputedStyle(element);
  return visibility !== "hidden" && visibility !== "collapse";
}
