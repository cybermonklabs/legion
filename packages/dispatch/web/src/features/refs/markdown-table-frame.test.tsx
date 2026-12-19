import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import type { DisplayTree } from "../../api/types";
import { loadMarkdownTableModel } from "../../components/MarkdownTableFrame";
import {
  EMPTY_TABLE_VIEW,
  readTableView,
  updateTableView,
} from "../../components/markdown-table-state";
import { tableResizeActive } from "../../theme/classes";
import fixtures from "./__fixtures__/display-trees.json";
import { MarkdownBody } from "./MarkdownBody";
import { MarkdownPreview } from "./MarkdownPreview";
import { loadedEngine, setParseWorkerFactory, warmMarkdownRenderer } from "./markdown-engine";
import { markdownWorkerThreshold } from "./markdown-worker-threshold";
import { installFakeParseWorker, restoreParseWorker } from "./parse-worker-fixture";
import { WHOLE_TEXT } from "./task-comments";
import { ATTACH_BATCH } from "./useRenderedMarkdown";

/**
 * Each route of a post's block paint draws each Markdown table in its frame: the reading Go made
 * of a stored text, the page's own parse, the parse worker's answer and a body painted in slices,
 * each from texts of two tables with words between them. A table is in its frame when its box
 * that scrolls holds it, the frame holds that box and the line above it, and the line holds the
 * frame's controls, which are drawn only once the paint is complete. A one-line paint draws no
 * frame, and a paint that is stopped leaves the frames of the last complete one.
 *
 * The stored trees are Go's own, from the fixture `pmdoc`'s `TestWebDisplayFixture` writes, whose
 * four table texts were written for these rows.
 */

beforeAll(async () => {
  await Promise.all([warmMarkdownRenderer(), loadMarkdownTableModel()]);
});

afterEach(restoreParseWorker);

/** One fixture case: the stored text and the reading Go made of it. */
interface Fixture {
  readonly name: string;
  readonly markdown: string;
  readonly latest: DisplayTree;
}

function stored(name: string): Fixture {
  const found = (fixtures as Fixture[]).find((fixture) => fixture.name === name);
  if (found === undefined) {
    throw new Error(`no stored text named ${name} in the display-tree fixture`);
  }
  return found;
}

/** Each table of `container` as its frame holds it: whether its scroll box holds it, whether the
 *  frame holds that box and its line, and the count the line says once the frame's controls are
 *  drawn in it - `null` while the line holds no Search and filter. */
function framing(container: HTMLElement) {
  return [...container.querySelectorAll("table")].map((table) => {
    const box = table.parentElement;
    const frame = box?.parentElement;
    const bar = frame?.querySelector<HTMLElement>(":scope > [data-markdown-table-bar]");
    const controls =
      bar === null || bar === undefined
        ? false
        : within(bar).queryByRole("button", { name: "Search and filter" }) !== null;
    return {
      box: box?.hasAttribute("data-markdown-table-scroll") === true,
      count: controls ? (bar?.querySelector("span")?.textContent ?? "") : null,
      frame: frame?.hasAttribute("data-markdown-table-frame") === true,
    };
  });
}

/** That `container` draws a table for each count of `rows`, in order, each in its frame with the
 *  line above it and its box that scrolls, and the line saying its count of body rows: `3 rows`,
 *  `1 row`. The words between two tables stand between their frames. */
function expectFramed(container: HTMLElement, rows: readonly number[]): void {
  expect(framing(container)).toEqual(
    rows.map((count) => ({
      box: true,
      count: `${count} ${count === 1 ? "row" : "rows"}`,
      frame: true,
    }))
  );
  const after = [...container.querySelectorAll("[data-markdown-table-frame]")].slice(1);
  expect(after.map((frame) => frame.previousElementSibling?.localName)).toEqual(
    after.map(() => "p")
  );
}

/** The element a body is painted into, which carries `data-markdown-pending` while its paint is
 *  owed or still landing. */
function pendingMark(container: HTMLElement): string | null {
  return (container.firstElementChild as HTMLElement).getAttribute("data-markdown-pending");
}

/** The body rows of `table`, as they stand in its content body. */
function bodyRows(table: Element | null | undefined): HTMLElement[] {
  return [
    ...(table?.querySelectorAll<HTMLElement>(":scope > tbody[data-markdown-table-content] > tr") ??
      []),
  ].slice(1);
}

