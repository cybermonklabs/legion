import { useCallback, useState } from "react";

/** How far past the window, above it and below it, an element still counts as near the screen:
 *  about one answered ask card's height, so a card scrolled towards has its read out before it
 *  shows. The margin widens the window alone: inside an inner scroller, such as the Inbox's
 *  reading pane, an element counts once it shows in that scroller. */
const NEAR_MARGIN = "400px 0px";

type NearListener = (near: boolean) => void;

/** The one IntersectionObserver every `useNearScreen` on the page shares, and who listens for each
 *  element it watches. It is dropped once it watches nothing, so the next watch builds a new one,
 *  and one built from another `IntersectionObserver` than the current one (a unit test installs
 *  its own) is not reused. */
let shared:
  | {
      readonly listeners: Map<Element, NearListener>;
      readonly observer: IntersectionObserver;
    }
  | undefined;

/** Hands `listener` whether `element` is near the screen at each report of the shared observer,
 *  the first of which comes once the browser has laid the element out, and returns the call that
 *  stops it. An element takes one watch at a time. */
function watch(element: Element, listener: NearListener): () => void {
  if (!(shared?.observer instanceof IntersectionObserver)) {
    const listeners = new Map<Element, NearListener>();
    const observer = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) listeners.get(entry.target)?.(entry.isIntersecting);
      },
      { rootMargin: NEAR_MARGIN }
    );
    shared = { listeners, observer };
  }
  const { listeners, observer } = shared;
  listeners.set(element, listener);
  observer.observe(element);
  return () => {
    observer.unobserve(element);
    listeners.delete(element);
    if (listeners.size === 0) {
      observer.disconnect();
      if (shared?.observer === observer) shared = undefined;
    }
  };
}

/** The callback ref `useNearScreen` returns: it watches the element it is given and returns the
 *  cleanup that stops the watch, which React 19 calls when the element detaches. */
export type NearScreenRef = (element: Element | null) => (() => void) | undefined;

/**
 * Whether the element the returned ref is on stands on screen or within `NEAR_MARGIN` of it. It
 * counts as near until the browser first reports where it stands, and always where the browser
 * has no `IntersectionObserver`, so a host that acts on it does what it did with no watch at all
 * until the browser says otherwise. An element the ref moves to keeps the last answer until its
 * own first report.
 */
export function useNearScreen(): readonly [near: boolean, ref: NearScreenRef] {
  const [near, setNear] = useState(true);
  const ref = useCallback(
    (element: Element | null) =>
      element === null || typeof IntersectionObserver === "undefined"
        ? undefined
        : watch(element, setNear),
    []
  );
  return [near, ref];
}
