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
  readonly hide: (element: Element) => void;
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

    constructor(callback: IntersectionObserverCallback) {
      this.callback = callback;
      live.add(this);
    }

    disconnect(): void {
      this.targets.clear();
      live.delete(this);
    }

    observe(target: Element): void {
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

  const report = (element: Element, placement: Placement | undefined) => {
    const height = placement?.height ?? 100;
    const screen = placement?.screen ?? 800;
    const visible = placement === undefined ? height : (placement.visible ?? height);
    for (const observer of [...live]) {
      if (!observer.targets.has(element)) continue;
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
    hide: (element) => report(element, { visible: 0 }),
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
