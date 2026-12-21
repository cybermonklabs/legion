import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { type RenderResult, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";

import { nextFrame } from "../__tests__/frames";
import {
  DOCUMENT_SCROLL_ATTRIBUTE,
  type FootLayer,
  footPassNow,
  MARK_ATTRIBUTE,
  SCROLL_SETTLE_MS,
  useFootInset,
} from "./useFootInset";

// happy-dom lays nothing out and has no hit test, so the harness is the geometry. The float, in
// the foot's status layer as Pending changes is, stands 1rem above the foot of the screen, and so
// does the tall float beside it; every point of either hits the float and then the element a row
// names (`under`), and, where a row names one, an element above the float first (`over`). Each
// row gives the boxes it needs (`boxes`), by `data-testid`, each a top and a bottom edge on the
// screen, and sizes each scroll container's padding box and content (`sized`). Every other
// element has no box. happy-dom computes no initial value for `top` and `bottom`, so each sticky
// element states its own, as a browser's computed style reads them.
/** The height of each float, by its testid. */
const FLOAT_HEIGHTS: Readonly<Record<string, number>> = { float: 48, "tall-float": 96 };
const REM = 16;

/** The top and bottom edge, on the screen, of each element that has a box, by its testid, and
 *  its left and right edges where a row gives them, else 0 and 1000. */
let boxes: Record<
  string,
  { readonly top: number; readonly bottom: number; readonly left?: number; readonly right?: number }
> = {};

/** The testid of the element under every point of the float. */
let under = "";

/** The testid of an element above the float, where a row names one: at every point of it, or only
 *  at the points `overAt` lists. */
let over: string | null = null;

/** The points the element above the float covers, by their index among the nine a pass asks
 *  about (0 to 2 the top row), or every point where this is null. */
let overAt: readonly number[] | null = null;

/** Whether the hit test passes through the corners of the float, the first, third, seventh and
 *  ninth of the nine points the hook asks about in a pass, as through the corners a button's
 *  rounding leaves out. */
let corners = false;

/** How many points the hook has asked the hit test about. */
let points = 0;

let restoreRects: () => void = () => undefined;

function rect(top: number, bottom: number, left: number, right: number): DOMRect {
  return {
    bottom,
    height: bottom - top,
    left,
    right,
    toJSON: () => ({}),
    top,
    width: right - left,
    x: left,
    y: top,
  };
}

beforeEach(() => {
  boxes = {};
  under = "";
  over = null;
  overAt = null;
  corners = false;
  points = 0;
  const spy = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const name = this.getAttribute("data-testid") ?? "";
    const floatHeight = FLOAT_HEIGHTS[name];
    if (floatHeight !== undefined) {
      return rect(window.innerHeight - REM - floatHeight, window.innerHeight - REM, 600, 900);
    }
    const placed = boxes[name];
    return placed === undefined
      ? rect(0, 0, 0, 0)
      : rect(placed.top, placed.bottom, placed.left ?? 0, placed.right ?? 1000);
  });
  restoreRects = () => spy.mockRestore();
  Object.defineProperty(document, "elementsFromPoint", {
    configurable: true,
    value: () => {
      points += 1;
      const index = (points - 1) % 9;
      const above =
        over !== null && (overAt === null || overAt.includes(index))
          ? [screen.getByTestId(over)]
          : [];
      const corner = corners && [0, 2, 6, 8].includes(index);
      const float = corner ? [] : [screen.getByTestId("float")];
      return [...above, ...float, screen.getByTestId(under)];
    },
  });
});

afterEach(() => {
  restoreRects();
  Reflect.deleteProperty(document, "elementsFromPoint");
});

/** A ref that gives a scroll container a padding box `client` px tall around `scroll` px of
 *  content and padding. */
function sized(client: number, scroll: number) {
  return (element: HTMLElement | null) => {
    if (element === null) return;
    Object.defineProperties(element, {
      clientHeight: { configurable: true, get: () => client },
      scrollHeight: { configurable: true, get: () => scroll },
    });
  };
}

/** A float of the status layer, or of `layer`, while `active`, `float` or, by `testid`,
 *  `tall-float`. */
function Float({
  active = true,
  layer = "status",
  testid = "float",
}: {
  active?: boolean;
  layer?: FootLayer;
  testid?: string;
}) {
  const ref = useRef<HTMLDivElement>(null);
  useFootInset(ref, active, layer);
  return <div data-testid={testid} ref={ref} style={{ position: "fixed" }} />;
}

/** Renders `page` under the float, lets one pass run, and then runs `check`. */
async function afterAPass(page: ReactNode, check: () => void): Promise<void> {
  const view = render(
    <>
      {page}
      <Float />
    </>
  );
  try {
    await nextFrame();
    expect(points).toBeGreaterThan(0);
    check();
  } finally {
    view.unmount();
  }
}

/** The issues table's box, reaching the foot of the screen under the float and holding more rows
 *  than it shows, with its last row's first cell pinned on the left and stuck at `top`. */
function Table({ top }: { top: number | "auto" }) {
  return (
    <div data-testid="table-box" ref={sized(600, 2000)} style={{ overflowY: "auto" }}>
      <table>
        <tbody>
          <tr>
            <td data-testid="pinned" style={{ bottom: "auto", left: 0, position: "sticky", top }}>
              CORE-2
            </td>
            <td>Ship the parser</td>
          </tr>
        </tbody>
      </table>
    </div>
  );
}

test("a float over a cell sticky only on the left, in the table's last row, gives the table's box the end room", async () => {
  boxes = { "table-box": { bottom: window.innerHeight, top: 100 } };
  under = "pinned";
  await afterAPass(<Table top="auto" />, () => {
    expect(screen.getByTestId("table-box")).toHaveAttribute(MARK_ATTRIBUTE);
  });
});

test("a float over a cell stuck at the top gives no scroller further out the end room", async () => {
  boxes = { "table-box": { bottom: window.innerHeight, top: 100 } };
  under = "pinned";
  await afterAPass(<Table top={0} />, () => {
    expect(screen.getByTestId("table-box")).not.toHaveAttribute(MARK_ATTRIBUTE);
  });
});

