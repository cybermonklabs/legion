import { expect, spyOn, test } from "bun:test";
import { act, render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";

import { installResizeObserver } from "../../__tests__/scroll-box";
import { useCardLineFit } from "./card-line-fit";

function FittedHeader({ id }: { readonly id: string }): ReactNode {
  const {
    parts: { asked, end, line, strip },
    split,
  } = useCardLineFit({ badged: true, led: false, whole: false });
  return (
    <div data-testid={id} data-split={split}>
      <span data-measure={id} ref={asked} />
      <span data-strip="" ref={strip} style={{ position: "absolute" }} />
      <div ref={end}>
        <span data-copy-ref="">
          <button type="button">Copy</button>
        </span>
      </div>
      <span ref={line}>
        <span>Author</span>
        <time dateTime="2026-09-20">September 20</time>
      </span>
    </div>
  );
}

function installFitPage(far: readonly string[] = []) {
  const resize = installResizeObserver();
  const frames = new Map<number, FrameRequestCallback>();
  let nextFrame = 0;
  const page = { far: new Set(far), measured: [] as string[], now: 0, width: 100 };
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
    const header = this.closest("[data-testid]")?.getAttribute("data-testid");
    const top = header != null && page.far.has(header) ? 3 * window.innerHeight : 0;
    return new DOMRect(0, top, this.hasAttribute("data-strip") ? page.width : 30, 15);
  });
  const fonts = Object.getOwnPropertyDescriptor(document, "fonts");
  const fontEvents = new EventTarget();
  Object.defineProperty(document, "fonts", { configurable: true, value: fontEvents });
  return {
    fontEvents,
    frames,
    page,
    resize: (id: string) => {
      const strip = screen.getByTestId(id).querySelector("[data-strip]");
      if (strip === null) throw new Error(`header ${id} draws no strip`);
      resize.resize(strip);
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
      resize.restore();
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
    fit.resize("only");
    expect(fit.page.measured).toEqual(["only"]);
    expect(screen.getByTestId("only")).toHaveAttribute("data-split", "true");
    expect(fit.frames.size).toBe(0);
  } finally {
    view.unmount();
    await fit.restore();
  }
});

test("a header far off screen waits for the frame budget, one near the screen refits at once even behind it, and a Copy label change refits before another frame", async () => {
  const fit = installFitPage(["second"]);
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
      expect(screen.getByTestId("first")).toHaveAttribute("data-split", "true");
    });
    expect(measured).toEqual(["first"]);
    expect(screen.getByTestId("second")).toHaveAttribute("data-split", "false");
    expect(fit.frames.size).toBe(1);

    fit.page.width = 100;
    fit.resize("first");
    expect(measured).toEqual(["first", "first"]);
    expect(screen.getByTestId("first")).toHaveAttribute("data-split", "false");
    expect(fit.frames.size).toBe(1);

    fit.page.width = 40;
    fit.runFrame(() => {
      expect(measured).toEqual(["first", "first", "second"]);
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

test("a queued header that comes near the screen before the next frame refits in that frame, ahead of the headers still far off it", async () => {
  const fit = installFitPage(["second", "third", "fourth"]);
  const headers = ["first", "second", "third", "fourth"];
  const view = render(headers.map((id) => <FittedHeader id={id} key={id} />));
  try {
    fit.page.width = 40;
    act(() => {
      fit.fontEvents.dispatchEvent(new Event("loadingdone"));
    });
    fit.page.far.delete("fourth");
    const drawnNear = () =>
      expect(
        screen.getByTestId("fourth"),
        "the header that came near the screen, when the frame is drawn"
      ).toHaveAttribute("data-split", "true");
    if (fit.frames.size > 0) {
      fit.runFrame(drawnNear);
    } else {
      drawnNear();
    }
    while (fit.frames.size > 0) fit.runFrame();
    for (const id of headers) {
      expect(screen.getByTestId(id)).toHaveAttribute("data-split", "true");
    }
  } finally {
    view.unmount();
    await fit.restore();
  }
});
