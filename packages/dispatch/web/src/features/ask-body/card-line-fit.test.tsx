import { expect, spyOn, test } from "bun:test";
import { act, render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";

import { useCardLineFit } from "./card-line-fit";

function FittedHeader({ id }: { readonly id: string }): ReactNode {
  const { parts, split } = useCardLineFit({ badged: true, led: false, whole: false });
  return (
    <div data-testid={id} data-split={split}>
      <span data-measure={id} ref={parts.asked} />
      <span data-strip="" ref={parts.strip} style={{ position: "absolute" }} />
      <div ref={parts.end}>
        <span data-copy-ref="">
          <button type="button">Copy</button>
        </span>
      </div>
      <span ref={parts.line}>
        <span>Author</span>
        <time dateTime="2026-09-20">September 20</time>
      </span>
    </div>
  );
}

function installFitPage() {
  const sizeObserver = globalThis.ResizeObserver;
  const sizeWatchers = new Set<SizeWatcher>();
  class SizeWatcher implements ResizeObserver {
    readonly targets = new Set<Element>();
    constructor(readonly callback: ResizeObserverCallback) {
      sizeWatchers.add(this);
    }
    observe(target: Element): void {
      this.targets.add(target);
    }
    unobserve(target: Element): void {
      this.targets.delete(target);
    }
    disconnect(): void {
      this.targets.clear();
    }
  }
  globalThis.ResizeObserver = SizeWatcher;
  const frames = new Map<number, FrameRequestCallback>();
  let nextFrame = 0;
  const page = { measured: [] as string[], now: 0, width: 100 };
  const nowSpy = spyOn(performance, "now").mockImplementation(() => page.now);
  const request = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
    frames.set(++nextFrame, callback);
    return nextFrame;
  });
  const cancel = spyOn(window, "cancelAnimationFrame").mockImplementation((id) => {
    frames.delete(id);
  });
  const dimensions = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const id = this.getAttribute("data-measure");
    if (id !== null) {
      page.measured.push(id);
      page.now += 20;
    }
    return new DOMRect(0, 0, this.hasAttribute("data-strip") ? page.width : 30, 15);
  });
  const fonts = Object.getOwnPropertyDescriptor(document, "fonts");
  const fontEvents = new EventTarget();
  Object.defineProperty(document, "fonts", { configurable: true, value: fontEvents });
  return {
    fontEvents,
    frames,
    page,
    resize: (target: Element, drawn: () => void) => {
      act(() => {
        for (const watcher of sizeWatchers) {
          if (watcher.targets.has(target)) watcher.callback([], watcher);
        }
        drawn();
      });
    },
    runFrame: (drawn?: () => void) => {
      const frame = frames.entries().next().value;
      if (frame === undefined) throw new Error("queued header did not request a frame");
      frames.delete(frame[0]);
      act(() => {
        frame[1](page.now);
        drawn?.();
      });
    },
    restore: async () => {
      if (fonts === undefined) Reflect.deleteProperty(document, "fonts");
      else Object.defineProperty(document, "fonts", fonts);
      dimensions.mockRestore();
      request.mockRestore();
      cancel.mockRestore();
      nowSpy.mockRestore();
      globalThis.ResizeObserver = sizeObserver;
      const budgetClosed = Promise.withResolvers<void>();
      setTimeout(budgetClosed.resolve, 0);
      await budgetClosed.promise;
    },
  };
}

test("a resized header refits before the frame that draws its new size", async () => {
  const fit = installFitPage();
  const view = render(<FittedHeader id="only" />);
  try {
    expect(fit.page.measured).toEqual(["only"]);
    fit.page.measured.length = 0;
    fit.page.width = 40;
    const strip = screen.getByTestId("only").querySelector("[data-strip]");
    if (strip === null) throw new Error("the header draws no strip");
    fit.resize(strip, () => {
      expect(fit.page.measured).toEqual(["only"]);
      expect(screen.getByTestId("only")).toHaveAttribute("data-split", "true");
    });
    while (fit.frames.size > 0) fit.runFrame();
    expect(fit.page.measured).toEqual(["only"]);
  } finally {
    view.unmount();
    await fit.restore();
  }
});

test("font refits stop once the frame's budget is spent, and a Copy label change refits before another frame", async () => {
  const fit = installFitPage();
  const { measured } = fit.page;
  const view = render(
    <>
      <FittedHeader id="first" />
      <FittedHeader id="second" />
    </>
  );
  try {
    expect(measured).toEqual(["first", "second"]);
    measured.length = 0;
    fit.page.width = 40;
    act(() => {
      fit.fontEvents.dispatchEvent(new Event("loadingdone"));
      fit.fontEvents.dispatchEvent(new Event("loadingdone"));
      expect(screen.getByTestId("first")).toHaveAttribute("data-split", "true");
    });
    expect(measured).toEqual(["first"]);
    expect(screen.getByTestId("second")).toHaveAttribute("data-split", "false");
    expect(fit.frames.size).toBe(1);

    fit.runFrame(() => {
      expect(measured).toEqual(["first", "second"]);
      expect(screen.getByTestId("second")).toHaveAttribute("data-split", "true");
    });
    while (fit.frames.size > 0) fit.runFrame();

    measured.length = 0;
    fit.page.width = 100;
    const first = screen.getByTestId("first");
    const copied = within(first).getByRole("button", { name: "Copy" });
    const changed = Promise.withResolvers<void>();
    const observer = new MutationObserver(() => changed.resolve());
    observer.observe(copied, { childList: true, characterData: true, subtree: true });
    try {
      await act(async () => {
        copied.textContent = "Copied";
        await changed.promise;
      });
    } finally {
      observer.disconnect();
    }
    expect(first).toHaveAttribute("data-split", "false");
    expect(screen.getByTestId("second")).toHaveAttribute("data-split", "true");
    expect(measured).toEqual(["first"]);
    expect(fit.frames.size).toBe(0);
  } finally {
    view.unmount();
    await fit.restore();
  }
});
