import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { afterFrameAndTasks } from "../__tests__/frames";
import { installResizeObserver, type ResizeControl } from "../__tests__/scroll-box";
import { FittingTabs, TABS_END_ATTRIBUTE } from "./FittingTabs";
import { tabButtonId } from "./Tabs";

const NAMES = ["Alpha", "Bravo", "Charlie", "Delta", "Echo"] as const;
type Name = (typeof NAMES)[number];
const TABS = NAMES.map((id) =>
  id === "Charlie" ? { count: 7, id, label: id } : { id, label: id }
);

const TAB = 100;
const MORE = 40;
const BARE_BUTTON = 30;
const END = 100;

let room = 0;
let sizes: ResizeControl;
let rects: { mockRestore: () => void };

function widthOf(element: Element): number {
  if (element.getAttribute("role") === "tab") return TAB;
  if (element.matches("[data-tabs-menu-more]")) return MORE;
  if (element.matches(`[${TABS_END_ATTRIBUTE}]`)) return END;
  if (element.matches("[data-tabs-menu-words]")) {
    return element.textContent === "More" ? MORE : TAB;
  }
  if (element.matches("[data-tabs-menu]")) {
    return BARE_BUTTON + widthOf(element.querySelector("[data-tabs-menu-words]") as Element);
  }
  return room;
}

beforeEach(() => {
  sizes = installResizeObserver();
  rects = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return { width: widthOf(this) } as DOMRect;
  });
});

afterEach(() => {
  rects.mockRestore();
  sizes.restore();
});

function Row({
  asMenu = false,
  busy = false,
  chosen = (_: Name) => {},
  end = false,
  left = () => {},
}) {
  const [active, setActive] = useState<Name>("Alpha");
  return (
    <>
      <FittingTabs
        activeTab={active}
        ariaLabel="Views"
        asMenu={asMenu}
        idPrefix="view"
        onBeforeTabChange={left}
        onSelect={(tab) => {
          chosen(tab);
          setActive(tab);
        }}
        tabs={TABS}
      >
        {end ? <div {...{ [TABS_END_ATTRIBUTE]: "" }}>Keys</div> : null}
      </FittingTabs>
      <div
        aria-busy={busy || undefined}
        aria-labelledby={`view-${active}-tab`}
        id={`view-${active}-panel`}
        role="tabpanel"
      >
        <input aria-label="In the view" />
      </div>
    </>
  );
}

function resizeTo(width: number) {
  room = width;
  sizes.resize();
}

const inReach = (elements: readonly HTMLElement[]) =>
  elements.filter((element) => element.closest("[inert]") === null);
const tabNames = () => inReach(screen.getAllByRole("tab")).map((tab) => tab.textContent);
const menuButton = () => inReach(screen.getAllByRole("button"))[0] ?? null;

async function inTheMenu(user: ReturnType<typeof userEvent.setup>): Promise<string[]> {
  await user.click(screen.getByRole("button"));
  const items = within(await screen.findByRole("menu")).getAllByRole("menuitemradio");
  const names = items.map((item) => item.textContent ?? "");
  await user.keyboard("{Escape}");
  return names;
}

test("tabs that do not fit leave from the end of the row into More, and come back when they fit", async () => {
  const user = userEvent.setup();
  room = 3 * TAB + BARE_BUTTON + MORE;
  render(<Row />);
  expect(tabNames()).toEqual(["Alpha", "Bravo", "Charlie 7"]);
  expect(menuButton()).toHaveTextContent("More");
  expect(await inTheMenu(user)).toEqual(["Delta", "Echo"]);

  resizeTo(room - 1);
  expect(tabNames()).toEqual(["Alpha", "Bravo"]);
  expect(await inTheMenu(user)).toEqual(["Charlie 7", "Delta", "Echo"]);

  resizeTo(room + 1);
  expect(tabNames()).toEqual(["Alpha", "Bravo", "Charlie 7"]);
});

test("the tabs fit in the room a control at the row's end leaves them", () => {
  room = 3 * TAB + BARE_BUTTON + MORE + END;
  render(<Row end />);
  expect(tabNames()).toEqual(["Alpha", "Bravo", "Charlie 7"]);
  expect(menuButton()).toHaveTextContent("More");

  resizeTo(room + TAB);
  expect(tabNames()).toEqual(["Alpha", "Bravo", "Charlie 7", "Delta"]);
});

test("the row draws no More while every tab fits", () => {
  room = NAMES.length * TAB;
  render(<Row />);
  expect(tabNames()).toHaveLength(NAMES.length);
  expect(menuButton()).toBeNull();

  resizeTo(room - 1);
  expect(tabNames()).toEqual(["Alpha", "Bravo", "Charlie 7", "Delta"]);
  expect(menuButton()).toHaveTextContent("More");
});

test("a tab chosen from the menu names the menu's button and the panel, and the row makes room for its name", async () => {
  const user = userEvent.setup();
  const left: string[] = [];
  room = 3 * TAB + BARE_BUTTON + MORE;
  render(<Row left={() => left.push("left")} />);
  await user.click(screen.getByRole("button", { name: "More" }));
  await user.click(await screen.findByRole("menuitemradio", { name: "Echo" }));

  expect(left).toEqual(["left"]);
  expect(menuButton()).toHaveAccessibleName("Echo");
  expect(screen.getByRole("tabpanel", { name: "Echo" })).toBeInTheDocument();
  expect(tabNames()).toEqual(["Alpha", "Bravo"]);
});

