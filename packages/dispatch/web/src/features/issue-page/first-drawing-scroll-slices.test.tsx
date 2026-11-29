import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { act } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { displayTree } from "../../__tests__/display-trees";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KEY, node, specRef, statement } from "./decisions-filter/decisions-fixtures";
import { CLEARANCE } from "./identity-block";
import type { NodeChip, TreeNode } from "./issue-tree";
import { framesByHand } from "./outline-fixtures";
import {
  BAND_PX,
  drawOutline,
  idsOf,
  type LayoutByHand,
  layoutByHand,
  outlineRow,
  outlineRows,
  ROW_PX,
  SCREEN_PX,
  type TasksByHand,
  tasksByHand,
} from "./slices-fixtures";
import { focusedRow } from "./slots/stage-fixtures";

/**
 * The first drawing of the outline's rows and its scroll once its later rows are drawn in slices
 * ("The first drawing and its scroll" of the plan), rows 1, 3, 4 and 5; rows 2 and 6 are
 * `first-drawing-scroll.test.tsx`'s. The rows the page opens on are the first screen drawn: the
 * question that waits on the reader, the node an address names, and the rows that fill a screen
 * above and below it. The commit that draws them brings that row under the header in its layout
 * effect, before any frame. The question takes the focus in the frame after, as at the base, and
 * the node an address names in the frame after the commit that has every row up to it drawn,
 * each with no scroll of its own, which then moves nothing. A read that answers later with rows
 * above the focused row leaves it where it stood, until the reader acts; from then on nothing the
 * page does moves the focus or the scroll.
 *
 * happy-dom lays nothing out, so the page is laid out by hand (`layoutByHand`), every row 100 px
 * tall in a window 600 px tall under a header's band, and the slices are tasks run by hand
 * (`tasksByHand`); the frames are held by hand (`framesByHand`), so a case reads the page before
 * the frame and after it.
 */

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** Every stand-in a case made, put back after it. */
let restores: (() => void)[] = [];
let layout: LayoutByHand;
let tasks: TasksByHand;
/** Runs every frame asked for and not run yet (`framesByHand`). */
let runFrames: () => Promise<void>;
beforeEach(() => {
  layout = layoutByHand({ band: true });
  tasks = tasksByHand();
  const frames = framesByHand();
  runFrames = () => frames.run();
  restores = [layout.restore, tasks.restore, frames.restore];
});
afterEach(() => {
  for (const restore of restores.reverse()) restore();
});

/** Forty comments, `c00` to `c39`, with an open question that waits on the reader, `q30`, in
 *  place of the 31st where `asking`. */
function issueOf(asking: boolean): TreeNode {
  return node({
    children: idsOf(40).map((id) =>
      asking && id === "c30"
        ? node({
            id: "q30",
            question: true,
            state: "open",
            text: "Which width does the header condense at?",
            type: "ask",
            waiting: true,
          })
        : node({ id, text: `The comment ${id}.`, type: "comment" })
    ),
    id: KEY,
    type: "issue",
  });
}

/** `root` with a comment `c29b` drawn before its 31st row, as a read that answers with it does. */
function withOneAbove(root: TreeNode): TreeNode {
  const above = node({ id: "c29b", text: "A comment the later read brings.", type: "comment" });
  return { ...root, children: [...root.children.slice(0, 30), above, ...root.children.slice(30)] };
}

/** Every focus given to a row from now on, by the row's node id, with its options. */
function watchFocuses(): { readonly given: { id?: string; options?: FocusOptions }[] } {
  const given: { id?: string; options?: FocusOptions }[] = [];
  const real = HTMLElement.prototype.focus;
  const spy = spyOn(HTMLElement.prototype, "focus").mockImplementation(function (
    this: HTMLElement,
    options?: FocusOptions
  ) {
    const id = this.closest<HTMLElement>("[data-node-row]")?.dataset.nodeId;
    given.push({
      ...(id === undefined ? {} : { id }),
      ...(options === undefined ? {} : { options }),
    });
    real.call(this, options);
  });
  restores.push(() => spy.mockRestore());
  return { given };
}

