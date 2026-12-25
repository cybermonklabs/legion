import { afterEach, expect, spyOn, test } from "bun:test";
import { render } from "@testing-library/react";
import type { ReactNode } from "react";

import { afterFrameAndTasks } from "../__tests__/frames";
import { type Continuation, RowWindow, useWindowRow } from "./RowWindow";
import type { PagingQuery } from "./row-paging";

function fixed(
  cursor: string | undefined,
  query: PagingQuery,
  load: (cursor: string) => void
): Continuation {
  return {
    cursor,
    live: { key: "fixed", read: () => ({ cursor, query }), subscribe: () => () => undefined },
    load: async (asked) => {
      load(asked);
      return "landed";
    },
    query,
  };
}

const ROW_PX = 20;

const restores: (() => void)[] = [];

afterEach(() => {
  for (const restore of restores.splice(0)) restore();
});

function layOutRows(height: number): void {
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const rowHeight = this.hasAttribute("data-window-row") ? height : 0;
    return {
      bottom: rowHeight,
      height: rowHeight,
      left: 0,
      right: 100,
      toJSON: () => ({}),
      top: 0,
      width: 100,
      x: 0,
      y: 0,
    } as DOMRect;
  });
  const offsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get(this: HTMLElement) {
      return this.getBoundingClientRect().height;
    },
  });
  restores.push(() => {
    rect.mockRestore();
    if (offsetHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "offsetHeight");
    else Object.defineProperty(HTMLElement.prototype, "offsetHeight", offsetHeight);
  });
}

function Row({ name }: { name: string }): ReactNode {
  return <li {...useWindowRow()}>{name}</li>;
}

function List({ after, rows }: { after: Continuation; rows: readonly string[] }): ReactNode {
  return (
    <RowWindow after={after} estimate={() => ROW_PX} label="Rows" rowKey={(row) => row} rows={rows}>
      {(row) => <Row name={row} />}
    </RowWindow>
  );
}

const rowsOf = (from: number, to: number) =>
  Array.from({ length: to - from }, (_, index) => `row ${from + index}`);

test("RowWindow requests a page once per cursor, and rows added above it ask for nothing", async () => {
  layOutRows(ROW_PX);
  const load: string[] = [];
  const continuation = (cursor: string): Continuation =>
    fixed(cursor, "idle", (asked) => load.push(asked));
  const view = render(<List after={continuation("c1")} rows={rowsOf(0, 10)} />);
  try {
    await afterFrameAndTasks();
    expect(load).toEqual(["c1"]);

    view.rerender(<List after={continuation("c1")} rows={rowsOf(-1, 10)} />);
    await afterFrameAndTasks();
    view.rerender(<List after={continuation("c1")} rows={rowsOf(-2, 10)} />);
    await afterFrameAndTasks();
    expect(load, "rows added above the list asked for the same page again").toEqual(["c1"]);

    view.rerender(<List after={continuation("c2")} rows={rowsOf(-2, 20)} />);
    await afterFrameAndTasks();
    expect(load).toEqual(["c1", "c2"]);
  } finally {
    view.unmount();
  }
});

test("RowWindow requests no page while its rows have no layout", async () => {
  layOutRows(0);
  const load: string[] = [];
  const view = render(
    <List after={fixed("c1", "idle", (asked) => load.push(asked))} rows={rowsOf(0, 10)} />
  );
  try {
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(load, "a list with no layout requested a page").toEqual([]);
  } finally {
    view.unmount();
  }
});

test("RowWindow asks for no next page when the page that landed moved the end off the screen", async () => {
  layOutRows(ROW_PX);
  const load: string[] = [];
  const continuation = (cursor: string): Continuation =>
    fixed(cursor, "idle", (asked) => load.push(asked));
  const view = render(<List after={continuation("c1")} rows={rowsOf(0, 10)} />);
  try {
    await afterFrameAndTasks();
    expect(load).toEqual(["c1"]);

    view.rerender(<List after={continuation("c2")} rows={rowsOf(0, 200)} />);
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(load, "the window asked for the next page with its end off the screen").toEqual(["c1"]);
  } finally {
    view.unmount();
  }
});

test("RowWindow loads nothing from a commit that draws the end while the query has paused", async () => {
  layOutRows(ROW_PX);
  const load: string[] = [];
  const continuation = (query: "idle" | "paused"): Continuation =>
    fixed("a", query, (asked) => load.push(asked));
  const view = render(<List after={continuation("idle")} rows={rowsOf(0, 200)} />);
  try {
    await afterFrameAndTasks();
    expect(load).toEqual([]);

    view.rerender(<List after={continuation("paused")} rows={rowsOf(0, 10)} />);
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(load, "the window loaded while its query was paused").toEqual([]);

    view.rerender(<List after={continuation("idle")} rows={rowsOf(0, 10)} />);
    await afterFrameAndTasks();
    expect(load).toEqual(["a"]);
  } finally {
    view.unmount();
  }
});

test("RowWindow loads the new cursor once from a commit that draws the end while the cursor moves", async () => {
  layOutRows(ROW_PX);
  const load: string[] = [];
  const continuation = (cursor: string): Continuation =>
    fixed(cursor, "idle", (asked) => load.push(asked));
  const view = render(<List after={continuation("a")} rows={rowsOf(0, 200)} />);
  try {
    await afterFrameAndTasks();
    expect(load).toEqual([]);

    view.rerender(<List after={continuation("b")} rows={rowsOf(0, 10)} />);
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    view.rerender(<List after={continuation("b")} rows={rowsOf(0, 10)} />);
    await afterFrameAndTasks();
    expect(load, "the window loaded a cursor it never drew, or the new one twice").toEqual(["b"]);
  } finally {
    view.unmount();
  }
});
