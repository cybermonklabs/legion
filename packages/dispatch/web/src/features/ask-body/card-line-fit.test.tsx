import { expect, spyOn, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { installResizeObserver } from "../../__tests__/scroll-box";
import { useCardLineFit } from "./card-line-fit";

function FittedHeader({ id }: { readonly id: string }): ReactNode {
  const { parts, split } = useCardLineFit({ badged: true, led: false, whole: false });
  return (
    <div data-testid={id} data-split={split}>
      <span data-measure={id} ref={parts.asked} />
      <span data-strip="" ref={parts.strip} style={{ position: "absolute" }} />
      <div ref={parts.end} />
      <span ref={parts.line}>
        <span>Author</span>
        <time dateTime="2026-09-20">September 20</time>
      </span>
    </div>
  );
}

test("font refits coalesce and yield before measuring the next header", () => {
  const resize = installResizeObserver();
  const frames = new Map<number, FrameRequestCallback>();
  let nextFrame = 0;
  let now = 0;
  let width = 100;
  const measured: string[] = [];
  const nowSpy = spyOn(performance, "now").mockImplementation(() => now);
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
      measured.push(id);
      now += 20;
    }
    return new DOMRect(0, 0, this.hasAttribute("data-strip") ? width : 30, 15);
  });
  const fonts = Object.getOwnPropertyDescriptor(document, "fonts");
  const fontEvents = new EventTarget();
  Object.defineProperty(document, "fonts", { configurable: true, value: fontEvents });
  const view = render(
    <>
      <FittedHeader id="first" />
      <FittedHeader id="second" />
    </>
  );
  try {
    expect(measured).toEqual(["first", "second"]);
    measured.length = 0;
    width = 40;
    act(() => {
      fontEvents.dispatchEvent(new Event("loadingdone"));
      fontEvents.dispatchEvent(new Event("loadingdone"));
    });
    expect(measured).toEqual([]);
    expect(frames.size).toBe(1);

    for (const id of ["first", "second"]) {
      const frame = frames.entries().next().value;
      if (frame === undefined) throw new Error("queued header did not request a frame");
      frames.delete(frame[0]);
      const count = measured.length;
      act(() => frame[1](now));
      expect(measured.slice(count)).toEqual([id]);
      expect(screen.getByTestId(id)).toHaveAttribute("data-split", "true");
    }
    expect(frames.size).toBe(0);
  } finally {
    view.unmount();
    if (fonts === undefined) Reflect.deleteProperty(document, "fonts");
    else Object.defineProperty(document, "fonts", fonts);
    dimensions.mockRestore();
    request.mockRestore();
    cancel.mockRestore();
    nowSpy.mockRestore();
    resize.restore();
  }
});