test("a float over a column stuck at the height of the screen, whose short content does not overflow it, gives that column the end room", async () => {
  const height = window.innerHeight;
  boxes = { cards: { bottom: 300, top: 0 }, margin: { bottom: height, top: 0 } };
  under = "margin";
  await afterAPass(
    <>
      <main data-testid="main" id="main-content" {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }} />
      <aside
        data-testid="margin"
        ref={sized(height, height)}
        style={{ bottom: "auto", overflowY: "auto", position: "sticky", top: 0 }}
      >
        <div data-testid="cards">Keep alpha?</div>
      </aside>
    </>,
    () => {
      expect(screen.getByTestId("margin")).toHaveAttribute(MARK_ATTRIBUTE);
      expect(screen.getByTestId("main")).not.toHaveAttribute(MARK_ATTRIBUTE);
      expect(document.body).not.toHaveAttribute(MARK_ATTRIBUTE);
    }
  );
});

// The chord indicator shows for a second, between two keys, and its layer gives no end room: room
// that came and went with it would move content under a reader whom the browser's scroll
// anchoring holds at the end. The same float in the status layer gives main its room.
test("a float of the chord layer over main gives no end room, and the same float of the status layer does", async () => {
  boxes = { main: { bottom: window.innerHeight, top: 0 } };
  under = "main";
  for (const layer of ["chord", "status"] as const) {
    const view = render(
      <>
        <main data-testid="main" {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }} />
        <Float layer={layer} />
      </>
    );
    try {
      await nextFrame();
      if (layer === "chord") expect(screen.getByTestId("main")).not.toHaveAttribute(MARK_ATTRIBUTE);
      else expect(screen.getByTestId("main")).toHaveAttribute(MARK_ATTRIBUTE, "padding");
    } finally {
      view.unmount();
    }
  }
});

test("a float over a code block as tall as its content, whose last line ends 3px above its foot, gives the end room to main, which the document scrolls, and not to the code block", async () => {
  const height = window.innerHeight;
  boxes = {
    code: { bottom: height, top: height - 60 },
    line: { bottom: height - 3, top: height - 17 },
  };
  under = "line";
  await afterAPass(
    <main data-testid="main" id="main-content" {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}>
      <pre data-testid="code" ref={sized(60, 60)} style={{ overflowX: "auto", overflowY: "auto" }}>
        <code data-testid="line" style={{ display: "inline" }}>
          let parsed = parse(source);
        </code>
      </pre>
    </main>,
    () => {
      expect(screen.getByTestId("code")).not.toHaveAttribute(MARK_ATTRIBUTE);
      expect(screen.getByTestId("main")).toHaveAttribute(MARK_ATTRIBUTE, "padding");
    }
  );
});

test("a float over an element outside main and inside no scroller gives no element the end room, body included", async () => {
  boxes = { beside: { bottom: window.innerHeight, top: 0 } };
  under = "beside";
  await afterAPass(
    <>
      <main data-testid="main" id="main-content" {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }} />
      <div data-testid="beside">Beside the page</div>
    </>,
    () => {
      expect(screen.getByTestId("main")).not.toHaveAttribute(MARK_ATTRIBUTE);
      expect(document.body).not.toHaveAttribute(MARK_ATTRIBUTE);
    }
  );
});

// The new issue page's frame states that the document scrolls its column, the tallest child of
// the row that holds the stuck Contents pane and the column, and not `main`. A float over the
// column's last words gives that column the end room, as padding, so the column grows with it,
// the row's content box with the column, and the pane, held in that box, keeps its place at the
// end of the document's scroll; room in `main`, below the row, would carry the pane off it.
// happy-dom lays out no sticky box, so this case reads where the room goes, and the place itself
// is read in a browser (`e2e/foot-sweep.e2e.ts`, the frame's `:stuck` cells).
test("a float over the frame's column gives the end room to the column that states the document scrolls it, beside its stuck Contents pane, and none to the row or main", async () => {
  const height = window.innerHeight;
  boxes = {
    column: { bottom: height, top: 100 },
    words: { bottom: height - 10, top: height - 40 },
  };
  under = "words";
  await afterAPass(
    <main data-testid="main" id="main-content">
      <div data-testid="row" style={{ display: "flex" }}>
        <aside data-testid="contents" style={{ bottom: "auto", position: "sticky", top: 63 }} />
        <div data-testid="column" {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}>
          <p data-testid="words">The tree's last row.</p>
        </div>
      </div>
    </main>,
    () => {
      expect(screen.getByTestId("column")).toHaveAttribute(MARK_ATTRIBUTE, "padding");
      expect(screen.getByTestId("row")).not.toHaveAttribute(MARK_ATTRIBUTE);
      expect(screen.getByTestId("main")).not.toHaveAttribute(MARK_ATTRIBUTE);
      expect(document.body).not.toHaveAttribute(MARK_ATTRIBUTE);
    }
  );
});

// The end room a float gave a scroller, as the float goes. Room taken away while the reader stands
// in it shortens the scroll under them: `scrollTop` clamps, and what they read jumps by what was
// taken. So room the reader stands in stays until a scroll leaves it, and room they do not stand
// in goes at once. Each case reads the table's box at the foot of the screen, holding 2,000px of
// scroll in a 600px box. The float's band reaches 64px above the box's foot, so its end room is
// 80px, and the reader stands in it with less than 80px of the scroll left: past 1,320px. The
// tall float's band reaches 112px, so with it the room is 128px.

/** The table's box under the float, while `float`, and the tall float, while `tall`. */
function TableUnderFloats({ float, tall = false }: { float: boolean; tall?: boolean }) {
  return (
    <>
      <Table top="auto" />
      <Float active={float} />
      <Float active={tall} testid="tall-float" />
    </>
  );
}

/** Scrolls `box` to `top`, as a reader's scroll does, which the hook hears on `window`. */
function scrollBox(box: HTMLElement, top: number): void {
  box.scrollTop = top;
  window.dispatchEvent(new Event("scroll"));
}

/** Renders the table's box under the floats `floats` names, lets one pass run, and runs `read`
 *  with the box and the render; then scrolls the box to its start, out of any room, so no room
 *  outlives the case, and unmounts. */
async function withTheTable(
  floats: { float: boolean; tall?: boolean },
  read: (box: HTMLElement, view: RenderResult) => Promise<void>
): Promise<void> {
  boxes = { "table-box": { bottom: window.innerHeight, top: 100 } };
  under = "pinned";
  const view = render(<TableUnderFloats {...floats} />);
  const box = screen.getByTestId("table-box");
  try {
    await nextFrame();
    await read(box, view);
  } finally {
    scrollBox(box, 0);
    await nextFrame();
    view.unmount();
  }
}

