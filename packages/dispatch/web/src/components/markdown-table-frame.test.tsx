import { beforeAll, expect, test } from "bun:test";
import { act, type RenderResult, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { installResizeObserver, layOutScrollBox } from "../__tests__/scroll-box";
import {
  loadedEngine,
  type MarkdownEngine,
  warmMarkdownRenderer,
} from "../features/refs/markdown-engine";
import { loadMarkdownTableModel, MarkdownTableFrames } from "./MarkdownTableFrame";
import { readMarkdownTable, readTableColumns } from "./markdown-table-cells";
import { domTableFrameHost, frameTableElement } from "./markdown-table-dom-host";
import type { MarkdownTableFrameHost } from "./markdown-table-frame-host";
import { drawRestingLine, frameLineButtons, RESTING_LINE } from "./markdown-table-resting-line";
import { EMPTY_TABLE_VIEW, readTableView, updateTableView } from "./markdown-table-state";
import { TABLE_SCROLL_LABEL } from "./table-scroll-label";

let engine: MarkdownEngine;

beforeAll(async () => {
  await Promise.all([warmMarkdownRenderer(), loadMarkdownTableModel()]);
  const ready = loadedEngine();
  if (ready === undefined) throw new Error("the Markdown engine did not load");
  engine = ready;
});

const FRUIT = [
  "| Name | Count | Kind |",
  "| --- | --: | --- |",
  "| cherry | 3 | stone |",
  "| apple | 10 | pome |",
  "| banana | 2 | berry |",
].join("\n");

/** A framed post table drawn from `markdown`, its view kept under `stateKey`. Given `widths`,
 *  each header is `widths[i]` px wide as the page lays it out - 34 px more while it holds its
 *  filter, as the open row draws one in it - with a 10 px font and 6 px of padding each side, so
 *  its floor is 42 px. */
function framed(
  markdown: string,
  widths: readonly number[] = [],
  stateKey = `frame-${crypto.randomUUID()}`
): { readonly host: MarkdownTableFrameHost; readonly done: () => void } {
  const node = engine.parse(markdown, "space", "text")?.firstChild;
  if (node === null || node === undefined) throw new Error("no table");
  const holder = document.createElement("div");
  holder.className = "dispatch-markdown";
  holder.append(
    engine.serializer.serializeFragment(node.type.schema.topNodeType.create(null, node).content, {
      document,
    })
  );
  document.body.append(holder);
  const table = holder.querySelector("table");
  if (table === null) throw new Error("the engine painted no table");
  const host = domTableFrameHost(frameTableElement(table), {
    columns: readTableColumns(node),
    id: stateKey,
    ownsScrollStop: true,
    readTable: () => readMarkdownTable(node),
    revision: 0,
    stateKey,
  });
  if (widths.length > 0) {
    host.headers.forEach(({ cell }, index) => {
      cell.style.fontSize = "10px";
      cell.style.paddingLeft = "6px";
      cell.style.paddingRight = "6px";
      cell.getBoundingClientRect = () => {
        const filter = cell.querySelector('[data-control="column-filter"]') === null ? 0 : 34;
        return new DOMRect(0, 0, (widths[index] ?? 50) + filter, 30);
      };
    });
  }
  return {
    done: () => {
      holder.remove();
      updateTableView(stateKey, () => EMPTY_TABLE_VIEW);
    },
    host,
  };
}

/** The first cell's text of each body row, in the order the rows stand, with whether each is
 *  hidden. */
function rowsShown(host: MarkdownTableFrameHost): string[] {
  return [...host.table.querySelectorAll("tbody[data-markdown-table-content] > tr")]
    .slice(1)
    .map(
      (row) =>
        `${row.querySelector("td")?.textContent}${(row as HTMLElement).hidden ? " (hidden)" : ""}`
    );
}

function colWidths(host: MarkdownTableFrameHost): string[] {
  return [...host.colgroup.querySelectorAll("col")].map((col) => col.style.width);
}

test("the read-only scroll box takes one named tab stop only while it overflows", () => {
  const observers = installResizeObserver();
  const { done, host } = framed(FRUIT);
  const view = render(<MarkdownTableFrames hosts={[host]} />);
  try {
    const box = { client: 400, scroll: 400 };
    layOutScrollBox(host.scrollBox, box);
    expect(observers.observed()).toEqual([host.scrollBox, host.table]);
    const stop = () => ({
      ariaLabel: host.scrollBox.getAttribute("aria-label"),
      role: host.scrollBox.getAttribute("role"),
      tabindex: host.scrollBox.getAttribute("tabindex"),
    });
    const none = { ariaLabel: null, role: null, tabindex: null };

    observers.resize();
    expect(stop()).toEqual(none);

    box.scroll = 900;
    observers.resize(host.table);
    expect(stop()).toEqual({ ariaLabel: TABLE_SCROLL_LABEL, role: "region", tabindex: "0" });

    box.scroll = 400;
    observers.resize(host.scrollBox);
    expect(stop()).toEqual(none);
  } finally {
    view.unmount();
    done();
    observers.restore();
  }
});

test("the bar at rest counts the rows beside Columns and Search and filter, and the table keeps its own widths", () => {
  const fruit = framed(FRUIT);
  const single = framed("| Only |\n| --- |\n| one |");
  const view = render(<MarkdownTableFrames hosts={[fruit.host, single.host]} />);
  try {
    const bar = within(fruit.host.bar);
    expect(bar.getByText("3 rows")).toBeInTheDocument();
    expect(bar.getByRole("button", { name: "Columns" })).toBeInTheDocument();
    expect(bar.getByRole("button", { name: "Search and filter" })).toBeInTheDocument();
    expect(within(single.host.bar).getByText("1 row")).toBeInTheDocument();
    expect(bar.queryByRole("searchbox")).toBeNull();
    expect(fruit.host.frame.querySelector('[data-control="column-filter"]')).toBeNull();

    expect(
      fruit.host.headers.map(({ controls }) =>
        within(controls).getByRole("button").getAttribute("aria-label")
      )
    ).toEqual(["Sort by Name", "Sort by Count", "Sort by Kind"]);
    for (const { cell, resize } of fruit.host.headers) {
      expect(cell).not.toHaveAttribute("aria-sort");
      expect(resize.children).toHaveLength(1);
    }
    expect(fruit.host.colgroup.children).toHaveLength(0);
    expect(fruit.host.table).not.toHaveAttribute("data-markdown-table-resized");
    expect(fruit.host.table).not.toHaveAttribute("style");
    expect(fruit.host.frame.querySelector("[style]")).toBeNull();
  } finally {
    view.unmount();
    fruit.done();
    single.done();
  }
});

/** The page's idle callbacks, held until `idle` runs them: happy-dom has none, and a frame on a
 *  page with none draws its header controls at its first draw. */
function holdIdleCallbacks(): { readonly idle: () => void; readonly restore: () => void } {
  const held = new Map<number, IdleRequestCallback>();
  let next = 0;
  const original = {
    cancel: globalThis.cancelIdleCallback,
    request: globalThis.requestIdleCallback,
  };
  globalThis.requestIdleCallback = (callback) => {
    next += 1;
    held.set(next, callback);
    return next;
  };
  globalThis.cancelIdleCallback = (id) => {
    held.delete(id);
  };
  return {
    idle: () =>
      act(() => {
        for (const [id, callback] of [...held]) {
          held.delete(id);
          callback({ didTimeout: false, timeRemaining: () => 50 });
        }
      }),
    restore: () => {
      if (original.request === undefined) Reflect.deleteProperty(globalThis, "requestIdleCallback");
      else globalThis.requestIdleCallback = original.request;
      if (original.cancel === undefined) Reflect.deleteProperty(globalThis, "cancelIdleCallback");
      else globalThis.cancelIdleCallback = original.cancel;
    },
  };
}

test("the line comes first, and each header's controls once the browser is idle, at the first focus or pointer in the frame, or while its view is on", async () => {
  const idle = holdIdleCallbacks();
  const user = userEvent.setup();
  const focused = framed(FRUIT);
  const pointed = framed(FRUIT);
  const waiting = framed(FRUIT);
  const sorted = framed(FRUIT);
  updateTableView(sorted.host.stateKey, (current) => ({
    ...current,
    sort: { column: "Count", desc: false },
  }));
  /** Each header's sort control, by its name, and how many edges each header holds. */
  const controlsOf = ({ host }: { readonly host: MarkdownTableFrameHost }) => ({
    edges: host.headers.map(({ resize }) => resize.children.length),
    sorts: host.headers.map(
      ({ controls }) => within(controls).queryByRole("button")?.getAttribute("aria-label") ?? null
    ),
  });
  const none = { edges: [0, 0, 0], sorts: [null, null, null] };
  const drawn = { edges: [1, 1, 1], sorts: ["Sort by Name", "Sort by Count", "Sort by Kind"] };
  const view = render(
    <MarkdownTableFrames hosts={[focused.host, pointed.host, waiting.host, sorted.host]} />
  );
  try {
    for (const frame of [focused, pointed, waiting]) {
      expect(within(frame.host.bar).getByRole("button", { name: "Columns" })).toBeInTheDocument();
      expect(controlsOf(frame)).toEqual(none);
    }
    expect(controlsOf(sorted)).toEqual(drawn);

    // Tab stops on the line first, and goes on from it to the header's sort control.
    await user.tab();
    expect(within(focused.host.bar).getByRole("button", { name: "Columns" })).toHaveFocus();
    expect(controlsOf(focused)).toEqual(drawn);
    await user.tab();
    await user.tab();
    expect(
      within(focused.host.headers[0]?.controls ?? focused.host.frame).getByRole("button")
    ).toHaveFocus();

    await user.hover(within(pointed.host.bar).getByText("3 rows"));
    expect(controlsOf(pointed)).toEqual(drawn);
    expect(controlsOf(waiting)).toEqual(none);

    idle.idle();
    expect(controlsOf(waiting)).toEqual(drawn);
  } finally {
    view.unmount();
    for (const frame of [focused, pointed, waiting, sorted]) frame.done();
    idle.restore();
  }
});

/** The markup of `node`, each element's attributes in the order of their names, without the mark
 *  of a copy of the line at rest. */
function markupOf(node: Node | null | undefined): string {
  if (node === null || node === undefined) return "";
  if (!(node instanceof Element)) return node.textContent ?? "";
  const attributes = node
    .getAttributeNames()
    .filter((name) => name !== RESTING_LINE)
    .sort()
    .map((name) => `${name}="${node.getAttribute(name)}"`);
  const inner = [...node.childNodes].map(markupOf).join("");
  return `<${node.localName} ${attributes.join(" ")}>${inner}</${node.localName}>`;
}

test("a place's copy of the line at rest is the frame's own line, which takes its place at the first focus, click or idle, with the focus and the press", async () => {
  const idle = holdIdleCallbacks();
  const own = framed(FRUIT);
  const resting = [framed(FRUIT), framed(FRUIT), framed(FRUIT)].map((frame) => {
    drawRestingLine(frame.host.bar, frame.host.rowCount);
    return { ...frame, host: { ...frame.host, restingLine: true } };
  });
  const [focused, clicked, waiting] = resting;
  if (focused === undefined || clicked === undefined || waiting === undefined) {
    throw new Error("no frames");
  }
  const view = render(
    <MarkdownTableFrames hosts={[own.host, focused.host, clicked.host, waiting.host]} />
  );
  /** Whether `frame` drew its own line and its header controls. */
  const live = ({ host }: { readonly host: MarkdownTableFrameHost }) => ({
    resting: host.bar.querySelector(`[${RESTING_LINE}]`) !== null,
    sorts: host.headers.filter(({ controls }) => controls.childElementCount > 0).length,
    own: frameLineButtons(host.bar).length,
  });
  try {
    expect(own.host.bar.firstElementChild).not.toBeNull();
    expect(markupOf(focused.host.bar.firstElementChild)).toBe(
      markupOf(own.host.bar.firstElementChild)
    );
    for (const frame of resting) expect(live(frame)).toEqual({ own: 0, resting: true, sorts: 0 });

    const columns = within(focused.host.bar).getByRole("button", { name: "Columns" });
    act(() => columns.focus());
    expect(live(focused)).toEqual({ own: 2, resting: false, sorts: 3 });
    expect(within(focused.host.bar).getByRole("button", { name: "Columns" })).toHaveFocus();

    const open = within(clicked.host.bar).getByRole("button", { name: "Search and filter" });
    await act(async () => open.click());
    expect(live(clicked).resting).toBe(false);
    expect(
      within(clicked.host.bar).getByRole("searchbox", { name: "Search this table" })
    ).toHaveFocus();

    expect(live(waiting)).toEqual({ own: 0, resting: true, sorts: 0 });
    idle.idle();
    expect(live(waiting)).toEqual({ own: 2, resting: false, sorts: 3 });
  } finally {
    view.unmount();
    for (const frame of [own, ...resting]) frame.done();
    idle.restore();
  }
});

test("a sort shows its chip and the header's aria-sort, and a press on the chip removes it", async () => {
  const user = userEvent.setup();
  const { done, host } = framed(FRUIT);
  const view = render(<MarkdownTableFrames hosts={[host]} />);
  try {
    const name = host.headers[0];
    if (name === undefined) throw new Error("no header");
    const sortName = within(name.controls).getByRole("button", { name: "Sort by Name" });

    await user.click(sortName);
    expect(name.cell).toHaveAttribute("aria-sort", "ascending");
    expect(
      within(host.bar).getByRole("button", { name: /^Sorted by Name, A to Z/ })
    ).toBeInTheDocument();
    expect(rowsShown(host)).toEqual(["apple", "banana", "cherry"]);

    await user.click(sortName);
    expect(name.cell).toHaveAttribute("aria-sort", "descending");
    expect(rowsShown(host)).toEqual(["cherry", "banana", "apple"]);

    // A press on another column sorts by it alone.
    const count = host.headers[1];
    await user.click(
      within(count?.controls ?? host.frame).getByRole("button", { name: "Sort by Count" })
    );
    expect(name.cell).not.toHaveAttribute("aria-sort");
    expect(count?.cell).toHaveAttribute("aria-sort", "ascending");
    expect(rowsShown(host)).toEqual(["banana", "cherry", "apple"]);

    await user.click(within(host.bar).getByRole("button", { name: /^Sorted by Count, A to Z/ }));
    expect(count?.cell).not.toHaveAttribute("aria-sort");
    expect(within(host.bar).queryByRole("button", { name: /^Sorted by/ })).toBeNull();
    expect(rowsShown(host)).toEqual(["cherry", "apple", "banana"]);
    expect(within(host.bar).getByRole("button", { name: "Search and filter" })).toHaveFocus();
    expect(readTableView(host.stateKey)).toBe(EMPTY_TABLE_VIEW);
  } finally {
    view.unmount();
    done();
  }
});

test("Search and filter opens with the focus in its search box, and Close shuts it and hands the focus back", async () => {
  const user = userEvent.setup();
  const { done, host } = framed(FRUIT);
  const view = render(<MarkdownTableFrames hosts={[host]} />);
  try {
    await user.click(within(host.bar).getByRole("button", { name: "Search and filter" }));
    const search = within(host.bar).getByRole("searchbox", { name: "Search this table" });
    expect(search).toHaveFocus();
    expect(host.bar.querySelector('[data-control="control-row"]')).not.toBeNull();
    expect(within(host.bar).getByText("3 of 3 rows")).toBeInTheDocument();
    for (const { controls } of host.headers) {
      expect(controls.querySelector('[data-control="column-filter"]')).not.toBeNull();
    }
    // Open with nothing narrowed, every row shows and the table is no view.
    expect(rowsShown(host)).toEqual(["cherry", "apple", "banana"]);

    await user.type(search, "AN");
    expect(within(host.bar).getByText("1 of 3 rows")).toBeInTheDocument();
    expect(rowsShown(host)).toEqual(["banana", "cherry (hidden)", "apple (hidden)"]);

    await user.click(within(host.bar).getByRole("button", { name: "Close" }));
    expect(within(host.bar).queryByRole("searchbox")).toBeNull();
    expect(host.frame.querySelector('[data-control="column-filter"]')).toBeNull();
    expect(within(host.bar).getByRole("button", { name: "Search and filter" })).toHaveFocus();
    expect(rowsShown(host)).toEqual(["cherry", "apple", "banana"]);
    expect(readTableView(host.stateKey)).toBe(EMPTY_TABLE_VIEW);
  } finally {
    view.unmount();
    done();
  }
});

test("Clear takes off the search, each filter and the sort, and keeps the widths and the open row", async () => {
  const user = userEvent.setup();
  const { done, host } = framed(FRUIT, [100, 80, 120]);
  const view = render(<MarkdownTableFrames hosts={[host]} />);
  try {
    await user.click(within(host.bar).getByRole("button", { name: "Columns" }));
    await user.click(screen.getByRole("button", { name: "Make Name wider" }));
    await user.click(within(host.bar).getByRole("button", { name: "Search and filter" }));
    await user.type(within(host.bar).getByRole("searchbox", { name: "Search this table" }), "e");
    await user.click(
      within(host.headers[1]?.controls ?? host.frame).getByRole("button", { name: "Sort by Count" })
    );
    act(() =>
      updateTableView(host.stateKey, (current) => ({
        ...current,
        filters: new Map([["Kind", ["pome", "stone"]]]),
      }))
    );
    expect(
      within(host.bar).getByRole("button", { name: "Remove Kind: pome, stone filter" })
    ).toBeInTheDocument();
    expect(rowsShown(host)).toEqual(["cherry", "apple", "banana (hidden)"]);

    await user.click(within(host.bar).getByRole("button", { name: "Clear" }));
    expect(within(host.bar).getByRole("searchbox", { name: "Search this table" })).toHaveValue("");
    expect(within(host.bar).queryByRole("button", { name: /filter$/ })).toBeNull();
    expect(host.headers[1]?.cell).not.toHaveAttribute("aria-sort");
    expect(rowsShown(host)).toEqual(["cherry", "apple", "banana"]);
    expect(readTableView(host.stateKey)).toEqual({
      ...EMPTY_TABLE_VIEW,
      open: true,
      starts: new Map([
        ["Name", 100],
        ["Count", 80],
        ["Kind", 120],
      ]),
      widths: new Map([["Name", 124]]),
    });
    expect(colWidths(host)).toEqual(["124px", "80px", "120px"]);
  } finally {
    view.unmount();
    done();
  }
});

test("a width step writes every column's width and the table's, and Narrower stops at the floor", async () => {
  const user = userEvent.setup();
  const { done, host } = framed(FRUIT, [100, 60, 120]);
  const view = render(<MarkdownTableFrames hosts={[host]} />);
  try {
    await user.click(within(host.bar).getByRole("button", { name: "Columns" }));
    await user.click(screen.getByRole("button", { name: "Make Name wider" }));
    expect(colWidths(host)).toEqual(["124px", "60px", "120px"]);
    expect(host.table).toHaveAttribute("data-markdown-table-resized", "true");
    expect(host.table.style.width).toBe("304px");

    // 60 px less one step is under the floor of 3em (30 px) and the padding (12 px).
    const narrower = screen.getByRole("button", { name: "Make Count narrower" });
    await user.click(narrower);
    expect(colWidths(host)).toEqual(["124px", "42px", "120px"]);
    expect(narrower).toHaveAttribute("aria-disabled", "true");
    await user.click(narrower);
    expect(colWidths(host)).toEqual(["124px", "42px", "120px"]);
    expect(host.table.style.width).toBe("286px");
  } finally {
    view.unmount();
    done();
  }
});

test("a touch drag of a header's edge sets its column's width, held at the floor, and a double click gives back its start", async () => {
  const user = userEvent.setup();
  const { done, host } = framed(FRUIT, [100, 80, 120]);
  const view = render(<MarkdownTableFrames hosts={[host]} />);
  try {
    const edge = host.headers[1]?.resize.firstElementChild;
    if (edge === null || edge === undefined) throw new Error("the header has no edge");
    await user.pointer([
      { coords: { clientX: 300 }, keys: "[TouchA>]", target: edge },
      { coords: { clientX: 380 }, pointerName: "TouchA", target: edge },
    ]);
    expect(colWidths(host)).toEqual(["100px", "160px", "120px"]);
    expect(host.table.style.width).toBe("380px");
    // Another pointer moves nothing.
    await user.pointer({ coords: { clientX: 500 }, pointerName: "mouse", target: edge });
    expect(colWidths(host)).toEqual(["100px", "160px", "120px"]);
    await user.pointer([
      { coords: { clientX: -700 }, pointerName: "TouchA", target: edge },
      { keys: "[/TouchA]", target: edge },
    ]);
    expect(colWidths(host)).toEqual(["100px", "42px", "120px"]);
    expect(readTableView(host.stateKey).widths).toEqual(new Map([["Count", 42]]));

    await user.dblClick(edge);
    expect(host.colgroup.children).toHaveLength(0);
    expect(host.table).not.toHaveAttribute("style");
  } finally {
    view.unmount();
    done();
  }
});

test("Default width of the last column set takes the cols, the attribute and the style away", async () => {
  const user = userEvent.setup();
  const { done, host } = framed(FRUIT, [100, 80, 120]);
  const view = render(<MarkdownTableFrames hosts={[host]} />);
  try {
    await user.click(within(host.bar).getByRole("button", { name: "Columns" }));
    const reset = screen.getByRole("button", { name: "Kind default width" });
    expect(reset).toHaveAttribute("aria-disabled", "true");
    await user.click(screen.getByRole("button", { name: "Make Kind wider" }));
    await user.click(screen.getByRole("button", { name: "Make Name wider" }));
    expect(colWidths(host)).toEqual(["124px", "80px", "144px"]);
    expect(reset).not.toHaveAttribute("aria-disabled");

    await user.click(reset);
    expect(colWidths(host)).toEqual(["124px", "80px", "120px"]);
    expect(host.table.style.width).toBe("324px");

    await user.click(screen.getByRole("button", { name: "Name default width" }));
    expect(host.colgroup.children).toHaveLength(0);
    expect(host.table).not.toHaveAttribute("data-markdown-table-resized");
    expect(host.table).not.toHaveAttribute("style");
    expect(readTableView(host.stateKey)).toBe(EMPTY_TABLE_VIEW);
  } finally {
    view.unmount();
    done();
  }
});

// A column's key is its header's words, so a header named after a member of `Object.prototype`
// reads that member nowhere: its width is none until one is set, and a width set is a number.
test("a header named constructor, __proto__ or toString has no width until one is set, and no filter is on", async () => {
  const user = userEvent.setup();
  const { done, host } = framed(
    [
      "| constructor | \\_\\_proto\\_\\_ | toString |",
      "| --- | --- | --- |",
      "| cherry | 3 | stone |",
      "| apple | 10 | pome |",
    ].join("\n"),
    [100, 80, 120]
  );
  const view = render(<MarkdownTableFrames hosts={[host]} />);
  try {
    expect(host.columns.map((column) => column.key)).toEqual([
      "constructor",
      "__proto__",
      "toString",
    ]);
    expect(host.colgroup.children).toHaveLength(0);
    expect(host.table).not.toHaveAttribute("style");
    await user.click(within(host.bar).getByRole("button", { name: "Columns" }));
    for (const name of ["constructor", "__proto__", "toString"]) {
      expect(screen.getByRole("button", { name: `${name} default width` }), name).toHaveAttribute(
        "aria-disabled",
        "true"
      );
    }

    await user.click(screen.getByRole("button", { name: "Make constructor wider" }));
    await user.click(screen.getByRole("button", { name: "Make __proto__ wider" }));
    expect(colWidths(host)).toEqual(["124px", "104px", "120px"]);
    expect(host.table.style.width).toBe("348px");
    expect(readTableView(host.stateKey).widths).toEqual(
      new Map([
        ["constructor", 124],
        ["__proto__", 104],
      ])
    );
    expect(screen.getByRole("button", { name: "toString default width" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await user.click(screen.getByRole("button", { name: "__proto__ default width" }));
    expect(colWidths(host)).toEqual(["124px", "80px", "120px"]);

    await user.click(within(host.bar).getByRole("button", { name: "Search and filter" }));
    expect(within(host.bar).getByText("2 of 2 rows")).toBeInTheDocument();
    expect(within(host.bar).queryByRole("button", { name: /filter$/ })).toBeNull();
    expect(rowsShown(host)).toEqual(["cherry", "apple"]);
  } finally {
    view.unmount();
    done();
  }
});

// The start widths of the columns the reader left alone are kept in the view from the first width
// set, so a frame drawn again over the same view - a repaint, an editor built again - while
// Search and filter is open, whose filters widen the headers, lays every column out as before.
test("a frame drawn again over its view keeps every column's width while Search and filter is open", async () => {
  const user = userEvent.setup();
  const stateKey = `frame-${crypto.randomUUID()}`;
  const first = framed(FRUIT, [100, 80, 120], stateKey);
  const second = framed(FRUIT, [100, 80, 120], stateKey);
  const firstView = render(<MarkdownTableFrames hosts={[first.host]} />);
  let secondView: RenderResult | undefined;
  try {
    await user.click(within(first.host.bar).getByRole("button", { name: "Columns" }));
    await user.click(screen.getByRole("button", { name: "Make Count wider" }));
    await user.click(within(first.host.bar).getByRole("button", { name: "Search and filter" }));
    expect(first.host.frame.querySelector('[data-control="column-filter"]')).not.toBeNull();
    expect(colWidths(first.host)).toEqual(["100px", "104px", "120px"]);
    firstView.unmount();

    secondView = render(<MarkdownTableFrames hosts={[second.host]} />);
    expect(second.host.frame.querySelector('[data-control="column-filter"]')).not.toBeNull();
    expect(colWidths(second.host)).toEqual(["100px", "104px", "120px"]);
    expect(second.host.table.style.width).toBe("324px");
  } finally {
    if (secondView === undefined) firstView.unmount();
    else secondView.unmount();
    second.done();
    first.done();
  }
});
