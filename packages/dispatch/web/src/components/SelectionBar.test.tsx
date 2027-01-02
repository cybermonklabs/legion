import { expect, jest, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createRef, type ReactNode, useRef, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { realClock, tick } from "../__tests__/fake-clock";
import { FootFloat } from "../__tests__/foot-float";
import { nextFrame } from "../__tests__/frames";
import { drawOver, layRowsOut, layRowsOutWithScroll, watchMoves } from "../__tests__/laid-out-rows";
import { signedInClient } from "../__tests__/reloaded-write";
import { userOnFakeClock } from "../__tests__/user";
import { SEND_DEADLINE_MS, SendStoppedError } from "../features/writes/keyed-write";
import { useKeyedWrite } from "../features/writes/useKeyedWrite";
import { DOCUMENT_SCROLL_ATTRIBUTE, footPassNow, MARK_ATTRIBUTE } from "../hooks/useFootInset";
import { OVER_INSET_PROPERTY, TOP_ROOM_ATTRIBUTE, TOP_ROOM_PROPERTY } from "../hooks/useOverInset";
import type { ControlSize } from "./control-names";
import { holdHandOff } from "./focus-place";
import { ROW_MARKER } from "./row-marker";
import {
  focusListStop,
  type LandingTarget,
  type MarkedList as MarkedListModel,
  SELECTION_BAR_TOP_PROPERTY,
  SelectionBar,
  useLastMarkedPlace,
} from "./SelectionBar";

const PLACEMENT_CSS = ".fixed{position:fixed}";

function tickedRows(): Element[] {
  return [...document.querySelectorAll('input[type="checkbox"]:checked')].flatMap(
    (mark) => mark.parentElement ?? []
  );
}

test("nothing is drawn while no row is selected", () => {
  const view = render(
    <SelectionBar count={0} label="Selected rows" marked={tickedRows}>
      <button type="button">Clear selection</button>
    </SelectionBar>
  );
  try {
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
    expect(view.container.textContent).toBe("");
  } finally {
    view.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("the count and the actions are drawn, over the list rather than in it", async () => {
  const user = userEvent.setup();
  const presses: string[] = [];
  const style = document.createElement("style");
  style.textContent = PLACEMENT_CSS;
  document.head.appendChild(style);
  const view = render(
    <SelectionBar count={3} label="Selected rows" marked={tickedRows}>
      <button onClick={() => presses.push("clear")} type="button">
        Clear selection
      </button>
    </SelectionBar>
  );
  try {
    const bar = screen.getByRole("toolbar", { name: "Selected rows" });
    expect(bar).toHaveAttribute("data-control", "selection-bar");
    expect(bar.textContent).toContain("3 selected");
    expect(getComputedStyle(bar).position).toBe("fixed");

    await user.click(screen.getByRole("button", { name: "Clear selection" }));
    expect(presses).toEqual(["clear"]);
  } finally {
    view.unmount();
    style.remove();
  }
});

test("a state of the caller's own is said in place of the count, at a count of zero as well", () => {
  const view = render(
    <SelectionBar count={0} label="Selected rows" marked={tickedRows} state="Snoozing 3…">
      <button type="button">Clear selection</button>
    </SelectionBar>
  );
  try {
    const bar = screen.getByRole("toolbar", { name: "Selected rows" });
    expect(bar.textContent).toContain("Snoozing 3…");
    expect(bar.textContent).not.toContain("0 selected");
  } finally {
    view.unmount();
  }
});

test("a notice is drawn in the bar, announced, and beside no action", () => {
  const view = render(
    <SelectionBar
      count={2}
      label="Selected rows"
      marked={tickedRows}
      notice="Two of those are not yours to snooze."
    >
      <button type="button">Clear selection</button>
    </SelectionBar>
  );
  try {
    const bar = screen.getByRole("toolbar", { name: "Selected rows" });
    const notice = screen.getByRole("alert");
    expect(notice.textContent).toBe("Two of those are not yours to snooze.");
    expect(bar.contains(notice)).toBe(true);
    expect(notice.parentElement).toBe(bar);
    expect(screen.getByRole("button", { name: "Clear selection" }).parentElement).not.toBe(bar);
  } finally {
    view.unmount();
  }
});

function withCss<T>(css: string, read: () => T): T {
  const sheet = document.createElement("style");
  sheet.textContent = css;
  document.head.appendChild(sheet);
  try {
    return read();
  } finally {
    sheet.remove();
  }
}

function windowWidth(width: number): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width });
  return () => window_.happyDOM.setViewport({ width: was });
}

const PLACE_CSS = ".top-14{top:56px}.bottom-4{bottom:16px}";
const SM_PLACE_CSS = String.raw`.sm\:top-auto{top:auto}.sm\:bottom-4{bottom:16px}`;

function placeUnder(bar: Element, css: string): string {
  return withCss(css, () => {
    const style = getComputedStyle(bar);
    return `top ${style.top}, bottom ${style.bottom}`;
  });
}

test("from sm up the bar publishes how far above the screen's foot its top stands while it is drawn, the room of its whole height, the compact bar and the comfortable one alike", () => {
  const restoreWidth = windowWidth(640);
  const property = () =>
    document.documentElement.style.getPropertyValue(SELECTION_BAR_TOP_PROPERTY);
  let height = 132;
  const own = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.getAttribute("role") !== "toolbar") return own.call(this);
    const bottom = window.innerHeight - 16;
    return new DOMRect(8, bottom - height, 344, height);
  });
  const bar = (size: ControlSize, count: number) => (
    <SelectionBar count={count} label="Selected rows" marked={tickedRows} size={size}>
      <button type="button">Clear selection</button>
    </SelectionBar>
  );
  const view = render(bar("compact", 2));
  try {
    expect(property()).toBe("148px");
    height = 44;
    act(() => window.dispatchEvent(new Event("resize")));
    expect(property()).toBe("60px");
    view.rerender(bar("compact", 0));
    expect(property()).toBe("");
    view.rerender(bar("comfortable", 2));
    expect(property()).toBe("60px");
  } finally {
    view.unmount();
    rect.mockRestore();
    restoreWidth();
  }
});

// If this test fails because it is brittle, delete it.
test("below sm the compact bar stands under the header and publishes no band while it is drawn", () => {
  const restoreWidth = windowWidth(390);
  const own = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.getAttribute("role") !== "toolbar") return own.call(this);
    return new DOMRect(8, 56, 374, 132);
  });
  const view = render(
    <SelectionBar count={2} label="Selected rows" marked={tickedRows} size="compact">
      <button type="button">Clear selection</button>
    </SelectionBar>
  );
  try {
    const place = placeUnder(screen.getByRole("toolbar", { name: "Selected rows" }), PLACE_CSS);
    expect(place).toContain("top 56px");
    expect(place).not.toContain("bottom 16px");
    expect(document.documentElement.style.getPropertyValue(SELECTION_BAR_TOP_PROPERTY)).toBe("");
  } finally {
    view.unmount();
    rect.mockRestore();
    restoreWidth();
  }
});