test("a float that goes while the reader stands in the end room it gave a scroller leaves that room in place", async () => {
  await withTheTable({ float: true }, async (box, view) => {
    expect(box).toHaveAttribute(MARK_ATTRIBUTE);
    const room = box.getAttribute("style");
    expect(room).toContain("80px");
    box.scrollTop = 1400;
    view.rerender(<TableUnderFloats float={false} />);
    await nextFrame();
    expect(box).toHaveAttribute(MARK_ATTRIBUTE);
    expect(box.getAttribute("style")).toBe(room);
  });
});

test("end room kept after its float went stays through a scroll inside it, and goes at the first scroll that leaves it", async () => {
  await withTheTable({ float: true }, async (box, view) => {
    box.scrollTop = 1400;
    view.rerender(<TableUnderFloats float={false} />);
    await nextFrame();
    scrollBox(box, 1350);
    await nextFrame();
    expect(box).toHaveAttribute(MARK_ATTRIBUTE);
    scrollBox(box, 1300);
    await nextFrame();
    expect(box).not.toHaveAttribute(MARK_ATTRIBUTE);
    expect(box.getAttribute("style") ?? "").not.toContain("80px");
  });
});

test("a float that goes while the reader is out of the end room it gave takes that room at once", async () => {
  await withTheTable({ float: true }, async (box, view) => {
    expect(box).toHaveAttribute(MARK_ATTRIBUTE);
    box.scrollTop = 1300;
    view.rerender(<TableUnderFloats float={false} />);
    expect(box).not.toHaveAttribute(MARK_ATTRIBUTE);
  });
});

test("a float that goes while the reader stands in the part of the end room only it needed leaves the room whole until a scroll leaves that part", async () => {
  await withTheTable({ float: true, tall: true }, async (box, view) => {
    expect(box.getAttribute("style")).toContain("128px");
    box.scrollTop = 1400;
    view.rerender(<TableUnderFloats float />);
    await nextFrame();
    expect(box.getAttribute("style")).toContain("128px");
    scrollBox(box, 1340);
    await nextFrame();
    expect(box.getAttribute("style")).toContain("80px");
  });
});

// The document's room is padding, and a page that gives way to it rather than lengthening passes
// the clamp on to the box that grew: the issues table's box is the window less that padding. So
// the document's scroller keeps its room while a box it holds stands within it, however its own
// scroll stands. Here the float lies over a line of `main`, which the document scrolls, and the
// box beside that line holds 2,000px of scroll in a 600px box, as the table's does.

/** `main`, which the document scrolls, holding a line under the float and a box the page gives
 *  way to; the float shows while `float`. */
function PageGivingWay({ float }: { float: boolean }) {
  return (
    <>
      <main data-testid="main" id="main-content" {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}>
        <p data-testid="line">The last line of the page.</p>
        <div data-testid="given-way" ref={sized(600, 2000)} style={{ overflowY: "auto" }}>
          <p>A row of the table.</p>
        </div>
      </main>
      <Float active={float} />
    </>
  );
}

test("the document's scroller keeps its room while taking it would clamp a box the page gives way to, and loses it at the scroll that leaves that box's end", async () => {
  boxes = { line: { bottom: window.innerHeight, top: window.innerHeight - 20 } };
  under = "line";
  const view = render(<PageGivingWay float />);
  const main = screen.getByTestId("main");
  const box = screen.getByTestId("given-way");
  try {
    await nextFrame();
    expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
    expect(main.style.paddingBottom).toBe("80px");

    // The reader stands at the end of the box, which the page gave way for: the document's own
    // scroll is at its start and would clamp nothing, and the box would be clamped by 80px.
    scrollBox(box, 1400);
    view.rerender(<PageGivingWay float={false} />);
    await nextFrame();
    expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
    expect(main.style.paddingBottom).toBe("80px");

    scrollBox(box, 1300);
    await nextFrame();
    expect(main).not.toHaveAttribute(MARK_ATTRIBUTE);
    expect(main.style.paddingBottom).toBe("");
  } finally {
    scrollBox(box, 0);
    await nextFrame();
    view.unmount();
  }
});

test("footPassNow runs a foot pass immediately, releases kept room once a box leaves its end, and cancels a queued frame", async () => {
  boxes = { line: { bottom: window.innerHeight, top: window.innerHeight - 20 } };
  under = "line";
  const view = render(<PageGivingWay float />);
  const main = screen.getByTestId("main");
  const box = screen.getByTestId("given-way");
  const cancel = spyOn(window, "cancelAnimationFrame");
  try {
    await nextFrame();
    expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
    expect(main.style.paddingBottom).toBe("80px");

    scrollBox(box, 1400);
    view.rerender(<PageGivingWay float={false} />);
    await nextFrame();
    expect(main.style.paddingBottom).toBe("80px");

    // Moving the box off its end asks for the scroll's update at the next frame; `footPassNow`
    // runs the pass in its place, cancels that frame, and takes the kept room away at once in the
    // same task.
    scrollBox(box, 1300);
    expect(main.style.paddingBottom).toBe("80px");
    cancel.mockClear();
    expect(footPassNow()).toBe(true);
    expect(cancel).toHaveBeenCalledTimes(1);
    expect(main).not.toHaveAttribute(MARK_ATTRIBUTE);
    expect(main.style.paddingBottom).toBe("");
    // A second pass with nothing left to change reports false.
    expect(footPassNow()).toBe(false);
  } finally {
    cancel.mockRestore();
    scrollBox(box, 0);
    await nextFrame();
    view.unmount();
  }
});

test("footPassNow drops a float whose box is gone before its ResizeObserver runs", async () => {
  await withTheTable({ float: true }, async (box) => {
    expect(box).toHaveAttribute(MARK_ATTRIBUTE);
    expect(box.getAttribute("style")).toContain("80px");

    const float = screen.getByTestId("float");
    // The status corner stays mounted, but its last child went. No resize callback has run.
    float.getBoundingClientRect = () => new DOMRect();
    expect(box).toHaveAttribute(MARK_ATTRIBUTE);
    expect(footPassNow()).toBe(true);
    expect(box).not.toHaveAttribute(MARK_ATTRIBUTE);
    expect(box.getAttribute("style") ?? "").not.toContain("80px");
    expect(footPassNow()).toBe(false);
  });
});

