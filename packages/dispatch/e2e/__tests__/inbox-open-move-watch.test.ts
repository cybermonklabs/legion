import { expect, test } from "bun:test";

import { watchMoves } from "../inbox-open-press-record";

interface Box {
  readonly left: number;
  readonly top: number;
  readonly width: number;
  readonly height: number;
}

/** A page as `watchMoves` reads it, on a clock the row sets: one element whose box the row moves,
 *  and the observers and listeners the watch installs, each of which the row calls as the browser
 *  would. */
function pageOf() {
  let now = 0;
  let box: Box = { height: 20, left: 0, top: 900, width: 600 };
  const element = { getBoundingClientRect: () => box };
  let crossed: (records: unknown[]) => void = () => {};
  let mutated: () => void = () => {};
  const listeners = new Map<string, (event: { target: unknown }) => void>();
  const page = {
    addEventListener: (type: string, listener: (event: { target: unknown }) => void) =>
      listeners.set(type, listener),
    cancelAnimationFrame: () => {},
    document: {
      addEventListener: (type: string, listener: (event: { target: unknown }) => void) =>
        listeners.set(type, listener),
      documentElement: {},
      removeEventListener: () => {},
    },
    IntersectionObserver: class {
      constructor(callback: (records: unknown[]) => void) {
        crossed = callback;
      }
      observe() {}
      takeRecords() {
        return [];
      }
      disconnect() {}
    },
    MutationObserver: class {
      constructor(callback: () => void) {
        mutated = callback;
      }
      observe() {}
      takeRecords() {
        return [];
      }
      disconnect() {}
    },
    Node: class {},
    performance: { now: () => now },
    removeEventListener: () => {},
    requestAnimationFrame: () => 1,
  };
  /** An intersection record of the element made at `time` with the box it has now. */
  const record = (time: number, shows: boolean) => ({
    boundingClientRect: box,
    intersectionRect: shows ? { height: 20, width: 600 } : { height: 0, width: 0 },
    isIntersecting: shows,
    target: element,
    time,
  });
  return {
    at: (time: number) => {
      now = time;
    },
    crossed: (records: unknown[]) => crossed(records),
    element,
    move: (next: Box) => {
      box = next;
    },
    mutated: () => mutated(),
    page: page as unknown as Window & typeof globalThis,
    record,
    scroll: (target: unknown) => listeners.get("scroll")?.({ target }),
    resize: () => listeners.get("resize")?.({ target: null }),
  };
}

/** The entering times a watch keeps of one element that a record at 10 ms found out of view and
 *  one at 20 ms found in view, its callback running at 30 ms, after `between` acts on the page,
 *  and those it sets aside as unsettled; `inView` is what the shared rule reads at the callback. */
function enteredAfter(between: (page: ReturnType<typeof pageOf>) => void, inView = true) {
  const page = pageOf();
  const watch = watchMoves(page.page, () => inView);
  watch.paintedOut(page.element as unknown as Element, 1);
  page.at(12);
  page.crossed([page.record(10, false)]);
  page.move({ height: 20, left: 0, top: 300, width: 600 });
  const shown = page.record(20, true);
  page.at(25);
  between(page);
  page.at(30);
  page.crossed([shown]);
  const seen = watch.stop();
  return {
    entered: seen.entered.map(({ at }) => at),
    unsettled: (seen.unsettled ?? []).map(({ at }) => at),
  };
}

test.each([
  ["nothing came between the record and its callback", () => {}, true, [20], []],
  ["the shared rule reads the element out of view at the callback", () => {}, false, [], []],
  [
    "its box moved after the record",
    (page: ReturnType<typeof pageOf>) => page.move({ height: 20, left: 0, top: 280, width: 600 }),
    true,
    [],
    [],
  ],
  [
    "a mutation came after the record",
    (page: ReturnType<typeof pageOf>) => page.mutated(),
    true,
    [],
    [20],
  ],
  [
    "a scroll of a scroller came after the record",
    (page: ReturnType<typeof pageOf>) => page.scroll({}),
    true,
    [],
    [20],
  ],
  [
    "the window was resized after the record",
    (page: ReturnType<typeof pageOf>) => page.resize(),
    true,
    [],
    [20],
  ],
] as const)(
  "an entering record counts only where it shows the element as recorded, and one a layout change came after is set aside: %s",
  (_, between, inView, entered, unsettled) => {
    expect(enteredAfter(between, inView)).toEqual({
      entered: [...entered],
      unsettled: [...unsettled],
    });
  }
);

test("a record refused for a layout move leaves a later fresh entering record to count", () => {
  const page = pageOf();
  const watch = watchMoves(page.page, () => true);
  watch.paintedOut(page.element as unknown as Element, 1);
  page.crossed([page.record(10, false)]);
  page.move({ height: 20, left: 0, top: 300, width: 600 });
  const refused = page.record(20, true);
  page.at(25);
  page.mutated();
  page.at(30);
  page.crossed([refused]);
  page.move({ height: 20, left: 0, top: 900, width: 600 });
  page.crossed([page.record(40, false)]);
  page.move({ height: 20, left: 0, top: 300, width: 600 });
  page.at(52);
  page.crossed([page.record(50, true)]);
  expect(watch.stop().entered).toEqual([{ at: 50, element: 1 }]);
});
