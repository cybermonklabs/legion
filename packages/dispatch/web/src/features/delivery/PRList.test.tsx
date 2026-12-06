import { afterEach, expect, spyOn, test } from "bun:test";
import { act, cleanup, render, screen } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { endWindowScroll } from "../../__tests__/scroll-box";
import type { DeliveryPR } from "../../api/types";
import { SORT_MARK_WIDTH } from "../../components/DataTable";
import { surfaceMutedHoverBg } from "../../theme/classes";
import { surfaceBg, surfaceMutedBg } from "../../theme/shell-classes";
import { KeymapProvider } from "../shell/KeymapProvider";
import { appKeymap } from "../shell/keymap";
import type { SeriesToken } from "./lib/colorScale";
import { ROW_HEIGHT_PX } from "./lib/prList";
import { PRList } from "./PRList";

const base: DeliveryPR = {
  additions: 1,
  author: "octocat",
  components: [],
  created_at: "2024-06-01T00:00:00Z",
  deletions: 1,
  deploy_run: null,
  deployed_at: null,
  deployed_status: "waiting",
  first_commit_at: null,
  id: "acme/widgets#1",
  issue: null,
  issue_title: null,
  merged_at: "2024-06-01T01:00:00Z",
  number: 1,
  parent_agent: null,
  partial: false,
  priority: null,
  priority_from: null,
  repo: "acme/widgets",
  rework: false,
  sessions: [],
  title: "feat: widget 1",
  unfetchable_reason: null,
  url: "https://github.com/acme/widgets/pull/1",
};

/** `count` pull requests, newest merge first by number, so the default sort (merged, newest
 *  first) lists them as #1, #2, ... */
function prs(count: number): DeliveryPR[] {
  return Array.from({ length: count }, (_, i) => ({
    ...base,
    id: `acme/widgets#${i + 1}`,
    merged_at: new Date(Date.parse("2024-06-02T00:00:00Z") - (i + 1) * 60_000).toISOString(),
    number: i + 1,
    title: `feat: widget ${i + 1}`,
    url: `https://github.com/acme/widgets/pull/${i + 1}`,
  }));
}

/** The unit DOM has no layout engine, so the test supplies the two measurements the table reads:
 *  the height of the box the rows scroll in, which is the window it draws, and the height of a
 *  drawn row, which is what the virtualizer measures each one to be. */
function measureBoxAt(height: number): () => void {
  const box = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  const row = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return this.dataset.testid === "delivery-pr-list" ? height : (box?.get?.call(this) ?? 0);
    },
  });
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get() {
      return this.dataset.prRow === undefined ? (row?.get?.call(this) ?? 0) : ROW_HEIGHT_PX;
    },
  });
  return () => {
    if (box !== undefined) Object.defineProperty(HTMLElement.prototype, "clientHeight", box);
    else Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
    if (row !== undefined) Object.defineProperty(HTMLElement.prototype, "offsetHeight", row);
    else Reflect.deleteProperty(HTMLElement.prototype, "offsetHeight");
  };
}

function renderList(
  rows: DeliveryPR[],
  {
    onSelect = (_id: string) => {},
    onSelectRun = (_id: number) => {},
    selectedId,
    colorScale = new Map(),
  }: {
    onSelect?: (id: string) => void;
    onSelectRun?: (id: number) => void;
    selectedId?: string;
    colorScale?: ReadonlyMap<string, SeriesToken>;
  } = {}
) {
  return render(
    <KeymapProvider>
      <PRList
        allRepos={["acme/widgets"]}
        colorBy="repo"
        colorScale={colorScale}
        columnFilters={[]}
        counted
        facetCounts={{}}
        issueTitles={{}}
        onColumnFiltersChange={() => {}}
        onSelect={onSelect}
        onSelectRun={onSelectRun}
        onSortingChange={() => {}}
        prs={rows}
        selectedId={selectedId}
        sessionGroups={[]}
        sorting={[{ id: "merged", desc: true }]}
      />
    </KeymapProvider>
  );
}