// A float's `ResizeObserver` can arrive after the frame that runs the pass: the status corner's
// box went to 0 as the selection bar went, before its observer ran. A scroll's update reads every
// held float's box again before it gives any room, and runs the pass where one changed, so a
// float that lost its box gets none. The reader stays at the start of the box's scroll, out of
// any room, so room no float needs goes at that pass.

test("the frame's pass gives no end room for a float whose box went to 0 before its ResizeObserver ran, and the float beside it keeps its room", async () => {
  await withTheTable({ float: true, tall: true }, async (box) => {
    expect(box.getAttribute("style")).toContain("128px");
    // The tall float stays mounted, with no box. No resize callback has run.
    screen.getByTestId("tall-float").getBoundingClientRect = () => new DOMRect();
    const asked = points;
    scrollBox(box, 0);
    await nextFrame();
    expect(points).toBeGreaterThan(asked);
    expect(box).toHaveAttribute(MARK_ATTRIBUTE);
    expect(box.getAttribute("style")).toContain("80px");
    expect(box.getAttribute("style")).not.toContain("128px");
  });
});

// A scroll asks for no pass in its frames: its update gives the scrollers the last pass found
// their room again from their boxes, and hit-tests nothing. The pass runs once no scroll has
// arrived for `SCROLL_SETTLE_MS`, after a scroll that can move what lies under a float: the
// document's, or a box's that reaches a float. A page element a scroll moves, which publishes
// again, asks for no pass either while every float stands where it stood.

/** Past the moment a scroll settles (`SCROLL_SETTLE_MS`), and the frame of the pass it asks for. */
async function afterTheScrollSettles(): Promise<void> {
  const settled = Promise.withResolvers<void>();
  setTimeout(settled.resolve, SCROLL_SETTLE_MS + 20);
  await settled.promise;
  await nextFrame();
}

test("a scroll under a float hit-tests nothing in its frames and keeps the end room, and hit-tests the page once it settles", async () => {
  await withTheTable({ float: true }, async (box) => {
    const room = box.getAttribute("style");
    expect(room).toContain("80px");
    const asked = points;
    for (const top of [100, 200, 300]) {
      scrollBox(box, top);
      await nextFrame();
      expect(points).toBe(asked);
      expect(box).toHaveAttribute(MARK_ATTRIBUTE);
      expect(box.getAttribute("style")).toBe(room);
    }
    await afterTheScrollSettles();
    // One pass: the float's nine points.
    expect(points).toBe(asked + 9);
    expect(box.getAttribute("style")).toBe(room);
  });
});

test("a scroll that carries a scroller under a float gives it the room its foot now needs in that frame, with no hit test", async () => {
  boxes = { "table-box": { bottom: window.innerHeight - 30, top: 100 } };
  under = "pinned";
  const view = render(<TableUnderFloats float />);
  const box = screen.getByTestId("table-box");
  try {
    await nextFrame();
    // The float's band reaches 34px above the box's foot: 50px of room with the 1rem gap.
    expect(box.getAttribute("style")).toContain("50px");
    const asked = points;
    // The document's scroll carries the box down to the foot of the screen.
    boxes = { "table-box": { bottom: window.innerHeight, top: 130 } };
    window.dispatchEvent(new Event("scroll"));
    await nextFrame();
    expect(points).toBe(asked);
    expect(box.getAttribute("style")).toContain("80px");
  } finally {
    view.unmount();
  }
});

test("a scroll that brings a box of rows under a float gives it the end room once the scroll settles", async () => {
  boxes = {
    line: { bottom: window.innerHeight, top: window.innerHeight - 20 },
    rows: { bottom: window.innerHeight, top: 100 },
  };
  under = "line";
  const view = render(<PageWithReply listed />);
  const main = screen.getByTestId("main");
  const rows = screen.getByTestId("rows");
  try {
    await nextFrame();
    expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
    expect(rows).not.toHaveAttribute(MARK_ATTRIBUTE);
    // The document's scroll carries the box of rows under the float.
    under = "row";
    window.dispatchEvent(new Event("scroll"));
    await afterTheScrollSettles();
    expect(rows).toHaveAttribute(MARK_ATTRIBUTE);
    expect(main).not.toHaveAttribute(MARK_ATTRIBUTE);
  } finally {
    view.unmount();
  }
});

/** The `ResizeObserver`s made while `recordObservers` stands in for the real one, each with the
 *  elements it watches. happy-dom lays nothing out and runs no `ResizeObserver`, so a row that
 *  needs one to report hands it the change itself (`reportResize`), as a browser would. */
const observers: RecordingResizeObserver[] = [];
class RecordingResizeObserver {
  readonly targets = new Set<Element>();
  constructor(readonly callback: ResizeObserverCallback) {
    observers.push(this);
  }
  observe(target: Element) {
    this.targets.add(target);
  }
  unobserve(target: Element) {
    this.targets.delete(target);
  }
  disconnect() {
    this.targets.clear();
  }
}

/** Runs `run` with `RecordingResizeObserver` in place of the real `ResizeObserver`. */
async function recordObservers(run: () => Promise<void>): Promise<void> {
  const real = globalThis.ResizeObserver;
  observers.length = 0;
  globalThis.ResizeObserver = RecordingResizeObserver as unknown as typeof ResizeObserver;
  try {
    await run();
  } finally {
    globalThis.ResizeObserver = real;
  }
}

/** Hands each recording observer that watches one of `changed` an entry for each it watches. */
function reportResize(...changed: Element[]): void {
  for (const observer of observers) {
    const entries = [...observer.targets]
      .filter((target) => changed.includes(target))
      .map((target) => ({ target }) as ResizeObserverEntry);
    if (entries.length > 0) observer.callback(entries, observer as unknown as ResizeObserver);
  }
}

/** The Review margin beside main, with its left edge at `edge`, main ending there. */
function marginAt(edge: number): typeof boxes {
  const height = window.innerHeight;
  return {
    cards: { bottom: 300, left: edge, right: 1280, top: 0 },
    main: { bottom: height, right: edge, top: 0 },
    margin: { bottom: height, left: edge, right: 1280, top: 0 },
  };
}

/** main, which the document scrolls, and the Review margin beside it, stuck at the screen's
 *  height, with short content, under the float. */
