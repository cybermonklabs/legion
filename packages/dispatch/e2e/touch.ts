import type { Locator, Page } from "@playwright/test";

export interface Point {
  x: number;
  y: number;
}

export interface Finger {
  moveTo(point: Point, steps?: number): Promise<void>;
  lift(): Promise<void>;
}

export async function pressFinger(
  page: Page,
  at: Point,
  afterMove = (_point: Point) =>
    page.evaluate(() => new Promise<void>((resolve) => requestAnimationFrame(() => resolve())))
): Promise<Finger> {
  const session = await page.context().newCDPSession(page);
  let position = at;
  const dispatch = (type: "touchStart" | "touchMove" | "touchEnd", point?: Point) =>
    session.send("Input.dispatchTouchEvent", {
      touchPoints: point === undefined ? [] : [{ id: 1, x: point.x, y: point.y }],
      type,
    });
  await dispatch("touchStart", at);
  return {
    async moveTo(point, steps = 12) {
      const from = position;
      for (let step = 1; step <= steps; step += 1) {
        position = {
          x: from.x + ((point.x - from.x) * step) / steps,
          y: from.y + ((point.y - from.y) * step) / steps,
        };
        await dispatch("touchMove", position);
        await afterMove(position);
      }
    },
    async lift() {
      try {
        await dispatch("touchEnd");
      } finally {
        await session.detach();
      }
    },
  };
}

async function holdFinger(page: Page, holdMs: number): Promise<void> {
  await page.evaluate((ms) => {
    const held = Promise.withResolvers<void>();
    setTimeout(held.resolve, ms);
    return held.promise;
  }, holdMs);
}

function observeMoveFrame(page: Page) {
  return page.evaluateHandle(() => {
    const listeners = new AbortController();
    const options = { capture: true, passive: true, signal: listeners.signal };
    const frame = () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
    let latest: { point: Point; drawn: Promise<void> } | undefined;
    window.addEventListener(
      "touchmove",
      (event) => {
        const touch = event.changedTouches[0];
        if (event.isTrusted && event.touches.length === 1 && touch !== undefined) {
          latest = { point: { x: touch.clientX, y: touch.clientY }, drawn: frame() };
        }
      },
      options
    );
    const stop = () => listeners.abort();
    window.addEventListener("touchend", stop, options);
    window.addEventListener("touchcancel", stop, options);
    return (at: Point) => {
      const move = latest;
      latest = undefined;
      if (
        move !== undefined &&
        Math.abs(move.point.x - at.x) < 1 &&
        Math.abs(move.point.y - at.y) < 1
      ) {
        return move.drawn;
      }
      // Chrome can handle native scrolling without delivering this move to the DOM.
      return frame();
    };
  });
}

export async function touchDrag(
  page: Page,
  from: Point,
  to: Point,
  holdMs: number,
  steps = 12,
  frameWait: "after-command" | "after-move-event" = "after-command"
): Promise<void> {
  const observed = frameWait === "after-move-event" ? await observeMoveFrame(page) : undefined;
  const afterMove =
    observed === undefined
      ? undefined
      : (point: Point) => observed.evaluate((drawn, at) => drawn(at), point);
  try {
    const finger = await pressFinger(page, from, afterMove);
    if (holdMs > 0) {
      await holdFinger(page, holdMs);
    }
    await finger.moveTo(to, steps);
    await finger.lift();
  } finally {
    await observed?.dispose();
  }
}

export async function touchHold(page: Page, point: Point, holdMs: number): Promise<void> {
  const finger = await pressFinger(page, point);
  if (holdMs > 0) {
    await holdFinger(page, holdMs);
  }
  await finger.lift();
}

export async function centerOf(locator: Locator): Promise<Point> {
  await locator.scrollIntoViewIfNeeded();
  const box = await locator.boundingBox();
  if (box === null) {
    throw new Error("element is not visible for a touch gesture");
  }
  return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
}