/** How many nodes `root` holds, itself included, as a sliced paint counts what a batch puts in. */
function nodesIn(root: Node): number {
  let count = 1;
  for (let child = root.firstChild; child !== null; child = child.nextSibling) {
    count += nodesIn(child);
  }
  return count;
}

test("frames each table from a stored display tree", async () => {
  // A stored text is drawn from its tree, so nothing of it reaches the worker.
  setParseWorkerFactory(() => {
    throw new Error("a stored text was sent to the parse worker");
  });
  // The marked tables cite CORE-1 and CORE-2, whose summaries their references read.
  const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
    documents: [],
    key,
    project: "CORE",
    status: "in_progress",
    title: `Issue ${key}`,
  }));
  try {
    // Each header's sort control is named by the header's words, read from its table's node.
    for (const [name, rows, headers] of [
      ["two-tables", [3, 2], ["Fruit", "Count", "Kind", "Where"]],
      ["two-aligned-tables", [2, 2], ["Left", "Center", "Right", "Name", "Score"]],
      ["two-tables-with-marks-and-references", [2, 2], ["Issue", "Note", "Command", "Done"]],
    ] as const) {
      const text = stored(name);
      const view = render(
        <MarkdownBody markdown={text.markdown} taskComments={WHOLE_TEXT} tree={text.latest} />
      );
      try {
        await waitFor(() => expectFramed(view.container, rows));
        expect(
          [
            ...view.container.querySelectorAll("th [data-markdown-table-header-controls] button"),
          ].map((control) => control.getAttribute("aria-label")),
          name
        ).toEqual(headers.map((header) => `Sort by ${header}`));
      } catch (error) {
        throw new Error(`${name}: ${error}`);
      } finally {
        view.unmount();
      }
    }
    await act(async () => {
      await Promise.all(getIssueSummary.mock.results.map(({ value }) => value));
    });
  } finally {
    getIssueSummary.mockRestore();
  }
});

test("frames each table from a page parse", async () => {
  // The same text with no tree, short enough for the page's own thread to parse.
  const { markdown } = stored("two-tables");
  expect(markdown.length).toBeLessThanOrEqual(markdownWorkerThreshold);
  setParseWorkerFactory(() => {
    throw new Error("a short text was sent to the parse worker");
  });
  const view = render(<MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} />);
  try {
    await waitFor(() => expectFramed(view.container, [3, 2]));
    expect(view.container.textContent).toContain("The second table follows.");
  } finally {
    view.unmount();
  }
});

test("frames each table after a worker reply", async () => {
  const worker = installFakeParseWorker();
  const markdown = `${"A lead the worker parses with the tables. ".repeat(60)}\n\n${
    stored("two-tables").markdown
  }`;
  expect(markdown.length).toBeGreaterThan(markdownWorkerThreshold);
  const view = render(<MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} />);
  try {
    // The reader has the text while the worker parses it, and no table yet.
    await waitFor(() => expect(pendingMark(view.container)).toBe("true"));
    expect(view.container.querySelector("table")).toBeNull();

    await act(() => worker.answer(0));
    await waitFor(() => expectFramed(view.container, [3, 2]));
    await waitFor(() => expect(pendingMark(view.container)).toBeNull());
  } finally {
    view.unmount();
  }
});

/** Runs tasks, each inside `act`, until `landed` holds - at most 100 of them: a sliced paint builds
 *  off the page for as long as its budget lasts, which a loaded machine stretches over several
 *  tasks, and puts its first batch in at the end of its build. */
async function untilLanded(landed: () => boolean): Promise<void> {
  for (let task = 0; task < 100 && !landed(); task += 1) {
    await act(() => {
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, 0);
      return promise;
    });
  }
  expect(landed()).toBe(true);
}

test("frames each table after a sliced attach", async () => {
  const text = stored("two-tables-past-a-batch");
  const view = render(
    <MarkdownBody markdown={text.markdown} taskComments={WHOLE_TEXT} tree={text.latest} />
  );
  try {
    // The paint builds the body off the page, then puts it in a batch a task: once the first batch
    // is in, the long table stands framed with part of its rows, and no frame has its controls
    // while the body is still landing.
    await untilLanded(() => bodyRows(view.container.querySelector("table")).length > 0);
    const long = view.container.querySelector("table");
    expect(pendingMark(view.container)).toBe("true");
    expect(long?.closest("[data-markdown-table-frame]")).not.toBeNull();
    expect(bodyRows(long).length).toBeGreaterThan(0);
    expect(bodyRows(long).length).toBeLessThan(80);
    expect(view.container.querySelector("[data-markdown-table-bar] button")).toBeNull();

    await waitFor(() => expect(pendingMark(view.container)).toBeNull());
    await waitFor(() => expectFramed(view.container, [80, 1]));
    // The long table is more than one batch, so its rows landed across batches.
    expect(nodesIn(view.container.querySelector("table") as Node)).toBeGreaterThan(ATTACH_BATCH);
    expect(bodyRows(view.container.querySelector("table")).map((row) => row.textContent)).toEqual(
      Array.from({ length: 80 }, (_unused, at) => `row ${at + 1}value ${80 - at}`)
    );
  } finally {
    view.unmount();
  }
});

