import { act } from "@testing-library/react";
import { jump } from "./fake-clock";

export interface Placement {
  readonly height?: number;
  readonly screen?: number;
  readonly visible?: number;
  readonly touching?: boolean;
}

export interface IntersectionControl {
  readonly observed: () => readonly Element[];
  readonly show: (element: Element, placement?: Placement) => void;
  readonly cross: (element: Element, placement?: Placement) => void;
  readonly hide: (element: Element) => void;
  readonly away: (element: Element, screens: number, scroller: Element) => void;
  readonly restore: () => void;
}

export function installIntersectionObserver(
  initial?: (target: Element) => Placement | undefined
): IntersectionControl {
  const original = globalThis.IntersectionObserver;
  const live = new Set<ObserverStub>();

  class ObserverStub {
    readonly targets = new Set<Element>();
    readonly callback: IntersectionObserverCallback;
    readonly thresholds: readonly number[];
    readonly levels = new Map<Element, number>();
    readonly reach: number;
    readonly root: Element | null;

    constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
      this.callback = callback;
      this.thresholds = options?.threshold === undefined ? [0] : [options.threshold].flat();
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
      if (this.targets.has(target)) return;
      this.targets.add(target);
      const placement = initial?.(target);
      if (placement !== undefined) {
        queueMicrotask(() => {
          if (this.targets.has(target)) report(target, placement, false);
        });
      }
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

  const report = (
    element: Element,
    placement: Placement | undefined,
    crossing: boolean,
    inside?: (observer: ObserverStub) => boolean
  ) => {
    for (const observer of [...live]) {
      if (!observer.targets.has(element)) continue;
      const inRoot = observer.root === null || observer.root.contains(element);
      const shown = inRoot && (inside?.(observer) ?? true);
      const entry = entryOf(
        element,
        shown ? placement : { ...placement, touching: false, visible: 0 }
      );
      if (crossing && observer.levels.get(element) === observer.level(entry)) continue;
      observer.deliver(entry);
    }
  };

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
    away: (element, screens, scroller) =>
      report(element, undefined, false, (observer) =>
        observer.root === scroller ? screens <= observer.reach : screens <= 0
      ),
    observed: () => [...live].flatMap((observer) => [...observer.targets]),
    restore: () => {
      globalThis.IntersectionObserver = original;
    },
    show: (element, placement) => report(element, placement, false),
  };
}

export async function dwellOn(
  control: IntersectionControl,
  element: Element,
  placement?: Placement
): Promise<void> {
  act(() => control.show(element, placement));
  await jump(1_000);
}
