import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { installResizeObserver, type ResizeControl } from "../__tests__/scroll-box";
import { ROOMS_GIVEN_UP } from "./count-room";
import { FittingTabs } from "./FittingTabs";

const TAB = 100;
const ROOM = 16;
const TABS = [
  { id: "alpha", label: "Alpha" },
  { counted: true, id: "bravo", label: "Bravo" },
  { counted: true, id: "charlie", label: "Charlie" },
  { id: "delta", label: "Delta" },
];

let room = 0;
let sizes: ResizeControl;
let rects: { mockRestore: () => void };

function givenUp(element: Element): boolean {
  return element.closest('[role="tablist"]')?.className.includes(ROOMS_GIVEN_UP) === true;
}

function widthOf(element: Element): number {
  if (element.matches("[data-count-room]")) return ROOM;
  if (element.getAttribute("role") === "tab") {
    const held = element.querySelector("[data-count-room]") !== null && !givenUp(element);
    return TAB + (held ? ROOM : 0);
  }
  if (element.matches("[data-tabs-menu-more], [data-tabs-menu-words]")) return 40;
  if (element.matches("[data-tabs-menu]")) return 70;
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

const inRow = () =>
  screen
    .getAllByRole("tab")
    .filter((tab) => tab.closest("[inert]") === null)
    .map((tab) => tab.textContent);

const list = () => screen.getByRole("tablist");

test("a row too short for the empty places of its counts gives them up before it gives up a tab, and holds them again when they fit", () => {
  room = 4 * TAB + ROOM;
  render(
    <FittingTabs
      activeTab="alpha"
      ariaLabel="Views"
      asMenu={false}
      idPrefix="view"
      onSelect={() => {}}
      tabs={TABS}
    />
  );
  expect(inRow()).toEqual(["Alpha", "Bravo", "Charlie", "Delta"]);
  expect(list().className).toContain(ROOMS_GIVEN_UP);

  room = 4 * TAB + 2 * ROOM;
  sizes.resize();
  expect(inRow()).toEqual(["Alpha", "Bravo", "Charlie", "Delta"]);
  expect(list().className).not.toContain(ROOMS_GIVEN_UP);

  room = 3 * TAB;
  sizes.resize();
  expect(inRow()).toEqual(["Alpha", "Bravo"]);
});