test("does not frame inline and one-line paints", () => {
  const text = stored("two-tables");
  for (const [what, view] of [
    [
      "the inline body",
      render(
        <MarkdownBody
          markdown={text.markdown}
          taskComments={WHOLE_TEXT}
          tree={text.latest}
          variant="inline"
        />
      ),
    ],
    [
      "the one-line preview",
      render(
        <MarkdownPreview
          lines={2}
          markdown={text.markdown}
          taskComments={WHOLE_TEXT}
          tree={text.latest}
        />
      ),
    ],
  ] as const) {
    try {
      // The cells are drawn on one line, as words, with no table and no frame.
      expect(view.container.textContent, what).toContain("Fruit");
      expect(view.container.querySelector("table"), what).toBeNull();
      expect(view.container.querySelector("[data-markdown-table-frame]"), what).toBeNull();
      expect(view.container.querySelector("[data-markdown-table-bar]"), what).toBeNull();
    } finally {
      view.unmount();
    }
  }
});

test("an interrupted paint keeps the last complete frames", async () => {
  const worker = installFakeParseWorker();
  const short = stored("two-tables");
  const long = stored("two-tables-past-a-batch");
  const tableKey = `interrupted-${crypto.randomUUID()}`;
  const body = (markdown: string, tree?: DisplayTree) => (
    <MarkdownBody markdown={markdown} tableKey={tableKey} taskComments={WHOLE_TEXT} tree={tree} />
  );
  const frames = (container: HTMLElement) => [
    ...container.querySelectorAll<HTMLElement>("[data-markdown-table-frame]"),
  ];
  const hasControls = (frame: HTMLElement) =>
    frame.querySelector("[data-markdown-table-bar] button") !== null;
  /** What the reader reads of the first table's sort: its first header's `aria-sort` and the
   *  first cell of each body row, in the order they stand. */
  const sortOf = (frame: HTMLElement | undefined) => ({
    order: bodyRows(frame?.querySelector("table")).map((row) => row.firstElementChild?.textContent),
    sort: frame?.querySelector("th")?.getAttribute("aria-sort") ?? null,
  });
  const sorted = { order: ["apple", "banana", "cherry"], sort: "ascending" };

  const view = render(body(short.markdown, short.latest));
  try {
    await waitFor(() => expectFramed(view.container, [3, 2]));
    act(() => {
      updateTableView(`${tableKey}:0`, (current) => ({
        ...current,
        sort: { column: "Fruit", desc: false },
      }));
    });
    await waitFor(() => expect(sortOf(frames(view.container)[0])).toEqual(sorted));
    const complete = frames(view.container);

    // A longer text is painted a batch at a time. While it lands, the frames it has put on the
    // page have no controls, and the last complete ones, held off the page, keep theirs and the
    // sort.
    view.rerender(body(long.markdown, long.latest));
    await untilLanded(() => frames(view.container).some((frame) => !complete.includes(frame)));
    expect(pendingMark(view.container)).toBe("true");
    const landing = frames(view.container);
    expect(landing.length).toBeGreaterThan(0);
    expect(landing.some((frame) => complete.includes(frame))).toBe(false);
    expect(landing.map(hasControls)).toEqual(landing.map(() => false));
    expect(complete.map(hasControls)).toEqual([true, true]);
    expect(sortOf(complete[0])).toEqual(sorted);

    // The short text again stops that paint part-built: it publishes nothing, and the tables are
    // framed again under the views their keys kept.
    view.rerender(body(short.markdown, short.latest));
    expectFramed(view.container, [3, 2]);
    expect(sortOf(frames(view.container)[0])).toEqual(sorted);
    expect(landing.map(hasControls)).toEqual(landing.map(() => false));
    const repainted = frames(view.container);

    // A text for the worker: while its answer is owed, the frames the reader reads stay, with
    // their controls.
    const owed = `${"A body the worker parses. ".repeat(100)}\n\n${short.markdown}`;
    view.rerender(body(owed));
    await waitFor(() => expect(pendingMark(view.container)).toBe("true"));
    expect(frames(view.container)).toEqual(repainted);
    expect(repainted.map(hasControls)).toEqual([true, true]);

    // The short text paints before that answer lands, so the answer is dropped: it frames
    // nothing, and the frames of the paint that took its place stand, with the sort.
    view.rerender(body(short.markdown, short.latest));
    const last = frames(view.container);
    expectFramed(view.container, [3, 2]);
    await act(() => worker.answer(0));
    await waitFor(() => expect(pendingMark(view.container)).toBeNull());
    expect(frames(view.container)).toEqual(last);
    expectFramed(view.container, [3, 2]);
    expect(sortOf(last[0])).toEqual(sorted);
    expect(view.container.textContent).not.toContain("A body the worker parses.");
  } finally {
    view.unmount();
    updateTableView(`${tableKey}:0`, () => EMPTY_TABLE_VIEW);
  }
});

