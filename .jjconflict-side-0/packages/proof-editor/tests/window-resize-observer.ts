export function installWindowResizeObserver() {
  const observers = new Map<ResizeObserverCallback, Set<Element>>();
  class FakeResizeObserver {
    readonly #targets = new Set<Element>();
    constructor(callback: ResizeObserverCallback) {
      observers.set(callback, this.#targets);
    }
    observe(target: Element): void {
      this.#targets.add(target);
    }
    unobserve(target: Element): void {
      this.#targets.delete(target);
    }
    disconnect(): void {
      this.#targets.clear();
    }
  }
  const win = window as unknown as { ResizeObserver?: typeof ResizeObserver };
  const previous = win.ResizeObserver;
  win.ResizeObserver = FakeResizeObserver as unknown as typeof ResizeObserver;
  return {
    resize(target: Element): void {
      for (const [callback, targets] of observers) {
        if (targets.has(target)) callback([], {} as ResizeObserver);
      }
    },
    watched(target: Element): boolean {
      return [...observers.values()].some((targets) => targets.has(target));
    },
    restore(): void {
      if (previous === undefined) delete win.ResizeObserver;
      else win.ResizeObserver = previous;
    },
  };
}