function PageWithMargin() {
  const height = window.innerHeight;
  return (
    <>
      <main data-testid="main" id="main-content" {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }} />
      <aside
        data-testid="margin"
        ref={sized(height, height)}
        style={{ bottom: "auto", overflowY: "auto", position: "sticky", top: 0 }}
      >
        <div data-testid="cards">Keep alpha?</div>
      </aside>
      <Float />
    </>
  );
}

// A column beside the page that the reader widens - the Review margin, by its handle - comes under
// a float with no scroll, no window resize and no element that joins or leaves, and narrows the
// page's column, which the last pass found under the float. The row hands each observer that
// watches main or the margin, the two boxes that change width, the change, as a browser would at
// each frame of the drag.
test("a column beside the page that widens under a float, with no scroll, resize or element that joins, takes the end room in one pass once the drag settles", async () => {
  await recordObservers(async () => {
    // The float lies over main; the margin stands right of it.
    boxes = marginAt(960);
    under = "main";
    const view = render(<PageWithMargin />);
    const main = screen.getByTestId("main");
    const margin = screen.getByTestId("margin");
    try {
      await nextFrame();
      expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
      expect(margin).not.toHaveAttribute(MARK_ATTRIBUTE);
      const asked = points;
      // Three frames of the drag: the margin widens over the float, and main narrows.
      under = "margin";
      for (const edge of [800, 700, 576]) {
        boxes = marginAt(edge);
        reportResize(main, margin);
        await nextFrame();
        expect(points).toBe(asked);
      }
      await afterTheScrollSettles();
      // One pass: the float's nine points.
      expect(points).toBe(asked + 9);
      expect(margin).toHaveAttribute(MARK_ATTRIBUTE);
      expect(main).not.toHaveAttribute(MARK_ATTRIBUTE);
    } finally {
      view.unmount();
    }
  });
});

// A box that the last pass no longer found, and walked through no more, is watched no more: once
// the margin under the float takes the room, main, which narrows again as the reader drags on,
// asks for no pass.
test("a box the last pass no longer read asks for no pass when it changes width", async () => {
  await recordObservers(async () => {
    boxes = marginAt(960);
    under = "main";
    const view = render(<PageWithMargin />);
    const main = screen.getByTestId("main");
    const margin = screen.getByTestId("margin");
    try {
      await nextFrame();
      expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
      // A pass that finds the margin, and no longer main, under the float.
      under = "margin";
      footPassNow();
      expect(margin).toHaveAttribute(MARK_ATTRIBUTE);
      const asked = points;
      boxes = marginAt(700);
      reportResize(main);
      await afterTheScrollSettles();
      expect(points).toBe(asked);
    } finally {
      view.unmount();
    }
  });
});

// A window resize asks for its own pass, which reads the width of every box it watches before it
// writes: the change of width the browser then reports for main is one that pass already read, so
// it asks for no second pass.
test("a window resize that changes the width of a box the last pass read runs one pass, not a second once the change settles", async () => {
  await recordObservers(async () => {
    boxes = marginAt(960);
    under = "main";
    const view = render(<PageWithMargin />);
    const main = screen.getByTestId("main");
    try {
      await nextFrame();
      expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
      const asked = points;
      boxes = marginAt(800);
      window.dispatchEvent(new Event("resize"));
      await nextFrame();
      expect(points).toBe(asked + 9);
      // The browser's report of main's new width, after the frame that ran the pass.
      reportResize(main);
      await afterTheScrollSettles();
      expect(points).toBe(asked + 9);
    } finally {
      view.unmount();
    }
  });
});

// The status corner is there with no height while it shows nothing, and its width follows the
// page's region, which changes at each frame of a drag of the margin's handle: a resize of a float
// that leaves it with no height, as it had, changes nothing a pass reads, and asks for no pass.
test("a float with no height that its observer reports resized asks for no pass", async () => {
  await recordObservers(async () => {
    boxes = marginAt(960);
    under = "main";
    const view = render(
      <>
        <PageWithMargin />
        <Float testid="empty-float" />
      </>
    );
    try {
      await nextFrame();
      const asked = points;
      reportResize(screen.getByTestId("empty-float"));
      await nextFrame();
      await afterTheScrollSettles();
      expect(points).toBe(asked);
    } finally {
      view.unmount();
    }
  });
});

test("the scroll of a box that reaches no float hit-tests nothing, even once it settles", async () => {
  boxes = {
    side: { bottom: 300, top: 0 },
    "table-box": { bottom: window.innerHeight, top: 100 },
  };
  under = "pinned";
  const view = render(
    <>
      <nav data-testid="side" ref={sized(300, 1200)} style={{ overflowY: "auto" }}>
        <p>A link of the Navigation.</p>
      </nav>
      <TableUnderFloats float />
    </>
  );
  const side = screen.getByTestId("side");
  try {
    await nextFrame();
    expect(screen.getByTestId("table-box")).toHaveAttribute(MARK_ATTRIBUTE);
    const asked = points;
    side.scrollTop = 400;
    side.dispatchEvent(new Event("scroll"));
    await nextFrame();
    await afterTheScrollSettles();
    expect(points).toBe(asked);
    expect(screen.getByTestId("table-box")).toHaveAttribute(MARK_ATTRIBUTE);
  } finally {
    view.unmount();
  }
});

// A scroll brings a box that overflows under the float - a field of a handoff's JSON - and the
// reader scrolls that box on to its end at once, before the scroll settles. The pass the hook ran
// before had not read the box, so the box's own first scroll asks for one at the next frame, and
// the box takes its room then; a reader already at its end is kept at the new end, so its last
// lines come out from under the float. A box the last pass read asks for no pass at its scroll.

/** A ref like `sized` whose content grows by the end room the hook gives the box, as the spacer,
 *  or the padding, lengthens a browser's scroll: `content` px in a padding box `client` px tall. */
function sizedWithRoom(client: number, content: number) {
  return (element: HTMLElement | null) => {
    if (element === null) return;
    Object.defineProperties(element, {
      clientHeight: { configurable: true, get: () => client },
      scrollHeight: {
        configurable: true,
        get: () =>
          content +
          (Number.parseFloat(element.style.getPropertyValue("--foot-clearance")) ||
            Number.parseFloat(element.style.paddingBottom) ||
            0),
      },
    });
  };
}

