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

export async function dwellOn(
  control: IntersectionControl,
  element: Element,
  placement?: Placement
): Promise<void> {
  act(() => control.show(element, placement));
  await jump(1_000);
}
