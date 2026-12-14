import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { type RenderResult, render, screen } from "@testing-library/react";
import { type ReactNode, useRef } from "react";

import { nextFrame } from "../__tests__/frames";
import {
  CLEARANCE_PROPERTY,
  DOCUMENT_SCROLL_ATTRIBUTE,
  FOOT_SCROLL_PADDING_PROPERTY,
  footPassNow,
  MARK_ATTRIBUTE,
  useFootInset,
} from "./useFootInset";

// happy-dom lays nothing out and has no hit test, so the harness is the geometry. The float, in
// the foot's status layer as Pending changes is, stands 1rem above the foot of the screen, and so
// does the tall float beside it; every point of either hits the float and then the element a row
// names (`under`). Each row gives the boxes it needs (`boxes`), by `data-testid`, each a top and a
// bottom edge on the screen, and sizes each scroll container's padding box and content (`sized`).
// Every other element has no box. happy-dom computes no initial value for `top` and `bottom`, so
// each sticky element states its own, as a browser's computed style reads them.
/** The height of each float, by its testid. */
const FLOAT_HEIGHTS: Readonly<Record<string, number>> = { float: 48, "tall-float": 96 };
const REM = 16;

/** The top and bottom edge, on the screen, of each element that has a box, by its testid. */
let boxes: Record<string, { readonly top: number; readonly bottom: number }> = {};