/** The line above the first table of `container`. */
function barOf(container: HTMLElement): HTMLElement {
  const bar = container.querySelector<HTMLElement>("[data-markdown-table-bar]");
  if (bar === null) throw new Error("the table has no frame");
  return bar;
}

// A post painted again - its author's edit, an agent's turn as it streams - keeps each frame's
// bar and header slots in place, so the search box keeps its element, focus, caret and selection
// and the reader types on, and an open column filter stays mounted and filters.
test("a repaint keeps the focus and the caret in the search box, and an open column filter", async () => {
  const user = userEvent.setup();
  const tableKey = `repainted-${crypto.randomUUID()}`;
  const table = [
    "| Fruit | Kind |",
    "| --- | --- |",
    "| cherry | stone |",
    "| apple | pome |",
    "| banana | berry |",
  ].join("\n");
  const body = (lead: string) => (
    <MarkdownBody markdown={`${lead}\n\n${table}`} tableKey={tableKey} taskComments={WHOLE_TEXT} />
  );
  const view = render(body("A first lead."));
  const searchBox = () =>
    within(barOf(view.container)).getByRole<HTMLInputElement>("searchbox", {
      name: "Search this table",
    });
  const kindFilter = () =>
    within(
      view.container.querySelectorAll<HTMLElement>("[data-markdown-table-header-controls]")[1] ??
        view.container
    ).getByRole("button", { name: "Filter Kind" });
  try {
    await waitFor(() => expectFramed(view.container, [3]));
    const firstBar = barOf(view.container);
    await user.click(within(firstBar).getByRole("button", { name: "Search and filter" }));
    const typed = searchBox();
    await user.type(typed, "ana");
    typed.setSelectionRange(1, 2, "backward");

    view.rerender(body("A second lead."));
    expect(view.container.textContent).toContain("A second lead.");
    expect(barOf(view.container)).toBe(firstBar);
    const kept = searchBox();
    expect(kept).toBe(typed);
    expect(kept).toHaveFocus();
    expect(kept).toHaveValue("ana");
    expect([kept.selectionStart, kept.selectionEnd, kept.selectionDirection]).toEqual([
      1,
      2,
      "backward",
    ]);
    await user.keyboard("x");
    expect(kept).toHaveValue("axa");

    await user.clear(kept);
    await user.click(kindFilter());
    expect(screen.getByRole("option", { name: /^stone/ })).toBeInTheDocument();
    const trigger = kindFilter();
    view.rerender(body("A third lead."));
    expect(barOf(view.container)).toBe(firstBar);
    expect(kindFilter()).toBe(trigger);
    await user.click(screen.getByRole("option", { name: /^stone/ }));
    const frame = view.container.querySelector<HTMLElement>("[data-markdown-table-frame]");
    expect(frame === null ? [] : shownFirstCells(frame)).toEqual(["cherry"]);
  } finally {
    view.unmount();
    updateTableView(`${tableKey}:0`, () => EMPTY_TABLE_VIEW);
  }
});

