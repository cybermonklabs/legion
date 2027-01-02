import { afterEach, expect, spyOn, test } from "bun:test";
import { act, render } from "@testing-library/react";
import { type ReactNode, useRef } from "react";

import * as readersScroll from "../../lib/readers-scroll";
import { useListUnderField } from "./list-under-field";

const LINE = 20;

interface Drawn {
  readonly above: number;
  readonly field: number;
  readonly foot?: number;
  readonly head?: number;
  readonly line: number;
  list: number;
  port: number;
  readonly still?: "fixed" | "static";
}

function UnderField({
  above,
  foot,
  rows,
  still,
}: {
  readonly above: string;
  readonly foot: number;
  readonly rows: number;
  readonly still: Drawn["still"];
}): ReactNode {
  const field = useRef<HTMLTextAreaElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const option = useRef<HTMLDivElement>(null);
  useListUnderField({ field, layoutAbove: above, list, open: true, option });
  return (
    <div
      data-testid="port"
      style={{
        overflowY: still === undefined ? "auto" : "visible",
        position: still ?? "static",
        scrollPaddingBottom: foot,
      }}
    >
      <div data-testid="head" style={{ position: "sticky" }} />
      <textarea aria-label="Text" ref={field} />
      <div aria-label={`${rows} rows`} ref={list} role="listbox" tabIndex={-1} />
    </div>
  );
}

const restores: (() => void)[] = [];

afterEach(() => {
  for (const restore of restores.splice(0)) restore();
});

function drawn(sizes: Drawn) {
  const part = (element: Element) =>
    element.getAttribute("data-testid") ?? element.getAttribute("role") ?? element.localName;
  const listHeight = (list: HTMLElement) =>
    Math.min(sizes.list, Number.parseFloat(list.style.getPropertyValue("--picker-limit")) || 1e6);
  const own = {
    clientHeight: (element: HTMLElement) =>
      part(element) === "port" ? sizes.port : element.localName === "html" ? 768 : 0,
    offsetHeight: (element: HTMLElement) =>
      part(element) === "listbox" ? listHeight(element) : LINE,
    offsetTop: () => sizes.line,
    scrollHeight: (element: HTMLElement) => (part(element) === "port" ? 5_000 : 0),
  };
  for (const [name, read] of Object.entries(own)) {
    const was = Object.getOwnPropertyDescriptor(HTMLElement.prototype, name);
    Object.defineProperty(HTMLElement.prototype, name, {
      configurable: true,
      get(this: HTMLElement) {
        return read(this);
      },
    });
    restores.push(() => {
      if (was === undefined) Reflect.deleteProperty(HTMLElement.prototype, name);
      else Object.defineProperty(HTMLElement.prototype, name, was);
    });
  }
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const scrolled = this.closest('[data-testid="port"]')?.scrollTop ?? 0;
    const fieldTop = sizes.above - scrolled;
    switch (part(this)) {
      case "port":
        return new DOMRect(0, 0, 300, sizes.port);
      case "head":
        return new DOMRect(0, 0, 300, sizes.head);
      case "textarea":
        return new DOMRect(0, fieldTop, 300, sizes.field);
      case "listbox":
        return new DOMRect(0, fieldTop + sizes.field, 300, listHeight(this as HTMLElement));
      default:
        return new DOMRect();
    }
  });
  restores.push(() => rect.mockRestore());
  const point = spyOn(document, "elementFromPoint").mockImplementation((_x, y) =>
    document.querySelector(y < (sizes.head ?? 0) ? '[data-testid="head"]' : "textarea")
  );
  restores.push(() => point.mockRestore());
  const { foot = 0, still } = sizes;
  const view = render(<UnderField above="" foot={foot} rows={1} still={still} />);
  restores.push(() => view.unmount());
  const field = view.getByRole("textbox");
  const list = view.getByRole("listbox");
  return {
    again: (above = "") =>
      view.rerender(<UnderField above={above} foot={foot} rows={2} still={still} />),
    places: () => ({
      field: field.getBoundingClientRect().top,
      list: list.getBoundingClientRect().height,
      listFoot: list.getBoundingClientRect().bottom,
    }),
    sizes,
  };
}

test("a list with room under its text box keeps its height, and the box around both does not scroll", () => {
  const { places } = drawn({ above: 100, field: 80, line: 0, list: 200, port: 400 });
  expect(places()).toEqual({ field: 100, list: 200, listFoot: 380 });
});

test("a list without room scrolls into the box around it, and gives up the height that its text box lacks", () => {
  const scrolled = drawn({ above: 100, field: 80, line: 0, list: 200, port: 300 });
  expect(scrolled.places()).toEqual({ field: 20, list: 200, listFoot: 300 });
  restores.splice(0).forEach((restore) => {
    restore();
  });
  const cut = drawn({ above: 100, field: 80, line: 0, list: 200, port: 200 });
  expect(cut.places()).toEqual({ field: 1, list: 119, listFoot: 200 });
});

