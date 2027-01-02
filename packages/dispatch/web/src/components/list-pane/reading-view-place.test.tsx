import { afterEach, beforeEach, expect, test } from "bun:test";
import { act, render } from "@testing-library/react";
import { useRef } from "react";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { useReadingViewPlace } from "./useInboxLayout";

const WINDOW_HEIGHT = 800;

function Page({
  columns = false,
  footShown,
  open,
}: {
  readonly columns?: boolean;
  readonly footShown?: boolean;
  readonly open: string | undefined;
}) {
  const list = useRef<HTMLUListElement>(null);
  const listScroller = useRef<HTMLDivElement>(null);
  const region = useRef<HTMLElement>(null);
  const jump = useRef<HTMLElement>(null);
  const foot = footShown === undefined ? undefined : { away: 20, ref: jump, shown: footShown };
  useReadingViewPlace({ columns, foot, list, listScroller, open, region });
  return (
    <div>
      <section ref={region}>
        <div data-testid="scroller" ref={listScroller} style={{ overflowY: "auto" }}>
          <ul aria-label="Rows" ref={list} tabIndex={-1}>
            <li data-inbox-row="a" tabIndex={-1}>
              A
            </li>
            <li data-inbox-row="b" tabIndex={-1}>
              B
            </li>
          </ul>
        </div>
        {footShown === true ? <aside ref={jump}>Jump to latest</aside> : null}
      </section>
    </div>
  );
}

function placeAt(element: Element, top: () => number, height: number): void {
  Object.defineProperty(element, "getBoundingClientRect", {
    configurable: true,
    value: () => {
      const at = top();
      return DOMRect.fromRect({ height, width: 360, x: 0, y: at });
    },
  });
}

let windowMoves: number[] = [];
const realScrollBy = window.scrollBy;
const realScrollIntoView = Element.prototype.scrollIntoView;

beforeEach(() => {
  windowMoves = [];
  window.scrollBy = ((_across: number, down: number) => {
    windowMoves.push(down);
  }) as typeof window.scrollBy;
  Element.prototype.scrollIntoView = () => {};
  Object.defineProperty(document.documentElement, "clientHeight", {
    configurable: true,
    value: WINDOW_HEIGHT,
  });
});

afterEach(() => {
  window.scrollBy = realScrollBy;
  Element.prototype.scrollIntoView = realScrollIntoView;
  Reflect.deleteProperty(document.documentElement, "clientHeight");
});

async function backFromRow(): Promise<{
  readonly grow: () => void;
  readonly moved: () => boolean;
  readonly row: HTMLElement;
  readonly unmount: () => void;
}> {
  const sizes = installResizeObserver();
  let rowTop = 100;
  const drawn = render(<Page open={undefined} />);
  const scroller = drawn.getByTestId("scroller");
  const row = drawn.container.querySelector<HTMLElement>('[data-inbox-row="b"]');
  const list = drawn.getByRole("list", { name: "Rows" });
  if (row === null) throw new Error("no row b");
  placeAt(scroller, () => 0, 700);
  placeAt(row, () => rowTop, 40);
  drawn.rerender(<Page open="b" />);
  drawn.rerender(<Page open={undefined} />);
  await act(afterFrameAndTasks);
  const listTop = scroller.scrollTop;
  const movesAtBack = windowMoves.length;
  return {
    grow: () => {
      rowTop = 900;
      sizes.resize(list);
    },
    moved: () => scroller.scrollTop !== listTop || windowMoves.length !== movesAtBack,
    row,
    unmount: () => {
      drawn.unmount();
      sizes.restore();
    },
  };
}

test("at Back the place keeper shows the opened row again while the list grows, until the reader acts or a second has passed, and never after", async () => {
  const alone = await backFromRow();
  try {
    expect(document.activeElement, "Back gave the opened row the focus").toBe(alone.row);
    alone.grow();
    expect(
      alone.moved(),
      "with no act of the reader, a list that grows moves the row back into view"
    ).toBe(true);
  } finally {
    alone.unmount();
  }

  for (const type of ["wheel", "keydown", "pointerdown", "touchstart"] as const) {
    const page = await backFromRow();
    try {
      page.row.dispatchEvent(new Event(type, { bubbles: true }));
      page.grow();
      expect(page.moved(), `after a ${type}, a list that grows moves nothing`).toBe(false);
    } finally {
      page.unmount();
    }
  }

  const late = await backFromRow();
  try {
    await act(async () => {
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, 1_050);
      await promise;
    });
    late.grow();
    expect(late.moved(), "a list that grows after the second moves nothing").toBe(false);
  } finally {
    late.unmount();
  }
});

test("when the window widens to two columns with a row open, the place keeper takes no focus and moves nothing", async () => {
  const sizes = installResizeObserver();
  const drawn = render(<Page open={undefined} />);
  try {
    const scroller = drawn.getByTestId("scroller");
    const row = drawn.container.querySelector<HTMLElement>('[data-inbox-row="b"]');
    if (row === null) throw new Error("no row b");
    placeAt(scroller, () => 0, 700);
    placeAt(row, () => 900, 40);
    drawn.rerender(<Page open="b" />);
    const listTop = scroller.scrollTop;
    drawn.rerender(<Page columns open={undefined} />);
    await act(afterFrameAndTasks);
    expect(document.activeElement, "the row does not take the focus").not.toBe(row);
    expect({ list: scroller.scrollTop, window: windowMoves }, "nothing moves").toEqual({
      list: listTop,
      window: [],
    });
  } finally {
    drawn.unmount();
    sizes.restore();
  }
});

test("a Jump to latest control that appears after the keeper has ended does not move the list", async () => {
  const drawn = render(<Page footShown={false} open={undefined} />);
  try {
    const scroller = drawn.getByTestId("scroller");
    const row = drawn.container.querySelector<HTMLElement>('[data-inbox-row="b"]');
    if (row === null) throw new Error("no row b");
    placeAt(scroller, () => 0, 700);
    placeAt(row, () => 900, 40);
    drawn.rerender(<Page footShown={false} open="b" />);
    drawn.rerender(<Page footShown={false} open={undefined} />);
    expect(
      scroller.scrollTop,
      "queue a Back correction until Jump to latest appears"
    ).toBeGreaterThan(20);
    await act(async () => {
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, 1_100);
      await promise;
    });
    const before = scroller.scrollTop;
    const moves = windowMoves.length;
    row.dispatchEvent(new Event("keydown", { bubbles: true }));
    drawn.rerender(<Page footShown open={undefined} />);
    expect(scroller.scrollTop, "Back should have stopped moving the list").toBe(before);
    expect(windowMoves).toHaveLength(moves);
  } finally {
    drawn.unmount();
  }
});
