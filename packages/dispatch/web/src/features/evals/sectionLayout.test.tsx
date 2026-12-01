import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { act, cleanup, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { installTextLayout } from "../../__tests__/evals-fixture";
import { COMPACT_VIEWPORT_QUERY } from "../shell/useDialog";
import { SectionColumn, useSectionLayout } from "./sectionLayout";
import type { BoxLayout } from "./sectionSizes";
import { TEXT_CLASSES, type TextKind } from "./textLayout";

// What the tab's column reads for its sections' boxes (dispatch://INFRA-2918, the architect's
// (i), dispatch://INFRA-2918/comment/797ea6fe-22b8-4fa4-8614-7814688d2af0): the page's style is
// read at the first reading and again only where it can have changed, since each reading of it
// puts stand-ins in the page and recalculates its style; a notice at the width already read reads
// nothing. The column is 800 px wide, its words measured on a stubbed canvas.

/** The layout each render of the column's child saw. */
let seen: (BoxLayout | null)[];
/** The column's `ResizeObserver`'s callback, told the column's new size. */
let notify: ((width: number, height: number) => void) | undefined;
/** The listeners of each media query's change, by its query. */
let crossings: Map<string, Set<() => void>>;
/** The elements the page made since `made` was cleared, by tag. */
let made: string[];
const restores: (() => void)[] = [];

beforeEach(() => {
  seen = [];
  made = [];
  crossings = new Map();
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
  window.matchMedia = ((query: string) => {
    const listeners = crossings.get(query) ?? new Set<() => void>();
    crossings.set(query, listeners);
    return {
      addEventListener: (_: string, listener: () => void) => listeners.add(listener),
      matches: false,
      media: query,
      removeEventListener: (_: string, listener: () => void) => listeners.delete(listener),
    };
  }) as unknown as typeof window.matchMedia;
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

/** The column, mounted. */
function mountColumn(): void {
  render(
    <SectionColumn className="flex flex-col">
      <Box />
    </SectionColumn>
  );
}

/** The column, read at its observer's first notice of it 800 px wide; then what the page made
 *  forgotten. */
function renderColumn(): BoxLayout {
  mountColumn();
  act(() => notify?.(800, 0));
  const first = seen.at(-1);
  if (first === undefined || first === null) throw new Error("the column gave no layout");
  made = [];
  return first;
}

test("the first reading waits for the observer's first notice: the mount reads nothing of the page", () => {
  mountColumn();
  // Nothing read as the column mounts: no stand-in, and no layout for its boxes yet.
  expect(readStyle()).toBe(false);
  expect(seen.every((layout) => layout === null)).toBe(true);
  // The notice, after the browser's layout of the frame, says the width, which the column's own
  // box (800 px, `installTextLayout`) is not read for.
  act(() => notify?.(640, 0));
  expect(readStyle()).toBe(true);
  expect(seen.at(-1)?.width).toBe(640);
});

test("with no observer, the column is read as it mounts", () => {
  globalThis.ResizeObserver = undefined as unknown as typeof ResizeObserver;
  mountColumn();
  expect(seen.at(-1)?.width).toBe(800);
  expect(readStyle()).toBe(true);
});

test("an observer that has not reported by the end of the first frame: the column is read then", async () => {
  mountColumn();
  expect(seen.at(-1)).toBeNull();
  await waitFor(() => expect(seen.at(-1)?.width).toBe(800));
});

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
  // The column listens to the viewport crossing the shell's compact width, where the style sheet
  // sets its floor on the controls.
  const floor = crossings.get(COMPACT_VIEWPORT_QUERY);
  expect(floor?.size).toBe(1);
  act(() => {
    for (const crossed of floor ?? []) crossed();
  });
  const next = seen.at(-1);
  expect(readStyle()).toBe(true);
  expect(next?.width).toBe(800);
  expect(next?.text).not.toBe(first.text);
});

test("a face's font and letter spacing are set on its canvas once, however the faces alternate", () => {
  // Each canvas context the page makes, its font and letter spacing sets noted.
  const sets: string[] = [];
  const base = HTMLCanvasElement.prototype.getContext;
  HTMLCanvasElement.prototype.getContext = function (this: HTMLCanvasElement, ...args: unknown[]) {
    const context: unknown = Reflect.apply(base, this, args);
    if (typeof context !== "object" || context === null) return context;
    return new Proxy(context, {
      set: (target, key, value) => {
        if (key === "font" || key === "letterSpacing") sets.push(key);
        return Reflect.set(target, key, value);
      },
    });
  } as unknown as typeof base;
  restores.push(() => {
    HTMLCanvasElement.prototype.getContext = base;
  });
  const { text } = renderColumn();
  // Words of every face one after another, as a chart's figures are: a value, its label, a change.
  const kinds = Object.keys(TEXT_CLASSES) as TextKind[];
  for (let at = 0; at < 10; at += 1) {
    for (const kind of kinds) text.width(kind, `words ${kind} ${at}`);
  }
  expect(sets.filter((set) => set === "font").length).toBeLessThanOrEqual(kinds.length);
  expect(sets.filter((set) => set === "letterSpacing").length).toBeLessThanOrEqual(kinds.length);
});