/** Holds the first drawing of `root`'s rows to the row `landsOn`: in the task the reads that place
 *  the rows answered in, with no frame run, the commit draws that row's screen and not the
 *  outline's first and last rows, leaves it under the header and gives it no focus; the frame
 *  after gives it the focus, once and without the browser's scroll, and moves it nowhere. */
async function expectLandedAtFirstDrawing(
  container: HTMLElement,
  landsOn: string,
  focuses: { readonly given: { id?: string; options?: FocusOptions }[] },
  what: string
): Promise<void> {
  const drawn = outlineRows(container);
  expect(drawn, `${what}: the first drawing drew no row of it`).toContain(landsOn);
  expect(drawn, `${what}: the first drawing drew the outline's first row too`).not.toContain("c00");
  expect(drawn, `${what}: the first drawing drew the outline's last row too`).not.toContain("c39");
  const top = layout.topOf(outlineRow(container, landsOn));
  expect(
    top !== undefined && top >= BAND_PX && top < SCREEN_PX,
    `${what}: the first drawing left the row at ${top} px, not under the header's ${BAND_PX} px band`
  ).toBe(true);
  expect(
    focuses.given.filter((focus) => focus.id === landsOn),
    `${what}: the row took the focus in the commit that drew it`
  ).toEqual([]);
  const scrolled = layout.scrolls.length;
  await runFrames();
  expect(focusedRow(), `${what}: the frame after the first drawing gave it no focus`).toBe(landsOn);
  expect(
    focuses.given.filter((focus) => focus.id === landsOn),
    `${what}: the row was focused with the browser's scroll, or more than once`
  ).toEqual([{ id: landsOn, options: { preventScroll: true } }]);
  expect(layout.scrolls.slice(scrolled), `${what}: the focus scrolled the page`).toEqual([]);
  expect(layout.topOf(outlineRow(container, landsOn)), `${what}: the focus moved the row`).toBe(
    top
  );
}

// Row 1. Conversation, a question waiting on the reader: the first commit of rows draws the
// question's screen first, and its layout effect scrolls the question under the header before
// the frame is painted; the frame after gives it the focus with `preventScroll`.
test("row 1: the first commit of rows draws the waiting question's screen and brings it under the header", async () => {
  const root = issueOf(true);
  const outline = drawOutline({ placesSettled: false, root });
  try {
    expect(
      outlineRows(outline.view.container),
      "rows were drawn before the reads answered"
    ).toEqual([]);
    const focuses = watchFocuses();
    act(() => outline.redraw({ placesSettled: true }));
    await expectLandedAtFirstDrawing(
      outline.view.container,
      "q30",
      focuses,
      "the waiting question"
    );
  } finally {
    outline.view.unmount();
  }
});

// Row 3. An address that names a node drawn at the first drawing: the first commit of rows draws
// that node's screen and brings it under the header, as row 1 does for the question, and the node
// takes the focus only in the frame after the commit that has every row up to it drawn, so the
// rows a reader reads above the focus are there once it is: the slices draw them, and the commit
// of each leaves the node where it stood.
test("row 3: the first commit of rows draws the addressed node's screen, and the node takes the focus only once every row up to it is drawn", async () => {
  const root = issueOf(false);
  const named = root.children[30];
  if (named === undefined) throw new Error("the tree holds no 31st comment");
  const outline = drawOutline({ placesSettled: false, reveal: [root, named], root });
  const { container } = outline.view;
  const upToIt = idsOf(31);
  try {
    expect(outlineRows(container), "rows were drawn before the reads answered").toEqual([]);
    const focuses = watchFocuses();
    act(() => outline.redraw({ placesSettled: true }));
    const drawn = outlineRows(container);
    expect(drawn, "the first drawing drew no row of the addressed node").toContain("c30");
    expect(drawn, "the first drawing drew the outline's first row too").not.toContain("c00");
    expect(drawn, "the first drawing drew the outline's last row too").not.toContain("c39");
    const top = layout.topOf(outlineRow(container, "c30"));
    expect(
      top !== undefined && top >= BAND_PX && top < SCREEN_PX,
      `the first drawing left the addressed node at ${top} px, not under the header's ${BAND_PX} px band`
    ).toBe(true);
    // Each frame asked for, then the next slice, until no slice is left: wherever the node holds
    // the focus, every row up to it is drawn, and the frame that gave it the focus scrolled
    // nothing.
    do {
      const scrolled = layout.scrolls.length;
      await runFrames();
      if (focusedRow() === "c30") {
        expect(
          upToIt.filter((id) => outlineRow(container, id) === null),
          "the addressed node took the focus with these rows above it not drawn"
        ).toEqual([]);
        expect(layout.scrolls.slice(scrolled), "the focus scrolled the page").toEqual([]);
        break;
      }
    } while (await tasks.runNext());
    expect(focusedRow(), "the addressed node never took the focus").toBe("c30");
    expect(
      focuses.given.filter((focus) => focus.id === "c30"),
      "the addressed node was focused with the browser's scroll, or more than once"
    ).toEqual([{ id: "c30", options: { preventScroll: true } }]);
    expect(
      layout.topOf(outlineRow(container, "c30")),
      "the rows drawn above the addressed node, or its focus, moved it"
    ).toBe(top);
  } finally {
    outline.view.unmount();
  }
});

