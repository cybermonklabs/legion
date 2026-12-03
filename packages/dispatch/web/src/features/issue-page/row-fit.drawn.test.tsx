import { expect, spyOn, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useLayoutEffect, useRef, useState } from "react";

import { installResizeObserver } from "../../__tests__/scroll-box";
import { DETAILS_ATTRIBUTE, MarginSlotProvider } from "./margin-slot";
import { ROW_CONTROL_ATTRIBUTE, ROW_MORE_ATTRIBUTE, useRowFit } from "./row-fit";

/**
 * When the view row's fit (`useRowFit`) reads the row's box. Each read lays the page out again,
 * so the row is measured as its `ResizeObserver` calls it back, and never on a draw of the row
 * that changes nothing the observer watches, as each row the outline mounts draws the view row
 * again: a profile of an issue's cold load spent 8.4 s in those reads.
 */

/** The mark of the view row's own element in this file, by which its box is laid out and read. */
const VIEW_ROW = "data-view-row";

/** A view row as `IssuePresets` draws one from 1280 px: a toolbar of two toggles, then More's
 *  box. `onDrawn` is called after each commit that draws it. */
function ViewRow({ onDrawn }: { onDrawn: () => void }): ReactNode {
  const row = useRef<HTMLDivElement>(null);
  useRowFit(row, []);
  useLayoutEffect(() => onDrawn());
  return (
    <div ref={row} {...{ [VIEW_ROW]: "" }}>
      <div role="toolbar">
        <button type="button" {...{ [ROW_CONTROL_ATTRIBUTE]: "threads" }}>
          Threads
        </button>
        <button type="button" {...{ [ROW_CONTROL_ATTRIBUTE]: "documents" }}>
          Documents
        </button>
      </div>
      <span {...{ [ROW_MORE_ATTRIBUTE]: "" }}>
        <button type="button">More</button>
      </span>
    </div>
  );
}

/** The page around the view row: an outline whose rows mount one at a time, each a change of the
 *  page's state that draws the view row again with its controls and More unchanged. */
function Page({ onDrawn }: { onDrawn: () => void }): ReactNode {
  const [rows, setRows] = useState(0);
  return (
    <>
      <ViewRow onDrawn={onDrawn} />
      <button onClick={() => setRows((before) => before + 1)} type="button">
        Mount a row
      </button>
      <ol>
        {Array.from({ length: rows }, (_unused, at) => `Row ${at + 1}`).map((name) => (
          <li key={name}>{name}</li>
        ))}
      </ol>
    </>
  );
}

/** How many of the outline's rows mount, each drawing the view row again. */
const REDRAWS = 5;

/** How many times the view row's own box was read since `layTheRowOut` laid it out. */
let rowReads = 0;

/** The unit DOM lays nothing out: the row is 600 px across, each toggle 100 and More 60. Stubbed
 *  on Element, the prototype that owns the method. Counts each read of the row's own box in
 *  `rowReads`; answers the stub, which the row restores after it. */
function layTheRowOut(): { readonly mockRestore: () => void } {
  rowReads = 0;
  return spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.matches(`[${VIEW_ROW}]`)) {
      rowReads += 1;
      return new DOMRect(0, 0, 600, 35);
    }
    if (this.matches(`[${ROW_MORE_ATTRIBUTE}]`)) return new DOMRect(0, 0, 60, 35);
    return this.matches(`[${ROW_CONTROL_ATTRIBUTE}]`) ? new DOMRect(0, 0, 100, 35) : new DOMRect();
  });
}

// A draw that observes a new target - the row's first, or the version control as the issue read
// answers - reads the row before that frame is painted: the
// observer's first callback for it comes after the paint, and a frame drawn with nothing read
// leaves every control on the row, under the drawer or past the row's end.
test("the view row's first draw reads its box before its observer calls back", () => {
  const sizes = installResizeObserver();
  const boxes = layTheRowOut();
  const view = render(<Page onDrawn={() => undefined} />);
  try {
    expect(rowReads, "the first draw read the row's box").toBe(1);
  } finally {
    view.unmount();
    boxes.mockRestore();
    sizes.restore();
  }
});

// Details' drawer stands on the page whenever the page has one, shut or open (`margin/Margin.tsx`
// draws it `hidden` while it is shut), so opening it observes no new target: the draw that opens
// it reads the row, before that frame is painted, as the observer's callback for the drawer's
// new size comes after the paint.
test("the view row reads its box in the draw that opens Details, before its observer calls back", () => {
  const sizes = installResizeObserver();
  const boxes = layTheRowOut();
  const drawn = (open: boolean): ReactNode => (
    <MarginSlotProvider drawer={{ open, setOpen: () => undefined, setPage: () => undefined }}>
      <Page onDrawn={() => undefined} />
      <aside hidden={!open} {...{ [DETAILS_ATTRIBUTE]: "" }} />
    </MarginSlotProvider>
  );
  const view = render(drawn(false));
  try {
    const before = rowReads;
    view.rerender(drawn(true));
    expect(rowReads - before, "the draw that opened Details read the row's box").toBe(1);
  } finally {
    view.unmount();
    boxes.mockRestore();
    sizes.restore();
  }
});

test("the view row reads its box as its observer calls back, and not on a draw that changes nothing the observer watches", async () => {
  const sizes = installResizeObserver();
  const boxes = layTheRowOut();
  let draws = 0;
  const view = render(
    <Page
      onDrawn={() => {
        draws += 1;
      }}
    />
  );
  try {
    const row = view.container.querySelector(`[${VIEW_ROW}]`);
    const targets = [
      ["the row", row],
      ...[...view.container.querySelectorAll(`[${ROW_CONTROL_ATTRIBUTE}]`)].map(
        (control) =>
          [`the control ${control.getAttribute(ROW_CONTROL_ATTRIBUTE)}`, control] as const
      ),
      ["More", view.container.querySelector(`[${ROW_MORE_ATTRIBUTE}]`)],
    ] as const;
    for (const [name, target] of targets) {
      expect(target !== null && sizes.observed().includes(target), `${name} is observed`).toBe(
        true
      );
    }
    // The observer's first callback, which a browser sends for each target as it is first observed.
    sizes.resize();
    const readsBefore = rowReads;
    const drawsBefore = draws;
    const mount = screen.getByRole("button", { name: "Mount a row" });
    const user = userEvent.setup();
    for (let at = 0; at < REDRAWS; at += 1) await user.click(mount);
    expect(draws - drawsBefore, "each row the outline mounted drew the view row again").toBe(
      REDRAWS
    );
    expect(
      rowReads - readsBefore,
      "the view row's draws read its box, with nothing the observer watches changed"
    ).toBe(0);
    if (row === null) throw new Error("the view row is not drawn");
    sizes.resize(row);
    expect(rowReads - readsBefore, "the observer's callback read the row's box once").toBe(1);
    sizes.resize(row);
    expect(rowReads - readsBefore, "the observer's next callback read the row's box once").toBe(2);
  } finally {
    view.unmount();
    boxes.mockRestore();
    sizes.restore();
  }
});