// Keeping the same bar and header containers across a repaint keeps every control mounted: an
// open column filter keeps its typed search, its active option and its focus, and focus on any
// control of the bar - such as the Columns menu trigger - stays on that same element.
test("a repaint keeps an open list filter's search, active option and focus, focus on Columns, and the same bar element", async () => {
  const user = userEvent.setup();
  const tableKey = `controls-kept-${crypto.randomUUID()}`;
  const table = [
    "| Fruit | Kind |",
    "| --- | --- |",
    "| cherry | stone |",
    "| apple | pome |",
    "| cantaloupe | melon |",
    "| banana | berry |",
  ].join("\n");
  const body = (lead: string) => (
    <MarkdownBody markdown={`${lead}\n\n${table}`} tableKey={tableKey} taskComments={WHOLE_TEXT} />
  );
  const view = render(body("First paint."));
  const kindFilter = () =>
    within(
      view.container.querySelectorAll<HTMLElement>("[data-markdown-table-header-controls]")[1] ??
        view.container
    ).getByRole("button", { name: "Filter Kind" });
  try {
    await waitFor(() => expectFramed(view.container, [4]));
    const barBefore = barOf(view.container);
    await user.click(within(barBefore).getByRole("button", { name: "Search and filter" }));
    await user.click(kindFilter());
    const filterSearch = screen.getByRole<HTMLInputElement>("combobox");
    expect(filterSearch).toHaveFocus();
    await user.type(filterSearch, "o");
    const firstActive = filterSearch.getAttribute("aria-activedescendant");
    expect(firstActive).not.toBeNull();
    await user.keyboard("{ArrowDown}");
    const movedActive = filterSearch.getAttribute("aria-activedescendant");
    expect(movedActive).not.toBeNull();
    expect(movedActive).not.toBe(firstActive);

    view.rerender(body("Second paint."));
    expect(view.container.textContent).toContain("Second paint.");
    expect(barOf(view.container)).toBe(barBefore);
    const filterSearchAfter = screen.getByRole<HTMLInputElement>("combobox");
    expect(filterSearchAfter).toBe(filterSearch);
    expect(filterSearchAfter).toHaveValue("o");
    expect(filterSearchAfter.getAttribute("aria-activedescendant")).toBe(movedActive);
    expect(filterSearchAfter).toHaveFocus();

    // Second case: focus on the Columns menu trigger stays through a repaint.
    await user.keyboard("{Escape}");
    const columnsTrigger = within(barBefore).getByRole("button", { name: "Columns" });
    act(() => columnsTrigger.focus());
    expect(columnsTrigger).toHaveFocus();
    view.rerender(body("Third paint."));
    expect(view.container.textContent).toContain("Third paint.");
    expect(barOf(view.container)).toBe(barBefore);
    expect(within(barOf(view.container)).getByRole("button", { name: "Columns" })).toBe(
      columnsTrigger
    );
    expect(columnsTrigger).toHaveFocus();
  } finally {
    view.unmount();
    updateTableView(`${tableKey}:0`, () => EMPTY_TABLE_VIEW);
  }
});

// A repaint that replaces the table's frame interrupts any in-progress column resize drag: the
// browser drops pointer capture when the edge leaves the page, so releasing off the edge and
// hovering back over it with no button down (`buttons: 0`) must neither stay active nor change
// the column's width.
test("a column drag interrupted by a repaint ends, and a hover with buttons 0 changes no width", async () => {
  const tableKey = `drag-repaint-${crypto.randomUUID()}`;
  const table = [
    "| Fruit | Kind |",
    "| --- | --- |",
    "| cherry | stone |",
    "| apple | pome |",
  ].join("\n");
  const body = (lead: string) => (
    <MarkdownBody markdown={`${lead}\n\n${table}`} tableKey={tableKey} taskComments={WHOLE_TEXT} />
  );
  const view = render(body("First paint."));
  const firstEdge = (): HTMLSpanElement => {
    const edge = view.container.querySelector<HTMLSpanElement>(
      "[data-markdown-table-header-resize] > span"
    );
    if (edge === null) throw new Error("the header has no resize edge");
    return edge;
  };
  const pointer = (type: string, init: PointerEventInit) =>
    new PointerEvent(type, { bubbles: true, cancelable: true, pointerType: "mouse", ...init });
  try {
    await waitFor(() => expectFramed(view.container, [2]));
    const edge = firstEdge();
    act(() => {
      edge.dispatchEvent(
        pointer("pointerdown", { button: 0, buttons: 1, clientX: 100, pointerId: 1 })
      );
      edge.dispatchEvent(pointer("pointermove", { buttons: 1, clientX: 140, pointerId: 1 }));
    });
    expect(readTableView(`${tableKey}:0`).widths.get("Fruit")).toBe(40);
    expect(edge.className).toContain(tableResizeActive);

    // Repaint mid-drag, release off the edge, then hover over the edge with no button down.
    view.rerender(body("Second paint."));
    expect(view.container.textContent).toContain("Second paint.");
    const edgeAfter = firstEdge();
    act(() => {
      document.body.dispatchEvent(
        pointer("pointerup", { button: 0, buttons: 0, clientX: 200, pointerId: 1 })
      );
      edgeAfter.dispatchEvent(pointer("pointermove", { buttons: 0, clientX: 260, pointerId: 1 }));
    });
    expect(readTableView(`${tableKey}:0`).widths.get("Fruit")).toBe(40);
    expect(edgeAfter.className).not.toContain(tableResizeActive);
  } finally {
    view.unmount();
    updateTableView(`${tableKey}:0`, () => EMPTY_TABLE_VIEW);
  }
});