/** How much taller `c29` is laid out once its held chip draws its line: the two lines of 24 px a
 *  check's chips took at 390 px, which moved the row an address named 48 px. */
const CHIP_LINES_PX = 48;

/** `issueOf(false)` with `c29` tying a statement the tree holds the words of, whose chip the names
 *  read has not named, and that statement under the issue after the 40 comments. */
function issueWithAChipAbove(): TreeNode {
  const root = issueOf(false);
  const chip: NodeChip = { answered: false, gone: false, ref: specRef("r1") };
  const words = "The page draws its rows where they stay, whatever the size of the issue.";
  return {
    ...root,
    children: [
      ...root.children.map((child) => (child.id === "c29" ? { ...child, chips: [chip] } : child)),
      statement("r1", { text: words, tree: displayTree(words) }),
    ],
  };
}

/** Whether `row` is `c29` with its chip's line drawn. */
function chipLineDrawn(row: Element): boolean {
  return (
    row.getAttribute("data-node-id") === "c29" &&
    (row.querySelector("[data-chip-name]")?.textContent ?? "") !== ""
  );
}

// Row 3, a held chip above the addressed node. A chip the names read has not named holds its place
// with the line the tree holds for its block (`held-chip-lines.tsx`), and draws that line in the
// commit that first draws its row, where the engine has loaded (`NodeRow.tsx`'s `Chip` draws it
// under `HeadlineNow`, under which `plain-text.tsx`'s `usePlainHeadline` reads it in the render):
// the landing reads the row above the node as the page paints it, and its second look
// (`landOnRow`) finds nothing to do. Its projection drew the line in its own layout effect, so in
// a commit after the one that drew the rows, after the landing had read them: at 390 px a check's
// chips took two more lines there, and the page was painted with the row an address named 48 px
// lower than the landing put it. The control draws the line from that layout effect again
// (`usePlainHeadline` reading no line in the render under `HeadlineNow`): the landing's first read
// finds the chip with no line, and the case fails.
test("row 3, a held chip above the addressed node: its line is drawn in the commit that first draws its row, so the landing reads the row as it is painted", async () => {
  // Whether `c29` held its chip's line at the first read of the addressed node's box, which is in
  // a layout effect of the commit that first draws the rows.
  const lineAtFirstRead: boolean[] = [];
  layout.restore();
  layout = layoutByHand({
    band: true,
    height: (row) => {
      if (row.getAttribute("data-node-id") === "c30" && lineAtFirstRead.length === 0) {
        const above = document.querySelector('[data-node-row][data-node-id="c29"]');
        lineAtFirstRead.push(above !== null && chipLineDrawn(above));
      }
      return ROW_PX + (chipLineDrawn(row) ? CHIP_LINES_PX : 0);
    },
  });
  restores.push(layout.restore);
  const root = issueWithAChipAbove();
  const named = root.children[30];
  if (named === undefined) throw new Error("the tree holds no 31st comment");
  const outline = drawOutline(
    { placesSettled: false, reveal: [root, named], root },
    { heldChips: true }
  );
  const { container } = outline.view;
  try {
    const scrolled = layout.scrolls.length;
    await act(async () => outline.redraw({ placesSettled: true }));
    expect(
      lineAtFirstRead,
      "the commit that first drew the rows drew the held chip above the addressed node with no line"
    ).toEqual([true]);
    expect(
      layout.topOf(outlineRow(container, "c30")),
      "before any frame, the addressed node does not stand whole on screen, its foot 8 px above the window's"
    ).toBe(SCREEN_PX - CLEARANCE - ROW_PX);
    expect(
      layout.scrolls.slice(scrolled),
      "the landing scrolled more than once before any frame"
    ).toHaveLength(1);
  } finally {
    outline.view.unmount();
  }
});