test("below sm the bar over the top of the page publishes the band it covers and the room its page needs above its content, and takes both away when it goes", () => {
  const restoreWidth = windowWidth(390);
  window.scrollTo(0, 0);
  const sheet = document.createElement("style");
  sheet.textContent = `${PLACEMENT_CSS}main{padding-top:24px}`;
  document.head.appendChild(sheet);
  const own = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.getAttribute("role") === "toolbar") return new DOMRect(8, 56, 374, 106);
    if (this.tagName === "MAIN") return new DOMRect(0, 45, 390, 1200);
    return own.call(this);
  });
  const page = (count: number) => (
    <main>
      <SelectionBar count={count} label="Selected rows" marked={tickedRows} size="compact">
        <button type="button">Clear selection</button>
      </SelectionBar>
    </main>
  );
  const view = render(page(2));
  const over = () => document.documentElement.style.getPropertyValue(OVER_INSET_PROPERTY);
  const main = view.container.querySelector("main");
  try {
    expect(over()).toBe("178px");
    expect(main?.hasAttribute(TOP_ROOM_ATTRIBUTE)).toBe(true);
    expect(main?.style.getPropertyValue(TOP_ROOM_PROPERTY)).toBe("109px");
    view.rerender(page(0));
    expect(over()).toBe("");
    expect(main?.hasAttribute(TOP_ROOM_ATTRIBUTE)).toBe(false);
    expect(main?.style.getPropertyValue(TOP_ROOM_PROPERTY)).toBe("");
  } finally {
    view.unmount();
    rect.mockRestore();
    sheet.remove();
    restoreWidth();
  }
});

// If this test fails because it is brittle, delete it.
test("the phone bar stays at the top across sm, publishes no foot band and puts Select all in More", async () => {
  const restoreWidth = windowWidth(700);
  const user = userEvent.setup();
  let selectedAll = false;
  const selectAll = () => {
    selectedAll = true;
  };
  const bar = (count: number) => (
    <SelectionBar
      count={count}
      label="Selected rows"
      marked={tickedRows}
      phone={{ overflowAction: { label: "Select all", run: selectAll } }}
      size="comfortable"
    >
      <button type="button">Clear selection</button>
    </SelectionBar>
  );
  const property = () =>
    document.documentElement.style.getPropertyValue(SELECTION_BAR_TOP_PROPERTY);
  const view = render(bar(2));
  try {
    const toolbar = screen.getByRole("toolbar", { name: "Selected rows" });
    withCss(
      `${PLACE_CSS}${SM_PLACE_CSS}.sticky{position:sticky}.top-0{top:0}.h-11{height:44px}`,
      () => {
        const style = getComputedStyle(toolbar);
        expect([style.position, style.top, style.height]).toEqual(["sticky", "0px", "44px"]);
        expect(style.bottom).not.toBe("16px");
      }
    );
    expect(property()).toBe("");
    expect(screen.queryByRole("button", { name: "Select all" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "More selection actions" }));
    const all = screen.getByRole("button", { name: "Select all" });
    expect(all.hasAttribute("data-design-focus"), "Select all is not the shared button").toBe(true);
    await user.click(all);
    expect(selectedAll).toBe(true);
    view.rerender(bar(0));
    expect(screen.queryByRole("toolbar", { name: "Selected rows" })).toBeNull();
    expect(property()).toBe("");
  } finally {
    view.unmount();
    restoreWidth();
  }
});

test("phone overflow actions are only in More selection actions, and running one closes it", async () => {
  const user = userEvent.setup();
  let presses = 0;
  const view = render(
    <SelectionBar
      count={1}
      label="Selected rows"
      marked={tickedRows}
      phone={{ overflowActions: ["dismiss"] }}
    >
      {(place) =>
        place.at === "overflow" ? (
          <button
            onClick={() => {
              place.close();
              presses++;
            }}
            type="button"
          >
            Dismiss selected threads
          </button>
        ) : (
          <button type="button">Clear selection</button>
        )
      }
    </SelectionBar>
  );
  try {
    const bar = within(screen.getByRole("toolbar", { name: "Selected rows" }));
    const more = bar.getByRole("button", { name: "More selection actions" });
    const menu = () => screen.queryByRole("dialog", { name: "More selection actions" });
    expect(menu()).toBeNull();
    await user.click(more);
    expect(bar.queryByRole("button", { name: "Dismiss selected threads" })).toBeNull();
    await user.click(
      within(screen.getByRole("dialog", { name: "More selection actions" })).getByRole("button", {
        name: "Dismiss selected threads",
      })
    );
    expect(presses).toBe(1);
    expect(menu()).toBeNull();
    expect(more).toHaveFocus();
  } finally {
    view.unmount();
  }
});

const OWN_ROOM_PROPERTY = "--own-selection-bar-top";

test("two bars at the foot each publish their band under their own property alone, the default one and one given its own, and the one that goes leaves the other's standing", () => {
  const restoreWidth = windowWidth(640);
  const own = Element.prototype.getBoundingClientRect;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.getAttribute("role") !== "toolbar") return own.call(this);
    const height = this.getAttribute("aria-label") === "List rows" ? 42 : 44;
    const bottom = window.innerHeight - 16;
    return new DOMRect(8, bottom - height, 344, height);
  });
  const bars = (list: number, drawer: number) => (
    <>
      <SelectionBar count={list} label="List rows" marked={tickedRows} size="compact">
        <button type="button">Clear selection</button>
      </SelectionBar>
      <SelectionBar
        count={drawer}
        label="Drawer rows"
        marked={tickedRows}
        roomProperty={OWN_ROOM_PROPERTY}
      >
        <button type="button">Clear selection</button>
      </SelectionBar>
    </>
  );
  const read = () => {
    const { style } = document.documentElement;
    return {
      default: style.getPropertyValue(SELECTION_BAR_TOP_PROPERTY),
      own: style.getPropertyValue(OWN_ROOM_PROPERTY),
    };
  };
  const view = render(bars(2, 2));
  try {
    const reads: Record<string, { default: string; own: string }> = { "both drawn": read() };
    view.rerender(bars(2, 0));
    reads["the drawer's bar gone"] = read();
    view.rerender(bars(2, 2));
    view.rerender(bars(0, 2));
    reads["the List's bar gone"] = read();
    view.rerender(bars(0, 0));
    reads["both gone"] = read();
    expect(reads).toEqual({
      "both drawn": { default: "58px", own: "60px" },
      "both gone": { default: "", own: "" },
      "the List's bar gone": { default: "", own: "60px" },
      "the drawer's bar gone": { default: "58px", own: "" },
    });
  } finally {
    view.unmount();
    rect.mockRestore();
    restoreWidth();
  }
});

test("the bar's line takes tabindex -1 at every size, and its actions keep their Tab stops", () => {
  const sizes: readonly ControlSize[] = ["comfortable", "compact", "toolbar"];
  for (const size of sizes) {
    const view = render(
      <SelectionBar count={2} label="Selected rows" marked={tickedRows} size={size}>
        <button type="button">Clear selection</button>
      </SelectionBar>
    );
    try {
      const action = screen.getByRole("button", { name: "Clear selection" });
      expect(action.parentElement?.getAttribute("tabindex")).toBe("-1");
      expect(action.hasAttribute("tabindex")).toBe(false);
    } finally {
      view.unmount();
    }
  }
});