test("a list with two fifths of its height free under the whole text box takes that room, and the text box stays whole", () => {
  const { places } = drawn({ above: 100, field: 80, line: 50, list: 200, port: 162 });
  expect(places()).toEqual({ field: 1, list: 81, listFoot: 162 });
});

test("where the text box and two fifths of the list do not both fit, the line being typed goes first", () => {
  const low = drawn({ above: 100, field: 200, line: 170, list: 200, port: 200 });
  expect(low.places()).toEqual({ field: -169, list: 169, listFoot: 200 });
  restores.splice(0).forEach((restore) => {
    restore();
  });
  const high = drawn({ above: 100, field: 200, line: 10, list: 200, port: 200 });
  expect(high.places()).toEqual({ field: -9, list: 50, listFoot: 241 });
});

test("a line under the edge of its text box counts as the last line in it, where the browser scrolls it", () => {
  const { places } = drawn({ above: 100, field: 200, line: 400, list: 200, port: 150 });
  expect(places()).toEqual({ field: -179, list: 129, listFoot: 150 });
});

test("a line that would go under a sticky box stops at its foot, and the list takes the room down to the window's edge", () => {
  const box = { above: 400, field: 80, line: 10, list: 200, port: 400 };
  const whole = drawn({ ...box, foot: 50, head: 150 });
  expect(whole.places()).toEqual({ field: 150, list: 169, listFoot: 399 });
  restores.splice(0).forEach((restore) => {
    restore();
  });
  const line = drawn({ ...box, foot: 50, head: 250 });
  expect(line.places()).toEqual({ field: 240, list: 79, listFoot: 399 });
  restores.splice(0).forEach((restore) => {
    restore();
  });
  const clear = drawn({ ...box, foot: 50, head: 60 });
  expect(clear.places()).toEqual({ field: 70, list: 200, listFoot: 350 });
});

test("a list in a box that no scroll moves ends at the window's edge, and keeps a quarter of its height past it", () => {
  const box = { field: 40, line: 0, list: 200, port: 300, still: "fixed" } as const;
  const edge = window.innerHeight;
  for (const { list, listFoot, room } of [
    { list: 100, listFoot: edge, room: 100 },
    { list: 20, listFoot: edge, room: 20 },
    { list: 50, listFoot: edge + 80, room: -30 },
  ]) {
    const above = edge - box.field - room;
    const { places } = drawn({ ...box, above });
    expect(places(), `${room} px of room`).toEqual({ field: above, list, listFoot });
    restores.splice(0).forEach((restore) => {
      restore();
    });
  }
});

test("where no scroll lifts the list, it takes the room that is kept at the foot of the window", () => {
  const { style } = document.documentElement;
  style.scrollPaddingBottom = "160px";
  restores.push(() => style.removeProperty("scroll-padding-bottom"));
  const above = window.innerHeight - 340;
  const { places } = drawn({ above, field: 40, line: 0, list: 200, port: 300, still: "static" });
  expect(places()).toEqual({ field: above, list: 200, listFoot: window.innerHeight - 100 });
});

test("a list that was cut takes the room of a taller window", () => {
  const { places, sizes } = drawn({ above: 100, field: 80, line: 0, list: 200, port: 200 });
  expect(places().list).toBe(119);
  sizes.port = 500;
  act(() => {
    window.dispatchEvent(new Event("resize"));
  });
  expect(places()).toEqual({ field: 1, list: 200, listFoot: 281 });
});

test("a list that grows scrolls into view again", () => {
  const { again, places, sizes } = drawn({ above: 100, field: 80, line: 0, list: 60, port: 300 });
  expect(places().field).toBe(100);
  sizes.list = 200;
  again();
  expect(places()).toEqual({ field: 20, list: 200, listFoot: 300 });
});

test("a text box that changes its size moves no page once the reader has scrolled away, and does before", () => {
  const { again, places, sizes } = drawn({ above: 100, field: 80, line: 0, list: 200, port: 300 });
  const scrolling = spyOn(readersScroll, "theReaderIsScrolling").mockReturnValue(true);
  restores.push(() => scrolling.mockRestore());
  const opened = places();
  expect(opened).toEqual({ field: 20, list: 200, listFoot: 300 });
  sizes.port = 200;
  again("narrower");
  expect(places()).toEqual(opened);
  scrolling.mockReturnValue(false);
  again("narrower");
  expect(places()).toEqual({ field: 1, list: 119, listFoot: 200 });
});
