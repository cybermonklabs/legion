import { expect, type JSHandle, type Locator, type Page } from "@playwright/test";

import { gotoIssue } from "./issue-page";
import { onBody } from "./keyboard-issue";
import type { Box } from "./layout";

export async function delayFrames(page: Page, ms: number): Promise<void> {
  await page.evaluate((delay) => {
    const frame = window.requestAnimationFrame.bind(window);
    window.requestAnimationFrame = (callback) =>
      frame((time) => {
        window.setTimeout(() => callback(time), delay);
      });
  }, ms);
}

export function nextFrames(page: Page): Promise<void> {
  return page.evaluate(() => {
    const frames = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
    return frames.promise;
  });
}

export function paintedBox(target: Locator): Promise<Box | null> {
  return target.evaluate((element) => {
    const painted = Promise.withResolvers<Box | null>();
    const paint = new IntersectionObserver(([entry]) => {
      paint.disconnect();
      if (entry === undefined) return;
      const { height, width, x, y } = entry.boundingClientRect;
      painted.resolve(width === 0 && height === 0 ? null : { height, width, x, y });
    });
    paint.observe(element);
    return painted.promise;
  });
}

interface HeldAnimationFrames {
  cancelAnimationFrame: typeof cancelAnimationFrame;
  frames: Map<number, FrameRequestCallback>;
  requestAnimationFrame: typeof requestAnimationFrame;
}

const heldAnimationFramesKey = "__dispatchHeldAnimationFrames";

export async function withAnimationFramesHeld(
  page: Page,
  during: (framesHeld: () => Promise<number>) => Promise<void>
): Promise<void> {
  await page.evaluate((key) => {
    const target = window as typeof window & { [key: string]: HeldAnimationFrames | undefined };
    const frames = new Map<number, FrameRequestCallback>();
    let nextID = 0;
    target[key] = {
      cancelAnimationFrame: window.cancelAnimationFrame,
      frames,
      requestAnimationFrame: window.requestAnimationFrame,
    };
    window.requestAnimationFrame = ((callback: FrameRequestCallback) => {
      nextID += 1;
      frames.set(nextID, callback);
      return nextID;
    }) as typeof requestAnimationFrame;
    window.cancelAnimationFrame = ((frame: number) => {
      frames.delete(frame);
    }) as typeof cancelAnimationFrame;
  }, heldAnimationFramesKey);
  try {
    await during(() =>
      page.evaluate((key) => {
        const target = window as typeof window & { [key: string]: HeldAnimationFrames | undefined };
        return target[key]?.frames.size ?? 0;
      }, heldAnimationFramesKey)
    );
  } finally {
    await page.evaluate((key) => {
      const target = window as typeof window & { [key: string]: HeldAnimationFrames | undefined };
      const held = target[key];
      if (held === undefined) {
        return;
      }
      window.requestAnimationFrame = held.requestAnimationFrame;
      window.cancelAnimationFrame = held.cancelAnimationFrame;
      for (const callback of held.frames.values()) {
        held.requestAnimationFrame.call(window, callback);
      }
      delete target[key];
    }, heldAnimationFramesKey);
  }
}

export async function armScrollEnd(scroller: Locator): Promise<() => Promise<void>> {
  const armed = await scroller.evaluateHandle((element) => {
    const ended = Promise.withResolvers<void>();
    element.addEventListener("scrollend", () => ended.resolve(), { once: true });
    return { ended: ended.promise };
  });
  return () => armed.evaluate((scroll) => scroll.ended);
}

export function settledScrollTop(target: Locator | Page, stillFrames = 10): Promise<number> {
  return settledScrollProperty(target, "scrollTop", stillFrames);
}

export function settledPageHeight(page: Page): Promise<number> {
  return settledScrollProperty(page, "scrollHeight", 10);
}

function settledScrollProperty(
  target: Locator | Page,
  property: "scrollTop" | "scrollHeight",
  stillFrames: number
): Promise<number> {
  const box = "mainFrame" in target ? target.locator(":root") : target;
  return box.evaluate(
    async (node, { property, stillFrames }) => {
      let last = node[property];
      for (let still = 0, frames = 0; still < stillFrames && frames < stillFrames * 20; frames++) {
        const drawn = Promise.withResolvers<void>();
        requestAnimationFrame(() => drawn.resolve());
        setTimeout(drawn.resolve, 100);
        await drawn.promise;
        const current = node[property];
        still = current === last ? still + 1 : 0;
        last = current;
      }
      return last;
    },
    { property, stillFrames }
  );
}

export async function resizeSettled(page: Page, width: number): Promise<void> {
  await page.evaluate(async (width) => {
    const frame = () => {
      const drawn = Promise.withResolvers<void>();
      requestAnimationFrame(() => drawn.resolve());
      return drawn.promise;
    };
    for (let frames = 0; frames < 30; frames += 1) {
      await frame();
      if (window.innerWidth === width) break;
    }
    for (let frames = 0; frames < 4; frames += 1) await frame();
  }, width);
}