/** `main`, which the document scrolls, holding a line and a field of a handoff's JSON, a box 256px
 *  tall around 320px of lines. */
function PageWithJson() {
  return (
    <>
      <main data-testid="main" id="main-content" {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}>
        <p data-testid="line">The last line of the page.</p>
        <pre data-testid="json" ref={sizedWithRoom(256, 320)} style={{ overflowY: "auto" }}>
          <code data-testid="json-line" style={{ display: "block" }}>
            {'{ "needs": ["gate"] }'}
          </code>
        </pre>
      </main>
      <Float />
    </>
  );
}

test("a box a scroll brought under a float, which the reader scrolls to its end at once, takes its end room at the next frame and keeps the reader at its new end", async () => {
  boxes = {
    json: { bottom: window.innerHeight, top: window.innerHeight - 256 },
    line: { bottom: window.innerHeight, top: window.innerHeight - 20 },
  };
  under = "line";
  const view = render(<PageWithJson />);
  const json = screen.getByTestId("json");
  try {
    await nextFrame();
    expect(json).not.toHaveAttribute(MARK_ATTRIBUTE);
    // The document's scroll carries the box under the float.
    under = "json-line";
    window.dispatchEvent(new Event("scroll"));
    await nextFrame();
    json.scrollTop = 64;
    json.dispatchEvent(new Event("scroll"));
    await nextFrame();
    expect(json).toHaveAttribute(MARK_ATTRIBUTE);
    expect(json.scrollTop).toBeGreaterThan(64);
    expect(json.scrollTop).toBe(json.scrollHeight - json.clientHeight);
  } finally {
    view.unmount();
  }
});

test("the scroll of a box the last pass walked through under a float, a scroller or not, asks for no pass", async () => {
  const height = window.innerHeight;
  boxes = { code: { bottom: height, top: height - 60 } };
  under = "code-line";
  const view = render(
    <>
      <main data-testid="main" id="main-content" {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}>
        <pre
          data-testid="code"
          ref={sized(60, 60)}
          style={{ overflowX: "auto", overflowY: "auto" }}
        >
          <code data-testid="code-line" style={{ display: "inline" }}>
            let parsed = parse(source);
          </code>
        </pre>
      </main>
      <Float />
    </>
  );
  const code = screen.getByTestId("code");
  try {
    await nextFrame();
    const asked = points;
    code.scrollLeft = 40;
    code.dispatchEvent(new Event("scroll"));
    await nextFrame();
    expect(points).toBe(asked);
  } finally {
    view.unmount();
  }
});

test("a box that reaches a float but lies under none of its points asks for one pass at its first scroll, and none at the next", async () => {
  const height = window.innerHeight;
  boxes = {
    line: { bottom: height, top: height - 20 },
    notes: { bottom: height, top: height - 200 },
  };
  under = "line";
  const view = render(
    <>
      <main data-testid="main" id="main-content" {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}>
        <p data-testid="line">The last line of the page.</p>
      </main>
      <div data-testid="notes" ref={sized(200, 400)} style={{ overflowY: "auto" }}>
        <p>A note.</p>
      </div>
      <Float />
    </>
  );
  const notes = screen.getByTestId("notes");
  try {
    await nextFrame();
    const asked = points;
    notes.scrollTop = 50;
    notes.dispatchEvent(new Event("scroll"));
    await nextFrame();
    expect(points).toBe(asked + 9);
    notes.scrollTop = 100;
    notes.dispatchEvent(new Event("scroll"));
    await nextFrame();
    expect(points).toBe(asked + 9);
  } finally {
    view.unmount();
  }
});

// The reader scrolls the box to its end and then, at once, wheels the page. From then on the page
// carries the box, and room the box gains on the way moves nothing in it: only the box's own
// scroll, while it is the latest that moved the box, keeps the reader at the box's new end.

test("a scroll of the document after the reader scrolled a box to its end moves nothing in the box as the page carries it toward the foot", async () => {
  boxes = { json: { bottom: window.innerHeight - 30, top: window.innerHeight - 286 } };
  under = "json-line";
  const view = render(<PageWithJson />);
  const json = screen.getByTestId("json");
  try {
    await nextFrame();
    // The float's band reaches 34px above the box's foot: 50px of room with the 1rem gap.
    expect(json.getAttribute("style")).toContain("50px");
    const end = json.scrollHeight - json.clientHeight;
    json.scrollTop = end;
    json.dispatchEvent(new Event("scroll"));
    await nextFrame();
    expect(json.scrollTop).toBe(end);
    // The document's scroll carries the box down to the foot of the screen: it needs 80px now.
    boxes = { json: { bottom: window.innerHeight, top: window.innerHeight - 256 } };
    document.dispatchEvent(new Event("scroll"));
    await nextFrame();
    expect(json.getAttribute("style")).toContain("80px");
    expect(json.scrollTop).toBe(end);
  } finally {
    view.unmount();
  }
});

test("the pass once a scroll of the document settles gives a box the reader scrolled to its end before that its room, and leaves the box where the reader left it", async () => {
  boxes = {
    json: { bottom: 300, top: 44 },
    line: { bottom: window.innerHeight, top: window.innerHeight - 20 },
  };
  under = "line";
  const view = render(<PageWithJson />);
  const json = screen.getByTestId("json");
  try {
    await nextFrame();
    // The reader scrolls the box, away from the float, to its end.
    json.scrollTop = 64;
    json.dispatchEvent(new Event("scroll"));
    await nextFrame();
    // Then the document's scroll carries the box under the float.
    boxes = {
      json: { bottom: window.innerHeight, top: window.innerHeight - 256 },
      line: { bottom: window.innerHeight, top: window.innerHeight - 20 },
    };
    under = "json-line";
    document.dispatchEvent(new Event("scroll"));
    await afterTheScrollSettles();
    expect(json).toHaveAttribute(MARK_ATTRIBUTE);
    expect(json.scrollTop).toBe(64);
  } finally {
    view.unmount();
  }
});