/** The rows drawn, by the id each carries. */
function drawnRows(): string[] {
  return [...document.querySelectorAll<HTMLElement>("[data-pr-row]")].map(
    (row) => row.dataset.prRow ?? ""
  );
}

/** The scroll a browser would do and report: happy-dom lays nothing out and scrolls no box, so
 *  the test moves the box where the table asked to be taken and fires the event that follows,
 *  which is what draws the rows at that offset. */
function scrolledTo(top: number): void {
  act(() => {
    const box = screen.getByTestId("delivery-pr-list");
    box.scrollTop = top;
    box.dispatchEvent(new Event("scroll"));
  });
}

test("the list renders only its first window of rows, and a taller viewport renders more", () => {
  const restore = measureBoxAt(10 * ROW_HEIGHT_PX);
  try {
    renderList(prs(200));
    const shown = drawnRows();
    expect(shown[0]).toBe("acme/widgets#1");
    expect(shown.length).toBeLessThan(200);
    cleanup();
    restore();

    const taller = measureBoxAt(40 * ROW_HEIGHT_PX);
    try {
      renderList(prs(200));
      expect(drawnRows().length).toBeGreaterThan(shown.length);
    } finally {
      cleanup();
      taller();
    }
  } finally {
    cleanup();
    restore();
  }
});

test("arrowing past the last rendered row renders and focuses the next, and Home and End jump to the ends", async () => {
  const user = userEvent.setup();
  const restore = measureBoxAt(10 * ROW_HEIGHT_PX);
  const opened: string[] = [];
  try {
    renderList(prs(200), { onSelect: (id) => opened.push(id) });
    const box = screen.getByTestId("delivery-pr-list");
    // What the box scrolls, which happy-dom does not lay out: its 200 rows. The table asks the
    // box to go no further than that (the virtualizer bounds each scroll it asks for by the box's
    // scroll height), so without it every scroll the table asks for is to 0.
    Object.defineProperty(box, "scrollHeight", {
      configurable: true,
      get: () => 200 * ROW_HEIGHT_PX,
    });
    const drawn = drawnRows().length;
    expect(drawn).toBeLessThan(200);
    const rows = () => [...document.querySelectorAll<HTMLElement>("[data-pr-row]")];
    // No row is a Tab stop, as no row of the application's one table is: a row takes the focus
    // from a press on it, and the arrows walk the rows from the row that holds it.
    expect(rows().filter((row) => row.tabIndex === 0).length).toBe(0);
    act(() => rows()[0]?.focus());
    expect(document.activeElement).toBe(rows()[0] as HTMLElement);
    await user.keyboard("{ArrowDown}");
    await user.keyboard("{ArrowUp}");
    expect(document.activeElement).toBe(rows()[0] as HTMLElement);

    // The arrows walk the rows of the first window, which are drawn, and the press past its last
    // row asks the box to scroll to the row after it: as far as shows that row whole, its foot at
    // the box's foot. happy-dom moves the box where the table asks and fires no event, so the box
    // reads where the table asked before the test fires the scroll that follows.
    for (let i = 0; i < drawn; i += 1) {
      await user.keyboard("{ArrowDown}");
    }
    const next = (drawn + 1 - 10) * ROW_HEIGHT_PX;
    expect(box.scrollTop).toBe(next);
    scrolledTo(next);
    // Each scroll ends on the table's own timer: inside `act`, before the row reads on
    // (`endWindowScroll`), as at the Home below.
    await endWindowScroll();
    // The row after the last one of the first window: the table scrolled to it, drew it, and
    // put focus there.
    expect(document.activeElement?.getAttribute("data-pr-row")).toBe(`acme/widgets#${drawn + 1}`);
    expect(document.activeElement?.textContent).toContain(`feat: widget ${drawn + 1}`);

    await user.keyboard("{End}");
    // The foot of the list: a row the window never held, which the table asks the box to show at
    // its foot, so only the scroll that follows the key draws it.
    const foot = (200 - 10) * ROW_HEIGHT_PX;
    expect(box.scrollTop).toBe(foot);
    scrolledTo(foot);
    await endWindowScroll();
    expect(document.activeElement?.getAttribute("data-pr-row")).toBe("acme/widgets#200");
    await user.keyboard("{Home}");
    expect(box.scrollTop).toBe(0);
    scrolledTo(0);
    // The last scroll ends on the table's own timer: inside `act`, before the row reads on.
    await endWindowScroll();
    expect(document.activeElement?.getAttribute("data-pr-row")).toBe("acme/widgets#1");

    await user.keyboard("{Enter}");
    expect(opened).toEqual(["acme/widgets#1"]);
  } finally {
    cleanup();
    restore();
  }
});