test("the bar hands its own element back and takes focus, for a page whose keymap puts it there", () => {
  const barRef = createRef<HTMLElement>();
  const view = render(
    <SelectionBar barRef={barRef} count={1} label="Selected rows" marked={tickedRows}>
      <button type="button">Clear selection</button>
    </SelectionBar>
  );
  try {
    expect(barRef.current).toBe(screen.getByRole("toolbar", { name: "Selected rows" }));
    barRef.current?.focus();
    expect(screen.getByRole("toolbar", { name: "Selected rows" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

function MarkedList({
  count,
  returnFocus,
  selectAll,
}: {
  count: number;
  returnFocus: () => HTMLElement | null;
  selectAll?: () => void;
}): ReactNode {
  return (
    <>
      <button type="button">Filter</button>
      {["CORE-1", "CORE-2", "CORE-3"].map((key) => (
        <input aria-label={`Select ${key}`} key={key} type="checkbox" />
      ))}
      <SelectionBar
        count={count}
        label="Selected rows"
        marked={tickedRows}
        returnFocus={returnFocus}
      >
        {selectAll === undefined ? null : (
          <button onClick={selectAll} type="button">
            Select all
          </button>
        )}
        <button type="button">Clear selection</button>
      </SelectionBar>
    </>
  );
}

function rowBox(key: string): HTMLElement {
  return screen.getByRole("checkbox", { name: `Select ${key}` });
}

function pressInBar(name: string): HTMLElement {
  const action = screen.getByRole("button", { name });
  act(() => {
    action.focus();
    action.click();
  });
  return action;
}

test("the bar going while a control inside it holds the focus hands the focus to what returnFocus names", () => {
  const asked: string[] = [];
  const returnFocus = () => {
    asked.push(screen.queryByRole("toolbar") === null ? "after the bar went" : "with the bar up");
    return rowBox("CORE-2");
  };
  const view = render(<MarkedList count={2} returnFocus={returnFocus} />);
  try {
    pressInBar("Clear selection");
    view.rerender(<MarkedList count={0} returnFocus={returnFocus} />);
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
    expect(rowBox("CORE-2")).toHaveFocus();
    expect(asked).toEqual(["after the bar went"]);
  } finally {
    view.unmount();
  }
});

function ArchivingBar({
  attempt,
  handle,
  read,
}: {
  attempt: () => Promise<unknown>;
  handle: { read?: () => void };
  read: Promise<void>;
}): ReactNode {
  const [count, setCount] = useState(2);
  handle.read = () => setCount(0);
  const archive = useKeyedWrite({
    inline: true,
    label: () => "Archive",
    method: "POST",
    onSuccess: () => read.then(() => setCount(0)),
    write: () => attempt(),
  });
  return (
    <>
      {["CORE-1", "CORE-2", "CORE-3"].map((key) => (
        <input aria-label={`Select ${key}`} key={key} type="checkbox" />
      ))}
      <SelectionBar
        count={count}
        label="Selected rows"
        marked={tickedRows}
        returnFocus={() => rowBox("CORE-2")}
      >
        <button
          aria-disabled={archive.isPending || undefined}
          onClick={() => {
            if (!archive.isPending) archive.mutate();
          }}
          type="button"
        >
          Archive
        </button>
      </SelectionBar>
    </>
  );
}

test.each([
  ["may have been made, and a later read of the page", "stopped"],
  ["lands past the write deadline, and the read its landing starts", "late"],
] as const)(
  "a bar action whose write %s takes the bar away hands the focus to what returnFocus names",
  async (_ending, ending) => {
    jest.useFakeTimers();
    const answer = Promise.withResolvers<{ readonly id: string }>();
    const read = Promise.withResolvers<void>();
    const handle: { read?: () => void } = {};
    const client = signedInClient();
    const view = render(
      <QueryClientProvider client={client}>
        <ArchivingBar attempt={() => answer.promise} handle={handle} read={read.promise} />
      </QueryClientProvider>
    );
    try {
      const user = userOnFakeClock();
      const archive = screen.getByRole("button", { name: "Archive" });
      act(() => archive.focus());
      await user.keyboard("{Enter}");
      expect(archive).toHaveAttribute("aria-disabled", "true");
      if (ending === "stopped") {
        await tick(2_000);
        await act(async () => answer.reject(new SendStoppedError()));
        await tick(2_000);
        expect(archive).toHaveFocus();
        act(() => handle.read?.());
      } else {
        await tick(SEND_DEADLINE_MS + 10_000, 5_000);
        await act(async () => answer.resolve({ id: "archived" }));
        await tick(2_000);
        expect(archive).toHaveFocus();
        await act(async () => read.resolve());
      }
      await tick(100);
      expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
      expect(
        document.activeElement === rowBox("CORE-2"),
        `Focus was ${document.activeElement?.getAttribute("aria-label") ?? document.activeElement?.tagName}`
      ).toBe(true);
    } finally {
      await act(async () => read.resolve());
      disarm();
      view.unmount();
      client.clear();
      realClock();
    }
  }
);

test("the bar going while the focus is outside it moves nothing", () => {
  let asked = 0;
  const returnFocus = () => {
    asked += 1;
    return rowBox("CORE-2");
  };
  const view = render(<MarkedList count={2} returnFocus={returnFocus} />);
  try {
    const filter = screen.getByRole("button", { name: "Filter" });
    act(() => filter.focus());
    view.rerender(<MarkedList count={0} returnFocus={returnFocus} />);
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
    expect(filter).toHaveFocus();
    view.rerender(<MarkedList count={1} returnFocus={returnFocus} />);
    act(() => filter.blur());
    view.rerender(<MarkedList count={0} returnFocus={returnFocus} />);
    expect(document.activeElement).toBe(document.body);
    expect(asked).toBe(0);
    view.rerender(<MarkedList count={1} returnFocus={returnFocus} />);
    pressInBar("Clear selection");
    view.rerender(<MarkedList count={0} returnFocus={returnFocus} />);
    expect(rowBox("CORE-2")).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a new returnFocus on every render while the bar stays moves nothing, and the one the bar goes under is the one asked", () => {
  const asked: string[] = [];
  const naming = (key: string) => () => {
    asked.push(key);
    return rowBox(key);
  };
  const view = render(<MarkedList count={2} returnFocus={naming("CORE-1")} />);
  try {
    const clear = pressInBar("Clear selection");
    view.rerender(<MarkedList count={2} returnFocus={naming("CORE-3")} />);
    view.rerender(<MarkedList count={1} returnFocus={naming("CORE-1")} />);
    expect(clear).toHaveFocus();
    expect(asked).toEqual([]);
    view.rerender(<MarkedList count={0} returnFocus={naming("CORE-2")} />);
    expect(rowBox("CORE-2")).toHaveFocus();
    expect(asked).toEqual(["CORE-2"]);
  } finally {
    view.unmount();
  }
});

test("a control that takes itself out of a bar that stays hands the focus to what returnFocus names", async () => {
  const user = userEvent.setup();
  const asked: string[] = [];
  const returnFocus = () => {
    asked.push(screen.queryByRole("toolbar") === null ? "after the bar went" : "with the bar up");
    return rowBox("CORE-2");
  };
  function SelectingPage(): ReactNode {
    const [all, setAll] = useState(false);
    return (
      <MarkedList
        count={all ? 3 : 1}
        returnFocus={returnFocus}
        selectAll={all ? undefined : () => setAll(true)}
      />
    );
  }
  const view = render(<SelectingPage />);
  try {
    act(() => screen.getByRole("button", { name: "Select all" }).focus());
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("button", { name: "Select all" })).not.toBeInTheDocument();
    expect(screen.getByRole("toolbar", { name: "Selected rows" }).textContent).toContain(
      "3 selected"
    );
    expect(rowBox("CORE-2")).toHaveFocus();
    expect(asked).toEqual(["with the bar up"]);
  } finally {
    view.unmount();
  }
});

test("a control the reader moved the focus off moves nothing when it later goes from a bar that stays", () => {
  let asked = 0;
  const returnFocus = () => {
    asked += 1;
    return rowBox("CORE-2");
  };
  const selectAll = () => undefined;
  const selectAllButton = () => screen.getByRole("button", { name: "Select all" });
  const view = render(<MarkedList count={1} returnFocus={returnFocus} selectAll={selectAll} />);
  try {
    const filter = screen.getByRole("button", { name: "Filter" });
    act(() => selectAllButton().focus());
    act(() => filter.focus());
    view.rerender(<MarkedList count={3} returnFocus={returnFocus} />);
    expect(filter).toHaveFocus();
    view.rerender(<MarkedList count={1} returnFocus={returnFocus} selectAll={selectAll} />);
    act(() => selectAllButton().focus());
    act(() => filter.focus());
    view.rerender(<MarkedList count={2} returnFocus={returnFocus} selectAll={selectAll} />);
    act(() => filter.blur());
    view.rerender(<MarkedList count={3} returnFocus={returnFocus} />);
    expect(screen.getByRole("toolbar", { name: "Selected rows" })).toBeInTheDocument();
    expect(document.activeElement).toBe(document.body);
    expect(asked).toBe(0);
    view.rerender(<MarkedList count={1} returnFocus={returnFocus} selectAll={selectAll} />);
    pressInBar("Select all");
    view.rerender(<MarkedList count={3} returnFocus={returnFocus} />);
    expect(rowBox("CORE-2")).toHaveFocus();
    expect(asked).toBe(1);
  } finally {
    view.unmount();
  }
});

test("the bar going with a control the reader scrolled out of sight hands the focus to nothing", async () => {
  let asked = 0;
  const returnFocus = () => {
    asked += 1;
    return rowBox("CORE-2");
  };
  const view = render(<MarkedList count={2} returnFocus={returnFocus} />);
  let answered: () => void = () => undefined;
  try {
    const line = screen.getByRole("button", { name: "Clear selection" })
      .parentElement as HTMLElement;
    line.style.overflowX = "auto";
    const clear = pressInBar("Clear selection");
    answered = holdHandOff();
    line.scrollLeft = 400;
    line.getBoundingClientRect = () => new DOMRect(0, 700, 300, 44);
    clear.getBoundingClientRect = () => new DOMRect(-400, 704, 120, 36);
    act(() => {
      line.dispatchEvent(new Event("scroll"));
    });
    await act(nextFrame);
    view.rerender(<MarkedList count={0} returnFocus={returnFocus} />);
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
    expect(rowBox("CORE-2")).not.toHaveFocus();
    expect(document.activeElement).toBe(document.body);
    expect(asked).toBe(0);
  } finally {
    answered();
    disarm();
    view.unmount();
  }
});

function MarkedTable({
  count,
  returnFocus,
}: {
  count: number;
  returnFocus: () => HTMLElement | null;
}): ReactNode {
  return (
    <>
      <button type="button">Filter</button>
      {["CORE-1", "CORE-2", "CORE-3"].map((key) => (
        <div data-inbox-row={key} key={key} {...ROW_MARKER}>
          <input aria-label={`Select ${key}`} type="checkbox" />
        </div>
      ))}
      <SelectionBar
        count={count}
        label="Selected rows"
        marked={tickedRows}
        returnFocus={returnFocus}
      >
        <button type="button">Clear selection</button>
      </SelectionBar>
    </>
  );
}

test("the bar emptied by a refetch with no press hands the focus to no row", () => {
  let asked = 0;
  const returnFocus = () => {
    asked += 1;
    return rowBox("CORE-2");
  };
  const view = render(<MarkedTable count={2} returnFocus={returnFocus} />);
  const moves = watchMoves();
  try {
    act(() => screen.getByRole("button", { name: "Clear selection" }).focus());
    view.rerender(<MarkedTable count={0} returnFocus={returnFocus} />);
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
    expect(rowBox("CORE-2")).not.toHaveFocus();
    expect(document.activeElement).toBe(document.body);
    expect(moves.scrolled).toEqual([]);
    expect(asked).toBe(0);
  } finally {
    moves.restore();
    view.unmount();
  }
});

test("the bar emptied by the reader's press on the last row's mark hands the focus to what returnFocus names", () => {
  let asked = 0;
  const returnFocus = () => {
    asked += 1;
    return rowBox("CORE-2");
  };
  const view = render(<MarkedTable count={1} returnFocus={returnFocus} />);
  try {
    act(() => screen.getByRole("button", { name: "Clear selection" }).focus());
    const mark = rowBox("CORE-1");
    act(() => mark.click());
    view.rerender(<MarkedTable count={0} returnFocus={returnFocus} />);
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
    expect(rowBox("CORE-2")).toHaveFocus();
    expect(asked).toBe(1);
  } finally {
    view.unmount();
  }
});

const PLACED_KEYS = Array.from({ length: 20 }, (_, index) => `CORE-${index + 1}`);

function PlacedList({
  cards = false,
  count,
  dismissals = false,
  drawRow,
  drawTarget,
  fit,
  head = null,
  headings = [],
  last,
  leaving = [],
  listed,
  phone = false,
  selectAll = false,
  to,
  undrawn = [],
}: {
  cards?: boolean;
  count: number;
  dismissals?: boolean;
  drawRow?: (id: string, onLand?: (mark: HTMLElement) => void) => () => void;
  drawTarget?: LandingTarget["draw"];
  fit?: () => void;
  head?: Element | null;
  headings?: readonly string[];
  phone?: boolean;
  last: string | null;
  leaving?: readonly string[];
  listed: readonly string[];
  selectAll?: boolean;
  to?: string;
  undrawn?: readonly string[];
}): ReactNode {
  const list = useRef<HTMLUListElement>(null);
  const barRef = useRef<HTMLElement>(null);
  const markOf = (key: string) =>
    list.current?.querySelector<HTMLElement>(`[data-row="${key}"] input`) ?? null;
  const landAtPlace = useLastMarkedPlace({
    bar: () => barRef.current,
    control: markOf,
    drawRow,
    fit,
    head: () => head,
    lastMarked: () => last,
    leaving: (key) => leaving.includes(key),
    list: () => list.current,
    order: () => listed,
    shown: count > 0,
  });
  return (
    <>
      <ul aria-label="Rows" ref={list}>
        {listed.flatMap((key) =>
          undrawn.includes(key)
            ? []
            : [
                headings.includes(key) ? (
                  <li data-heading={key} key={`heading-${key}`}>
                    Group
                  </li>
                ) : null,
                <li data-row={key} key={key} tabIndex={key === to ? -1 : undefined}>
                  <input aria-label={`Select ${key}`} type="checkbox" />
                  {dismissals ? <button aria-label={`Dismiss ${key}`} type="button" /> : null}
                  {cards ? <article aria-label={`Card of ${key}`} /> : null}
                </li>,
              ]
        )}
      </ul>
      <SelectionBar
        barRef={barRef}
        count={count}
        countAction={!phone && selectAll ? { label: "Select all", run: () => {} } : undefined}
        label="Selected rows"
        marked={tickedRows}
        phone={phone ? {} : undefined}
        returnFocus={() =>
          landAtPlace.land(
            to === undefined
              ? undefined
              : Object.assign(
                  () => list.current?.querySelector<HTMLElement>(`[data-row="${to}"]`) ?? null,
                  { draw: drawTarget }
                )
          )
            ? null
            : focusListStop(list.current)
        }
      >
        {phone && selectAll ? <button type="button">Select all</button> : null}
        <button type="button">Dismiss</button>
      </SelectionBar>
    </>
  );
}

function without(keys: readonly string[], ...taken: string[]): string[] {
  return keys.filter((key) => !taken.includes(key));
}

function focusedName(): string | null {
  return document.activeElement?.getAttribute("aria-label") ?? null;
}

test("a landing on a row the list draws a frame later holds the focus on the list's own stop with no scroll, and gives that row the focus once it is drawn", async () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(
    <PlacedList count={1} last="CORE-13" listed={PLACED_KEYS} to="CORE-14" undrawn={["CORE-14"]} />
  );
  const moves = watchMoves();
  const scroll = spyOn(window, "scrollBy").mockImplementation(() => {});
  try {
    pressInBar("Dismiss");
    const from = moves.focused.length;
    view.rerender(
      <PlacedList
        count={0}
        last="CORE-13"
        listed={PLACED_KEYS}
        to="CORE-14"
        undrawn={["CORE-14"]}
      />
    );
    expect(screen.getByRole("list", { name: "Rows" })).toHaveFocus();
    await nextFrame();
    view.rerender(<PlacedList count={0} last="CORE-13" listed={PLACED_KEYS} to="CORE-14" />);
    const landing = document.querySelector<HTMLElement>('[data-row="CORE-14"]');
    expect(landing).not.toBeNull();
    expect(landing).toHaveFocus();
    expect(
      moves.focused
        .slice(from)
        .map(({ options, target }) => [
          target.dataset.row ?? target.getAttribute("aria-label"),
          options?.preventScroll,
        ])
    ).toEqual([
      ["Rows", true],
      ["CORE-14", true],
    ]);
    expect<readonly unknown[]>(scroll.mock.calls).toEqual([]);
    expect(moves.scrolled).toEqual([]);
  } finally {
    scroll.mockRestore();
    moves.restore();
    view.unmount();
    laidOut();
  }
});

test.each([false, true])(
  "a named undrawn target is requested, focused when drawn, and cancelled if the reader moves (cancel=%j)",
  async (cancel) => {
    const user = userEvent.setup();
    const laidOut = layRowsOut("[data-row]", 9);
    let complete: ((row: HTMLElement) => void) | undefined;
    let cancelled = 0;
    const drawTarget: LandingTarget["draw"] = (land) => {
      complete = land;
      return () => {
        cancelled += 1;
      };
    };
    const placed = (count: number) => (
      <>
        <button type="button">Elsewhere</button>
        <PlacedList
          count={count}
          drawTarget={drawTarget}
          last="CORE-13"
          listed={PLACED_KEYS}
          to="CORE-14"
          undrawn={["CORE-14"]}
        />
      </>
    );
    const view = render(placed(1));
    try {
      pressInBar("Dismiss");
      view.rerender(placed(0));
      const list = screen.getByRole("list", { name: "Rows" });
      expect(list).toHaveFocus();
      expect(complete).toBeDefined();
      if (cancel) {
        await user.click(screen.getByRole("button", { name: "Elsewhere" }));
        expect(cancelled).toBe(1);
      }
      const target = document.createElement("li");
      target.dataset.row = "CORE-14";
      target.tabIndex = -1;
      act(() => {
        list.append(target);
        complete?.(target);
      });
      expect(cancel ? screen.getByRole("button", { name: "Elsewhere" }) : target).toHaveFocus();
    } finally {
      view.unmount();
      laidOut();
    }
  }
);

test("a press that takes away the row marked last hands the focus to the row that moves up into its place, with no scroll", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(<PlacedList count={2} last="CORE-13" listed={PLACED_KEYS} />);
  const moves = watchMoves();
  try {
    pressInBar("Dismiss");
    view.rerender(
      <PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-12", "CORE-13")} />
    );
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
    const landing = rowBox("CORE-14");
    expect(landing).toHaveFocus();
    expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: landing });
    expect(moves.scrolled).toEqual([]);
  } finally {
    moves.restore();
    view.unmount();
    laidOut();
  }
});

test("a press that takes away the row marked last, with the row now at its place under the list's sticky head, hands the focus to the nearest row after it in sight", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(<PlacedList count={1} last="CORE-10" listed={PLACED_KEYS} />);
  const head = document.createElement("div");
  const drawn = drawOver(head, 60, "[data-row]", 9);
  const moves = watchMoves();
  try {
    pressInBar("Dismiss");
    view.rerender(<PlacedList count={0} last="CORE-10" listed={without(PLACED_KEYS, "CORE-10")} />);
    const landing = rowBox("CORE-12");
    expect(landing).toHaveFocus();
    expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: landing });
    expect(moves.scrolled).toEqual([]);
  } finally {
    moves.restore();
    drawn();
    view.unmount();
    laidOut();
  }
});

