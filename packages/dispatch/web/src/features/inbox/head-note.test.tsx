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

function boxOf(element: Element): DOMRect {
  if (element instanceof HTMLElement && element.matches("[data-ask-head-refusal]")) {
    const width = Number.parseFloat(element.style.width) || 0;
    return new DOMRect(
      Number.parseFloat(element.style.left) || 0,
      Number.parseFloat(element.style.top) || 0,
      width,
      width >= 600 ? 40 : 80
    );
  }
  const [x = 0, y = 0, width = 0, height = 0] = (element.getAttribute("data-box") ?? "")
    .split(",")
    .map(Number);
  return new DOMRect(x, y, width, height);
}

function CardUnderNote({ link, option }: { link: boolean; option: boolean }): ReactNode {
  const band = useRef<HTMLDivElement>(null);
  const [note, setNote] = useState<HTMLSpanElement | null>(null);
  useHeadNote(band, note);
  return (
    <article data-ask-card="" data-box="0,0,600,400">
      <div data-ask-card-head="" data-box="0,0,600,24" ref={band}>
        <span data-ask-head-issue="" data-box="0,0,200,24">
          CORE-1
        </span>
        <span data-ask-head-controls="" data-box="500,0,100,24">
          P1
        </span>
        <span data-ask-head-refusal="" ref={setNote}>
          <span role="alert">Dispatch refused the change.</span>
        </span>
      </div>
      <div>
        {link ? (
          <a data-box="0,30,60,20" href="/agents/release-bot">
            Release bot
          </a>
        ) : null}
        <span data-box="70,30,100,20">alice</span>
        <button aria-label="Pin" data-box="490,30,20,20" type="button" />
        <button data-box="520,30,70,20" type="button">
          Resolve
        </button>
      </div>
      {option ? (
        <button data-ask-option="" data-box="0,70,600,20" type="button">
          Ship it
        </button>
      ) : null}
    </article>
  );
}

for (const { link, name, option, width, words } of [
  {
    link: false,
    name: "ends before the thread's Pin and Resolve",
    option: false,
    width: 490,
    words: 150,
  },
  {
    link: true,
    name: "ends before Pin and Resolve and stands over a link at the card's start, which no narrower note clears",
    option: false,
    width: 490,
    words: 150,
  },
  {
    link: false,
    name: "keeps the card's width over Pin and Resolve while its words need that room",
    option: false,
    width: 600,
    words: 550,
  },
  {
    link: false,
    name: "keeps the card's width over Pin and Resolve where a narrower, taller note would stand over the first answer",
    option: true,
    width: 600,
    words: 150,
  },
]) {
  test(`a refusal that hangs over the card ${name}`, () => {
    const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element
    ) {
      return boxOf(this);
    });
    const own = (name: "clientWidth" | "scrollWidth") =>
      Object.getOwnPropertyDescriptor(HTMLElement.prototype, name);
    const kept = { clientWidth: own("clientWidth"), scrollWidth: own("scrollWidth") };
    Object.defineProperty(HTMLElement.prototype, "clientWidth", {
      configurable: true,
      get(this: HTMLElement): number {
        return this.matches("[data-ask-head-refusal]")
          ? Number.parseFloat(this.style.width) || 0
          : Number.parseFloat(this.getAttribute("data-box")?.split(",")[2] ?? "") || 0;
      },
    });
    Object.defineProperty(HTMLElement.prototype, "scrollWidth", {
      configurable: true,
      get(this: HTMLElement): number {
        return this.matches("[data-ask-head-refusal]") ? words : 0;
      },
    });
    const view = render(<CardUnderNote link={link} option={option} />);
    try {
      const note = view.container.querySelector<HTMLElement>("[data-ask-head-refusal]");
      expect({ top: note?.style.top, width: note?.style.width }).toEqual({
        top: "24px",
        width: `${width}px`,
      });
    } finally {
      view.unmount();
      for (const [name, descriptor] of Object.entries(kept)) {
        if (descriptor === undefined) Reflect.deleteProperty(HTMLElement.prototype, name);
        else Object.defineProperty(HTMLElement.prototype, name, descriptor);
      }
      boxes.mockRestore();
    }
  });
}
