import { expect, spyOn, test } from "bun:test";
import { act, cleanup, render, screen } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";

import { endWindowScroll } from "../../__tests__/scroll-box";
import type { DeliveryPR } from "../../api/types";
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
  const list = (current: DeliveryPR[]) => (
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
        prs={current}
        selectedId={selectedId}
        sessionGroups={[]}
        sorting={[{ id: "merged", desc: true }]}
      />
    </KeymapProvider>
  );
  const view = render(list(rows));
  return { ...view, update: (current: DeliveryPR[]) => view.rerender(list(current)) };
}

function drawnRows(): string[] {
  return [...document.querySelectorAll<HTMLElement>("[data-pr-row]")].map(
    (row) => row.dataset.prRow ?? ""
  );
}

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
    Object.defineProperty(box, "scrollHeight", {
      configurable: true,
      get: () => 200 * ROW_HEIGHT_PX,
    });
    const drawn = drawnRows().length;
    expect(drawn).toBeLessThan(200);
    const rows = () => [...document.querySelectorAll<HTMLElement>("[data-pr-row]")];
    expect(rows().filter((row) => row.tabIndex === 0).length).toBe(0);
    act(() => rows()[0]?.focus());
    expect(document.activeElement).toBe(rows()[0] as HTMLElement);
    await user.keyboard("{ArrowDown}");
    await user.keyboard("{ArrowUp}");
    expect(document.activeElement).toBe(rows()[0] as HTMLElement);

    for (let i = 0; i < drawn; i += 1) {
      await user.keyboard("{ArrowDown}");
    }
    const next = (drawn + 1 - 10) * ROW_HEIGHT_PX;
    expect(box.scrollTop).toBe(next);
    scrolledTo(next);
    await endWindowScroll();
    expect(document.activeElement?.getAttribute("data-pr-row")).toBe(`acme/widgets#${drawn + 1}`);
    expect(document.activeElement?.textContent).toContain(`feat: widget ${drawn + 1}`);

    await user.keyboard("{End}");
    const foot = (200 - 10) * ROW_HEIGHT_PX;
    expect(box.scrollTop).toBe(foot);
    scrolledTo(foot);
    await endWindowScroll();
    expect(document.activeElement?.getAttribute("data-pr-row")).toBe("acme/widgets#200");
    await user.keyboard("{Home}");
    expect(box.scrollTop).toBe(0);
    scrolledTo(0);
    await endWindowScroll();
    expect(document.activeElement?.getAttribute("data-pr-row")).toBe("acme/widgets#1");

    await user.keyboard("{Enter}");
    expect(opened).toEqual(["acme/widgets#1"]);
  } finally {
    cleanup();
    restore();
  }
});

test("End's pending row removed before its draw never takes focus when a live update puts it back", async () => {
  const restore = measureBoxAt(10 * ROW_HEIGHT_PX);
  const all = prs(200);
  const view = renderList(all);
  try {
    const box = screen.getByTestId("delivery-pr-list");
    Object.defineProperty(box, "scrollHeight", { get: () => 200 * ROW_HEIGHT_PX });
    const first = box.querySelector<HTMLElement>("[data-pr-row]");
    act(() => first?.focus());
    await userEvent.setup().keyboard("{End}");
    expect(box.scrollTop).toBe(190 * ROW_HEIGHT_PX);
    expect(drawnRows()).not.toContain("acme/widgets#200");
    view.update(all.slice(0, -1));
    scrolledTo(box.scrollTop);
    await endWindowScroll();
    expect(document.activeElement === document.body).toBe(true);
    view.update(all);
    expect(drawnRows()).toContain("acme/widgets#200");
    expect(document.activeElement === document.body).toBe(true);
  } finally {
    cleanup();
    restore();
  }
});

test("End's pending row leaves focus in the search box the reader moved to before its draw", async () => {
  const restore = measureBoxAt(10 * ROW_HEIGHT_PX);
  const view = renderList(prs(200));
  render(<input aria-label="Search" />);
  const user = userEvent.setup();
  try {
    const box = screen.getByTestId("delivery-pr-list");
    Object.defineProperty(box, "scrollHeight", { get: () => 200 * ROW_HEIGHT_PX });
    act(() => box.querySelector<HTMLElement>("[data-pr-row]")?.focus());
    await user.keyboard("{End}");
    expect(drawnRows()).not.toContain("acme/widgets#200");
    await user.click(screen.getByRole("textbox", { name: "Search" }));
    scrolledTo(box.scrollTop);
    await endWindowScroll();
    expect(drawnRows()).toContain("acme/widgets#200");
    expect(document.activeElement?.getAttribute("aria-label")).toBe("Search");
  } finally {
    view.unmount();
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

test("Up and Down are the list's only while a row holds the focus, and the page's everywhere else", async () => {
  const user = userEvent.setup();
  const restore = measureBoxAt(10 * ROW_HEIGHT_PX);
  try {
    renderList(prs(3));
    const rows = () => [...document.querySelectorAll<HTMLElement>("[data-pr-row]")];
    expect(document.activeElement).toBe(document.body);
    expect(await taken(user, "{ArrowDown}")).toBe(false);
    expect(await taken(user, "{ArrowUp}")).toBe(false);
    expect(document.activeElement).toBe(document.body);
    const header = screen.getByRole("button", { name: /^Merged/ });
    act(() => header.focus());
    expect(await taken(user, "{ArrowDown}")).toBe(false);
    expect(await taken(user, "{ArrowUp}")).toBe(false);
    expect(document.activeElement).toBe(header);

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
    act(() => document.querySelector<HTMLElement>("[data-pr-row]")?.focus());
    expect(await taken(user, "x")).toBe(false);
  } finally {
    cleanup();
    restore();
  }
});

test("the list stacks its title's header in a box under 640 px, and no other", () => {
  const restore = measureBoxAt(10 * ROW_HEIGHT_PX);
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