// A body that keeps its painted nodes across a repaint (`preservePaintedNodes`, an agent's turn as
// it streams) keeps each table's frame and the controls drawn into it: the table stays in one
// frame, paired with its node, under the view its key keeps, and the frame's line holds its
// controls once, whether the repaint left the table as it was or added a row to it.
test("a paint that keeps its nodes keeps each table's frame once, with its controls and its view", async () => {
  const tableKey = `kept-${crypto.randomUUID()}`;
  const rows = ["| cherry | stone |", "| apple | pome |", "| banana | berry |"];
  const body = (lead: string, extra: readonly string[] = []) => (
    <MarkdownBody
      markdown={`${lead}\n\n${["| Fruit | Kind |", "| --- | --- |", ...rows, ...extra].join("\n")}\n\nThe table ends here.`}
      preservePaintedNodes
      tableKey={tableKey}
      taskComments={WHOLE_TEXT}
    />
  );
  const frames = (container: HTMLElement) => [
    ...container.querySelectorAll<HTMLElement>("[data-markdown-table-frame]"),
  ];
  const trigger = (frame: HTMLElement) =>
    within(frame).getAllByRole("button", { name: "Search and filter" });
  const view = render(body("A first lead."));
  try {
    await waitFor(() => expectFramed(view.container, [3]));
    act(() => {
      updateTableView(`${tableKey}:0`, (current) => ({
        ...current,
        sort: { column: "Fruit", desc: false },
      }));
    });
    const [frame] = frames(view.container);
    if (frame === undefined) throw new Error("the table has no frame");
    await waitFor(() => expect(shownFirstCells(frame)).toEqual(["apple", "banana", "cherry"]));
    const [button] = trigger(frame);
    const sort = frame.querySelector("th [data-markdown-table-header-controls] button");

    // The lead changes: the frame is the one the reader was reading, with its own controls, its
    // sort and the mark of its node.
    view.rerender(body("A second lead."));
    await waitFor(() => expect(view.container.textContent).toContain("A second lead."));
    await waitFor(() => expectFramed(view.container, [3]));
    expect(frames(view.container)).toEqual([frame]);
    expect(trigger(frame)).toEqual([button]);
    expect(frame.querySelector("th [data-markdown-table-header-controls] button")).toBe(sort);
    expect(frame.getAttribute("data-markdown-table-node")).toBe("0");
    expect(frame.querySelector("th")?.getAttribute("aria-sort")).toBe("ascending");
    expect(shownFirstCells(frame)).toEqual(["apple", "banana", "cherry"]);

    // A row arrives: still one frame, one line of controls, and the new row sorted in its place.
    view.rerender(body("A second lead.", ["| apricot | stone |"]));
    await waitFor(() => expectFramed(view.container, [4]));
    const [grown] = frames(view.container);
    if (grown === undefined) throw new Error("the grown table has no frame");
    expect(grown.querySelectorAll("[data-markdown-table-bar]")).toHaveLength(1);
    expect(trigger(grown)).toHaveLength(1);
    expect(
      grown.querySelectorAll("th [data-markdown-table-header-controls] button[aria-label]")
    ).toHaveLength(2);
    await waitFor(() =>
      expect(shownFirstCells(grown)).toEqual(["apple", "apricot", "banana", "cherry"])
    );
  } finally {
    view.unmount();
    updateTableView(`${tableKey}:0`, () => EMPTY_TABLE_VIEW);
  }
});

