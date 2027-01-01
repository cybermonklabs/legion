import { afterEach, beforeAll, beforeEach, expect, spyOn } from "bun:test";
import type { EditorReferencePicker, ReferenceInsertion } from "@legion/proof-editor";
import { act, cleanup, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { renderWithQueries as render } from "../../__tests__/query-provider";
import {
  architectureTree,
  issueCollaborators,
  plannerAgent,
  searchResponse,
} from "../../__tests__/search-fixture";
import { api } from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { refPickerFakeClockTest as test } from "../refs/ref-picker-fixture";
import { DocumentRefPicker } from "./DocumentRefPicker";
import type { EditorHandle } from "./editor";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function fakeEditor() {
  const seen: { picker: EditorReferencePicker | null; insertions: ReferenceInsertion[] } = {
    insertions: [],
    picker: null,
  };
  const editor = {
    insertReference(insertion: ReferenceInsertion) {
      seen.insertions.push(insertion);
      return true;
    },
    setReferencePicker(picker: EditorReferencePicker | null) {
      seen.picker = picker;
    },
  } as unknown as EditorHandle;
  return { editor, seen };
}

let restore: { mockRestore: () => void }[] = [];

beforeEach(() => {
  restore = [
    spyOn(api, "listAgents").mockResolvedValue([plannerAgent()]),
    spyOn(api, "listUsers").mockResolvedValue([]),
    spyOn(api, "getIssueCollaborators").mockResolvedValue(issueCollaborators()),
    spyOn(api, "getArchitecture").mockResolvedValue(architectureTree()),
    spyOn(api, "search").mockResolvedValue(searchResponse([])),
  ];
});

afterEach(() => {
  cleanup();
  for (const spy of restore) spy.mockRestore();
});

async function openPicker() {
  const { editor, seen } = fakeEditor();
  render(
    <MemoryRouter>
      <DocumentRefPicker editor={editor} enabled issueKey="CORE-1" />
    </MemoryRouter>
  );
  await waitFor(() => expect(seen.picker).not.toBeNull());
  return seen;
}

test("a party picked after a `](` typed in a document is its mention", async () => {
  const seen = await openPicker();
  const text = "[the plan](@p";
  act(() => seen.picker?.onCaret({ bottom: 20, left: 0, text, top: 10 }));
  await screen.findByRole("option", { name: /^Planner\b/ });
  act(() => {
    expect(seen.picker?.pressKey("Enter")).toBe(true);
  });

  expect(seen.insertions).toEqual([
    {
      end: text.length,
      href: "dispatch://agent/planner-session",
      start: "[the plan](".length,
      text: "@Planner",
      trigger: "@",
    },
  ]);
});

interface DrawnSize {
  height: number;
  readonly width: number;
}

const DRAWN: DrawnSize = { height: 208, width: 320 };

function drawsTheList(drawn: DrawnSize = DRAWN): () => void {
  const own = {
    offsetHeight: Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight"),
    offsetWidth: Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetWidth"),
  };
  const size = (box: HTMLElement, side: "height" | "width") => {
    if (box.firstElementChild?.getAttribute("role") !== "listbox") return 0;
    const most = Number.parseFloat(box.style.getPropertyValue(`--available-${side}`));
    return Number.isNaN(most) ? drawn[side] : Math.min(drawn[side], most);
  };
  for (const [name, side] of [
    ["offsetHeight", "height"],
    ["offsetWidth", "width"],
  ] as const)
    Object.defineProperty(HTMLElement.prototype, name, {
      configurable: true,
      get(this: HTMLElement) {
        return size(this, side);
      },
    });
  const rect = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    const { bottom, left, top } = this.style;
    const [height, width] = [this.offsetHeight, this.offsetWidth];
    const from = top === "auto" ? window.innerHeight - Number.parseFloat(bottom) - height : top;
    return new DOMRect(
      Number.parseFloat(left) || 0,
      Number.parseFloat(String(from)) || 0,
      width,
      height
    );
  });
  return () => {
    rect.mockRestore();
    for (const [name, was] of Object.entries(own)) {
      if (was === undefined) Reflect.deleteProperty(HTMLElement.prototype, name);
      else Object.defineProperty(HTMLElement.prototype, name, was);
    }
  };
}

async function readsPlaces(
  drawn: DrawnSize,
  read: (
    listAt: (width: number, left: number, top: number) => Promise<number[] | undefined>,
    close: () => void
  ) => Promise<void>
): Promise<void> {
  const { innerHeight, innerWidth } = window;
  const undraw = drawsTheList(drawn);
  try {
    const seen = await openPicker();
    await read(
      async (width, left, top) => {
        Object.defineProperty(window, "innerWidth", { configurable: true, value: width });
        Object.defineProperty(window, "innerHeight", { configurable: true, value: 700 });
        act(() => seen.picker?.onCaret({ bottom: top + 20, left, text: "@", top }));
        const box = (await screen.findByRole("listbox")).parentElement;
        const at = box?.getBoundingClientRect();
        return at && [at.left, at.top, at.width, at.height];
      },
      () => {
        act(() => seen.picker?.onCaret(undefined));
        expect(screen.queryByRole("listbox")).toBeNull();
      }
    );
  } finally {
    cleanup();
    undraw();
    Object.defineProperty(window, "innerWidth", { configurable: true, value: innerWidth });
    Object.defineProperty(window, "innerHeight", { configurable: true, value: innerHeight });
  }
}

test("the list of a document stands at the caret where it fits there, and else is moved, narrowed or put over the line to stay in the window", async () => {
  await readsPlaces(DRAWN, async (listAt, close) => {
    for (const [width, left, top, place] of [
      [1280, 600, 300, [600, 324, 320, 208]],
      [390, 68, 300, [68, 324, 320, 208]],
      [1280, 600, 471, [600, 259, 320, 208]],
      [1280, 600, 466, [600, 490, 320, 208]],
      [390, 349, 300, [62, 324, 320, 208]],
      [280, 39, 300, [8, 324, 264, 208]],
      [1280, 600, 600, [600, 388, 320, 208]],
      [390, 349, 600, [62, 388, 320, 208]],
      [1280, 600, 300, [600, 324, 320, 208]],
    ] as const) {
      expect(await listAt(width, left, top)).toEqual([...place]);
      close();
    }
  });
});

test("an open list of a document keeps its side of the line as its rows narrow, and leaves it only where it no longer fits", async () => {
  const drawn = { ...DRAWN };
  await readsPlaces(drawn, async (listAt, close) => {
    expect(await listAt(1280, 600, 600)).toEqual([600, 388, 320, 208]);
    drawn.height = 54;
    expect(await listAt(1280, 601, 600)).toEqual([601, 542, 320, 54]);
    drawn.height = 208;
    expect(await listAt(1280, 602, 600)).toEqual([602, 388, 320, 208]);
    expect(await listAt(1280, 602, 100)).toEqual([602, 124, 320, 208]);
    close();
    drawn.height = 54;
    expect(await listAt(1280, 600, 600)).toEqual([600, 624, 320, 54]);
    drawn.height = 208;
    expect(await listAt(1280, 601, 600)).toEqual([601, 388, 320, 208]);
  });
});
