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

const FLOAT_HEIGHTS: Readonly<Record<string, number>> = { float: 48, "tall-float": 96 };
const REM = 16;

let boxes: Record<
  string,
  { readonly top: number; readonly bottom: number; readonly left?: number; readonly right?: number }
> = {};

let under = "";

let over: string | null = null;

let overAt: readonly number[] | null = null;

let corners = false;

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

function sized(client: number, scroll: number) {
  return (element: HTMLElement | null) => {
    if (element === null) return;
    Object.defineProperties(element, {
      clientHeight: { configurable: true, get: () => client },
      scrollHeight: { configurable: true, get: () => scroll },
    });
  };
}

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

function TableUnderFloats({ float, tall = false }: { float: boolean; tall?: boolean }) {
  return (
    <>
      <Table top="auto" />
      <Float active={float} />
      <Float active={tall} testid="tall-float" />
    </>
  );
}

function scrollBox(box: HTMLElement, top: number): void {
  box.scrollTop = top;
  window.dispatchEvent(new Event("scroll"));
}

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

    scrollBox(box, 1300);
    expect(main.style.paddingBottom).toBe("80px");
    cancel.mockClear();
    expect(footPassNow()).toBe(true);
    expect(cancel).toHaveBeenCalledTimes(1);
    expect(main).not.toHaveAttribute(MARK_ATTRIBUTE);
    expect(main.style.paddingBottom).toBe("");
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
    float.getBoundingClientRect = () => new DOMRect();
    expect(box).toHaveAttribute(MARK_ATTRIBUTE);
    expect(footPassNow()).toBe(true);
    expect(box).not.toHaveAttribute(MARK_ATTRIBUTE);
    expect(box.getAttribute("style") ?? "").not.toContain("80px");
    expect(footPassNow()).toBe(false);
  });
});

test("the frame's pass gives no end room for a float whose box went to 0 before its ResizeObserver ran, and the float beside it keeps its room", async () => {
  await withTheTable({ float: true, tall: true }, async (box) => {
    expect(box.getAttribute("style")).toContain("128px");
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
    expect(box.getAttribute("style")).toContain("50px");
    const asked = points;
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
    under = "row";
    window.dispatchEvent(new Event("scroll"));
    await afterTheScrollSettles();
    expect(rows).toHaveAttribute(MARK_ATTRIBUTE);
    expect(main).not.toHaveAttribute(MARK_ATTRIBUTE);
  } finally {
    view.unmount();
  }
});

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

function reportResize(...changed: Element[]): void {
  for (const observer of observers) {
    const entries = [...observer.targets]
      .filter((target) => changed.includes(target))
      .map((target) => ({ target }) as ResizeObserverEntry);
    if (entries.length > 0) observer.callback(entries, observer as unknown as ResizeObserver);
  }
}

function marginAt(edge: number): typeof boxes {
  const height = window.innerHeight;
  return {
    cards: { bottom: 300, left: edge, right: 1280, top: 0 },
    main: { bottom: height, right: edge, top: 0 },
    margin: { bottom: height, left: edge, right: 1280, top: 0 },
  };
}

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

test("a column beside the page that widens under a float, with no scroll, resize or element that joins, takes the end room in one pass once the drag settles", async () => {
  await recordObservers(async () => {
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
      under = "margin";
      for (const edge of [800, 700, 576]) {
        boxes = marginAt(edge);
        reportResize(main, margin);
        await nextFrame();
        expect(points).toBe(asked);
      }
      await afterTheScrollSettles();
      expect(points).toBe(asked + 9);
      expect(margin).toHaveAttribute(MARK_ATTRIBUTE);
      expect(main).not.toHaveAttribute(MARK_ATTRIBUTE);
    } finally {
      view.unmount();
    }
  });
});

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
      reportResize(main);
      await afterTheScrollSettles();
      expect(points).toBe(asked + 9);
    } finally {
      view.unmount();
    }
  });
});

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

test("a scroll of the document after the reader scrolled a box to its end moves nothing in the box as the page carries it toward the foot", async () => {
  boxes = { json: { bottom: window.innerHeight - 30, top: window.innerHeight - 286 } };
  under = "json-line";
  const view = render(<PageWithJson />);
  const json = screen.getByTestId("json");
  try {
    await nextFrame();
    expect(json.getAttribute("style")).toContain("50px");
    const end = json.scrollHeight - json.clientHeight;
    json.scrollTop = end;
    json.dispatchEvent(new Event("scroll"));
    await nextFrame();
    expect(json.scrollTop).toBe(end);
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
    json.scrollTop = 64;
    json.dispatchEvent(new Event("scroll"));
    await nextFrame();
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
    expect(json.getAttribute("style")).toContain("20px");
    json.scrollTop = json.scrollHeight - json.clientHeight;
    json.dispatchEvent(new Event("scroll"));
    await nextFrame();
    boxes = { json: { bottom: window.innerHeight - 30, top: window.innerHeight - 286 } };
    code.scrollLeft = 40;
    code.dispatchEvent(new Event("scroll"));
    await nextFrame();
    expect(json.getAttribute("style")).toContain("50px");
    const end = json.scrollHeight - json.clientHeight;
    expect(json.scrollTop).toBe(end);
    boxes = { json: { bottom: window.innerHeight, top: window.innerHeight - 256 } };
    document.dispatchEvent(new Event("scroll"));
    await nextFrame();
    expect(json.getAttribute("style")).toContain("80px");
    expect(json.scrollTop).toBe(end);
  } finally {
    view.unmount();
  }
});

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
      document.dispatchEvent(new Event("scroll"));
      await nextFrame();
      await nextFrame();
      expect(points).toBe(asked);
    }
  } finally {
    view.unmount();
  }
});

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

const TEST_TOP_PROPERTY = "--test-foot-top";

function TopWriter({ active, testid }: { active: boolean; testid: string }) {
  const ref = useRef<HTMLDivElement>(null);
  useFootInset(ref, active, "page", TEST_TOP_PROPERTY);
  return <div data-testid={testid} ref={ref} style={{ position: "fixed" }} />;
}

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