// A scroller nested in a held box - a code block scrolled sideways inside the margin sheet, the
// held box - moves only its own content, so the box's own scroll is still the reader's latest move
// of the box: the box stays held, and room it gains keeps the reader at its new end. Only a scroll
// of what holds the box, here the document, lets it go.
test("a scroll of a scroller nested in a held box keeps the box held, and a scroll of the document after it lets the box go", async () => {
  boxes = { json: { bottom: window.innerHeight - 60, top: window.innerHeight - 316 } };
  under = "json-line";
  const view = render(
    <>
      <main data-testid="main" id="main-content" {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}>
        <pre data-testid="json" ref={sizedWithRoom(256, 320)} style={{ overflowY: "auto" }}>
          <code
            data-testid="code"
            ref={sized(40, 40)}
            style={{ display: "block", overflowX: "auto", overflowY: "auto" }}
          >
            <span data-testid="json-line">{'{ "needs": ["gate"] }'}</span>
          </code>
        </pre>
      </main>
      <Float />
    </>
  );
  const json = screen.getByTestId("json");
  const code = screen.getByTestId("code");
  try {
    await nextFrame();
    // The float's band reaches 4px above the box's foot: 20px of room with the 1rem gap.
    expect(json.getAttribute("style")).toContain("20px");
    json.scrollTop = json.scrollHeight - json.clientHeight;
    json.dispatchEvent(new Event("scroll"));
    await nextFrame();
    // The box's foot comes down 30px with no scroll of what holds it, and the code block in it
    // scrolls sideways: the box needs 50px, and the reader stays at its new end.
    boxes = { json: { bottom: window.innerHeight - 30, top: window.innerHeight - 286 } };
    code.scrollLeft = 40;
    code.dispatchEvent(new Event("scroll"));
    await nextFrame();
    expect(json.getAttribute("style")).toContain("50px");
    const end = json.scrollHeight - json.clientHeight;
    expect(json.scrollTop).toBe(end);
    // The document's scroll carries the box down to the foot of the screen: it needs 80px now,
    // and the reader stays where they were.
    boxes = { json: { bottom: window.innerHeight, top: window.innerHeight - 256 } };
    document.dispatchEvent(new Event("scroll"));
    await nextFrame();
    expect(json.getAttribute("style")).toContain("80px");
    expect(json.scrollTop).toBe(end);
  } finally {
    view.unmount();
  }
});

/** A page element in the page's flow, not fixed, so a scroll of the document moves it, as one
 *  moves the Agents page's broadcast composer at the end of its list. */
function FlowingPageElement() {
  const ref = useRef<HTMLDivElement>(null);
  useFootInset(ref, true, "page");
  return <div data-testid="flowing" ref={ref} />;
}

test("a scroll that moves a page element and leaves every float where it stood hit-tests nothing in its frames", async () => {
  boxes = {
    flowing: { bottom: 260, top: 200 },
    "table-box": { bottom: window.innerHeight, top: 100 },
  };
  under = "pinned";
  const view = render(
    <>
      <FlowingPageElement />
      <TableUnderFloats float />
    </>
  );
  try {
    await nextFrame();
    await nextFrame();
    expect(screen.getByTestId("table-box")).toHaveAttribute(MARK_ATTRIBUTE);
    const asked = points;
    for (const top of [180, 160, 140]) {
      boxes = { ...boxes, flowing: { bottom: top + 60, top } };
      // The document's scroll, which holds the page element: its measure runs at the next frame
      // and publishes, and what that asks for runs at the frame after.
      document.dispatchEvent(new Event("scroll"));
      await nextFrame();
      await nextFrame();
      expect(points).toBe(asked);
    }
  } finally {
    view.unmount();
  }
});

// A `<textarea>` draws no `::after`, so the spacer never lands in it. Here the reply box's lines
// overflow it by 2px under the float. The walk passes it by to `main`, which the document
// scrolls, and a pass with nothing changed writes no mark.
test("a float over a reply box whose lines overflow it marks no form control, gives main the end room, and a pass with nothing changed writes no mark", async () => {
  const height = window.innerHeight;
  boxes = { reply: { bottom: height, top: height - 517 } };
  under = "reply";
  const view = render(
    <>
      <main data-testid="main" id="main-content" {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}>
        <textarea
          aria-label="Reply"
          data-testid="reply"
          defaultValue={"line 1\nline 2"}
          ref={sized(517, 519)}
          style={{ display: "block", overflowY: "auto" }}
        />
      </main>
      <Float />
    </>
  );
  const main = screen.getByTestId("main");
  const reply = screen.getByTestId("reply");
  const writes: MutationRecord[] = [];
  const watch = new MutationObserver((records) => writes.push(...records));
  try {
    await nextFrame();
    expect(reply).not.toHaveAttribute(MARK_ATTRIBUTE);
    expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
    watch.observe(document.body, { attributes: true, subtree: true });
    expect(footPassNow()).toBe(false);
    expect(footPassNow()).toBe(false);
    expect(reply).not.toHaveAttribute(MARK_ATTRIBUTE);
    await Promise.resolve();
    expect(writes.map((record) => record.attributeName)).toEqual([]);
  } finally {
    watch.disconnect();
    view.unmount();
  }
});

// Another layer over the float: the Review sheet, a modal dialog over the page, over `Jump to
// latest`, a button whose rounding leaves its four corner points out of the hit test. At each of
// its other points an element of the sheet stands above the button, so the button lies under the
// sheet whole and gives no scroller room, at its corners neither. With nothing above it, the
// button over the same sheet gives the sheet its room, its corners included.
test("a float another layer covers wherever it is hit gives that layer no end room, at its corners neither, and the float over it uncovered does", async () => {
  boxes = { sheet: { bottom: window.innerHeight, top: 100 } };
  const view = render(
    <>
      <main data-testid="main" id="main-content" {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}>
        <p data-testid="line">The last line of the page.</p>
      </main>
      <aside
        aria-modal="true"
        data-testid="sheet"
        ref={sized(600, 2000)}
        role="dialog"
        style={{ overflowY: "auto", position: "fixed" }}
      >
        <article data-testid="card">A comment of the margin.</article>
      </aside>
      <Float />
    </>
  );
  const sheet = screen.getByTestId("sheet");
  const main = screen.getByTestId("main");
  try {
    corners = true;
    over = "card";
    under = "line";
    footPassNow();
    expect(sheet).not.toHaveAttribute(MARK_ATTRIBUTE);
    expect(main).not.toHaveAttribute(MARK_ATTRIBUTE);
    over = null;
    under = "card";
    footPassNow();
    expect(sheet).toHaveAttribute(MARK_ATTRIBUTE);
  } finally {
    view.unmount();
  }
});