test("a press that takes away the row marked last, with the row now at its place out of sight, hands the focus to the nearest row before it in sight", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(<PlacedList count={1} last="CORE-19" listed={PLACED_KEYS} />);
  const moves = watchMoves();
  const scroll = spyOn(window, "scrollBy").mockImplementation(() => {});
  try {
    pressInBar("Dismiss");
    view.rerender(<PlacedList count={0} last="CORE-19" listed={without(PLACED_KEYS, "CORE-19")} />);
    const landing = rowBox("CORE-17");
    expect(landing).toHaveFocus();
    expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: landing });
    expect<readonly unknown[]>(scroll.mock.calls).toEqual([[0, 800 - window.innerHeight]]);
    expect(moves.scrolled).toEqual([]);
  } finally {
    scroll.mockRestore();
    moves.restore();
    view.unmount();
    laidOut();
  }
});

test("the hand-off owes its landing while the press's rows are still listed, and lands once they have gone", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(
    <PlacedList count={2} last="CORE-13" leaving={["CORE-12", "CORE-13"]} listed={PLACED_KEYS} />
  );
  const moves = watchMoves();
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(
      <PlacedList count={0} last="CORE-13" leaving={["CORE-12", "CORE-13"]} listed={PLACED_KEYS} />
    );
    expect(rowBox("CORE-13")).toHaveFocus();
    expect(moves.focused.at(-1)).toEqual({
      options: { preventScroll: true },
      target: rowBox("CORE-13"),
    });
    expect(moves.scrolled).toEqual([]);
    view.rerender(
      <PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-12", "CORE-13")} />
    );
    expect(rowBox("CORE-14")).toHaveFocus();
    expect(moves.scrolled).toEqual([]);
  } finally {
    moves.restore();
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

test("a landing owed on a row the reader cannot see parks the focus on the list's own stop", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(
    <PlacedList count={1} last="CORE-3" leaving={["CORE-3"]} listed={PLACED_KEYS} />
  );
  const moves = watchMoves();
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(<PlacedList count={0} last="CORE-3" leaving={["CORE-3"]} listed={PLACED_KEYS} />);
    const list = screen.getByRole("list", { name: "Rows" });
    expect(list).toHaveFocus();
    expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: list });
    expect(moves.scrolled).toEqual([]);
  } finally {
    moves.restore();
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

test("a wheel of the reader's own leaves the focus on the parked mark of a leaving row, and the landing is made once the rows go", async () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(
    <PlacedList count={2} last="CORE-13" leaving={["CORE-12", "CORE-13"]} listed={PLACED_KEYS} />
  );
  const moves = watchMoves();
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(
      <PlacedList count={0} last="CORE-13" leaving={["CORE-12", "CORE-13"]} listed={PLACED_KEYS} />
    );
    expect(rowBox("CORE-13")).toHaveFocus();
    const from = moves.focused.length;
    document.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
    await act(afterTask);
    expect(focusedName()).toBe("Select CORE-13");
    expect(moves.focused.slice(from).map((move) => move.target.getAttribute("aria-label"))).toEqual(
      []
    );
    expect(moves.scrolled).toEqual([]);
    view.rerender(
      <PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-12", "CORE-13")} />
    );
    expect(focusedName()).toBe("Select CORE-14");
    expect(moves.focused.at(-1)?.options).toEqual({ preventScroll: true });
    expect(moves.scrolled).toEqual([]);
  } finally {
    moves.restore();
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

function afterTask(): Promise<void> {
  return new Promise((settle) => setTimeout(settle, 0));
}

test("j from the parked mark of a leaving row moves the focus to the next row, not to the list's first", async () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(
    <PlacedList count={2} last="CORE-13" leaving={["CORE-12", "CORE-13"]} listed={PLACED_KEYS} />
  );
  const keymap = (event: KeyboardEvent) => {
    if (event.key !== "j") return;
    const row = document.activeElement?.closest("[data-row]");
    const next = row?.nextElementSibling ?? document.querySelector("[data-row]");
    next?.querySelector<HTMLElement>("input")?.focus();
  };
  window.addEventListener("keydown", keymap);
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(
      <PlacedList count={0} last="CORE-13" leaving={["CORE-12", "CORE-13"]} listed={PLACED_KEYS} />
    );
    expect(rowBox("CORE-13")).toHaveFocus();
    act(() => {
      document.activeElement?.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, key: "j" })
      );
    });
    await act(afterTask);
    expect(rowBox("CORE-14")).toHaveFocus();
  } finally {
    window.removeEventListener("keydown", keymap);
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

function stepKeys(): () => void {
  const keymap = (event: KeyboardEvent) => {
    const row = document.activeElement?.closest("[data-row]");
    const to =
      event.key === "j"
        ? row?.nextElementSibling
        : event.key === "k"
          ? row?.previousElementSibling
          : undefined;
    to?.querySelector<HTMLElement>("input")?.focus();
  };
  window.addEventListener("keydown", keymap);
  return () => window.removeEventListener("keydown", keymap);
}

test("j from the parked mark into another leaving row leaves the landing owed, and it is made once the rows have gone, never on the body", async () => {
  const user = userEvent.setup();
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(
    <PlacedList count={2} last="CORE-12" leaving={["CORE-12", "CORE-13"]} listed={PLACED_KEYS} />
  );
  const keys = stepKeys();
  const moves = watchMoves();
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(
      <PlacedList count={0} last="CORE-12" leaving={["CORE-12", "CORE-13"]} listed={PLACED_KEYS} />
    );
    expect(focusedName()).toBe("Select CORE-12");
    await user.keyboard("j");
    await act(afterTask);
    expect(focusedName()).toBe("Select CORE-13");
    view.rerender(
      <PlacedList count={0} last="CORE-12" listed={without(PLACED_KEYS, "CORE-12", "CORE-13")} />
    );
    expect(focusedName()).toBe("Select CORE-14");
    expect(moves.focused.at(-1)?.options).toEqual({ preventScroll: true });
    expect(moves.scrolled).toEqual([]);
  } finally {
    moves.restore();
    keys();
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

test.each([
  ["k to the row before the parked mark", "Select CORE-12"],
  ["a click on a control outside the list", "Search"],
  ["a click on a blank part of the page", "the page's body"],
] as const)(
  "%s ends what is owed, and the focus stays there once the rows have gone",
  async (what, stays) => {
    const user = userEvent.setup();
    const laidOut = layRowsOut("[data-row]", 9);
    const view = render(
      <PlacedList count={1} last="CORE-13" leaving={["CORE-13"]} listed={PLACED_KEYS} />
    );
    const outside = render(<button aria-label="Search" type="button" />);
    const keys = stepKeys();
    let answered: () => void = () => undefined;
    try {
      pressInBar("Dismiss");
      answered = holdHandOff();
      view.rerender(
        <PlacedList count={0} last="CORE-13" leaving={["CORE-13"]} listed={PLACED_KEYS} />
      );
      expect(focusedName()).toBe("Select CORE-13");
      if (what === "k to the row before the parked mark") await user.keyboard("k");
      else if (what === "a click on a control outside the list") {
        await user.click(screen.getByRole("button", { name: "Search" }));
      } else await user.click(document.body);
      await act(afterTask);
      const standing = () =>
        document.activeElement === document.body ? "the page's body" : focusedName();
      expect(standing()).toBe(stays);
      view.rerender(
        <PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-13")} />
      );
      expect(standing()).toBe(stays);
    } finally {
      keys();
      answered();
      disarm();
      outside.unmount();
      view.unmount();
      laidOut();
    }
  }
);

interface Parked {
  readonly end: () => void;
  readonly parked: HTMLElement;
  readonly view: RenderResult;
}

function parkOnLeaving(
  leaving: readonly string[],
  count: number,
  { dismissals = false, last = "CORE-13" }: { dismissals?: boolean; last?: string } = {}
): Parked {
  const laidOut = layRowsOut("[data-row]", 9);
  const page = (marks: number) => (
    <PlacedList
      count={marks}
      dismissals={dismissals}
      last={last}
      leaving={leaving}
      listed={PLACED_KEYS}
    />
  );
  const view = render(page(count));
  let answered: () => void = () => undefined;
  const end = () => {
    answered();
    disarm();
    view.unmount();
    laidOut();
  };
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(page(0));
    const parked = rowBox(last);
    expect(focusedName()).toBe(`Select ${last}`);
    return { end, parked, view };
  } catch (error) {
    end();
    throw error;
  }
}

test("the reader's own act takes back the landing the page's table owes, and nothing once it has landed", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const asked: string[] = [];
  let abandoned = 0;
  const drawRow = (id: string) => {
    asked.push(id);
    return () => {
      abandoned += 1;
    };
  };
  const view = render(
    <PlacedList
      count={1}
      drawRow={drawRow}
      last="CORE-14"
      listed={PLACED_KEYS}
      undrawn={["CORE-14"]}
    />
  );
  try {
    pressInBar("Dismiss");
    view.rerender(
      <PlacedList
        count={0}
        drawRow={drawRow}
        last="CORE-14"
        listed={PLACED_KEYS}
        undrawn={["CORE-14"]}
      />
    );
    expect(asked).toEqual(["CORE-14"]);
    expect(screen.getByRole("list", { name: "Rows" })).toHaveFocus();
    document.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
    expect(abandoned).toBe(1);

    view.rerender(
      <PlacedList
        count={1}
        drawRow={drawRow}
        last="CORE-14"
        listed={PLACED_KEYS}
        undrawn={["CORE-14"]}
      />
    );
    pressInBar("Dismiss");
    view.rerender(
      <PlacedList
        count={0}
        drawRow={drawRow}
        last="CORE-14"
        listed={PLACED_KEYS}
        undrawn={["CORE-14"]}
      />
    );
    view.rerender(<PlacedList count={0} drawRow={drawRow} last="CORE-14" listed={PLACED_KEYS} />);
    act(() => rowBox("CORE-14").focus());
    view.rerender(<PlacedList count={0} drawRow={drawRow} last="CORE-14" listed={PLACED_KEYS} />);
    document.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
    expect(abandoned).toBe(1);
  } finally {
    view.unmount();
    laidOut();
  }
});

function mountEndRoomPage({
  id,
  markTop,
  drawRow,
  undrawn,
}: {
  id: string;
  markTop: number;
  drawRow?: MarkedListModel["drawRow"];
  undrawn?: readonly string[];
}) {
  const viewHeight = 900;
  const scrollHeight = 2000;
  let boxHeight = 400;
  const fitHeights: number[] = [];
  const mainId = `${id}-main`;
  const lineId = `${id}-line`;
  const floatId = `${id}-float`;
  const head = document.createElement("div");
  const headBox = spyOn(head, "getBoundingClientRect").mockReturnValue(
    new DOMRect(0, 300, 800, 40)
  );
  const page = (
    count: number,
    float: boolean | "boxless",
    hidden?: readonly string[],
    listed = PLACED_KEYS
  ) => (
    <>
      <main data-testid={mainId} {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}>
        <PlacedList
          count={count}
          drawRow={drawRow}
          fit={() => {
            const main = document.querySelector<HTMLElement>(`[data-testid="${mainId}"]`);
            const pad = main === null ? 0 : Number.parseFloat(main.style.paddingBottom) || 0;
            boxHeight = 430 - Math.min(30, pad);
            fitHeights.push(boxHeight);
          }}
          head={head}
          last="CORE-10"
          listed={listed}
          undrawn={hidden}
        />
        <p data-testid={lineId}>The last line of the page.</p>
      </main>
      <FootFloat
        active={float !== false}
        boxHeight={float === "boxless" ? 0 : undefined}
        height={viewHeight}
        style={{ position: "fixed" }}
        testId={floatId}
      />
    </>
  );
  const innerHeight = Object.getOwnPropertyDescriptor(window, "innerHeight");
  const docScrollTop = document.documentElement.scrollTop;
  document.documentElement.scrollTop = 0;
  Object.defineProperty(window, "innerHeight", { configurable: true, value: viewHeight });
  const view = render(page(1, true, undrawn));
  const main = screen.getByTestId(mainId);
  const line = screen.getByTestId(lineId);
  const list = screen.getByRole("list", { name: "Rows" });
  const mark = undrawn?.includes("CORE-10") ? null : rowBox("CORE-10");
  list.style.overflowY = "auto";
  list.append(head);
  Object.defineProperties(list, {
    clientHeight: { configurable: true, get: () => boxHeight },
    scrollHeight: { configurable: true, get: () => scrollHeight },
  });
  list.getBoundingClientRect = () => new DOMRect(0, 300, 800, boxHeight);
  line.getBoundingClientRect = () => new DOMRect(0, viewHeight - 20, 800, 20);
  let markLeft = 10;
  const layOutMark = (node: HTMLElement) => {
    node.getBoundingClientRect = () => new DOMRect(markLeft, markTop, 16, 16);
  };
  if (mark !== null) layOutMark(mark);
  let boxTop = 0;
  let boxLeft = 0;
  const moved: ScrollToOptions[] = [];
  Object.defineProperties(list, {
    scrollLeft: {
      configurable: true,
      get: () => boxLeft,
      set: (value: number) => {
        moved.push({ left: value - boxLeft });
        markLeft -= value - boxLeft;
        boxLeft = value;
      },
    },
    scrollTop: {
      configurable: true,
      get: () => boxTop,
      set: (value: number) => {
        moved.push({ top: value - boxTop });
        markTop -= value - boxTop;
        boxTop = value;
      },
    },
  });
  Object.defineProperty(document, "elementsFromPoint", {
    configurable: true,
    value: () => {
      const node = screen.queryByTestId(floatId);
      return node === null ? [line] : [node, line];
    },
  });
  return {
    main,
    moved,
    placeBox: (top: number) => {
      boxTop = top;
    },
    scrollHeight,
    get boxHeight() {
      return boxHeight;
    },
    fitHeights,
    layOutMark,
    rerender: (...props: Parameters<typeof page>) => view.rerender(page(...props)),
    restore: () => {
      boxTop = 0;
      document.documentElement.scrollTop = 0;
      headBox.mockRestore();
      disarm();
      view.unmount();
      footPassNow();
      if (innerHeight === undefined) Reflect.deleteProperty(window, "innerHeight");
      else Object.defineProperty(window, "innerHeight", innerHeight);
      document.documentElement.scrollTop = docScrollTop;
      Reflect.deleteProperty(document, "elementsFromPoint");
    },
  };
}

// If this test fails because it is brittle, delete it.
test("a landing that scrolls a box off its end releases kept foot room and refits the box in the landing's own task", async () => {
  const page = mountEndRoomPage({ id: "end", markTop: 190 });
  const { main, scrollHeight, fitHeights, moved } = page;
  const mark = rowBox("CORE-10");
  try {
    await act(nextFrame);
    expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
    expect(main.style.paddingBottom).toBe("80px");
    page.placeBox(scrollHeight - page.boxHeight);
    page.rerender(1, false);
    expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
    expect(main.style.paddingBottom).toBe("80px");
    pressInBar("Dismiss");
    page.rerender(0, false);
    expect(mark).toHaveFocus();
    expect(main).not.toHaveAttribute(MARK_ATTRIBUTE);
    expect(main.style.paddingBottom).toBe("");
    expect(page.boxHeight).toBe(430);
    expect(fitHeights).toEqual([400, 430]);
    expect(mark.getBoundingClientRect().top).toBe(340);
    expect(moved).toEqual([{ top: -150 }]);
  } finally {
    page.restore();
  }
});

test("the row marked last still listed takes the focus out of sight too, shown whole at its nearest edge", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(<PlacedList count={1} last="CORE-3" listed={PLACED_KEYS} />);
  const moves = watchMoves();
  const mark = rowBox("CORE-3");
  const scroll = spyOn(window, "scrollBy").mockImplementation(() => {});
  try {
    pressInBar("Dismiss");
    view.rerender(<PlacedList count={0} last="CORE-3" listed={PLACED_KEYS} />);
    expect(mark).toHaveFocus();
    expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: mark });
    expect<readonly unknown[]>(scroll.mock.calls).toEqual([[0, -700]]);
    expect(moves.scrolled).toEqual([]);
  } finally {
    scroll.mockRestore();
    moves.restore();
    view.unmount();
    laidOut();
  }
});

