/**
 * An IntersectionObserver a test drives: every element any observer watches is recorded, and
 * `show` / `hide` report an element entering or leaving the viewport to every observer watching
 * it, as the browser would once it crossed one of the observer's thresholds. `away` reports an
 * element some screens beyond the viewport's edge to each observer as its own root margin sees
 * it. happy-dom implements no intersection, so a component's on-screen rule only runs where a
 * test says what is on screen.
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
  /** Reports `element` as `screens` screen heights beyond the viewport's edge, 0 on the screen:
   *  inside an observer whose vertical root margin (a percentage, as `"200% 0px"`) reaches that
   *  far, outside one whose margin does not. */
  readonly away: (element: Element, screens: number) => void;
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

    constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
      this.callback = callback;
      const margin = /^(-?\d+(?:\.\d+)?)%/.exec(options?.rootMargin ?? "");
      this.reach = margin === null ? 0 : Number(margin[1]) / 100;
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
      const visible = inside(observer) ? shown : 0;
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
    away: (element, screens) => report(element, undefined, (observer) => screens <= observer.reach),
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
