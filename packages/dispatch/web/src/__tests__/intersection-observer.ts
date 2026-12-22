/**
 * An IntersectionObserver a test drives: every element any observer watches is recorded, and
 * `show` / `hide` report an element entering or leaving the viewport to every observer watching
 * it, as the browser would once it crossed one of the observer's thresholds. `away` reports an
 * element some screens beyond the visible edge of the element that scrolls it, to each observer
 * as its own root and root margin see it. An observer with a root sees only that root's
 * descendants. happy-dom implements no intersection, so a component's on-screen rule only runs
 * where a test says what is on screen.
 */

import { act } from "@testing-library/react";
import { jump } from "./fake-clock";

/** How an element sits on a screen, in pixels; by default a 100 px element wholly on an 800 px
 *  screen. */
export interface Placement {
  readonly height?: number;
  readonly screen?: number;
  readonly visible?: number;
}

export interface IntersectionControl {
  /** Every element an observer currently watches. */
  readonly observed: () => readonly Element[];
  readonly show: (element: Element, placement?: Placement) => void;
  readonly hide: (element: Element) => void;
  /** Reports `element` as `screens` screen heights beyond the visible edge of `scroller`, the
   *  element that scrolls it, 0 on the screen: inside an observer whose root is `scroller` and
   *  whose vertical root margin (a percentage, as `"200% 0px"`) reaches that far. An observer of
   *  any other root sees the element through `scroller`'s clip, which a root margin does not
   *  widen, so only on the screen. */
  readonly away: (element: Element, screens: number, scroller: Element) => void;
  readonly restore: () => void;
}

export function installIntersectionObserver(): IntersectionControl {
  const original = globalThis.IntersectionObserver;
  const live = new Set<ObserverStub>();

  class ObserverStub {
    readonly targets = new Set<Element>();
    readonly callback: IntersectionObserverCallback;
    /** How many screens beyond the viewport's edge the observer's root margin reaches. */
    readonly reach: number;
    readonly root: Element | null;

    constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
      this.callback = callback;
      const margin = /^(-?\d+(?:\.\d+)?)%/.exec(options?.rootMargin ?? "");
      this.reach = margin === null ? 0 : Number(margin[1]) / 100;
      this.root = options?.root instanceof Element ? options.root : null;
      live.add(this);
    }

    disconnect(): void {
      this.targets.clear();
      live.delete(this);
    }

    observe(target: Element): void {
      this.targets.add(target);
    }

    takeRecords(): IntersectionObserverEntry[] {
      return [];
    }

    unobserve(target: Element): void {
      this.targets.delete(target);
    }
  }

  const report = (
    element: Element,
    placement: Placement | undefined,
    inside: (observer: ObserverStub) => boolean = () => true
  ) => {
    const height = placement?.height ?? 100;
    const screen = placement?.screen ?? 800;
    const shown = placement === undefined ? height : (placement.visible ?? height);
    for (const observer of [...live]) {
      if (!observer.targets.has(element)) continue;
      const inRoot = observer.root === null || observer.root.contains(element);
      const visible = inRoot && inside(observer) ? shown : 0;
      // The rule reads the heights alone, so the stub fills the vertical geometry.
      const entry = {
        boundingClientRect: { height },
        intersectionRatio: height === 0 ? 0 : visible / height,
        intersectionRect: { height: visible },
        isIntersecting: visible > 0,
        rootBounds: { height: screen },
        target: element,
      } as unknown as IntersectionObserverEntry;
      observer.callback([entry], observer as unknown as IntersectionObserver);
    }
  };

  globalThis.IntersectionObserver = ObserverStub as unknown as typeof IntersectionObserver;
  return {
    away: (element, screens, scroller) =>
      report(element, undefined, (observer) =>
        observer.root === scroller ? screens <= observer.reach : screens <= 0
      ),
    hide: (element) => report(element, { visible: 0 }),
    observed: () => [...live].flatMap((observer) => [...observer.targets]),
    restore: () => {
      globalThis.IntersectionObserver = original;
    },
    show: (element, placement) => report(element, placement),
  };
}

/** `element` stays on screen as `placement` says for a second, and every write that dwell starts
 *  lands. The test installs the fake clock this moves. */
export async function dwellOn(
  control: IntersectionControl,
  element: Element,
  placement?: Placement
): Promise<void> {
  act(() => control.show(element, placement));
  await jump(1_000);
}
