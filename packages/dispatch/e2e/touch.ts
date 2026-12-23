import type { BrowserContext, Locator, Page } from "@playwright/test";

export interface Point {
  x: number;
  y: number;
}

export interface Finger {
  moveTo(point: Point, steps?: number): Promise<void>;
  lift(): Promise<void>;
}

export async function pressFinger(page: Page, at: Point): Promise<Finger> {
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
        await page.evaluate(() => {
          const frame = Promise.withResolvers<void>();
          requestAnimationFrame(() => frame.resolve());
          return frame.promise;
        });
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

const installedClocks = new WeakSet<BrowserContext>();

async function prepareHold(page: Page, holdMs: number): Promise<void> {
  const context = page.context();
  if (holdMs > 0 && !installedClocks.has(context)) {
    await page.clock.install();
    installedClocks.add(context);
  }
}

export async function touchDrag(
  page: Page,
  from: Point,
  to: Point,
  holdMs: number,
  steps = 12
): Promise<void> {
  await prepareHold(page, holdMs);
  const finger = await pressFinger(page, from);
  try {
    if (holdMs > 0) await page.clock.runFor(holdMs);
    await finger.moveTo(to, steps);
  } finally {
    await finger.lift();
  }
}

export async function touchHold(page: Page, point: Point, holdMs: number): Promise<void> {
  await prepareHold(page, holdMs);
  const finger = await pressFinger(page, point);
  try {
    if (holdMs > 0) await page.clock.runFor(holdMs);
  } finally {
    await finger.lift();
  }
}

export async function centerOf(locator: Locator): Promise<Point> {
  await locator.scrollIntoViewIfNeeded();
  const box = await locator.boundingBox();
  if (box === null) {
    throw new Error("element is not visible for a touch gesture");
  }
  return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
}