// A table the paint draws that is no table node of its document - here one a stored tree puts in
// a heading, where the document holds no table - is reported and left as it was painted, with no
// frame, and the table the document holds is framed with its controls.
test("a painted table the document does not hold is reported and left unframed", async () => {
  const errors = quietConsoleError();
  const table = loadedEngine()
    ?.parse("| Fruit |\n| --- |\n| cherry |\n| apple |", "space", "text")
    ?.firstChild?.toJSON();
  if (table === undefined) throw new Error("the engine parsed no table");
  const tree = {
    content: [table, { attrs: { level: 2 }, content: [table], type: "heading" }],
    type: "doc",
  } as unknown as DisplayTree;
  const tableKey = `unheld-${crypto.randomUUID()}`;
  const view = render(
    <MarkdownBody markdown="| Fruit |" tableKey={tableKey} taskComments={WHOLE_TEXT} tree={tree} />
  );
  try {
    await waitFor(() =>
      expect(framing(view.container)).toEqual([
        { box: true, count: "2 rows", frame: true },
        { box: false, count: null, frame: false },
      ])
    );
    expect(view.container.querySelectorAll("[data-markdown-table-frame]")).toHaveLength(1);
    expect(errors.mock.calls.map(([message]) => message)).toContain(
      "Framing a painted table, it is no table node of the document painted"
    );
  } finally {
    view.unmount();
    updateTableView(`${tableKey}:0`, () => EMPTY_TABLE_VIEW);
  }
});

// A copy whose selection starts outside the body - in a comment's head - and crosses
// a sorted table writes the rows that show, in the order they show, with the words around the
// table and no word of the frame.
test("a copy that starts outside the body writes the rows its sorted table shows", async () => {
  const text = stored("two-tables");
  const tableKey = `copied-${crypto.randomUUID()}`;
  const view = render(
    <div>
      <p data-head="">A comment's head.</p>
      <MarkdownBody
        markdown={text.markdown}
        tableKey={tableKey}
        taskComments={WHOLE_TEXT}
        tree={text.latest}
      />
    </div>
  );
  try {
    await waitFor(() => expectFramed(view.container, [3, 2]));
    act(() => {
      updateTableView(`${tableKey}:0`, (current) => ({
        ...current,
        sort: { column: "Fruit", desc: true },
      }));
    });
    const head = view.container.querySelector<HTMLElement>("[data-head]");
    const frame = view.container.querySelector("[data-markdown-table-frame]");
    if (head === null || frame === null) throw new Error("the head or the table is not drawn");
    const selected = document.createRange();
    selected.setStart(head, 0);
    selected.setEndAfter(frame);
    document.getSelection()?.removeAllRanges();
    document.getSelection()?.addRange(selected);
    const copy = new ClipboardEvent("copy", {
      bubbles: true,
      cancelable: true,
      clipboardData: new DataTransfer(),
    });
    head.dispatchEvent(copy);
    expect(copy.defaultPrevented).toBe(true);
    const plain = copy.clipboardData?.getData("text/plain") ?? "";
    expect(plain.startsWith("A comment's head.")).toBe(true);
    expect(plain.match(/cherry|banana|apple/g)).toEqual(["cherry", "banana", "apple"]);
    const html = copy.clipboardData?.getData("text/html") ?? "";
    expect(html.match(/cherry|banana|apple/g)).toEqual(["cherry", "banana", "apple"]);
    for (const word of ["rows", "Columns", "Search and filter"]) {
      expect(plain, word).not.toContain(word);
      expect(html, word).not.toContain(word);
    }
  } finally {
    document.getSelection()?.removeAllRanges();
    view.unmount();
    updateTableView(`${tableKey}:0`, () => EMPTY_TABLE_VIEW);
  }
});

/** The first cell of each body row of `frame`'s table that shows, in the order they stand. */
function shownFirstCells(frame: HTMLElement): (string | undefined)[] {
  return bodyRows(frame.querySelector("table"))
    .filter((row) => !row.hidden)
    .map((row) => row.firstElementChild?.textContent ?? undefined);
}

