/**
 * An IntersectionObserver a test drives: every element any observer watches is recorded, and
 * `show` / `hide` report an element entering or leaving the viewport to every observer watching
 * it, as the browser would once it crossed one of the observer's thresholds. `cross` reports only
 * to the observers whose thresholds the new placement crosses, as Chromium decides. happy-dom
 * implements no intersection, so a component's on-screen rule only runs where a test says what is
 * on screen. Given `firstReport`, each observer also reports a newly observed element once, in a
 * later task as the browser does, on screen where `firstReport` says so when that task runs.
 */

import { act } from "@testing-library/react";
import { jump } from "./fake-clock";

/** How an element sits on a screen, in pixels; by default a 100 px element wholly on an 800 px
 *  screen. `touching` puts it on the screen's edge: intersecting, with no area in view. */
export interface Placement {
  readonly height?: number;
  readonly screen?: number;
  readonly visible?: number;
  readonly touching?: boolean;
}

export interface IntersectionControl {
  /** Every element an observer currently watches. */
  readonly observed: () => readonly Element[];
  readonly show: (element: Element, placement?: Placement) => void;
  readonly cross: (element: Element, placement?: Placement) => void;
  readonly hide: (element: Element) => void;
  readonly restore: () => void;
}

export function installIntersectionObserver(
  firstReport?: (element: Element) => boolean
): IntersectionControl {
  const original = globalThis.IntersectionObserver;
  const live = new Set<ObserverStub>();

  class ObserverStub {
    readonly targets = new Set<Element>();
    readonly callback: IntersectionObserverCallback;
    readonly thresholds: readonly number[];
    /** How many of the thresholds each target's last report reached. */
    readonly levels = new Map<Element, number>();

    constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
      this.callback = callback;
      this.thresholds = options?.threshold === undefined ? [0] : [options.threshold].flat();
      live.add(this);
    }

    disconnect(): void {
      this.targets.clear();
      live.delete(this);
    }

    observe(target: Element): void {
      if (this.targets.has(target)) return;
      this.targets.add(target);
      if (firstReport === undefined) return;
      setTimeout(() => {
        if (!this.targets.has(target)) return;
        this.deliver(entryOf(target, firstReport(target) ? undefined : { visible: 0 }));
      }, 0);
    }

    takeRecords(): IntersectionObserverEntry[] {
      return [];
    }

    unobserve(target: Element): void {
      this.targets.delete(target);
    }

    level(entry: IntersectionObserverEntry): number {
      if (!entry.isIntersecting) return 0;
      return this.thresholds.filter((threshold) => threshold <= entry.intersectionRatio).length;
    }

    deliver(entry: IntersectionObserverEntry): void {
      this.levels.set(entry.target, this.level(entry));
      this.callback([entry], this as unknown as IntersectionObserver);
    }
  }

  const report = (element: Element, placement: Placement | undefined, crossing: boolean) => {
    for (const observer of [...live]) {
      if (!observer.targets.has(element)) continue;
      const entry = entryOf(element, placement);
      if (crossing && observer.levels.get(element) === observer.level(entry)) continue;
      observer.deliver(entry);
    }
  };

  // Most rules read the heights alone, so the stub fills the vertical geometry and draws the
  // element as wide as its visible part is tall.
  const entryOf = (element: Element, placement: Placement | undefined) => {
    const height = placement?.height ?? 100;
    const screen = placement?.screen ?? 800;
    const visible =
      placement === undefined
        ? height
        : placement.touching === true
          ? 0
          : (placement.visible ?? height);
    return {
      boundingClientRect: { height, width: height },
      intersectionRatio: height === 0 ? 0 : visible / height,
      intersectionRect: { height: visible, width: visible },
      isIntersecting: visible > 0 || placement?.touching === true,
      rootBounds: { height: screen },
      target: element,
    } as unknown as IntersectionObserverEntry;
  };

  globalThis.IntersectionObserver = ObserverStub as unknown as typeof IntersectionObserver;
  return {
    cross: (element, placement) => report(element, placement, true),
    hide: (element) => report(element, { visible: 0 }, false),
    observed: () => [...live].flatMap((observer) => [...observer.targets]),
    restore: () => {
      globalThis.IntersectionObserver = original;
    },
    show: (element, placement) => report(element, placement, false),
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