test("a landing while the bar stays scrolls a cut mark wholly above the desktop bar or wholly below the phone bar", async () => {
  const landAt = async (width: number, phone: boolean) => {
    const restoreWidth = windowWidth(width);
    const scroll = layRowsOutWithScroll("[data-row]", phone ? 9.875 : 4);
    const view = render(
      <PlacedList count={1} last="CORE-11" listed={PLACED_KEYS} phone={phone} selectAll />
    );
    const moves = watchMoves();
    try {
      const bar = screen.getByRole("toolbar", { name: "Selected rows" });
      bar.getBoundingClientRect = () =>
        phone ? new DOMRect(8, 0, 374, 44) : new DOMRect(8, window.innerHeight - 76, 374, 60);
      pressInBar("Select all");
      view.rerender(<PlacedList count={20} last="CORE-11" listed={PLACED_KEYS} phone={phone} />);
      await Promise.resolve();
      const mark = rowBox("CORE-11");
      expect(screen.getByRole("toolbar", { name: "Selected rows" })).toBe(bar);
      expect(mark).toHaveFocus();
      expect(moves.scrolled).toEqual([]);
      const landed = mark.getBoundingClientRect();
      return {
        mark: [landed.top, landed.bottom],
        scrolls: scroll.scrolls(),
      };
    } finally {
      moves.restore();
      view.unmount();
      scroll.restore();
      restoreWidth();
    }
  };
  expect(await landAt(640, false)).toEqual({ mark: [592, 692], scrolls: [[0, 8]] });
  for (const width of [390, 700]) {
    const landed = await landAt(width, true);
    expect(landed.scrolls).toEqual([[0, -32]]);
    expect(landed.mark[0]).toBeCloseTo(44.5);
    expect(landed.mark[1]).toBeCloseTo(144.5);
  }
});