// A header whose words are a worded Dispatch link is painted with no `href`, so its column is
// keyed as its node reads it - the link's address - and its sort and its filter reach the model.
test("a header that is a worded Dispatch link sorts and filters its column", async () => {
  const user = userEvent.setup();
  const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
    documents: [],
    key,
    project: "CORE",
    status: "in_progress",
    title: `Issue ${key}`,
  }));
  const tableKey = `linked-${crypto.randomUUID()}`;
  const view = render(
    <MarkdownBody
      markdown={[
        "| [the spec](dispatch://CORE-2/spec) | Kind |",
        "| --- | --- |",
        "| cherry | stone |",
        "| apple | pome |",
        "| banana | berry |",
      ].join("\n")}
      tableKey={tableKey}
      taskComments={WHOLE_TEXT}
    />
  );
  try {
    await waitFor(() => expectFramed(view.container, [3]));
    const frame = view.container.querySelector<HTMLElement>("[data-markdown-table-frame]");
    const header = frame?.querySelector<HTMLElement>("th");
    const controls = header?.querySelector<HTMLElement>("[data-markdown-table-header-controls]");
    const bar = frame?.querySelector<HTMLElement>("[data-markdown-table-bar]");
    if (frame == null || header == null || controls == null || bar == null) {
      throw new Error("the table is not framed");
    }

    await user.click(within(controls).getByRole("button", { name: "Sort by CORE-2/spec" }));
    expect(header.getAttribute("aria-sort")).toBe("ascending");
    expect(shownFirstCells(frame)).toEqual(["apple", "banana", "cherry"]);

    await user.click(within(bar).getByRole("button", { name: "Search and filter" }));
    await user.click(within(controls).getByRole("button", { name: "Filter CORE-2/spec" }));
    await user.click(screen.getByRole("option", { name: /^banana/ }));
    expect(shownFirstCells(frame)).toEqual(["banana"]);
    await act(async () => {
      await Promise.all(getIssueSummary.mock.results.map(({ value }) => value));
    });
  } finally {
    view.unmount();
    updateTableView(`${tableKey}:0`, () => EMPTY_TABLE_VIEW);
    getIssueSummary.mockRestore();
  }
});

// A copy over a reference and a sorted table keeps what the page's copy of references writes of
// the reference - its `dispatch://` address in the text, a link at its absolute address in the
// rich text - and writes the rows the table shows, in the order they show.
test("a copy over a reference and a sorted table keeps the reference's address and the rows that show", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
    documents: [],
    key,
    project: "CORE",
    status: "in_progress",
    title: `Issue ${key}`,
  }));
  const tableKey = `cited-${crypto.randomUUID()}`;
  const view = render(
    <MarkdownBody
      markdown={[
        "See dispatch://CORE-1 first.",
        "",
        "| Fruit |",
        "| --- |",
        "| cherry |",
        "| apple |",
        "| banana |",
      ].join("\n")}
      tableKey={tableKey}
      taskComments={WHOLE_TEXT}
    />
  );
  try {
    await waitFor(() => expectFramed(view.container, [3]));
    await waitFor(() =>
      expect(
        view.container
          .querySelector('a[data-dispatch-ref="dispatch://CORE-1"]')
          ?.getAttribute("aria-label")
      ).toContain("Issue CORE-1")
    );
    act(() => {
      updateTableView(`${tableKey}:0`, (current) => ({
        ...current,
        sort: { column: "Fruit", desc: true },
      }));
    });
    const sentence = view.container.querySelector("p");
    const frame = view.container.querySelector("[data-markdown-table-frame]");
    if (sentence === null || frame === null)
      throw new Error("the sentence or the table is not drawn");
    const selected = document.createRange();
    selected.setStart(sentence, 0);
    selected.setEndAfter(frame);
    document.getSelection()?.removeAllRanges();
    document.getSelection()?.addRange(selected);
    const copy = new ClipboardEvent("copy", {
      bubbles: true,
      cancelable: true,
      clipboardData: new DataTransfer(),
    });
    sentence.dispatchEvent(copy);
    expect(copy.defaultPrevented).toBe(true);

    const plain = copy.clipboardData?.getData("text/plain") ?? "";
    expect(plain).toContain("See dispatch://CORE-1 first.");
    expect(plain.match(/cherry|banana|apple/g)).toEqual(["cherry", "banana", "apple"]);
    const markup = document.createElement("div");
    markup.innerHTML = copy.clipboardData?.getData("text/html") ?? "";
    expect(
      markup.querySelector('a[data-dispatch-ref="dispatch://CORE-1"]')?.getAttribute("href")
    ).toBe(new URL("/issues/CORE-1", document.baseURI).href);
    expect(
      [...markup.querySelectorAll("table tr")].map((row) => row.firstElementChild?.textContent)
    ).toEqual(["Fruit", "cherry", "banana", "apple"]);
    for (const word of ["rows", "Columns", "Search and filter"]) {
      expect(plain, word).not.toContain(word);
      expect(markup.textContent, word).not.toContain(word);
    }
  } finally {
    document.getSelection()?.removeAllRanges();
    view.unmount();
    updateTableView(`${tableKey}:0`, () => EMPTY_TABLE_VIEW);
    getIssueSummary.mockRestore();
  }
});
