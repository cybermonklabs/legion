import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { act, cleanup, render } from "@testing-library/react";
import type { ReactNode } from "react";

import { installTextLayout } from "../../__tests__/evals-fixture";
import { CONTROL_FLOOR_QUERY, SectionColumn, useSectionLayout } from "./sectionLayout";
import type { BoxLayout } from "./sectionSizes";

// What the tab's column reads for its sections' boxes (dispatch://INFRA-2918, the architect's
// (i), dispatch://INFRA-2918/comment/797ea6fe-22b8-4fa4-8614-7814688d2af0): the page's style is
// read at the first reading and again only where it can have changed, since each reading of it
// puts stand-ins in the page and recalculates its style; a notice at the width already read reads
// nothing. The column is 800 px wide, its words measured on a stubbed canvas.

/** The layout each render of the column's child saw. */
let seen: (BoxLayout | null)[];
/** The column's `ResizeObserver`'s callback, told the column's new size. */
let notify: ((width: number, height: number) => void) | undefined;
/** The listeners of the viewport's crossing of the controls' floor. */
let crossings: Set<() => void>;
/** The elements the page made since `made` was cleared, by tag. */
let made: string[];
const restores: (() => void)[] = [];

beforeEach(() => {
  seen = [];
  made = [];
  crossings = new Set();
  restores.push(installTextLayout(800));
  const observer = globalThis.ResizeObserver;
  globalThis.ResizeObserver = class {
    constructor(callback: ResizeObserverCallback) {
      notify = (width, height) =>
        callback(
          [{ contentRect: { height, width } } as unknown as ResizeObserverEntry],
          this as unknown as ResizeObserver
        );
    }
    disconnect(): void {}
    observe(): void {}
    unobserve(): void {}
  } as unknown as typeof ResizeObserver;
  const media = window.matchMedia;
  window.matchMedia = ((query: string) => ({
    addEventListener: (_: string, listener: () => void) => crossings.add(listener),
    matches: false,
    media: query,
    removeEventListener: (_: string, listener: () => void) => crossings.delete(listener),
  })) as unknown as typeof window.matchMedia;
  const create = document.createElement.bind(document);
  const creating = spyOn(document, "createElement").mockImplementation(((tag: string) => {
    made.push(tag);
    return create(tag);
  }) as typeof document.createElement);
  restores.push(() => {
    globalThis.ResizeObserver = observer;
    window.matchMedia = media;
    creating.mockRestore();
  });
});

afterEach(() => {
  cleanup();
  for (const restore of restores.splice(0).reverse()) restore();
  notify = undefined;
});

/** A box of the column: it notes the layout each of its renders sees. */
function Box(): ReactNode {
  seen.push(useSectionLayout());
  return null;
}

/** The column, read as it is first laid out; then what the page made forgotten. */
function renderColumn(): BoxLayout {
  render(
    <SectionColumn className="flex flex-col">
      <Box />
    </SectionColumn>
  );
  const first = seen.at(-1);
  if (first === undefined || first === null) throw new Error("the column gave no layout");
  made = [];
  return first;
}

/** Whether the page made a stand-in to read its style by: a control's, a face's or a canvas. */
const readStyle = () => made.some((tag) => ["button", "span", "canvas"].includes(tag));

test("a notice at the width already read reads nothing and draws nothing, whatever the column's height", () => {
  const first = renderColumn();
  expect(first.width).toBe(800);
  const renders = seen.length;
  // The observer's first notice, and each view's arrival, which grows the column.
  act(() => notify?.(800, 0));
  act(() => notify?.(800, 1200));
  act(() => notify?.(800, 2400));
  expect(readStyle()).toBe(false);
  expect(seen.length).toBe(renders);
});

test("a new width draws the boxes at it and reads no style, keeping the faces and the controls", () => {
  const first = renderColumn();
  // A scrollbar takes 15 px of the column as the page grows.
  act(() => notify?.(785, 1200));
  const next = seen.at(-1);
  expect(next?.width).toBe(785);
  expect(readStyle()).toBe(false);
  expect(next?.text).toBe(first.text);
  expect(next?.controls).toBe(first.controls);
});

test("the viewport crossing the controls' floor reads the style again", () => {
  const first = renderColumn();
  expect(crossings.size).toBe(1);
  expect(CONTROL_FLOOR_QUERY).toBe("(max-width: 1279px)");
  act(() => {
    for (const crossed of crossings) crossed();
  });
  const next = seen.at(-1);
  expect(readStyle()).toBe(true);
  expect(next?.width).toBe(800);
  expect(next?.text).not.toBe(first.text);
});

test("the style sheet's floor on the controls is the one the column listens to", async () => {
  const sheet = await Bun.file(new URL("../../styles.css", import.meta.url)).text();
  // The rule that gives every button and every checkbox label 44 px, under that media query.
  const floor = new RegExp(
    `@media ${CONTROL_FLOOR_QUERY.replace(/[()]/g, "\\$&")} \\{[^@]*button,[^@]*min-height: 44px`
  );
  expect(floor.test(sheet)).toBe(true);
});