test("a landing of one host's bar reads that bar's top edge alone as the cover at the foot, and none of another host's bar drawn first in the document over the same place", async () => {
  const landAt = async (own: DOMRect | null) => {
    const restoreWidth = windowWidth(640);
    const scroll = layRowsOutWithScroll("[data-row]", 4);
    const page = (count: number, selectAll: boolean) => (
      <>
        <SelectionBar count={2} label="List rows" marked={tickedRows} size="compact">
          <button type="button">Clear selection</button>
        </SelectionBar>
        <PlacedList count={count} last="CORE-11" listed={PLACED_KEYS} selectAll={selectAll} />
      </>
    );
    const view = render(page(1, own !== null));
    const moves = watchMoves();
    try {
      screen.getByRole("toolbar", { name: "List rows" }).getBoundingClientRect = () =>
        new DOMRect(8, window.innerHeight - 16 - 132, 374, 132);
      if (own === null) {
        pressInBar("Dismiss");
        view.rerender(page(0, false));
        expect(screen.queryByRole("toolbar", { name: "Selected rows" })).not.toBeInTheDocument();
      } else {
        screen.getByRole("toolbar", { name: "Selected rows" }).getBoundingClientRect = () => own;
        pressInBar("Select all");
        view.rerender(page(20, false));
      }
      await Promise.resolve();
      const mark = rowBox("CORE-11");
      expect(mark).toHaveFocus();
      expect(moves.scrolled).toEqual([]);
      const landed = mark.getBoundingClientRect();
      return {
        mark: [landed.top, landed.bottom],
        scrolls: scroll.scrolls(),
      };
    } finally {
      moves.restore();
      view.unmount();
      scroll.restore();
      restoreWidth();
    }
  };
  const unmoved = { mark: [600, 700], scrolls: [] };
  expect({
    "its own bar staying under the checkbox": await landAt(new DOMRect(8, 692, 374, 60)),
    "its own bar staying beside the checkbox": await landAt(new DOMRect(400, 692, 374, 60)),
    "its own bar gone": await landAt(null),
  }).toEqual({
    "its own bar staying under the checkbox": { mark: [592, 692], scrolls: [[0, 8]] },
    "its own bar staying beside the checkbox": unmoved,
    "its own bar gone": unmoved,
  });
});