// A layer that covers only part of a float, as a tooltip over the top of `Jump to latest`: the
// points it covers count for nothing, so the layer gets no room for the float, and the points it
// leaves uncovered still give the scroller under them its room.
test("a float another layer covers at some points gives no room for those points and keeps the room of the rest", () => {
  boxes = { sheet: { bottom: window.innerHeight, top: 100 } };
  const view = render(
    <>
      <main data-testid="main" id="main-content" {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}>
        <p data-testid="line">The last line of the page.</p>
      </main>
      <aside
        data-testid="sheet"
        ref={sized(600, 2000)}
        style={{ overflowY: "auto", position: "fixed" }}
      >
        <article data-testid="card">A comment of the margin.</article>
      </aside>
      <Float />
    </>
  );
  try {
    over = "card";
    overAt = [0, 1, 2];
    under = "line";
    footPassNow();
    expect(screen.getByTestId("main")).toHaveAttribute(MARK_ATTRIBUTE, "padding");
    expect(screen.getByTestId("sheet")).not.toHaveAttribute(MARK_ATTRIBUTE);
  } finally {
    view.unmount();
  }
});

// What wakes a pass between scrolls: elements that join or leave the page. A reply box whose text
// React holds, as a composer's is, replaces its own text node at each keystroke, since React
// writes the box's default value; that adds and removes no element and moves nothing under a
// float, so it asks for no pass and runs no hit test. A box of rows that joins the page under the
// float does ask for one. Two frames follow the last change: the test asks for its next frame
// before the observer's microtask asks for the pass's frame, so the pass runs in the second.

/** `main`, which the document scrolls, holding a line under the float, a reply box whose text
 *  React holds and, while `listed`, a box of rows that scrolls. */
function PageWithReply({ listed = false }: { listed?: boolean }) {
  const [text, setText] = useState("");
  return (
    <>
      <main data-testid="main" id="main-content" {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}>
        <p data-testid="line">The last line of the page.</p>
        {listed ? (
          <div data-testid="rows" ref={sized(600, 2000)} style={{ overflowY: "auto" }}>
            <p data-testid="row">A row.</p>
          </div>
        ) : null}
        <textarea
          aria-label="Reply"
          onChange={(event) => setText(event.target.value)}
          value={text}
        />
      </main>
      <Float />
    </>
  );
}

/** Two frames: the one the observer's call asks for, and one after it. */
async function afterTheObserver(): Promise<void> {
  await nextFrame();
  await nextFrame();
}

test("keystrokes in a reply box whose text React holds run no hit test, and the end room stays", async () => {
  const user = userEvent.setup();
  boxes = { line: { bottom: window.innerHeight, top: window.innerHeight - 20 } };
  under = "line";
  const view = render(<PageWithReply />);
  const main = screen.getByTestId("main");
  const reply = screen.getByRole("textbox", { name: "Reply" });
  const swaps: MutationRecord[] = [];
  const watch = new MutationObserver((records) => swaps.push(...records));
  watch.observe(reply, { childList: true });
  try {
    await nextFrame();
    expect(main.style.paddingBottom).toBe("80px");
    const asked = points;
    await user.type(reply, "The");
    await afterTheObserver();
    expect(reply).toHaveValue("The");
    // Each keystroke swapped the box's text node, as the hook's observer over `body` hears it.
    expect(swaps.length).toBeGreaterThanOrEqual(3);
    expect(points).toBe(asked);
    expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
    expect(main.style.paddingBottom).toBe("80px");
  } finally {
    watch.disconnect();
    view.unmount();
  }
});

test("a box of rows that joins the page under a float asks for a pass, which gives it the end room", async () => {
  boxes = {
    line: { bottom: window.innerHeight, top: window.innerHeight - 20 },
    rows: { bottom: window.innerHeight, top: 100 },
  };
  under = "line";
  const view = render(<PageWithReply />);
  const main = screen.getByTestId("main");
  try {
    await nextFrame();
    expect(main.style.paddingBottom).toBe("80px");
    const asked = points;
    under = "row";
    view.rerender(<PageWithReply listed />);
    await afterTheObserver();
    expect(points).toBeGreaterThan(asked);
    expect(screen.getByTestId("rows")).toHaveAttribute(MARK_ATTRIBUTE);
    expect(main).not.toHaveAttribute(MARK_ATTRIBUTE);
  } finally {
    view.unmount();
  }
});

/** The property the two page elements of the case below write (`topProperty`). */
const TEST_TOP_PROPERTY = "--test-foot-top";

/** A page element fixed at the foot of the screen, by `testid`, that writes `TEST_TOP_PROPERTY`
 *  while `active`, as a selection bar writes `SELECTION_BAR_TOP_PROPERTY`. */
function TopWriter({ active, testid }: { active: boolean; testid: string }) {
  const ref = useRef<HTMLDivElement>(null);
  useFootInset(ref, active, "page", TEST_TOP_PROPERTY);
  return <div data-testid={testid} ref={ref} style={{ position: "fixed" }} />;
}

// Two page elements write the same `topProperty`, whose writers the hook holds as a set
// (`writeTop`). The property holds the higher band of the two; the higher one going leaves it at
// the other's band rather than unset under the bar that stays; and it is unset once neither
// counts.
test("two page elements that write the same topProperty leave it at the higher band, at the other's when the higher one goes, and unset when both go", () => {
  const screenFoot = window.innerHeight;
  boxes = {
    higher: { bottom: screenFoot - 16, top: screenFoot - 140 },
    lower: { bottom: screenFoot - 16, top: screenFoot - 76 },
  };
  const property = () => document.documentElement.style.getPropertyValue(TEST_TOP_PROPERTY);
  const page = (higher: boolean, lower: boolean) => (
    <>
      <TopWriter active={lower} testid="lower" />
      <TopWriter active={higher} testid="higher" />
    </>
  );
  const view = render(page(true, true));
  try {
    const read: Record<string, string> = { "both stand": property() };
    view.rerender(page(false, true));
    read["the higher one gone"] = property();
    view.rerender(page(true, true));
    view.rerender(page(true, false));
    read["the lower one gone"] = property();
    view.rerender(page(false, false));
    read["both gone"] = property();
    expect(read).toEqual({
      "both gone": "",
      "both stand": "140px",
      "the higher one gone": "76px",
      "the lower one gone": "140px",
    });
  } finally {
    view.unmount();
  }
});