/** The testid of the element under every point of the float. */
let under = "";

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
    return placed === undefined ? rect(0, 0, 0, 0) : rect(placed.top, placed.bottom, 0, 1000);
  });
  restoreRects = () => spy.mockRestore();
  Object.defineProperty(document, "elementsFromPoint", {
    configurable: true,
    value: () => {
      points += 1;
      return [screen.getByTestId("float"), screen.getByTestId(under)];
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

/** A float of the status layer while `active`, `float` or, by `testid`, `tall-float`. */
function Float({ active = true, testid = "float" }: { active?: boolean; testid?: string }) {
  const ref = useRef<HTMLDivElement>(null);
  useFootInset(ref, active, "status");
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

    // Moving the box off its end asks for a pass at the next frame; `footPassNow` cancels that
    // frame and takes the kept room away at once in the same task.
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
// box went to 0 as the selection bar went, before its observer ran. The frame's pass reads every
// held float's box again before it gives any room, so a float that lost its box gets none, and a
// float whose box stands as it was gets the room it had. The reader stays at the start of the
// box's scroll, out of any room, so room no float needs goes at that pass.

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

test("the frame's pass gives a float whose box stands as it was the same end room as before", async () => {
  await withTheTable({ float: true }, async (box) => {
    const room = box.getAttribute("style");
    expect(room).toContain("80px");
    const asked = points;
    scrollBox(box, 0);
    await nextFrame();
    expect(points).toBeGreaterThan(asked);
    expect(box).toHaveAttribute(MARK_ATTRIBUTE);
    expect(box.getAttribute("style")).toBe(room);
  });
});

// A mark gives its scroller a bottom scroll padding with its end room. End room lets the last
// content scroll clear of the floats, but the browser's focus scroll moves a scroller only for a
// control outside its scrollport less that padding: from `xl` up the Conversation's `Jump to
// latest` stands over the Review margin's column, and a control the reader tabbed to there, in
// the column's scrollport, stayed wholly under it. The padding reaches from the lower edge of the
// scrollport to 1rem above the floats found over it. The float's band reaches 64px up from the
// screen's bottom edge, so a scroller whose lower edge is that edge takes 80px.

/** The scroll padding the document element holds for the document's scroller. */
function documentScrollPadding(): string {
  return document.documentElement.style.getPropertyValue(FOOT_SCROLL_PADDING_PROPERTY);
}

test("a float over a column stuck at the height of the screen gives the column a bottom scroll padding to 1rem above the float, which goes with its mark", async () => {
  const height = window.innerHeight;
  boxes = { cards: { bottom: 300, top: 0 }, margin: { bottom: height, top: 0 } };
  under = "margin";
  const page = (float: boolean) => (
    <>
      <aside
        data-testid="margin"
        ref={sized(height, height)}
        style={{ bottom: "auto", overflowY: "auto", position: "sticky", top: 0 }}
      >
        <div data-testid="cards">Keep alpha?</div>
      </aside>
      <Float active={float} />
    </>
  );
  const view = render(page(true));
  try {
    await nextFrame();
    const margin = screen.getByTestId("margin");
    expect(margin).toHaveAttribute(MARK_ATTRIBUTE);
    expect(margin.style.getPropertyValue("scroll-padding-bottom")).toBe("80px");
    expect(documentScrollPadding()).toBe("");
    view.rerender(page(false));
    expect(margin).not.toHaveAttribute(MARK_ATTRIBUTE);
    expect(margin.style.getPropertyValue("scroll-padding-bottom")).toBe("");
  } finally {
    view.unmount();
  }
});

// A box whose lower edge lies below the screen has its foot at the screen's edge, so its
// clearance, and its end room, leave out the part below. Its scroll padding is measured from the
// lower edge of its scrollport, so it counts that part too: 200px below and 80px above is 280px.
// The end room is read whichever way the box takes it.
test("a scroller whose lower edge lies below the screen takes a scroll padding of its clearance and the part below the screen", async () => {
  boxes = { "table-box": { bottom: window.innerHeight + 200, top: 100 } };
  under = "pinned";
  await afterAPass(<Table top="auto" />, () => {
    const { style } = screen.getByTestId("table-box");
    expect({
      room: style.getPropertyValue(CLEARANCE_PROPERTY) || style.paddingBottom,
      scroll: style.getPropertyValue("scroll-padding-bottom"),
    }).toEqual({ room: "80px", scroll: "280px" });
  });
});

// The document element scrolls the content of the element that states the document scrolls it,
// so a scroll padding on `main` would hold nothing back: the document's scroller's goes on the
// document element, which the root's `scroll-padding-bottom` rules read (`styles.css`).
test("a float over a line of main gives the document element the scroll padding, and main none, and takes it away with main's mark", async () => {
  boxes = { line: { bottom: window.innerHeight, top: window.innerHeight - 20 } };
  under = "line";
  const view = render(<PageGivingWay float />);
  const main = screen.getByTestId("main");
  try {
    await nextFrame();
    expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
    expect(documentScrollPadding()).toBe("80px");
    expect(main.style.getPropertyValue("scroll-padding-bottom")).toBe("");
    view.rerender(<PageGivingWay float={false} />);
    expect(main).not.toHaveAttribute(MARK_ATTRIBUTE);
    expect(documentScrollPadding()).toBe("");
  } finally {
    view.unmount();
  }
});

/** The new issue page's frame column, a column flexbox the document scrolls, ending with the box
 *  to write in, sticky to its foot at `order: 1` (`slots/foot.tsx`), an element of the foot's
 *  page layer. */
function FrameColumnWithBox() {
  const box = useRef<HTMLElement>(null);
  useFootInset(box, true, "page");
  return (
    <div
      data-testid="column"
      style={{ display: "flex", flexDirection: "column" }}
      {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}
    >
      <p data-testid="row">The outline's last row.</p>
      <section
        data-testid="foot-box"
        ref={box}
        style={{ bottom: 0, order: 1, position: "sticky", top: "auto" }}
      />
    </div>
  );
}

// The box stands 0-56px up from the screen's bottom edge and the float rides 1rem above it, at
// 72-120px. The column's room goes above the box, 1rem above the float less the box's top, 80px;
// the scroll padding reaches from the screen's bottom edge, past the box, to 1rem above the
// float: 136px.
test("a float over the frame's column above its box sticky to the foot gives the document element a scroll padding past the box to 1rem above the float", async () => {
  boxes = { "foot-box": { bottom: window.innerHeight, top: window.innerHeight - 56 } };
  under = "row";
  await afterAPass(<FrameColumnWithBox />, () => {
    const column = screen.getByTestId("column");
    expect(column).toHaveAttribute(MARK_ATTRIBUTE, "after");
    expect(column.style.getPropertyValue(CLEARANCE_PROPERTY)).toBe("80px");
    expect(column.style.getPropertyValue("scroll-padding-bottom")).toBe("");
    expect(documentScrollPadding()).toBe("136px");
  });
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

test("a shared topProperty follows the surviving compact publisher when its wrapper loses its box", () => {
  const foot = window.innerHeight;
  boxes = {
    higher: { bottom: foot, top: foot - 240 },
    lower: { bottom: foot, top: foot - 160 },
  };
  const view = render(
    <>
      <TopWriter active testid="higher" />
      <TopWriter active testid="lower" />
    </>
  );
  const property = () => document.documentElement.style.getPropertyValue(TEST_TOP_PROPERTY);
  try {
    expect(property()).toBe("240px");
    boxes.higher = { bottom: 0, top: 0 };
    window.dispatchEvent(new Event("resize"));
    expect(property()).toBe("160px");
    view.rerender(
      <>
        <TopWriter active={false} testid="higher" />
        <TopWriter active testid="lower" />
      </>
    );
    expect(property()).toBe("160px");
    view.unmount();
    expect(property()).toBe("");
  } finally {
    view.unmount();
  }
});