test("with no row marked, the bar gone with the focus hands it to the first row in sight, with no scroll", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(<PlacedList count={20} last={null} listed={PLACED_KEYS} />);
  const moves = watchMoves();
  try {
    pressInBar("Dismiss");
    view.rerender(<PlacedList count={0} last={null} listed={PLACED_KEYS} />);
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
    const landing = rowBox("CORE-10");
    expect(landing).toHaveFocus();
    expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: landing });
    expect(moves.scrolled).toEqual([]);
  } finally {
    moves.restore();
    view.unmount();
    laidOut();
  }
});

test("with no row marked and no row left, the bar gone with the focus hands it to the list's own stop", () => {
  const view = render(<PlacedList count={20} last={null} listed={PLACED_KEYS} />);
  const moves = watchMoves();
  try {
    pressInBar("Dismiss");
    view.rerender(<PlacedList count={0} last={null} listed={[]} />);
    const list = screen.getByRole("list", { name: "Rows" });
    expect(list).toHaveFocus();
    expect(list).toHaveAttribute("tabindex", "-1");
    expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: list });
    expect(moves.scrolled).toEqual([]);
  } finally {
    moves.restore();
    view.unmount();
  }
});

test.each([
  ["a control outside the list", "Confirm"],
  ["the page's body", "Select CORE-14"],
  ["the list's own stop", "Select CORE-14"],
] as const)(
  "a landing owed while the page moves the focus to %s ends on %s once the rows have gone",
  (where, ends) => {
    const leaving = ["CORE-12", "CORE-13"];
    const { end, view } = parkOnLeaving(leaving, 2);
    const dialog = render(<button aria-label="Confirm" type="button" />);
    try {
      act(() => {
        if (where === "a control outside the list") {
          screen.getByRole("button", { name: "Confirm" }).focus();
        } else if (where === "the page's body") {
          rowBox("CORE-13").blur();
        } else {
          focusListStop(screen.getByRole("list", { name: "Rows" }));
        }
      });
      view.rerender(
        <PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, ...leaving)} />
      );
      expect(focusedName()).toBe(ends);
    } finally {
      dialog.unmount();
      end();
    }
  }
);