test("a deployed row's 'deployed' opens its deploy run, and the row's own click opens the PR", async () => {
  const user = userEvent.setup();
  const restore = measureBoxAt(10 * ROW_HEIGHT_PX);
  const opened: string[] = [];
  const runs: number[] = [];
  try {
    renderList(
      [
        {
          ...base,
          deploy_run: 500,
          deployed_at: "2024-06-01T01:40:00Z",
          deployed_status: "deployed",
        },
      ],
      { onSelect: (id) => opened.push(id), onSelectRun: (id) => runs.push(id) }
    );
    await user.click(screen.getByRole("button", { name: "Open deploy run #500" }));
    expect(runs).toEqual([500]);
    expect(opened).toEqual([]);
  } finally {
    cleanup();
    restore();
  }
});

test("the list shows merge-to-production lead times in minutes and hours", () => {
  const restore = measureBoxAt(10 * ROW_HEIGHT_PX);
  try {
    renderList(
      prs(2).map((pr) => ({
        ...pr,
        merged_at: "2024-06-01T01:00:00Z",
        deployed_at: pr.number === 1 ? "2024-06-01T01:05:00Z" : "2024-06-01T03:00:00Z",
        deployed_status: "deployed",
      }))
    );
    const times = screen.getAllByTitle("Merge to production");
    expect(times.map((time) => time.textContent)).toEqual(["5.0m", "2.0h"]);
  } finally {
    cleanup();
    restore();
  }
});

// The rows' hover: the row carried it, but each cell of an unselected row painted the surface,
// and a cell's background covers its row's, so the hover never showed. The row paints the surface
// and its hover, and only a selected row's cells paint, in the selected colour.
test("an unselected row's hover shows on every cell, and a selected row keeps its colour", () => {
  const restore = measureBoxAt(10 * ROW_HEIGHT_PX);
  try {
    renderList(prs(2), { selectedId: "acme/widgets#2" });
    const plain = document.querySelector<HTMLElement>('[data-pr-row="acme/widgets#1"]');
    const picked = document.querySelector<HTMLElement>('[data-pr-row="acme/widgets#2"]');
    if (plain === null || picked === null) throw new Error("the two rows are not drawn");

    expect(plain).toHaveClass(...surfaceBg.split(" "), ...surfaceMutedHoverBg.split(" "));
    const plainCells = [...plain.querySelectorAll("td")];
    expect(plainCells.length).toBeGreaterThan(0);
    // No cell of the unselected row paints a background over the row's, in any state or theme.
    expect(
      plainCells.flatMap((cell) => [...cell.classList].filter((name) => /(^|:)bg-/.test(name)))
    ).toEqual([]);

    expect(picked).toHaveClass(...surfaceMutedBg.split(" "));
    for (const cell of picked.querySelectorAll("td")) {
      expect(cell).toHaveClass(...surfaceMutedBg.split(" "));
    }
  } finally {
    cleanup();
    restore();
  }
});