export interface Viewport {
  readonly height: number;
  readonly width: number;
}

export const ISSUE_PAGE_BREAKPOINTS = [761, 768, 901, 1024, 1241, 1280] as const;

export function acrossABreakpoint(from: number, to: number): boolean {
  return ISSUE_PAGE_BREAKPOINTS.some(
    (breakpoint) => Math.min(from, to) < breakpoint && breakpoint <= Math.max(from, to)
  );
}

export async function resizeTo(page: Page, size: Viewport): Promise<void> {
  await page.setViewportSize(size);
  await resizeSettled(page, size.width);
}

export async function openAt(
  page: Page,
  size: Viewport,
  path: string,
  load: boolean
): Promise<void> {
  if (!load) {
    await resizeTo(page, size);
    return;
  }
  const drawn = page.viewportSize();
  if (drawn?.height !== size.height || drawn.width !== size.width) {
    await page.goto("about:blank");
    await page.setViewportSize(size);
  }
  await gotoIssue(page, path);
}

interface ScrollOffsets {
  boxes: number[][];
  window: number[];
}

function scrollingBoxes(page: Page): Promise<JSHandle<Element[]>> {
  return page.evaluateHandle(() =>
    Array.from(document.querySelectorAll("*")).filter((element) => {
      const tall = element.scrollHeight > element.clientHeight;
      const wide = element.scrollWidth > element.clientWidth;
      if (!tall && !wide) return false;
      const style = getComputedStyle(element);
      return (tall && style.overflowY !== "visible") || (wide && style.overflowX !== "visible");
    })
  );
}

export async function scrollOffsets(page: Page): Promise<() => Promise<ScrollOffsets>> {
  const boxes = await scrollingBoxes(page);
  return () =>
    page.evaluate(
      (scrolling) => ({
        boxes: scrolling.map((box) => [box.scrollTop, box.scrollLeft]),
        window: [window.scrollX, window.scrollY],
      }),
      boxes
    );
}

async function expectFocusStaysOnBody(page: Page, landed: string): Promise<void> {
  await expect
    .poll(() => onBody(page), `the focus did not stay on the page's body as ${landed}`)
    .toBe(true);
  await nextFrames(page);
  expect(await onBody(page), `the focus left the page's body a frame after ${landed}`).toBe(true);
}

export async function expectStillOnBody(
  page: Page,
  offsets: () => Promise<ScrollOffsets>,
  before: ScrollOffsets,
  landed: string
): Promise<void> {
  await expectFocusStaysOnBody(page, landed);
  expect(await offsets(), `the page or a box in it scrolled as ${landed}`).toEqual(before);
}

interface ViewPlaces {
  across: number;
  boxes: number[][];
  inView: [string, number][];
  window: number[];
}

export async function viewPlaces(
  page: Page,
  items: string,
  name: string
): Promise<() => Promise<ViewPlaces>> {
  const held = await page.evaluateHandle(
    ({ scrolling, selector }) => {
      let box = document.querySelector(selector)?.parentElement ?? null;
      while (box !== null && !scrolling.includes(box)) box = box.parentElement;
      if (box === null) throw new Error(`no box that scrolls holds ${selector}`);
      return { box, others: scrolling.filter((element) => element !== box) };
    },
    { scrolling: await scrollingBoxes(page), selector: items }
  );
  return () =>
    page.evaluate(
      ({ scrolling, selector, attribute }) => {
        const inView: [string, number][] = [];
        const edges = scrolling.box.getBoundingClientRect();
        for (const item of scrolling.box.querySelectorAll(selector)) {
          const at = item.getBoundingClientRect();
          if (at.bottom > edges.top && at.top < edges.bottom) {
            inView.push([item.getAttribute(attribute) ?? "", Math.round(at.top - edges.top)]);
          }
        }
        return {
          across: scrolling.box.scrollLeft,
          boxes: scrolling.others.map((other) => [other.scrollTop, other.scrollLeft]),
          inView,
          window: [window.scrollX, window.scrollY],
        };
      },
      { attribute: name, scrolling: held, selector: items }
    );
}

export async function expectViewStillOnBody(
  page: Page,
  places: () => Promise<ViewPlaces>,
  before: ViewPlaces,
  landed: string
): Promise<void> {
  expect(
    before.inView.length,
    `the row compares nothing: no element stood in the box's view as \`before\` was read, so none can be seen to move as ${landed}`
  ).toBeGreaterThan(0);
  await expectFocusStaysOnBody(page, landed);
  const after = await places();
  expect(
    { across: after.across, boxes: after.boxes, window: after.window },
    `the page or a box in it scrolled as ${landed}`
  ).toEqual({ across: before.across, boxes: before.boxes, window: before.window });
  const now = new Map(after.inView);
  expect(
    before.inView.map(([item]) => [item, now.get(item)]),
    `what the reader saw in the box moved as ${landed}`
  ).toEqual(before.inView);
}
