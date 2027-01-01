import { act } from "@testing-library/react";
import { jump } from "./fake-clock";

export interface Placement {
  readonly height?: number;
  readonly screen?: number;
  readonly visible?: number;
}

export interface IntersectionControl {
  readonly observed: () => readonly Element[];
  readonly show: (element: Element, placement?: Placement) => void;
  readonly frame: (element: Element, placement: Placement) => void;
  readonly hide: (element: Element) => void;
  readonly away: (element: Element, screens: number, scroller: Element) => void;
  readonly late: (element: Element) => () => void;
  readonly restore: () => void;
}

export function installIntersectionObserver(
  initial?: (target: Element) => Placement | undefined
): IntersectionControl {
  const original = globalThis.IntersectionObserver;
  const live = new Set<ObserverStub>();

  class ObserverStub {
    readonly targets = new Set<Element>();
    readonly crossed = new Map<Element, number>();
    readonly thresholds: readonly number[];
    readonly callback: IntersectionObserverCallback;
    readonly reach: number;
    readonly root: Element | null;

    constructor(callback: IntersectionObserverCallback, options?: IntersectionObserverInit) {
      this.callback = callback;
      const margin = /^(-?\d+(?:\.\d+)?)%/.exec(options?.rootMargin ?? "");
      this.reach = margin === null ? 0 : Number(margin[1]) / 100;
      this.root = options?.root instanceof Element ? options.root : null;
      this.thresholds = [options?.threshold ?? 0].flat();
      live.add(this);
    }

    disconnect(): void {
      this.targets.clear();
      live.delete(this);
    }

    observe(target: Element): void {
      if (!this.targets.has(target)) this.crossed.delete(target);
      this.targets.add(target);
      const placement = initial?.(target);
      if (placement !== undefined) {
        queueMicrotask(() => {
          if (this.targets.has(target)) report(target, placement);
        });
      }
    }

    takeRecords(): IntersectionObserverEntry[] {
      return [];
    }

    unobserve(target: Element): void {
      this.targets.delete(target);
    }
  }

  const delivery = (
    observer: ObserverStub,
    element: Element,
    placement: Placement | undefined,
    inside: (observer: ObserverStub) => boolean = () => true
  ) => {
    const height = placement?.height ?? 100;
    const screen = placement?.screen ?? 800;
    const shown = placement === undefined ? height : (placement.visible ?? height);
    const inRoot = observer.root === null || observer.root.contains(element);
    const visible = inRoot && inside(observer) ? shown : 0;
    const entry = {
      boundingClientRect: { height },
      intersectionRatio: height === 0 ? 0 : visible / height,
      intersectionRect: { height: visible },
      isIntersecting: visible > 0,
      rootBounds: { height: screen },
      target: element,
    } as unknown as IntersectionObserverEntry;
    return () => observer.callback([entry], observer as unknown as IntersectionObserver);
  };

  const report = (
    element: Element,
    placement: Placement | undefined,
    inside?: (observer: ObserverStub) => boolean
  ) => {
    for (const observer of [...live]) {
      if (observer.targets.has(element)) delivery(observer, element, placement, inside)();
    }
  };

  globalThis.IntersectionObserver = ObserverStub as unknown as typeof IntersectionObserver;
  return {
    away: (element, screens, scroller) =>
      report(element, undefined, (observer) =>
        observer.root === scroller ? screens <= observer.reach : screens <= 0
      ),
    frame: (element, placement) => {
      const height = placement.height ?? 100;
      const visible = placement.visible ?? height;
      for (const observer of [...live]) {
        if (!observer.targets.has(element)) continue;
        const crossed =
          visible === 0
            ? 0
            : observer.thresholds.filter((threshold) => threshold <= visible / height).length;
        if (observer.crossed.get(element) === crossed) continue;
        observer.crossed.set(element, crossed);
        delivery(observer, element, placement)();
      }
    },
    hide: (element) => report(element, { visible: 0 }),
    late: (element) => {
      const queued = [...live]
        .filter((observer) => observer.targets.has(element))
        .map((observer) => delivery(observer, element, undefined));
      return () => {
        for (const deliver of queued) deliver();
      };
    },
    observed: () => [...live].flatMap((observer) => [...observer.targets]),
    restore: () => {
      globalThis.IntersectionObserver = original;
    },
    show: (element, placement) => report(element, placement),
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
