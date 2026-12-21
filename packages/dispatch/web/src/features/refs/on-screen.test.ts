import { afterEach, expect, test } from "bun:test";

import { jump, onFakeClock } from "../../__tests__/fake-clock";
import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { isOnScreen, watchOnScreen } from "./on-screen";

const bodies: HTMLElement[] = [];

function body(): HTMLElement {
  const element = document.createElement("div");
  document.body.append(element);
  bodies.push(element);
  return element;
}

afterEach(() => {
  for (const element of bodies.splice(0)) element.remove();
});

test("a body asked for again within a second keeps what the screen said of it, and nothing watches it between its asks", async () => {
  const screen = installIntersectionObserver();
  const element = body();

  try {
    await onFakeClock(async () => {
      const first = watchOnScreen(element);
      screen.show(element);
      expect(isOnScreen(element)).toBe(true);

      // Its job is posted, and the body streams on and asks again with its next frame, before the
      // observer reports anything more.
      first();
      expect(screen.observed()).toEqual([]);
      expect(isOnScreen(element)).toBe(false);
      await jump(500);
      const second = watchOnScreen(element);
      expect(isOnScreen(element)).toBe(true);

      // A body that asks again only after a second is told nothing until the observer reports.
      second();
      await jump(1_001);
      const third = watchOnScreen(element);
      expect(isOnScreen(element)).toBe(false);
      third();
    });
  } finally {
    screen.restore();
  }
});

test("a body the screen reports in a view that is not drawn reads as off the screen", () => {
  const screen = installIntersectionObserver();
  const view = body();
  const element = document.createElement("div");
  view.append(element);
  // A live view mounted behind the one in front: laid over the page, and hidden.
  view.style.visibility = "hidden";

  const stop = watchOnScreen(element);
  try {
    screen.show(element);
    expect(isOnScreen(element)).toBe(false);
    view.style.visibility = "";
    expect(isOnScreen(element)).toBe(true);

    // A browser that knows the option only by its first name, `checkVisibilityCSS`.
    const drawn = Element.prototype.checkVisibility;
    Object.defineProperty(element, "checkVisibility", {
      configurable: true,
      value(options?: { checkVisibilityCSS?: boolean }) {
        return drawn.call(this, { checkVisibilityCSS: options?.checkVisibilityCSS });
      },
    });
    view.style.visibility = "hidden";
    expect(isOnScreen(element)).toBe(false);
    view.style.visibility = "";

    // A browser without `checkVisibility()` reads the same from the computed style.
    Object.defineProperty(element, "checkVisibility", { configurable: true, value: undefined });
    view.style.visibility = "hidden";
    expect(isOnScreen(element)).toBe(false);
    view.style.visibility = "";
    expect(isOnScreen(element)).toBe(true);
  } finally {
    stop();
    screen.restore();
  }
});
