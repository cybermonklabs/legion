import { afterEach, expect, spyOn, test } from "bun:test";
import { act, cleanup, render, screen } from "@testing-library/react";
import { useRef, useState } from "react";

import { useRoomToOpen } from "./panel-room";

const WINDOW = 200;
const ANCHOR = { height: 20, top: 90 };

const page = { row: 0, scrolled: 0 };
const restores: (() => void)[] = [];

afterEach(() => {
  cleanup();
  for (const restore of restores.splice(0)) restore();
});

function List({ row }: { readonly row: number }) {
  const anchor = useRef<HTMLButtonElement>(null);
  const [popup, setPopup] = useState<HTMLElement | null>(null);
  page.row = row;
  useRoomToOpen(popup, anchor);
  return (
    <>
      <button ref={anchor} type="button">
        Open
      </button>
      <div ref={setPopup}>
        <button type="button">Row</button>
      </div>
    </>
  );
}

function openList({ row, scrolled }: { readonly row: number; readonly scrolled: number }) {
  Object.assign(page, { row, scrolled });
  const { innerHeight } = window;
  window.innerHeight = WINDOW;
  restores.push(() => {
    window.innerHeight = innerHeight;
  });
  for (const [element, name, size] of [
    [document.documentElement, "clientHeight", WINDOW],
    [HTMLElement.prototype, "scrollHeight", 5_000],
  ] as const) {
    const was = Object.getOwnPropertyDescriptor(element, name);
    Object.defineProperty(element, name, { configurable: true, value: size });
    restores.push(() => {
      if (was === undefined) Reflect.deleteProperty(element, name);
      else Object.defineProperty(element, name, was);
    });
  }
  const rects = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.textContent === "Row") return new DOMRect(0, 0, 100, page.row);
    return new DOMRect(0, ANCHOR.top - page.scrolled, 100, ANCHOR.height);
  });
  restores.push(() => rects.mockRestore());
  const scroll = spyOn(window, "scrollBy").mockImplementation((...by: unknown[]) => {
    page.scrolled += Number(by[1]);
  });
  restores.push(() => scroll.mockRestore());
  const { rerender } = render(<List row={row} />);
  return {
    rowsCome: (height: number) => rerender(<List row={height} />),
    top: () => screen.getByRole("button", { name: "Open" }).getBoundingClientRect().top,
  };
}

const scrollEvent = () => act(() => void document.dispatchEvent(new Event("scroll")));

test("the event of a scroll that ended before a list opened does not keep its rows from getting room", () => {
  const { rowsCome, top } = openList({ row: 0, scrolled: 10 });
  scrollEvent();
  expect(top()).toBe(80);
  rowsCome(130);
  expect(top()).toBe(38);
});

test("a list that made room for its first rows makes more for higher ones", () => {
  const { rowsCome, top } = openList({ row: 100, scrolled: 0 });
  expect(top()).toBe(68);
  scrollEvent();
  rowsCome(130);
  expect(top()).toBe(38);
});

test("a list that the reader has scrolled stays where they left it", () => {
  const { rowsCome, top } = openList({ row: 0, scrolled: 0 });
  page.scrolled = 5;
  scrollEvent();
  rowsCome(130);
  expect(top()).toBe(85);
});