test("the open tab chosen again from the menu changes nothing", async () => {
  const user = userEvent.setup();
  const told: string[] = [];
  render(<Row asMenu={true} chosen={(tab) => told.push(tab)} left={() => told.push("left")} />);
  await user.click(screen.getByRole("button", { name: "Alpha" }));
  await user.click(await screen.findByRole("menuitemradio", { name: "Alpha" }));
  expect(told).toEqual([]);
  await user.click(screen.getByRole("button", { name: "Alpha" }));
  await user.click(await screen.findByRole("menuitemradio", { name: "Bravo" }));
  expect(told).toEqual(["left", "Bravo"]);
});

test("the arrow keys walk the tabs in the row alone, and Tab reaches the row while the menu holds the chosen tab", async () => {
  const user = userEvent.setup();
  room = 3 * TAB + BARE_BUTTON + MORE;
  render(<Row />);
  await user.tab();
  expect(screen.getByRole("tab", { name: "Alpha" })).toHaveFocus();
  await user.keyboard("{ArrowLeft}");
  expect(screen.getByRole("tab", { name: "Charlie 7" })).toHaveFocus();
  await user.keyboard("{ArrowRight}");
  expect(screen.getByRole("tab", { name: "Alpha" })).toHaveFocus();

  await user.click(screen.getByRole("button", { name: "More" }));
  await user.click(await screen.findByRole("menuitemradio", { name: "Delta" }));
  expect(screen.getByRole("button", { name: "Delta" })).toHaveFocus();
  await user.tab({ shift: true });
  expect(screen.getByRole("tab", { name: "Alpha" })).toHaveFocus();
});

test.each([
  { asMenu: true, named: "asked for", width: 10 * TAB },
  { asMenu: false, named: "where the first two tabs do not fit", width: 2 * TAB },
])("one control holds every tab, $named, and reads the active one", async ({ asMenu, width }) => {
  const user = userEvent.setup();
  room = width;
  render(<Row asMenu={asMenu} />);
  expect(tabNames()).toEqual([]);
  expect(inReach(screen.getAllByRole("tablist"))).toEqual([]);
  expect(menuButton()).toHaveAccessibleName("Alpha");
  expect(await inTheMenu(user)).toEqual(["Alpha", "Bravo", "Charlie 7", "Delta", "Echo"]);
});

function CountedMenu({ count, subject }: { count?: number; subject: string }) {
  return (
    <FittingTabs
      activeTab="Charlie"
      ariaLabel="Views"
      asMenu
      idPrefix="view"
      onSelect={() => {}}
      subject={subject}
      tabs={NAMES.map((id) =>
        id === "Charlie" && count !== undefined ? { count, id, label: id } : { id, label: id }
      )}
    />
  );
}

test("the menu that holds the active tab keeps the room of a count that goes, as the tab does, while the subject stays, and keeps none for another subject", () => {
  room = 10 * TAB;
  const view = render(<CountedMenu count={12} subject="CORE-1" />);
  const held = () => {
    const tab = screen.getByRole("tab", { hidden: true, name: /^Charlie/ });
    const words = document.querySelector("[data-tabs-menu] [data-tabs-menu-words]");
    return {
      menu: words?.querySelector("[aria-hidden]")?.outerHTML,
      tab: tab.querySelector("[aria-hidden]")?.outerHTML,
    };
  };
  try {
    view.rerender(<CountedMenu subject="CORE-1" />);
    expect(menuButton()).toHaveAccessibleName("Charlie");
    const kept = held();
    expect(kept.tab).toContain('data-kept="12"');
    expect(kept.menu).toBe(kept.tab);
    view.rerender(<CountedMenu subject="CORE-2" />);
    expect(held()).toEqual({ menu: undefined, tab: undefined });
  } finally {
    view.unmount();
  }
});

test("a tab that leaves the row with the focus hands the focus to the menu that holds it", async () => {
  const user = userEvent.setup();
  room = 3 * TAB + BARE_BUTTON + MORE;
  render(<Row />);
  await user.click(screen.getByRole("tab", { name: "Charlie 7" }));
  expect(screen.getByRole("tab", { name: "Charlie 7" })).toHaveFocus();
  resizeTo(2 * TAB + BARE_BUTTON + TAB);
  expect(screen.getByRole("button", { name: "Charlie 7" })).toHaveFocus();
});

async function frames(count: number): Promise<void> {
  for (let frame = 0; frame < count; frame += 1) await afterFrameAndTasks();
}

function scriptTab(name: Name): HTMLElement {
  const tab = document.getElementById(tabButtonId("view", name));
  if (tab === null) throw new Error(`no tab ${name}`);
  return tab;
}

test("a tab a script chooses while the focus is lost takes the focus once its view is drawn, the tab in the row and the menu's button when it is off the row", async () => {
  room = 3 * TAB + BARE_BUTTON + MORE;
  render(<Row />);
  act(() => scriptTab("Bravo").click());
  await frames(4);
  expect(screen.getByRole("tab", { name: "Bravo" })).toHaveFocus();

  act(() => (document.activeElement as HTMLElement).blur());
  act(() => scriptTab("Echo").click());
  await frames(4);
  expect(menuButton()).toHaveAccessibleName("Echo");
  expect(menuButton()).toHaveFocus();
});

test("a tab a script chooses waits while its view is busy, and takes no focus the view or the reader took first", async () => {
  room = 5 * TAB;
  const { rerender } = render(<Row busy />);
  act(() => scriptTab("Bravo").click());
  await frames(4);
  expect(document.body).toHaveFocus();
  rerender(<Row />);
  await frames(4);
  expect(screen.getByRole("tab", { name: "Bravo" })).toHaveFocus();

  act(() => (document.activeElement as HTMLElement).blur());
  act(() => scriptTab("Delta").click());
  act(() => screen.getByRole("textbox", { name: "In the view" }).focus());
  await frames(4);
  expect(screen.getByRole("textbox", { name: "In the view" })).toHaveFocus();
});
