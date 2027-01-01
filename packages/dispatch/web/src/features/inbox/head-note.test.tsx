import { expect, spyOn, test } from "bun:test";
import { act, render } from "@testing-library/react";
import { type ReactNode, useRef, useState } from "react";

import { useHeadNote } from "./head-note";

function installBrowserResizeObserver(size: (target: Element) => string) {
  const original = globalThis.ResizeObserver;
  const live = new Set<ObserverStub>();

  class ObserverStub implements ResizeObserver {
    readonly reported = new Map<Element, string | null>();
    readonly callback: ResizeObserverCallback;

    constructor(callback: ResizeObserverCallback) {
      this.callback = callback;
      live.add(this);
    }

    disconnect(): void {
      this.reported.clear();
    }

    observe(target: Element): void {
      if (!this.reported.has(target)) this.reported.set(target, null);
    }

    unobserve(target: Element): void {
      this.reported.delete(target);
    }
  }

  globalThis.ResizeObserver = ObserverStub;
  return {
    frame: (): number => {
      let heard = 0;
      act(() => {
        for (const observer of [...live]) {
          const changed = [...observer.reported.keys()].filter(
            (target) => observer.reported.get(target) !== size(target)
          );
          if (changed.length === 0) continue;
          for (const target of changed) observer.reported.set(target, size(target));
          heard += changed.length;
          observer.callback(
            changed.map((target) => ({ target }) as ResizeObserverEntry),
            observer
          );
        }
      });
      return heard;
    },
    restore: () => {
      globalThis.ResizeObserver = original;
    },
  };
}

function Head({ children }: { children?: ReactNode }): ReactNode {
  const band = useRef<HTMLDivElement>(null);
  const [note, setNote] = useState<HTMLSpanElement | null>(null);
  useHeadNote(band, note);
  return (
    <div data-ask-card-head="" ref={band}>
      <span data-ask-head-issue="">CORE-1</span>
      <span data-ask-head-controls="">P1</span>
      <span data-ask-head-refusal="" ref={setNote}>
        {children}
      </span>
    </div>
  );
}

test("a refusal over the card head hears its head resize and goes quiet while nothing resizes", () => {
  const widths = new Map<string, number>([
    ["[data-ask-card-head]", 600],
    ["[data-ask-head-issue]", 200],
    ["[data-ask-head-controls]", 100],
  ]);
  const widthOf = (element: Element): number => {
    for (const [selector, width] of widths) if (element.matches(selector)) return width;
    return 0;
  };
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.matches("[data-ask-head-controls]")) return new DOMRect(500, 0, widthOf(this), 24);
    return new DOMRect(0, 0, widthOf(this), 24);
  });
  const sizes = installBrowserResizeObserver((target) => `${widthOf(target)}`);
  const view = render(
    <Head>
      <span role="alert">Dispatch refused the change.</span>
    </Head>
  );
  try {
    const note = view.container.querySelector<HTMLElement>("[data-ask-head-refusal]");
    expect(note?.style.width).toBe("200px");
    expect(sizes.frame()).toBeGreaterThan(0);
    const heard = [sizes.frame(), sizes.frame(), sizes.frame()];
    expect(heard).toEqual([0, 0, 0]);
    widths.set("[data-ask-head-issue]", 300);
    expect(sizes.frame()).toBe(1);
    expect(note?.style.width).toBe("300px");
    expect(sizes.frame()).toBe(0);
  } finally {
    view.unmount();
    sizes.restore();
    boxes.mockRestore();
  }
});