// Row 3, a row above the addressed node grown in a later commit of the task that draws it, before
// any frame: here the held chips' lines handed over only in the commit after the one that first
// draws the rows (`drawOutline`'s `heldChips: "late"`), after the landing's layout effect has
// brought the node on screen, as the chip's own projection once drew its line. At 390 px a
// check's chips took two more lines there, the row an address named stood 48 px lower than the
// landing put it when the page was painted, and the frame that focused it, once every row above it
// was drawn, scrolled it back. The node stands where the landing's rule puts it (`bringOnScreen`)
// once the task's commits are done, before any frame, and nothing moves it after. The control
// leaves the landing to the commit that draws the row alone (`landOnRow`'s second look, once the
// task's commits are done, taken out): the node stands 48 px lower before the first frame, and the
// case fails.
test("row 3, a row above the addressed node grown in the task that draws it: the node stands where the landing puts it before any frame, and nothing moves it after", async () => {
  layout.restore();
  layout = layoutByHand({
    band: true,
    height: (row) => ROW_PX + (chipLineDrawn(row) ? CHIP_LINES_PX : 0),
  });
  restores.push(layout.restore);
  const root = issueWithAChipAbove();
  const named = root.children[30];
  if (named === undefined) throw new Error("the tree holds no 31st comment");
  const outline = drawOutline(
    { placesSettled: false, reveal: [root, named], root },
    { heldChips: "late" }
  );
  const { container } = outline.view;
  try {
    const focuses = watchFocuses();
    await act(async () => outline.redraw({ placesSettled: true }));
    const above = outlineRow(container, "c29");
    expect(
      above !== null && chipLineDrawn(above),
      "the chip above the addressed node drew no line in the task that drew the rows"
    ).toBe(true);
    const top = layout.topOf(outlineRow(container, "c30"));
    expect(
      top,
      "before any frame, the addressed node does not stand whole on screen, its foot 8 px above the window's"
    ).toBe(SCREEN_PX - CLEARANCE - ROW_PX);
    do {
      const scrolled = layout.scrolls.length;
      await runFrames();
      if (focusedRow() === "c30") {
        expect(layout.scrolls.slice(scrolled), "the focus scrolled the page").toEqual([]);
        break;
      }
    } while (await tasks.runNext());
    expect(focusedRow(), "the addressed node never took the focus").toBe("c30");
    expect(
      focuses.given.filter((focus) => focus.id === "c30"),
      "the addressed node was focused with the browser's scroll, or more than once"
    ).toEqual([{ id: "c30", options: { preventScroll: true } }]);
    expect(
      layout.topOf(outlineRow(container, "c30")),
      "the rows drawn above the addressed node, or its focus, moved it"
    ).toBe(top);
  } finally {
    outline.view.unmount();
  }
});