// Each row leads with its merge's dot, drawn in the `--color-series-*` token the window's colour
// scale gives its value (here its repository), as a `var()` so the token's own value follows the
// scheme; a value the scale holds no colour for takes the placeholder's grey token.
test("renders merge colour dot with var(--color-series-*) and placeholder token", () => {
  const restore = measureBoxAt(10 * ROW_HEIGHT_PX);
  try {
    renderList([base, { ...base, id: "acme/gadgets#2", number: 2, repo: "acme/gadgets" }], {
      colorScale: new Map<string, SeriesToken>([["acme/widgets", "--color-series-1"]]),
    });
    const dots = Object.fromEntries(
      [...document.querySelectorAll<HTMLElement>("[data-pr-row]")].map((row) => [
        row.dataset.prRow ?? "",
        row.querySelector<HTMLElement>("td:first-child [aria-hidden='true']")?.style
          .backgroundColor,
      ])
    );
    expect(dots).toEqual({
      "acme/gadgets#2": "var(--color-series-placeholder)",
      "acme/widgets#1": "var(--color-series-1)",
    });
  } finally {
    cleanup();
    restore();
  }
});

/** Presses `keys` (user-event's spelling) where the focus is, and answers whether the page took
 *  the press: a key nothing prevents is the browser's, which scrolls the page with an arrow. The
 *  listener that reads it is added to the window after the keymap's own, so it sees what the
 *  keymap did. */
async function taken(user: UserEvent, keys: string): Promise<boolean> {
  let prevented = false;
  const read = (event: KeyboardEvent) => {
    prevented = event.defaultPrevented;
  };
  window.addEventListener("keydown", read);
  try {
    await user.keyboard(keys);
  } finally {
    window.removeEventListener("keydown", read);
  }
  return prevented;
}

// INFRA-3135's review round 1 (thread PRRT_kwDORFy7ds63p6zE): the arrows were the list's while
// it held any row, so with the focus on the page's body, a header or a control outside the list
// they moved the focus into it and the page no longer scrolled. A row that holds the focus is the
// only place they are the list's, as before the shared table.
test("Up and Down are the list's only while a row holds the focus, and the page's everywhere else", async () => {
  const user = userEvent.setup();
  const restore = measureBoxAt(10 * ROW_HEIGHT_PX);
  try {
    renderList(prs(3));
    const rows = () => [...document.querySelectorAll<HTMLElement>("[data-pr-row]")];
    // The page's body, then a header's sort button: neither key is taken, and no row is focused.
    expect(document.activeElement).toBe(document.body);
    expect(await taken(user, "{ArrowDown}")).toBe(false);
    expect(await taken(user, "{ArrowUp}")).toBe(false);
    expect(document.activeElement).toBe(document.body);
    const header = screen.getByRole("button", { name: /^Merged/ });
    act(() => header.focus());
    expect(await taken(user, "{ArrowDown}")).toBe(false);
    expect(await taken(user, "{ArrowUp}")).toBe(false);
    expect(document.activeElement).toBe(header);

    // A row's own link, which Tab reaches: the focus is in a row, so the arrows walk the rows.
    act(() => rows()[0]?.querySelector("a")?.focus());
    expect(await taken(user, "{ArrowDown}")).toBe(true);
    expect(document.activeElement).toBe(rows()[1] as HTMLElement);
    expect(await taken(user, "{ArrowUp}")).toBe(true);
    expect(document.activeElement).toBe(rows()[0] as HTMLElement);
  } finally {
    cleanup();
    restore();
  }
});

// The same thread: `x` was registered for this list and listed in the shortcut help as "Select
// or deselect the focused row", though the list selects nothing, so the key did nothing.
test("the list registers no select key, so the shortcut help lists no x for it", async () => {
  const user = userEvent.setup();
  const restore = measureBoxAt(10 * ROW_HEIGHT_PX);
  try {
    renderList(prs(3));
    expect(
      appKeymap
        .describe()
        .filter((entry) => entry.scope === "delivery")
        .map((entry) => [entry.id, entry.keys])
    ).toEqual([
      ["delivery-next", ["ArrowDown"]],
      ["delivery-previous", ["ArrowUp"]],
      ["delivery-open", ["o"]],
      ["delivery-open-enter", ["Enter"]],
    ]);
    // And on a focused row, `x` is the browser's.
    act(() => document.querySelector<HTMLElement>("[data-pr-row]")?.focus());
    expect(await taken(user, "x")).toBe(false);
  } finally {
    cleanup();
    restore();
  }
});