test.each([
  "a pointer press on empty space in the bar's line",
  "focus moved onto the bar's line",
] as const)("with a landing owed, %s ends the landing unmade while the bar stays", async (how) => {
  const laidOut = layRowsOut("[data-row]", 9);
  const leaving = ["CORE-12", "CORE-13"];
  const view = render(
    <PlacedList count={2} last="CORE-13" leaving={leaving} listed={PLACED_KEYS} />
  );
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(<PlacedList count={0} last="CORE-13" leaving={leaving} listed={PLACED_KEYS} />);
    expect(focusedName()).toBe("Select CORE-13");
    view.rerender(<PlacedList count={1} last="CORE-13" leaving={leaving} listed={PLACED_KEYS} />);
    const line = screen.getByRole("button", { name: "Dismiss" }).parentElement;
    if (line === null) throw new Error("the bar draws no line around its actions");
    expect(line.getAttribute("tabindex")).toBe("-1");
    if (how === "a pointer press on empty space in the bar's line") {
      act(() => {
        line.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
        line.focus();
        line.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
        line.click();
      });
      await act(afterTask);
    } else {
      act(() => line.focus());
    }
    expect(document.activeElement === line).toBe(true);
    view.rerender(
      <PlacedList count={1} last="CORE-13" listed={without(PLACED_KEYS, ...leaving)} />
    );
    expect(document.activeElement === line).toBe(true);
  } finally {
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});