// Row 3, the reader acting first. A waiting focus never takes the focus back from the reader: the
// reader's first act - a key, a press - ends the address's landing while it still waits for the
// rows above its node (`IssueTree.tsx`'s `landOnRow`, which calls off its wait on
// `RowSlices.whenDrawnUpTo`), so the slices drawing the last of those rows give the node no focus,
// wherever the reader's keys left it. The keys here end on the page itself: Tab into the tree,
// `j` to the next row, and Escape out of it. That is where the landing's own look at the focus in
// its frame lets a late focus through (`focusOnDocument`), so the call-off alone holds the focus
// there; a focus the keys left on a row that look stops anyway.
test("row 3: a key pressed while the rows above the addressed node are still to be drawn keeps the focus where the keys put it, once every slice and frame has run", async () => {
  const user = userEvent.setup();
  const root = issueOf(false);
  const named = root.children[30];
  if (named === undefined) throw new Error("the tree holds no 31st comment");
  const outline = drawOutline({ placesSettled: false, reveal: [root, named], root });
  const { container } = outline.view;
  try {
    const focuses = watchFocuses();
    act(() => outline.redraw({ placesSettled: true }));
    await runFrames();
    expect(outlineRow(container, "c00"), "the first drawing drew the outline's first row").toBe(
      null
    );
    expect(focusedRow(), "the addressed node took the focus with rows above it not drawn").toBe(
      undefined
    );

    await user.keyboard("{Tab}");
    const entered = focusedRow();
    expect(entered, "Tab from the page entered the tree at no row").not.toBe(undefined);
    await user.keyboard("j");
    const ids = idsOf(40);
    const moved = ids[ids.indexOf(entered ?? "") + 1];
    expect(focusedRow(), "j did not move to the row after the one Tab entered at").toBe(moved);
    await user.keyboard("{Escape}");
    expect(document.activeElement, "Escape on a row did not leave the tree").toBe(document.body);
    expect(
      outlineRow(container, "c00"),
      "the keys drew every row above the addressed node before the slices did"
    ).toBe(null);

    do await runFrames();
    while (await tasks.runNext());
    await runFrames();
    expect(outlineRows(container), "the slices left rows not drawn").toEqual(ids);
    expect(
      focuses.given.filter((focus) => focus.id === "c30"),
      "the address's landing focused its node after the reader's keys"
    ).toEqual([]);
    expect(document.activeElement, "the focus is not where the reader's keys left it").toBe(
      document.body
    );
  } finally {
    outline.view.unmount();
  }
});

// Row 4. A read that answers later with a row above the focused one leaves the focused row where
// it stood (the slices' row 3), while the reader has not acted.
test("row 4: a later read that draws a row above the focused row leaves it where it stood", async () => {
  const root = issueOf(true);
  const outline = drawOutline({ root });
  try {
    await runFrames();
    expect(focusedRow(), "the page opened on no question").toBe("q30");
    const before = layout.topOf(outlineRow(outline.view.container, "q30"));
    act(() => outline.redraw({ root: withOneAbove(root) }));
    expect(
      outlineRows(outline.view.container),
      "the later read's row was not drawn above the question"
    ).toContain("c29b");
    expect(
      layout.topOf(outlineRow(outline.view.container, "q30")),
      "the later read's row moved the focused question"
    ).toBe(before);
    expect(focusedRow(), "the later read moved the focus").toBe("q30");
  } finally {
    outline.view.unmount();
  }
});

// Row 5. Once the reader has pressed, scrolled or typed, a later read moves neither the focus nor
// the scroll: the opening is done, as at the base.
test("row 5: once the reader has pressed, scrolled or typed, a later read moves neither the focus nor the scroll", async () => {
  // Each act is the one event the page reads it by (`useNodeEditing.ts`'s `READER_ACTS`), made on
  // the page itself, so it presses, turns or types on nothing else.
  const acts: readonly (readonly [string, () => Event])[] = [
    ["a press", () => new PointerEvent("pointerdown", { bubbles: true })],
    ["a turn of the wheel", () => new WheelEvent("wheel", { bubbles: true })],
    ["a key", () => new KeyboardEvent("keydown", { bubbles: true, key: "Shift" })],
  ];
  for (const [what, made] of acts) {
    const root = issueOf(true);
    const outline = drawOutline({ root });
    try {
      await runFrames();
      expect(focusedRow(), `before ${what}, the page opened on no question`).toBe("q30");
      act(() => {
        document.body.dispatchEvent(made());
      });
      const scrolled = layout.scrolls.length;
      outline.redraw({ root: withOneAbove(root) });
      await runFrames();
      expect(
        outlineRows(outline.view.container),
        `after ${what}, the later read's row was not drawn`
      ).toContain("c29b");
      expect(focusedRow(), `after ${what}, the later read moved the focus`).toBe("q30");
      expect(layout.scrolls.slice(scrolled), `after ${what}, the later read scrolled`).toEqual([]);
    } finally {
      outline.view.unmount();
    }
  }
});