// INFRA-3135's review round 1, R10: the List and the priorities table name their title column as
// the one whose header stacks in a box under 640 px; the Delivery list named none, so on a phone
// its Title header was drawn as no other table's is. It names its `title` too.
test("the list stacks its title's header in a box under 640 px, and no other", () => {
  const restore = measureBoxAt(10 * ROW_HEIGHT_PX);
  // On `Element.prototype`, which owns the method: bun's `mockRestore` leaves a copy on a
  // prototype that only inherits it, which would hide every later test's spy on `Element`.
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    return new DOMRect(0, 0, this.dataset.testid === "delivery-pr-list" ? 390 : 100, 40);
  });
  try {
    renderList(prs(3));
    const header = (name: RegExp) =>
      screen.getByRole("columnheader", { name }).querySelector("span");
    expect(header(/^Title/)).toHaveClass("flex-col");
    expect(header(/^Author/)).not.toHaveClass("flex-col");
  } finally {
    cleanup();
    rect.mockRestore();
    restore();
  }
});

/** Where the list keeps the reader's widths, order and visibility of its columns. */
const LAYOUT_KEY = "dispatch.delivery-prs";

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0)) restore();
  localStorage.removeItem(LAYOUT_KEY);
});

// dispatch://INFRA-2918/spec#b-r7: a reader's stored widths may cut a header, drawing it narrower
// than its label and its filter. Here the reader's stored widths are cut ones, under every
// column's minimum, and each header still draws its label whole unsorted, and its label and its
// sort mark's slot whole while the list is sorted by it, where that is wider than its column's
// minimum. happy-dom lays nothing out: each label is given a width wider than its column's
// minimum where the header reads it, a range over what it holds.
test("its Parent agent, Lead time and Rework headers draw at their natural width, sorted and unsorted", () => {
  const natural: Readonly<Record<string, number>> = {
    "Lead time": 90,
    "Parent agent": 120,
    Rework: 80,
  };
  const range = spyOn(Range.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Range
  ) {
    return new DOMRect(0, 0, natural[this.startContainer.textContent ?? ""] ?? 0, 16);
  });
  restores.push(() => range.mockRestore());
  localStorage.setItem(
    LAYOUT_KEY,
    JSON.stringify({
      order: [],
      sizing: { leadTime: 68, parentAgent: 60, rework: 36 },
      visibility: {},
    })
  );
  const sorting = (id?: string) => (id === undefined ? [] : [{ desc: false, id }]);
  const list = (sortedBy?: string) => (
    <KeymapProvider>
      <PRList
        allRepos={["acme/widgets"]}
        colorBy="repo"
        colorScale={new Map()}
        columnFilters={[]}
        counted
        facetCounts={{}}
        issueTitles={{}}
        onColumnFiltersChange={() => {}}
        onSelect={() => {}}
        onSelectRun={() => {}}
        onSortingChange={() => {}}
        prs={prs(2)}
        selectedId={undefined}
        sessionGroups={[]}
        sorting={sorting(sortedBy)}
      />
    </KeymapProvider>
  );
  const view = render(list());
  try {
    const widths = () =>
      Object.keys(natural).map(
        (label) => screen.getByRole("columnheader", { name: new RegExp(`^${label}`) }).style.width
      );
    // Each header's natural width, with the mark's slot where the list is sorted by its column.
    const whole = (sortedBy?: string) =>
      Object.entries(natural).map(
        ([label, width]) => `${width + (label === sortedBy ? SORT_MARK_WIDTH : 0)}px`
      );
    expect(widths()).toEqual(whole());
    for (const [label, id] of [
      ["Parent agent", "parentAgent"],
      ["Lead time", "leadTime"],
      ["Rework", "rework"],
    ] as const) {
      view.rerender(list(id));
      expect(screen.getByRole("columnheader", { name: new RegExp(`^${label}`) })).toHaveAttribute(
        "aria-sort"
      );
      expect(widths()).toEqual(whole(label));
    }
  } finally {
    cleanup();
  }
});
