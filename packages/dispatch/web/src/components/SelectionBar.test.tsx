import { expect, spyOn, test } from "bun:test";
import {
  act,
  type RenderHookResult,
  type RenderResult,
  render,
  renderHook,
  screen,
  within,
} from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { createRef, type ReactNode, type RefObject, useRef, useState } from "react";

import { disarm } from "../__tests__/armed-press";
import { SIZE_CSS, sizeUnder } from "../__tests__/control-size";
import { FootFloat } from "../__tests__/foot-float";
import { nextFrame } from "../__tests__/frames";
import { COMPOSING, KEY_CODE_229 } from "../__tests__/input-method-keys";
import { drawOver, layRowsOut, layRowsOutWithScroll, watchMoves } from "../__tests__/laid-out-rows";
import { DOCUMENT_SCROLL_ATTRIBUTE, footPassNow, MARK_ATTRIBUTE } from "../hooks/useFootInset";
import type { ControlSize } from "./control-names";
import { ARM_ON_PRESS, holdHandOff, pressIsArmedOwn, useFocusPlace } from "./focus-place";
import { ROW_MARKER } from "./row-marker";
import {
  focusListStop,
  type LandingTarget,
  type MarkedList as MarkedListModel,
  type MarkedPlace,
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

test("the bar's box takes the page's size: the comfortable padding by default, the compact padding at the compact size", () => {
  const bar = (size?: ControlSize) => (
    <SelectionBar count={2} label="Selected rows" marked={tickedRows} size={size}>
      <button type="button">Clear selection</button>
    </SelectionBar>
  );
  const view = render(bar());
  const padding = () =>
    sizeUnder(screen.getByRole("toolbar", { name: "Selected rows" }), SIZE_CSS).padding;
  try {
    expect(padding()).toBe("8px 16px 8px 16px");
    view.rerender(bar("comfortable"));
    expect(padding()).toBe("8px 16px 8px 16px");
    view.rerender(bar("compact"));
    expect(padding()).toBe("4px 8px 4px 8px");
  } finally {
    view.unmount();
  }
});

const LINE_CSS =
  ".flex-nowrap{flex-wrap:nowrap}.flex-wrap{flex-wrap:wrap}.overflow-x-auto{overflow-x:auto}";
const SM_LINE_CSS = String.raw`.sm\:flex-wrap{flex-wrap:wrap}.sm\:overflow-x-visible{overflow-x:visible}`;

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

test("the compact bar's line wraps at every width and scrolls nowhere sideways, and the comfortable line keeps one line that scrolls", () => {
  const lineAt = (size: ControlSize) => {
    const view = render(
      <SelectionBar count={2} label="Selected rows" marked={tickedRows} size={size}>
        <button type="button">Clear selection</button>
      </SelectionBar>
    );
    try {
      const line = screen.getByRole("button", { name: "Clear selection" }).parentElement;
      if (line === null) throw new Error("the bar draws no line around its actions");
      const read = () => {
        const style = getComputedStyle(line);
        return `${style.flexWrap}, ${style.overflowX === "auto" ? "scrolls sideways" : "scrolls nowhere"}`;
      };
      return [withCss(LINE_CSS, read), withCss(LINE_CSS + SM_LINE_CSS, read)];
    } finally {
      view.unmount();
    }
  };
  expect(lineAt("compact")).toEqual(["wrap, scrolls nowhere", "wrap, scrolls nowhere"]);
  expect(lineAt("comfortable")).toEqual(["nowrap, scrolls sideways", "nowrap, scrolls sideways"]);
});

const PLACE_CSS = ".top-14{top:56px}.bottom-4{bottom:16px}";
const SM_PLACE_CSS = String.raw`.sm\:top-auto{top:auto}.sm\:bottom-4{bottom:16px}`;

function placeUnder(bar: Element, css: string): string {
  return withCss(css, () => {
    const style = getComputedStyle(bar);
    return `top ${style.top}, bottom ${style.bottom}`;
  });
}

test("every bar stands under the header below sm and at the foot from sm up, the compact bar as the comfortable one", () => {
  const placeAt = (size: ControlSize) => {
    const view = render(
      <SelectionBar count={2} label="Selected rows" marked={tickedRows} size={size}>
        <button type="button">Clear selection</button>
      </SelectionBar>
    );
    try {
      const bar = screen.getByRole("toolbar", { name: "Selected rows" });
      return [placeUnder(bar, PLACE_CSS), placeUnder(bar, PLACE_CSS + SM_PLACE_CSS)];
    } finally {
      view.unmount();
    }
  };
  const sizes: readonly ControlSize[] = ["compact", "comfortable", "toolbar"];
  for (const size of sizes) {
    const [phone, wide] = placeAt(size);
    expect(`${size} below sm: ${phone}`).toContain("top 56px");
    expect(`${size} below sm: ${phone}`).not.toContain("bottom 16px");
    expect(`${size} from sm: ${wide}`).toContain("bottom 16px");
    expect(`${size} from sm: ${wide}`).not.toContain("top 56px");
  }
});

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
    await user.click(screen.getByRole("button", { name: "Select all" }));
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
      phone={{
        overflowActions: [
          {
            id: "dismiss",
            draw: (close) => (
              <button
                onClick={() => {
                  close();
                  presses++;
                }}
                type="button"
              >
                Dismiss selected threads
              </button>
            ),
          },
        ],
      }}
    >
      <button type="button">Clear selection</button>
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

test("the bar emptied by the reader's Clear selection hands the focus to what returnFocus names", () => {
  let asked = 0;
  const returnFocus = () => {
    asked += 1;
    return rowBox("CORE-2");
  };
  const view = render(<MarkedTable count={2} returnFocus={returnFocus} />);
  try {
    pressInBar("Clear selection");
    view.rerender(<MarkedTable count={0} returnFocus={returnFocus} />);
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
    expect(rowBox("CORE-2")).toHaveFocus();
    expect(asked).toBe(1);
  } finally {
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

test("an Escape that ends an input method's composition in the bar arms nothing, so the bar emptied after it hands the focus to no row", () => {
  let asked = 0;
  const returnFocus = () => {
    asked += 1;
    return rowBox("CORE-2");
  };
  const escapeInBar = (composing: KeyboardEventInit) => {
    const clear = screen.getByRole("button", { name: "Clear selection" });
    act(() => {
      clear.focus();
      clear.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, key: "Escape", ...composing })
      );
    });
  };
  const view = render(<MarkedTable count={2} returnFocus={returnFocus} />);
  try {
    for (const composing of [COMPOSING, KEY_CODE_229]) {
      escapeInBar(composing);
      view.rerender(<MarkedTable count={0} returnFocus={returnFocus} />);
      expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
      expect(document.activeElement).toBe(document.body);
      expect(asked).toBe(0);
      view.rerender(<MarkedTable count={2} returnFocus={returnFocus} />);
    }
    escapeInBar({});
    view.rerender(<MarkedTable count={0} returnFocus={returnFocus} />);
    expect(rowBox("CORE-2")).toHaveFocus();
    expect(asked).toBe(1);
  } finally {
    view.unmount();
  }
});

const EPIC_KEYS = ["CORE-1", "CORE-2", "CORE-3", "CORE-4"];

function EpicList({
  count,
  held,
  keys,
  noStartNext,
  returnFocus,
}: {
  count: number;
  held: boolean;
  keys: readonly string[];
  noStartNext?: string;
  returnFocus: () => HTMLElement | null;
}): ReactNode {
  const hold = held ? "true" : undefined;
  return (
    <section {...ARM_ON_PRESS}>
      <button type="button">Filter</button>
      {keys.map((key) => (
        <div data-issue-row={key} key={key} tabIndex={-1} {...ROW_MARKER}>
          <input aria-label={`Select ${key}`} type="checkbox" />
          {key === noStartNext ? null : (
            <button aria-disabled={hold} aria-label={`Start next ${key}`} type="button">
              Start next
            </button>
          )}
        </div>
      ))}
      <SelectionBar
        count={count}
        label="Selected issues"
        marked={tickedRows}
        returnFocus={returnFocus}
      >
        <button aria-disabled={hold} type="button">
          Take out of epic
        </button>
      </SelectionBar>
    </section>
  );
}

function startNextOf(key: string): HTMLElement {
  return screen.getByRole("button", { name: `Start next ${key}` });
}

function epicRow(key: string): HTMLElement {
  const row = startNextOf(key).closest<HTMLElement>("[data-issue-row]");
  if (row === null) throw new Error(`Start next ${key} stands in no row`);
  return row;
}

function webKitClick(button: HTMLElement, around: HTMLElement | null): void {
  act(() => {
    button.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    if (around !== null) around.focus();
    else if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
    button.click();
  });
}

function focusLanding(): string {
  const focused = document.activeElement;
  if (focused === null || focused === document.body) return "the body";
  return focused.getAttribute("aria-label") ?? focused.textContent ?? "";
}

interface Landing {
  readonly asked: number;
  readonly landed: string;
}

interface HeldCase {
  readonly whileHeld: (user: UserEvent, redraw: () => void) => Promise<void>;
  readonly belongs: Landing;
}

async function takeOutOfEpic(
  whileHeld: HeldCase["whileHeld"],
  redrawn: boolean,
  focusing: boolean
): Promise<Landing> {
  const user = userEvent.setup();
  let asked = 0;
  const returnFocus = () => {
    asked += 1;
    return rowBox("CORE-4");
  };
  const list = (count: number, held: boolean, keys: readonly string[] = EPIC_KEYS) => (
    <EpicList count={count} held={held} keys={keys} returnFocus={returnFocus} />
  );
  const view = render(list(2, false));
  try {
    if (focusing) pressInBar("Take out of epic");
    else act(() => screen.getByRole("button", { name: "Take out of epic" }).click());
    view.rerender(list(2, true));
    const answered = holdHandOff();
    await whileHeld(user, () => {
      if (redrawn) view.rerender(list(2, true));
    });
    const kept = without(EPIC_KEYS, "CORE-2", "CORE-3");
    view.rerender(list(0, true, kept));
    answered();
    view.rerender(list(0, false, kept));
    return { asked, landed: focusLanding() };
  } finally {
    view.unmount();
    disarm();
    window.scrollTo(0, 0);
  }
}

async function eachTakenOut(
  cases: Readonly<Record<string, HeldCase>>,
  focusing = true
): Promise<{ got: Record<string, Landing>; want: Record<string, Landing> }> {
  const got: Record<string, Landing> = {};
  const want: Record<string, Landing> = {};
  for (const [named, { belongs, whileHeld }] of Object.entries(cases)) {
    for (const redrawn of [false, true]) {
      const where = `${named}, ${redrawn ? "the bar drawn again" : "no render of the bar"} before it goes`;
      got[where] = await takeOutOfEpic(whileHeld, redrawn, focusing);
      want[where] = belongs;
    }
  }
  return { got, want };
}

test("a click or a double click on a marked row's held Start next while Take out of epic's writes are out hands the focus to what returnFocus names once the bar goes with that row", async () => {
  const handedOn = { asked: 1, landed: "Select CORE-4" };
  const { got, want } = await eachTakenOut({
    "nothing after the press": { belongs: handedOn, whileHeld: async (_user, redraw) => redraw() },
    "a click on the marked row's held Start next": {
      belongs: handedOn,
      whileHeld: async (user, redraw) => {
        await user.click(startNextOf("CORE-2"));
        redraw();
      },
    },
    "a double click on the marked row's held Start next": {
      belongs: handedOn,
      whileHeld: async (user, redraw) => {
        await user.dblClick(startNextOf("CORE-2"));
        redraw();
      },
    },
    "WebKit's double click on the marked row's held Start next, the focus on the body": {
      belongs: handedOn,
      whileHeld: async (_user, redraw) => {
        webKitClick(startNextOf("CORE-2"), null);
        webKitClick(startNextOf("CORE-2"), null);
        redraw();
      },
    },
    "WebKit's double click on the marked row's held Start next, the focus on its row": {
      belongs: handedOn,
      whileHeld: async (_user, redraw) => {
        webKitClick(startNextOf("CORE-2"), epicRow("CORE-2"));
        webKitClick(startNextOf("CORE-2"), epicRow("CORE-2"));
        redraw();
      },
    },
  });
  expect(got).toEqual(want);
});

test("the bar going after the focus moved onto a held Start next of a row it keeps, after a later click on an unheld control or a blank spot, or after a press that never focused the bar, leaves the focus where the reader put it", async () => {
  const focused = await eachTakenOut({
    "a click on the held Start next of a row the writes keep": {
      belongs: { asked: 0, landed: "Start next CORE-1" },
      whileHeld: async (user, redraw) => {
        await user.click(startNextOf("CORE-1"));
        redraw();
      },
    },
    "a click on the marked row's held Start next, then on the unheld Filter": {
      belongs: { asked: 0, landed: "Filter" },
      whileHeld: async (user, redraw) => {
        await user.click(startNextOf("CORE-2"));
        redraw();
        await user.click(screen.getByRole("button", { name: "Filter" }));
        redraw();
      },
    },
    "a click on the marked row's held Start next, then on a blank spot of the page": {
      belongs: { asked: 0, landed: "the body" },
      whileHeld: async (user, redraw) => {
        await user.click(startNextOf("CORE-2"));
        redraw();
        await user.click(document.body);
        redraw();
      },
    },
  });
  expect(focused.got).toEqual(focused.want);
  const unfocused = await eachTakenOut(
    {
      "a click on the marked row's held Start next after a press that left the focus off the bar": {
        belongs: { asked: 0, landed: "the body" },
        whileHeld: async (user, redraw) => {
          await user.click(startNextOf("CORE-2"));
          redraw();
        },
      },
    },
    false
  );
  expect(unfocused.got).toEqual(unfocused.want);
});

test("a marked row's held Start next the reader clicked and then scrolled out of sight hands the focus to nothing as the bar goes with its row", async () => {
  const { got, want } = await eachTakenOut({
    "a click on the marked row's held Start next, then a scroll past it": {
      belongs: { asked: 0, landed: "the body" },
      whileHeld: async (user, redraw) => {
        const start = startNextOf("CORE-2");
        await user.click(start);
        window.scrollTo(0, 400);
        start.getBoundingClientRect = () => new DOMRect(0, -400, 120, 32);
        await act(nextFrame);
        redraw();
      },
    },
  });
  expect(got).toEqual(want);
});

test("a marked row drawn out of sight without scrolling takes focus on its checkbox as Take out of epic's bar goes", async () => {
  const last = "CORE-2";
  let asked = 0;
  function List({ held = false, settled = false }: { held?: boolean; settled?: boolean }) {
    const list = useRef<HTMLDivElement>(null);
    const place = useLastMarkedPlace({
      bar: () => screen.queryByRole("toolbar", { name: "Selected issues" }),
      control: (key) => screen.queryByRole("checkbox", { name: `Select ${key}` }),
      lastMarked: () => last,
      list: () => list.current,
      order: () => EPIC_KEYS,
      shown: !settled,
    });
    return (
      <div ref={list}>
        <EpicList
          count={settled ? 0 : 1}
          held={held}
          keys={EPIC_KEYS}
          noStartNext={settled ? last : undefined}
          returnFocus={() => {
            asked += 1;
            place.land();
            return null;
          }}
        />
      </div>
    );
  }

  for (const redrawn of [false, true]) {
    const { scrollX, scrollY } = window;
    const user = userEvent.setup();
    const view = render(<List />);
    asked = 0;
    try {
      const row = epicRow(last);
      const mark = rowBox(last);
      const start = startNextOf(last);
      await user.click(mark);
      expect(mark).toBeChecked();
      pressInBar("Take out of epic");
      view.rerender(<List held />);
      const answered = holdHandOff();
      let top = 48;
      const box = () => new DOMRect(0, top, 120, 32);
      for (const element of [row, mark, start]) element.getBoundingClientRect = box;
      const scrolled = [window.scrollX, window.scrollY];
      expect(start).toHaveAttribute("aria-disabled", "true");
      await user.click(start);
      expect(start).toHaveFocus();
      top = -400;
      await act(nextFrame);
      expect([window.scrollX, window.scrollY]).toEqual(scrolled);
      if (redrawn) view.rerender(<List held />);
      view.rerender(<List held settled />);
      answered();
      expect(screen.queryByRole("toolbar", { name: "Selected issues" })).not.toBeInTheDocument();
      expect(start).not.toBeInTheDocument();
      expect(row).toBeInTheDocument();
      expect({ asked, landed: focusLanding() }).toEqual({ asked: 1, landed: `Select ${last}` });
      expect(mark).toHaveFocus();
    } finally {
      view.unmount();
      disarm();
      window.scrollTo(scrollX, scrollY);
    }
  }
});

test("a click on a marked row's held Start next that took no focus from the bar, or whose focus a key then moved to another row, hands on nothing as the bar goes", async () => {
  const { got, want } = await eachTakenOut({
    "the focus dropped onto the body, then WebKit's click on the marked row's held Start next": {
      belongs: { asked: 0, landed: "the body" },
      whileHeld: async (_user, redraw) => {
        act(() => screen.getByRole("button", { name: "Take out of epic" }).blur());
        webKitClick(startNextOf("CORE-2"), null);
        redraw();
      },
    },
    "a click on the marked row's held Start next, then a key moving the focus to CORE-3's row": {
      belongs: { asked: 0, landed: "the body" },
      whileHeld: async (user, redraw) => {
        await user.click(startNextOf("CORE-2"));
        await user.keyboard("j");
        act(() => epicRow("CORE-3").focus());
        redraw();
      },
    },
  });
  expect(got).toEqual(want);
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
        countAction={!phone && selectAll ? <button type="button">Select all</button> : undefined}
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
  "a named undrawn target is requested, focused when drawn, and cancelled if the reader moves (cancel=%s)",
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

test("a landing on the page's named target, with the focus parked on the row marked last, which the press then moves, is made on that target once the rows have gone", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(
    <PlacedList
      count={2}
      last="CORE-13"
      leaving={["CORE-12", "CORE-13"]}
      listed={PLACED_KEYS}
      to="CORE-14"
    />
  );
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(
      <PlacedList
        count={0}
        last="CORE-13"
        leaving={["CORE-12", "CORE-13"]}
        listed={PLACED_KEYS}
        to="CORE-14"
      />
    );
    expect(rowBox("CORE-13")).toHaveFocus();
    view.rerender(
      <PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-12")} to="CORE-14" />
    );
    expect(document.querySelector('[data-row="CORE-14"]')).toHaveFocus();
  } finally {
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

test("k from the parked mark into another leaving row owes the landing again from that mark, and it is made on the page's named target once the rows stop leaving", async () => {
  const user = userEvent.setup();
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(
    <PlacedList
      count={2}
      last="CORE-13"
      leaving={["CORE-12", "CORE-13"]}
      listed={PLACED_KEYS}
      to="CORE-14"
    />
  );
  const keys = stepKeys();
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(
      <PlacedList
        count={0}
        last="CORE-13"
        leaving={["CORE-12", "CORE-13"]}
        listed={PLACED_KEYS}
        to="CORE-14"
      />
    );
    expect(focusedName()).toBe("Select CORE-13");
    await user.keyboard("k");
    await act(afterTask);
    expect(focusedName()).toBe("Select CORE-12");
    view.rerender(<PlacedList count={0} last="CORE-13" listed={PLACED_KEYS} to="CORE-14" />);
    expect(document.querySelector('[data-row="CORE-14"]')).toHaveFocus();
  } finally {
    keys();
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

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

for (const edge of ["bottom", "header"] as const) {
  test(`the row at the removed row's place takes focus when 70% of its mark is clipped at the ${edge}`, () => {
    const laidOut = layRowsOut("[data-row]", 9);
    const atBottom = edge === "bottom";
    const height = atBottom ? 730 : 750;
    const head = document.createElement("div");
    head.getBoundingClientRect = () => new DOMRect(0, 0, 200, 70);
    const last = atBottom ? "CORE-17" : "CORE-10";
    const next = atBottom ? "CORE-18" : "CORE-11";
    const view = render(<PlacedList count={1} head={head} last={last} listed={PLACED_KEYS} />);
    const list = screen.getByRole("list", { name: "Rows" });
    list.style.overflowY = "auto";
    list.append(head);
    list.getBoundingClientRect = () => new DOMRect(0, 0, 200, height);
    Object.defineProperties(list, { clientHeight: { value: height }, clientWidth: { value: 200 } });
    const hit = drawOver(head, 70, "[data-row]", 9, { at: height, element: list });
    const moved: ScrollToOptions[] = [];
    let listTop = 0;
    let listLeft = 0;
    Object.defineProperties(list, {
      scrollLeft: {
        configurable: true,
        get: () => listLeft,
        set: (value: number) => {
          moved.push({ left: value - listLeft });
          listLeft = value;
        },
      },
      scrollTop: {
        configurable: true,
        get: () => listTop,
        set: (value: number) => {
          moved.push({ top: value - listTop });
          listTop = value;
        },
      },
    });
    const moves = watchMoves();
    try {
      pressInBar("Dismiss");
      view.rerender(
        <PlacedList count={0} head={head} last={last} listed={without(PLACED_KEYS, last)} />
      );
      const mark = rowBox(next);
      expect(mark).toHaveFocus();
      expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: mark });
      expect(moved).toEqual([{ top: atBottom ? 70 : -70 }]);
    } finally {
      moves.restore();
      hit();
      view.unmount();
      laidOut();
    }
  });
}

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

test("a wheel whose read comes after the press's rows have gone leaves the landing owed, and it is made at the read", async () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(
    <PlacedList count={2} last="CORE-13" leaving={["CORE-12", "CORE-13"]} listed={PLACED_KEYS} />
  );
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(
      <PlacedList count={0} last="CORE-13" leaving={["CORE-12", "CORE-13"]} listed={PLACED_KEYS} />
    );
    expect(focusedName()).toBe("Select CORE-13");
    document.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
    view.rerender(
      <PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-12", "CORE-13")} />
    );
    expect(document.body).toHaveFocus();
    await act(afterTask);
    expect(focusedName()).toBe("Select CORE-14");
  } finally {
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

test("a click outside the rows leaves focus on the body when the parked row goes before the read", async () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const leaving = ["CORE-13"];
  const view = render(
    <PlacedList count={1} last="CORE-13" leaving={leaving} listed={PLACED_KEYS} />
  );
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(<PlacedList count={0} last="CORE-13" leaving={leaving} listed={PLACED_KEYS} />);
    const parked = rowBox("CORE-13");
    expect(focusedName()).toBe("Select CORE-13");

    act(() => {
      document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      parked.blur();
      document.body.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
    });
    const kept = without(PLACED_KEYS, "CORE-13");
    view.rerender(<PlacedList count={0} last="CORE-13" listed={kept} />);
    expect(parked.isConnected).toBe(false);
    expect(document.activeElement?.tagName).toBe("BODY");
    await act(afterTask);
    expect(focusedName()).toBeNull();
    view.rerender(<PlacedList count={0} last="CORE-13" listed={kept} />);
    expect(document.activeElement?.tagName).toBe("BODY");
  } finally {
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

test("window blur ends the key wait so a later keyup does not owe the landing again", async () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const leaving = ["CORE-13"];
  const view = render(
    <PlacedList count={1} last="CORE-13" leaving={leaving} listed={PLACED_KEYS} />
  );
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(<PlacedList count={0} last="CORE-13" leaving={leaving} listed={PLACED_KEYS} />);
    const parked = rowBox("CORE-13");
    expect(focusedName()).toBe("Select CORE-13");

    const key = { bubbles: true, code: "KeyJ", key: "j" };
    act(() => {
      parked.dispatchEvent(new KeyboardEvent("keydown", key));
      window.dispatchEvent(new Event("blur"));
      parked.dispatchEvent(new KeyboardEvent("keyup", key));
    });
    await act(afterTask);
    expect(focusedName()).toBe("Select CORE-13");
    view.rerender(<PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-13")} />);
    expect(focusedName()).toBeNull();
    expect(document.activeElement?.tagName).toBe("BODY");
  } finally {
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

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

test("a press on another row's own Dismiss while a landing is owed is read after its click, and the landing is made once that row goes", async () => {
  const leaving = ["CORE-12", "CORE-13"];
  const page = (count: number, listed: readonly string[], named: readonly string[]) => (
    <PlacedList count={count} dismissals last="CORE-13" leaving={named} listed={listed} />
  );
  const { end, view } = parkOnLeaving(leaving, 2, { dismissals: true });
  try {
    const own = screen.getByRole("button", { name: "Dismiss CORE-15" });
    act(() => {
      own.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      own.focus();
    });
    await act(() => Bun.sleep(100));
    act(() => {
      own.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
      own.click();
    });
    view.rerender(page(0, PLACED_KEYS, [...leaving, "CORE-15"]));
    await act(afterTask);
    expect(focusedName()).toBe("Dismiss CORE-15");
    view.rerender(page(0, without(PLACED_KEYS, "CORE-12", "CORE-13"), ["CORE-15"]));
    expect(focusedName()).toBe("Dismiss CORE-15");
    view.rerender(page(0, without(PLACED_KEYS, "CORE-12", "CORE-13", "CORE-15"), []));
    expect(focusedName()).toBe("Select CORE-14");
  } finally {
    end();
  }
});

test("a press whose control leaves the page before its pointerup is read after that pointerup, and the landing is made then", async () => {
  const { end, parked, view } = parkOnLeaving(["CORE-13"], 1);
  try {
    act(() => {
      parked.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    });
    view.rerender(<PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-13")} />);
    expect(parked.isConnected).toBe(false);
    expect(document.activeElement?.tagName).toBe("BODY");
    await act(afterTask);
    expect(document.activeElement?.tagName).toBe("BODY");
    act(() => {
      rowBox("CORE-14").dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
    });
    await act(afterTask);
    expect(focusedName()).toBe("Select CORE-14");
  } finally {
    end();
  }
});

test("a press the browser cancels is read after its pointercancel, and the landing is made once the rows go", async () => {
  const { end, parked, view } = parkOnLeaving(["CORE-13"], 1);
  try {
    act(() => {
      parked.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      parked.dispatchEvent(new PointerEvent("pointercancel", { bubbles: true }));
    });
    await act(afterTask);
    expect(focusedName()).toBe("Select CORE-13");
    view.rerender(<PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-13")} />);
    expect(focusedName()).toBe("Select CORE-14");
  } finally {
    end();
  }
});

test("window blur ends a press's wait so a later pointerup does not owe the landing again", async () => {
  const { end, parked, view } = parkOnLeaving(["CORE-13"], 1);
  try {
    act(() => {
      parked.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      window.dispatchEvent(new Event("blur"));
      parked.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
    });
    await act(afterTask);
    expect(focusedName()).toBe("Select CORE-13");
    view.rerender(<PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-13")} />);
    expect(focusedName()).toBeNull();
    expect(document.activeElement?.tagName).toBe("BODY");
  } finally {
    end();
  }
});

test("Shift alone on the parked mark of a leaving row moves nothing, and the landing is still made once the rows go", async () => {
  const user = userEvent.setup();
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
    await user.keyboard("{Shift}");
    await act(afterTask);
    expect(moves.focused.slice(from).map((move) => move.target.getAttribute("aria-label"))).toEqual(
      []
    );
    expect(focusedName()).toBe("Select CORE-13");
    view.rerender(
      <PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-12", "CORE-13")} />
    );
    expect(focusedName()).toBe("Select CORE-14");
  } finally {
    moves.restore();
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

test("Shift+Tab from the parked mark of a leaving row goes to the row before it, and its Tab is the reader's act", async () => {
  const user = userEvent.setup();
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(
    <PlacedList count={1} last="CORE-13" leaving={["CORE-13"]} listed={PLACED_KEYS} />
  );
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(
      <PlacedList count={0} last="CORE-13" leaving={["CORE-13"]} listed={PLACED_KEYS} />
    );
    expect(rowBox("CORE-13")).toHaveFocus();
    await user.keyboard("{Shift>}");
    await act(afterTask);
    expect(focusedName()).toBe("Select CORE-13");
    await user.keyboard("{Tab}{/Shift}");
    await act(afterTask);
    expect(focusedName()).toBe("Select CORE-12");
    view.rerender(<PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-13")} />);
    expect(focusedName()).toBe("Select CORE-12");
  } finally {
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

test("⌘C on the parked mark of a leaving row, whose keyup never comes, is read after its keydown, and the landing is made once the rows go", async () => {
  const { end, parked, view } = parkOnLeaving(["CORE-12", "CORE-13"], 2);
  try {
    const meta = { bubbles: true, code: "MetaLeft", key: "Meta" };
    act(() => {
      parked.dispatchEvent(new KeyboardEvent("keydown", { ...meta, metaKey: true }));
      parked.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, code: "KeyC", key: "c", metaKey: true })
      );
      parked.dispatchEvent(new KeyboardEvent("keyup", meta));
    });
    await act(afterTask);
    expect(focusedName()).toBe("Select CORE-13");
    view.rerender(
      <PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-12", "CORE-13")} />
    );
    expect(focusedName()).toBe("Select CORE-14");
  } finally {
    end();
  }
});

test("Meta alone on the parked mark of a leaving row ends nothing, and the landing is made once the rows go", async () => {
  const { end, parked, view } = parkOnLeaving(["CORE-12", "CORE-13"], 2);
  try {
    act(() => {
      parked.dispatchEvent(
        new KeyboardEvent("keydown", {
          bubbles: true,
          code: "MetaLeft",
          key: "Meta",
          metaKey: true,
        })
      );
    });
    view.rerender(
      <PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-12", "CORE-13")} />
    );
    expect(focusedName()).toBe("Select CORE-14");
    await act(afterTask);
    expect(focusedName()).toBe("Select CORE-14");
  } finally {
    end();
  }
});

test("Space on the parked mark of a leaving row ticks it, and the landing is made once the rows go", async () => {
  const user = userEvent.setup();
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
    const mark = rowBox("CORE-13");
    expect(mark).toHaveFocus();
    const tickedOn: (string | null)[] = [];
    mark.addEventListener("change", () => tickedOn.push(focusedName()));
    const from = moves.focused.length;
    await user.keyboard("[Space>]");
    await act(afterTask);
    await user.keyboard("[/Space]");
    await act(afterTask);
    expect(mark).toBeChecked();
    expect(tickedOn).toEqual(["Select CORE-13"]);
    expect(focusedName()).toBe("Select CORE-13");
    expect(moves.focused.slice(from).map((move) => move.target.getAttribute("aria-label"))).toEqual(
      []
    );
    expect(moves.scrolled.length).toBe(0);
    view.rerender(
      <PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-12", "CORE-13")} />
    );
    expect(focusedName()).toBe("Select CORE-14");
    expect(moves.focused.at(-1)?.options).toEqual({ preventScroll: true });
    expect(moves.scrolled.length).toBe(0);
  } finally {
    moves.restore();
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

function rowsApart(keys: readonly string[]): ReactNode {
  return (
    <ul aria-label="Rows">
      {keys.map((key) => (
        <li data-row={key} key={key}>
          <input aria-label={`Select ${key}`} type="checkbox" />
        </li>
      ))}
    </ul>
  );
}

function handOffApart(): RenderHookResult<MarkedPlace, unknown> {
  const stop = screen.getByRole("list", { name: "Rows" });
  return renderHook(() =>
    useLastMarkedPlace({
      bar: () => null,
      control: (key) => stop.querySelector<HTMLElement>(`[data-row="${key}"] input`),
      lastMarked: () => "CORE-13",
      leaving: (key) => key === "CORE-13",
      list: () => stop,
      order: () => PLACED_KEYS,
      shown: false,
    })
  );
}

test.each([
  ["a wheel", "the hook's unmount"],
  ["a key", "the hook's unmount"],
  ["a wheel", "a new landing owed"],
  ["a key", "a new landing owed"],
] as const)(
  "%s's read of the focus, ended by %s before it runs, moves nothing",
  async (what, ending) => {
    const laidOut = layRowsOut("[data-row]", 9);
    const rows = render(rowsApart(PLACED_KEYS));
    const hand = handOffApart();
    let mounted = true;
    try {
      act(() => {
        hand.result.current.land();
      });
      const mark = rowBox("CORE-13");
      expect(mark).toHaveFocus();
      if (what === "a wheel") document.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
      else
        mark.dispatchEvent(
          new KeyboardEvent("keydown", { bubbles: true, code: "Enter", key: "Enter" })
        );
      if (ending === "the hook's unmount") {
        hand.unmount();
        mounted = false;
      } else {
        act(() => {
          hand.result.current.land();
        });
      }
      if (what === "a key") {
        mark.dispatchEvent(
          new KeyboardEvent("keyup", { bubbles: true, code: "Enter", key: "Enter" })
        );
      }
      await act(afterTask);
      expect(focusedName()).toBe("Select CORE-13");
    } finally {
      if (mounted) hand.unmount();
      rows.unmount();
      laidOut();
    }
  }
);

test.each(["the hook's unmount", "a new landing owed"] as const)(
  "a press's read of the focus, ended by %s before its pointerup, moves nothing",
  async (ending) => {
    const laidOut = layRowsOut("[data-row]", 9);
    const rows = render(rowsApart(PLACED_KEYS));
    const hand = handOffApart();
    let mounted = true;
    try {
      act(() => {
        hand.result.current.land();
      });
      const mark = rowBox("CORE-13");
      expect(mark).toHaveFocus();
      act(() => {
        mark.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      });
      if (ending === "the hook's unmount") {
        hand.unmount();
        mounted = false;
      } else {
        act(() => {
          hand.result.current.land();
        });
      }
      rows.rerender(rowsApart(without(PLACED_KEYS, "CORE-13")));
      expect(document.activeElement?.tagName).toBe("BODY");
      act(() => {
        document.body.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
      });
      await act(afterTask);
      expect(document.activeElement?.tagName).toBe("BODY");
    } finally {
      if (mounted) hand.unmount();
      rows.unmount();
      laidOut();
    }
  }
);

test("a landing with nothing leaving moves the focus once, onto its mark", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(<PlacedList count={2} last="CORE-13" listed={PLACED_KEYS} />);
  const moves = watchMoves();
  try {
    pressInBar("Dismiss");
    const from = moves.focused.length;
    view.rerender(
      <PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-12", "CORE-13")} />
    );
    expect(rowBox("CORE-14")).toHaveFocus();
    expect(moves.focused.slice(from).map((move) => move.target.getAttribute("aria-label"))).toEqual(
      ["Select CORE-14"]
    );
  } finally {
    moves.restore();
    view.unmount();
    laidOut();
  }
});

test("a landing owed on a row under the list's sticky head parks the focus on the list's own stop", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const head = document.createElement("div");
  const drawn = drawOver(head, 60, "[data-row]", 9);
  const view = render(
    <PlacedList count={1} head={head} last="CORE-10" leaving={["CORE-10"]} listed={PLACED_KEYS} />
  );
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(
      <PlacedList count={0} head={head} last="CORE-10" leaving={["CORE-10"]} listed={PLACED_KEYS} />
    );
    expect(screen.getByRole("list", { name: "Rows" })).toHaveFocus();
  } finally {
    answered();
    disarm();
    drawn();
    view.unmount();
    laidOut();
  }
});

test("with no row marked, a press still taking away the first row in sight owes the landing to the first row in sight once it has gone", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(
    <PlacedList count={20} last={null} leaving={["CORE-10"]} listed={PLACED_KEYS} />
  );
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(<PlacedList count={0} last={null} leaving={["CORE-10"]} listed={PLACED_KEYS} />);
    expect(screen.getByRole("list", { name: "Rows" })).toHaveFocus();
    view.rerender(<PlacedList count={0} last={null} listed={without(PLACED_KEYS, "CORE-10")} />);
    expect(rowBox("CORE-11")).toHaveFocus();
  } finally {
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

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

test("a delayed landing whose row marked last is listed but undrawn asks drawRow and owes its cancellation", () => {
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
      leaving={["CORE-14"]}
      listed={PLACED_KEYS}
      undrawn={["CORE-14"]}
    />
  );
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(
      <PlacedList
        count={0}
        drawRow={drawRow}
        last="CORE-14"
        leaving={["CORE-14"]}
        listed={PLACED_KEYS}
        undrawn={["CORE-14"]}
      />
    );
    expect(asked).toEqual([]);
    expect(screen.getByRole("list", { name: "Rows" })).toHaveFocus();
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
  } finally {
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

test("with the foot's pass still to come as the bar goes, the table's own landing waits for it and follows the list's layout made current", async () => {
  const laidOut = layRowsOut("[data-row]", 9);
  Object.defineProperty(document, "elementsFromPoint", { configurable: true, value: () => [] });
  const asked: string[] = [];
  const drawRow = (id: string) => {
    asked.push(`draw ${id}`);
    return () => undefined;
  };
  const fit = () => {
    asked.push("fit");
  };
  const placed = (count: number) => (
    <PlacedList
      count={count}
      drawRow={drawRow}
      fit={fit}
      last="CORE-14"
      listed={PLACED_KEYS}
      undrawn={["CORE-14"]}
    />
  );
  const view = render(placed(1));
  const float = render(<FootFloat />);
  try {
    await act(nextFrame);
    pressInBar("Dismiss");
    view.rerender(placed(0));
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
    expect(asked).toEqual([]);
    await act(nextFrame);
    expect(asked).toEqual(["fit", "draw CORE-14"]);
    expect(screen.getByRole("list", { name: "Rows" })).toHaveFocus();
  } finally {
    disarm();
    float.unmount();
    view.unmount();
    Reflect.deleteProperty(document, "elementsFromPoint");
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

test("the first fit releases stale float room before choosing the row now at the marked place", async () => {
  const page = mountEndRoomPage({ id: "boxless", markTop: 710 });
  const { main, fitHeights } = page;
  try {
    page.layOutMark(rowBox("CORE-11"));
    rowBox("CORE-9").getBoundingClientRect = () => new DOMRect(10, 650, 16, 16);
    await act(nextFrame);
    expect(main.style.paddingBottom).toBe("80px");

    pressInBar("Dismiss");
    page.rerender(0, "boxless", undefined, without(PLACED_KEYS, "CORE-10"));
    expect(main.style.paddingBottom).toBe("80px");
    expect(fitHeights).toEqual([]);
    await act(nextFrame);
    expect(focusedName()).toBe("Select CORE-11");
    expect(fitHeights).toEqual([430, 430]);
    expect(main.style.paddingBottom).toBe("");
  } finally {
    page.restore();
  }
});

test("a deferred drawRow landing that scrolls a box off its end releases kept foot room, refits and re-checks in the landing's own task", async () => {
  let pendingLand: ((mark: HTMLElement) => void) | undefined;
  const drawRow = (_id: string, onLand?: (mark: HTMLElement) => void) => {
    pendingLand = onLand;
    return () => {
      pendingLand = undefined;
    };
  };
  const undrawn = ["CORE-10"];
  const page = mountEndRoomPage({ id: "deferred", markTop: 720, drawRow, undrawn });
  const { main, scrollHeight, fitHeights, moved } = page;
  try {
    await act(nextFrame);
    expect(main).toHaveAttribute(MARK_ATTRIBUTE, "padding");
    page.placeBox(scrollHeight - page.boxHeight);
    page.rerender(1, false, undrawn);
    expect(main.style.paddingBottom).toBe("80px");
    pressInBar("Dismiss");
    page.rerender(0, false, undrawn);
    expect(pendingLand).toBeDefined();
    expect(fitHeights).toEqual([400]);
    page.rerender(0, false, []);
    const mark = rowBox("CORE-10");
    page.layOutMark(mark);
    act(() => {
      page.placeBox(1000);
      mark.focus({ preventScroll: true });
      pendingLand?.(mark);
    });
    expect(main).not.toHaveAttribute(MARK_ATTRIBUTE);
    expect(main.style.paddingBottom).toBe("");
    expect(page.boxHeight).toBe(430);
    expect(fitHeights).toEqual([400, 430]);
    expect(moved).toEqual([{ top: 6 }]);
    expect(mark.getBoundingClientRect().bottom).toBe(730);
  } finally {
    page.restore();
  }
});

test.each([
  ["an unnamed row that stays", "CORE-11", "Select CORE-11"],
  ["an unnamed row a later live read removes", "CORE-13", null],
] as const)(
  "the bar going for a cause not the reader's with focus in %s owes nothing and a later commit lands nothing",
  (_kind, heldRow, afterRemoval) => {
    const laidOut = layRowsOut("[data-row]", 9);
    const view = render(<PlacedList count={2} last="CORE-13" listed={PLACED_KEYS} />);
    const moves = watchMoves();
    try {
      const mark = rowBox(heldRow);
      act(() => mark.focus());
      const from = moves.focused.length;
      view.rerender(<PlacedList count={0} last="CORE-13" listed={PLACED_KEYS} />);
      expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
      expect(mark).toHaveFocus();
      expect(moves.focused.slice(from)).toEqual([]);
      expect(moves.scrolled).toEqual([]);
      view.rerender(
        <PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-12", "CORE-13")} />
      );
      expect(focusedName()).toBe(afterRemoval);
      expect(moves.focused.slice(from)).toEqual([]);
      expect(moves.scrolled).toEqual([]);
    } finally {
      moves.restore();
      view.unmount();
      laidOut();
    }
  }
);

test.each([
  [
    "a key",
    "Select CORE-14",
    () => [
      new KeyboardEvent("keydown", { bubbles: true, code: "KeyJ", key: "j" }),
      new KeyboardEvent("keyup", { bubbles: true, code: "KeyJ", key: "j" }),
    ],
  ],
  [
    "a press",
    "the body",
    () => [
      new PointerEvent("pointerdown", { bubbles: true }),
      new PointerEvent("pointerup", { bubbles: true }),
    ],
  ],
  ["a wheel", "Select CORE-14", () => [new WheelEvent("wheel", { bubbles: true })]],
] as const)(
  "%s of the reader's own ends a landing that is owed, and its read once the rows have gone ends on %s",
  async (_what, ends, acts) => {
    const laidOut = layRowsOut("[data-row]", 9);
    const view = render(
      <PlacedList count={2} last="CORE-13" leaving={["CORE-12", "CORE-13"]} listed={PLACED_KEYS} />
    );
    let answered: () => void = () => undefined;
    try {
      pressInBar("Dismiss");
      answered = holdHandOff();
      view.rerender(
        <PlacedList
          count={0}
          last="CORE-13"
          leaving={["CORE-12", "CORE-13"]}
          listed={PLACED_KEYS}
        />
      );
      expect(rowBox("CORE-13")).toHaveFocus();
      for (const event of acts()) document.dispatchEvent(event);
      act(() => {
        (document.activeElement as HTMLElement).blur();
      });
      view.rerender(
        <PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-12", "CORE-13")} />
      );
      expect(document.body).toHaveFocus();
      await act(afterTask);
      expect(focusLanding()).toBe(ends);
    } finally {
      answered();
      disarm();
      view.unmount();
      laidOut();
    }
  }
);

test("a landing is read against the box the commit leaves, so a mark the room left out of sight is passed over", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(
    <PlacedList count={2} last="CORE-13" leaving={["CORE-12", "CORE-13"]} listed={PLACED_KEYS} />
  );
  const scroll = spyOn(window, "scrollBy").mockImplementation(() => {});
  const height = Object.getOwnPropertyDescriptor(window, "innerHeight");
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(
      <PlacedList count={0} last="CORE-13" leaving={["CORE-12", "CORE-13"]} listed={PLACED_KEYS} />
    );
    expect(rowBox("CORE-13")).toHaveFocus();
    Object.defineProperty(window, "innerHeight", { configurable: true, value: 150 });
    view.rerender(
      <PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, "CORE-12", "CORE-13")} />
    );
    expect(focusedName()).toBe("Select CORE-11");
    expect<readonly unknown[]>(scroll.mock.calls).toEqual([[0, 200 - 150]]);
  } finally {
    answered();
    disarm();
    if (height === undefined) Reflect.deleteProperty(window, "innerHeight");
    else Object.defineProperty(window, "innerHeight", height);
    scroll.mockRestore();
    view.unmount();
    laidOut();
  }
});

test("a press that takes away the row marked last, with no row in sight at its place or before it, hands the focus to the nearest row after it", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(<PlacedList count={1} last="CORE-3" listed={PLACED_KEYS} />);
  const moves = watchMoves();
  try {
    pressInBar("Dismiss");
    view.rerender(<PlacedList count={0} last="CORE-3" listed={without(PLACED_KEYS, "CORE-3")} />);
    const landing = rowBox("CORE-11");
    expect(landing).toHaveFocus();
    expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: landing });
    expect(moves.scrolled).toEqual([]);
  } finally {
    moves.restore();
    view.unmount();
    laidOut();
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

test("the row marked last still listed under the list's sticky head takes the focus, scrolled out from under the head by the least distance", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const head = document.createElement("div");
  const headBox = spyOn(head, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 200, 60));
  const view = render(<PlacedList count={1} head={head} last="CORE-10" listed={PLACED_KEYS} />);
  const moves = watchMoves();
  const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
  try {
    pressInBar("Dismiss");
    view.rerender(<PlacedList count={0} head={head} last="CORE-10" listed={PLACED_KEYS} />);
    const mark = rowBox("CORE-10");
    expect(mark).toHaveFocus();
    expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: mark });
    expect<readonly unknown[]>(scrolled.mock.calls).toEqual([[0, -60]]);
    expect(moves.scrolled).toEqual([]);
  } finally {
    scrolled.mockRestore();
    moves.restore();
    view.unmount();
    headBox.mockRestore();
    laidOut();
  }
});

test("the bar's Dismiss with the row marked last at the window's bottom edge scrolls just the cut, without the root's scroll padding", () => {
  const view = render(<PlacedList count={1} last="CORE-1" listed={["CORE-1"]} />);
  const mark = rowBox("CORE-1");
  let top = window.innerHeight - 6;
  mark.getBoundingClientRect = () => new DOMRect(10, top, 13, 13);
  const list = screen.getByRole("list", { name: "Rows" });
  list.style.overflowY = "auto";
  list.getBoundingClientRect = () => new DOMRect(0, 400, 200, 500);
  Object.defineProperties(list, { clientHeight: { value: 500 }, clientWidth: { value: 200 } });
  const style = document.documentElement.style;
  const padding = style.scrollPaddingBottom;
  style.scrollPaddingBottom = "5rem";
  const scroll = spyOn(window, "scrollBy").mockImplementation(
    (_x?: number | ScrollToOptions, y?: number) => {
      top -= y ?? 0;
    }
  );
  const movedAcross: number[] = [];
  let listLeft = 0;
  Object.defineProperty(list, "scrollLeft", {
    configurable: true,
    get: () => listLeft,
    set: (value: number) => {
      movedAcross.push(value - listLeft);
      listLeft = value;
    },
  });
  const moves = watchMoves();
  try {
    pressInBar("Dismiss");
    view.rerender(<PlacedList count={0} last="CORE-1" listed={["CORE-1"]} />);
    expect(mark).toHaveFocus();
    expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: mark });
    expect(mark.getBoundingClientRect().bottom).toBe(window.innerHeight);
    expect<readonly unknown[]>(scroll.mock.calls).toEqual([[0, 7]]);
    expect(movedAcross, "the landing moved the list across").toEqual([]);
    expect(list.scrollTop, "the landing scrolled the list").toBe(0);
    expect(moves.scrolled).toEqual([]);
  } finally {
    moves.restore();
    scroll.mockRestore();
    style.scrollPaddingBottom = padding;
    view.unmount();
  }
});

test("a landing while the bar stays under the header below sm shows a checkbox under the bar wholly below it by the least scroll, and from sm up, with the bar at the foot, scrolls nothing", async () => {
  const landAt = async (width: number, css: string, height: number) => {
    const restoreWidth = windowWidth(width);
    const scroll = layRowsOutWithScroll("[data-row]", 9);
    const view = render(<PlacedList count={1} last="CORE-11" listed={PLACED_KEYS} selectAll />);
    const moves = watchMoves();
    try {
      const bar = screen.getByRole("toolbar", { name: "Selected rows" });
      const [top, bottom] = withCss(css, () => {
        const style = getComputedStyle(bar);
        return [style.top, style.bottom];
      });
      const barTop =
        top === "auto"
          ? window.innerHeight - Number.parseFloat(bottom) - height
          : Number.parseFloat(top);
      bar.getBoundingClientRect = () => new DOMRect(8, barTop, 374, height);
      pressInBar("Select all");
      view.rerender(<PlacedList count={20} last="CORE-11" listed={PLACED_KEYS} />);
      await Promise.resolve();
      const mark = rowBox("CORE-11");
      expect(screen.getByRole("toolbar", { name: "Selected rows" })).toBe(bar);
      expect(mark).toHaveFocus();
      expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: mark });
      expect(moves.scrolled).toEqual([]);
      const landed = mark.getBoundingClientRect();
      const stands = bar.getBoundingClientRect();
      return {
        bar: [stands.top, stands.bottom],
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
  expect({
    "below sm": await landAt(390, PLACE_CSS, 210),
    "from sm up": await landAt(640, PLACE_CSS + SM_PLACE_CSS, 106),
  }).toEqual({
    "below sm": { bar: [56, 266], mark: [266, 366], scrolls: [[0, -166]] },
    "from sm up": { bar: [646, 752], mark: [100, 200], scrolls: [] },
  });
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

test.each([
  ["the window", false],
  ["a scroll box", true],
] as const)(
  "Select all keeps the small checkbox focused without scrolling its wide row in %s when the bar is beside the checkbox",
  async (_placement, inBox) => {
    const restoreWidth = windowWidth(inBox ? 1440 : 1000);
    const scroll = layRowsOutWithScroll("[data-row]", 4);
    const view = render(<PlacedList count={1} last="CORE-11" listed={PLACED_KEYS} selectAll />);
    const moves = watchMoves();
    try {
      const list = screen.getByRole("list", { name: "Rows" });
      const mark = rowBox("CORE-11");
      const row = mark.closest("li") as HTMLElement;
      row.getBoundingClientRect = () => {
        const drawn = Element.prototype.getBoundingClientRect.call(row);
        return new DOMRect(0, drawn.top - list.scrollTop, 800, 1000);
      };
      mark.getBoundingClientRect = () =>
        new DOMRect(24, row.getBoundingClientRect().top + 84, 16, 16);
      if (inBox) {
        list.style.overflowX = "auto";
        list.style.overflowY = "auto";
        list.getBoundingClientRect = () => new DOMRect(0, 100, 800, 600);
      }
      const bar = screen.getByRole("toolbar", { name: "Selected rows" });
      bar.getBoundingClientRect = () => new DOMRect(272, 692, 455, 60);
      expect(mark.getBoundingClientRect().right).toBeLessThan(272);
      expect(row.getBoundingClientRect().right).toBeGreaterThan(272);
      expect(mark.getBoundingClientRect().bottom).toBe(700);
      pressInBar("Select all");
      view.rerender(<PlacedList count={20} last="CORE-11" listed={PLACED_KEYS} />);
      await Promise.resolve();
      expect(screen.getByRole("toolbar", { name: "Selected rows" })).toBe(bar);
      expect(mark).toHaveFocus();
      expect(moves.focused.at(-1)).toEqual({ options: { preventScroll: true }, target: mark });
      expect(moves.scrolled).toEqual([]);
      expect(mark.getBoundingClientRect().bottom).toBe(700);
      expect(mark.getBoundingClientRect().top).toBe(684);
      expect(row.getBoundingClientRect().bottom).toBeGreaterThan(window.innerHeight);
      expect(list.scrollTop).toBe(0);
      expect(scroll.scrolls()).toEqual([]);
    } finally {
      moves.restore();
      view.unmount();
      scroll.restore();
      restoreWidth();
    }
  }
);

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

test("with no row marked, a row in sight under the list's sticky head is passed over to the next row in sight", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(<PlacedList count={20} last={null} listed={PLACED_KEYS} />);
  const head = document.createElement("div");
  const drawn = drawOver(head, 60, "[data-row]", 9);
  const moves = watchMoves();
  try {
    pressInBar("Dismiss");
    view.rerender(<PlacedList count={0} last={null} listed={PLACED_KEYS} />);
    const landing = rowBox("CORE-11");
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
  ["the names end with the act's row still listed", "Select CORE-13"],
  ["the act's row goes before the names end", "Select CORE-14"],
] as const)(
  "j from the parked mark into another leaving row, where %s, ends on %s",
  async (when, ends) => {
    const user = userEvent.setup();
    const leaving = ["CORE-11", "CORE-12", "CORE-13"];
    const { end, view } = parkOnLeaving(leaving, 3, { last: "CORE-12" });
    const keys = stepKeys();
    try {
      await user.keyboard("j");
      await act(afterTask);
      expect(focusedName()).toBe("Select CORE-13");
      if (when === "the names end with the act's row still listed") {
        view.rerender(<PlacedList count={0} last="CORE-12" listed={PLACED_KEYS} />);
        expect(focusedName()).toBe(ends);
        view.rerender(
          <PlacedList count={0} last="CORE-12" listed={without(PLACED_KEYS, "CORE-13")} />
        );
        expect(focusLanding()).toBe("the body");
      } else {
        const kept = without(PLACED_KEYS, "CORE-12", "CORE-13");
        view.rerender(<PlacedList count={0} last="CORE-12" leaving={leaving} listed={kept} />);
        view.rerender(<PlacedList count={0} last="CORE-12" listed={kept} />);
        expect(focusedName()).toBe(ends);
      }
    } finally {
      keys();
      end();
    }
  }
);

const UNTICK_PRESS = ["CORE-12", "CORE-13"];

function untickList(
  count: number,
  listed: readonly string[],
  leaving: readonly string[] = []
): ReactNode {
  return <PlacedList count={count} last="CORE-13" leaving={leaving} listed={listed} />;
}

async function untickWhileHeld(view: RenderResult): Promise<() => void> {
  const user = userEvent.setup();
  pressInBar("Dismiss");
  const answered = holdHandOff();
  view.rerender(untickList(2, PLACED_KEYS, UNTICK_PRESS));
  await user.click(rowBox("CORE-13"));
  view.rerender(untickList(1, PLACED_KEYS, UNTICK_PRESS));
  expect(focusedName()).toBe("Select CORE-13");
  expect(screen.getByRole("toolbar", { name: "Selected rows" })).toBeInTheDocument();
  return answered;
}

test("a click that unticks the row marked last while the press's writes are out lands on the row now at its place when the writes take its row and the bar away together", async () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(untickList(2, PLACED_KEYS));
  let answered: () => void = () => undefined;
  try {
    answered = await untickWhileHeld(view);
    view.rerender(untickList(0, without(PLACED_KEYS, ...UNTICK_PRESS)));
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
    expect(focusLanding()).toBe("Select CORE-14");
  } finally {
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

test.each([
  "the page drops the focus onto the body and the bar goes before the rows",
  "the page moves the focus to a control outside the rows and then onto the body",
  "the reader clicks a blank part of the page",
] as const)(
  "after a click that unticks the row marked last while the press's writes are out, where %s, the bar's going moves nothing",
  async (then) => {
    const user = userEvent.setup();
    const laidOut = layRowsOut("[data-row]", 9);
    const view = render(untickList(2, PLACED_KEYS));
    const outside = render(<button aria-label="Confirm" type="button" />);
    const barFirst =
      then === "the page drops the focus onto the body and the bar goes before the rows";
    let answered: () => void = () => undefined;
    try {
      answered = await untickWhileHeld(view);
      if (barFirst) {
        act(() => rowBox("CORE-13").blur());
      } else if (
        then === "the page moves the focus to a control outside the rows and then onto the body"
      ) {
        act(() => {
          const control = screen.getByRole("button", { name: "Confirm" });
          control.focus();
          control.blur();
        });
      } else {
        await user.click(document.body);
      }
      expect(focusLanding()).toBe("the body");
      const moves = watchMoves();
      try {
        if (barFirst) {
          view.rerender(untickList(0, PLACED_KEYS, UNTICK_PRESS));
          expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
          expect(focusLanding()).toBe("the body");
        }
        view.rerender(untickList(0, without(PLACED_KEYS, ...UNTICK_PRESS)));
        expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
        expect(focusLanding()).toBe("the body");
        expect(moves.focused.map((move) => move.target.getAttribute("aria-label"))).toEqual([]);
      } finally {
        moves.restore();
      }
    } finally {
      answered();
      disarm();
      outside.unmount();
      view.unmount();
      laidOut();
    }
  }
);

test.each(["⌘C, whose keyup never comes,", "a wheel"] as const)(
  "%s on the checkbox of the row marked last while the press's writes are out keeps it remembered, and the landing is made on the row now at its place when the writes take its row and the bar away together",
  async (how) => {
    const laidOut = layRowsOut("[data-row]", 9);
    const view = render(untickList(2, PLACED_KEYS));
    let answered: () => void = () => undefined;
    try {
      pressInBar("Dismiss");
      answered = holdHandOff();
      view.rerender(untickList(2, PLACED_KEYS, UNTICK_PRESS));
      const mark = rowBox("CORE-13");
      act(() => mark.focus());
      act(() => {
        if (how === "a wheel") {
          mark.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
          return;
        }
        const meta = { bubbles: true, code: "MetaLeft", key: "Meta" };
        mark.dispatchEvent(new KeyboardEvent("keydown", { ...meta, metaKey: true }));
        mark.dispatchEvent(
          new KeyboardEvent("keydown", { bubbles: true, code: "KeyC", key: "c", metaKey: true })
        );
        mark.dispatchEvent(new KeyboardEvent("keyup", meta));
      });
      await act(afterTask);
      expect(focusedName()).toBe("Select CORE-13");
      view.rerender(untickList(0, without(PLACED_KEYS, ...UNTICK_PRESS)));
      expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
      expect(focusLanding()).toBe("Select CORE-14");
    } finally {
      answered();
      disarm();
      view.unmount();
      laidOut();
    }
  }
);

test.each([
  ["rows after the place in sight", 15, "Select CORE-18"],
  ["no row in sight", 40, "Rows"],
] as const)(
  "a wheel that scrolls the remembered checkbox of the row marked last out of sight, with %s, lands from the sight after it once the writes take the rows and the bar away, and scrolls nothing back",
  async (_sight, first, landed) => {
    let laidOut = layRowsOut("[data-row]", 9);
    const view = render(untickList(2, PLACED_KEYS));
    const scroll = spyOn(window, "scrollBy").mockImplementation(() => {});
    let answered: () => void = () => undefined;
    try {
      pressInBar("Dismiss");
      answered = holdHandOff();
      view.rerender(untickList(2, PLACED_KEYS, UNTICK_PRESS));
      const mark = rowBox("CORE-13");
      act(() => mark.focus());
      act(() => {
        mark.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
      });
      laidOut();
      laidOut = layRowsOut("[data-row]", first);
      await act(afterTask);
      expect(focusedName()).toBe("Select CORE-13");
      const moves = watchMoves();
      try {
        view.rerender(untickList(0, without(PLACED_KEYS, ...UNTICK_PRESS)));
        expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
        expect(focusLanding()).toBe(landed);
        expect(moves.focused.at(-1)?.options).toEqual({ preventScroll: true });
        expect(moves.scrolled.length).toBe(0);
        expect(scroll.mock.calls).toEqual([]);
      } finally {
        moves.restore();
      }
    } finally {
      scroll.mockRestore();
      answered();
      disarm();
      view.unmount();
      laidOut();
    }
  }
);

function OpenRowView({
  count,
  gives,
  held,
  leaving = [],
  marker,
  open,
}: {
  count: number;
  gives: boolean;
  held?: boolean;
  leaving?: readonly string[];
  marker: boolean;
  open: string;
}): ReactNode {
  const view = useRef<HTMLDivElement>(null);
  const barRef = useRef<HTMLElement>(null);
  const viewOf = (key: string) => (key === open ? view.current : null);
  const landAtPlace = useLastMarkedPlace({
    bar: () => barRef.current,
    control: (key) => viewOf(key)?.querySelector<HTMLElement>("input") ?? null,
    lastMarked: () => "CORE-1",
    leaving: (key) => leaving.includes(key),
    list: () => view.current,
    order: () => [open],
    row: gives ? viewOf : undefined,
    shown: count > 0,
  });
  return (
    <>
      <div key={open} ref={view} {...(marker ? ROW_MARKER : {})}>
        <input aria-label={`Select ${open}`} defaultChecked={held !== undefined} type="checkbox" />
        {held === undefined ? null : (
          <button aria-disabled={held || undefined} aria-label={`Dismiss ${open}`} type="button" />
        )}
      </div>
      <SelectionBar
        barRef={barRef}
        count={count}
        label="Selected rows"
        marked={tickedRows}
        returnFocus={() => (landAtPlace.land() ? null : focusListStop(view.current))}
        rows={landAtPlace.rows}
      >
        <button type="button">Dismiss</button>
      </SelectionBar>
    </>
  );
}

test.each([
  ["an element the list gives as the row", "Select CORE-2", true, false],
  ["an element the list does not give, with no row marker", "the body", false, false],
  ["an element the list does not give, with the row marker", "Select CORE-2", false, true],
] as const)(
  "a wheel on the parked mark of a leaving row drawn as %s ends on %s once the row goes",
  async (_drawn, ends, gives, marker) => {
    const view = render(<OpenRowView count={1} gives={gives} marker={marker} open="CORE-1" />);
    let answered: () => void = () => undefined;
    try {
      pressInBar("Dismiss");
      answered = holdHandOff();
      view.rerender(
        <OpenRowView count={0} gives={gives} leaving={["CORE-1"]} marker={marker} open="CORE-1" />
      );
      expect(focusLanding()).toBe("Select CORE-1");
      document.dispatchEvent(new WheelEvent("wheel", { bubbles: true }));
      await act(afterTask);
      expect(focusLanding()).toBe("Select CORE-1");
      view.rerender(<OpenRowView count={0} gives={gives} marker={marker} open="CORE-2" />);
      expect(focusLanding()).toBe(ends);
    } finally {
      answered();
      disarm();
      view.unmount();
    }
  }
);

test("a press on a control the bar's action holds in a marked row the list gives, with no row marker, counts as the bar's press, and the landing is made on the next row's mark once the row goes", async () => {
  const view = render(<OpenRowView count={1} gives held={false} marker={false} open="CORE-1" />);
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(
      <OpenRowView count={1} gives held leaving={["CORE-1"]} marker={false} open="CORE-1" />
    );
    const own = screen.getByRole("button", { name: "Dismiss CORE-1" });
    expect(own.getAttribute("aria-disabled")).toBe("true");
    act(() => {
      own.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
      own.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
      own.click();
    });
    await act(afterTask);
    expect(focusLanding()).toBe("the body");
    view.rerender(<OpenRowView count={0} gives held={false} marker={false} open="CORE-2" />);
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
    expect(focusLanding()).toBe("Select CORE-2");
  } finally {
    answered();
    disarm();
    view.unmount();
  }
});

function ViewWithNoMark({
  held,
  option,
  selected,
}: {
  held: boolean;
  option: boolean;
  selected: boolean;
}): ReactNode {
  const view = useRef<HTMLDivElement>(null);
  return (
    <>
      <div ref={view}>
        {option ? <input aria-label="Ledger first" defaultChecked type="checkbox" /> : null}
        <button aria-disabled={held || undefined} aria-label="Dismiss CORE-1" type="button" />
      </div>
      <SelectionBar
        count={1}
        label="Selected rows"
        marked={() => (selected && view.current !== null ? [view.current] : [])}
        rows={() => (view.current === null ? [] : [view.current])}
      >
        <button type="button">Dismiss</button>
      </SelectionBar>
    </>
  );
}

test.each([
  ["the page's selection holds the view, which draws no checkbox", false, true, true],
  [
    "a ticked option is the view's first checkbox, and the page's selection holds no row",
    true,
    false,
    false,
  ],
] as const)(
  "a control the bar's action holds in a row it names is its press's own by the page's selection alone, where %s",
  (_drawn, option, selected, own) => {
    const view = render(<ViewWithNoMark held={false} option={option} selected={selected} />);
    let answered: () => void = () => undefined;
    try {
      pressInBar("Dismiss");
      view.rerender(<ViewWithNoMark held option={option} selected={selected} />);
      answered = holdHandOff();
      expect(pressIsArmedOwn(screen.getByRole("button", { name: "Dismiss CORE-1" }))).toBe(own);
    } finally {
      answered();
      disarm();
      view.unmount();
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

test("a pointer press on empty space in the bar's line while writes are held hands focus on from the bar when the bar goes with the rows", async () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const leaving = ["CORE-12", "CORE-13"];
  const view = render(
    <PlacedList count={2} last="CORE-13" leaving={leaving} listed={PLACED_KEYS} />
  );
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(<PlacedList count={2} last="CORE-13" leaving={leaving} listed={PLACED_KEYS} />);
    const line = screen.getByRole("button", { name: "Dismiss" }).parentElement;
    if (line === null) throw new Error("the bar draws no line around its actions");
    expect(line.getAttribute("tabindex")).toBe("-1");
    act(() => {
      line.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      line.focus();
      line.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
      line.click();
    });
    expect(document.activeElement === line).toBe(true);
    for (const _ of [0, 1]) {
      await act(nextFrame);
      await act(afterTask);
    }
    expect(document.activeElement === line).toBe(true);
    view.rerender(
      <PlacedList count={0} last="CORE-13" listed={without(PLACED_KEYS, ...leaving)} />
    );
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
    expect(focusLanding()).toBe("Select CORE-14");
  } finally {
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

function RowsWithHandOff({
  listRef,
  listed,
  marked,
}: {
  listRef: RefObject<HTMLUListElement | null>;
  listed: readonly string[];
  marked: readonly string[];
}): ReactNode {
  const noteFocus = useFocusPlace(
    (element) => element.closest("[data-row]"),
    (row) => (row.isConnected && row instanceof HTMLElement ? row : null)
  );
  return (
    <ul aria-label="Rows" {...ARM_ON_PRESS} onFocus={noteFocus} ref={listRef}>
      {listed.map((key) => (
        <li data-row={key} key={key}>
          <input
            aria-label={`Select ${key}`}
            defaultChecked={marked.includes(key)}
            type="checkbox"
          />
          <button aria-label={`Priority ${key}`} type="button" />
        </li>
      ))}
    </ul>
  );
}

function HandOffRows({
  count,
  leaving = [],
  listed,
  marked,
}: {
  count: number;
  leaving?: readonly string[];
  listed: readonly string[];
  marked: readonly string[];
}): ReactNode {
  const list = useRef<HTMLUListElement>(null);
  const barRef = useRef<HTMLElement>(null);
  const landAtPlace = useLastMarkedPlace({
    bar: () => barRef.current,
    control: (key) => list.current?.querySelector<HTMLElement>(`[data-row="${key}"] input`) ?? null,
    lastMarked: () => "CORE-13",
    leaving: (key) => leaving.includes(key),
    list: () => list.current,
    order: () => listed,
    shown: count > 0,
  });
  return (
    <main>
      <RowsWithHandOff listRef={list} listed={listed} marked={marked} />
      <SelectionBar
        barRef={barRef}
        count={count}
        label="Selected rows"
        marked={tickedRows}
        returnFocus={() => (landAtPlace.land() ? null : focusListStop(list.current))}
      >
        <button type="button">Dismiss</button>
      </SelectionBar>
    </main>
  );
}

function clickMark(mark: HTMLElement): void {
  act(() => {
    mark.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    mark.focus();
    mark.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
    mark.click();
  });
}

test("a click that unticks the row marked last while the press's writes are out, with its row and the bar then taken away together within the click's frame, lands on the mark of the row now at its place, not where the list's own hand-off would", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const page = (count: number, listed: readonly string[], leaving: readonly string[] = []) => (
    <HandOffRows count={count} leaving={leaving} listed={listed} marked={UNTICK_PRESS} />
  );
  const view = render(page(2, PLACED_KEYS));
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(page(2, PLACED_KEYS, UNTICK_PRESS));
    clickMark(rowBox("CORE-13"));
    expect(rowBox("CORE-13")).not.toBeChecked();
    view.rerender(page(1, PLACED_KEYS, UNTICK_PRESS));
    expect(focusedName()).toBe("Select CORE-13");
    expect(screen.getByRole("toolbar", { name: "Selected rows" })).toBeInTheDocument();
    view.rerender(page(0, without(PLACED_KEYS, ...UNTICK_PRESS)));
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
    expect(focusedName()).toBe("Select CORE-14");
  } finally {
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

test.each([
  ["the bar stays over another mark", ["CORE-12", "CORE-13"], 1],
  ["the bar goes with the only mark", ["CORE-13"], 0],
] as const)(
  "with no landing of the bar's owed, a click on a marked row's mark whose row an update then takes away, where %s, hands the focus on by the list's own hand-off",
  (_bar, marked, after) => {
    const laidOut = layRowsOut("[data-row]", 9);
    const page = (count: number, listed: readonly string[]) => (
      <HandOffRows count={count} listed={listed} marked={marked} />
    );
    const view = render(page(marked.length, PLACED_KEYS));
    try {
      clickMark(rowBox("CORE-13"));
      view.rerender(page(after, PLACED_KEYS));
      expect(focusedName()).toBe("Select CORE-13");
      view.rerender(page(after, without(PLACED_KEYS, "CORE-13")));
      expect(focusedName()).toBe("Priority CORE-12");
    } finally {
      disarm();
      view.unmount();
      laidOut();
    }
  }
);

test("a click that unticks a leaving row's mark while another mark keeps the bar up, with that row then taken away and the bar still drawn in the host's next commit, lands by the list's own hand-off, not on the body", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const page = (count: number, listed: readonly string[], leaving: readonly string[] = []) => (
    <HandOffRows count={count} leaving={leaving} listed={listed} marked={UNTICK_PRESS} />
  );
  const view = render(page(2, PLACED_KEYS));
  let answered: () => void = () => undefined;
  try {
    pressInBar("Dismiss");
    answered = holdHandOff();
    view.rerender(page(2, PLACED_KEYS, UNTICK_PRESS));
    clickMark(rowBox("CORE-15"));
    expect(rowBox("CORE-15")).toBeChecked();
    view.rerender(page(3, PLACED_KEYS, UNTICK_PRESS));
    clickMark(rowBox("CORE-13"));
    expect(rowBox("CORE-13")).not.toBeChecked();
    view.rerender(page(2, PLACED_KEYS, UNTICK_PRESS));
    expect(focusedName()).toBe("Select CORE-13");
    const kept = without(PLACED_KEYS, ...UNTICK_PRESS);
    view.rerender(page(2, kept));
    view.rerender(page(1, kept));
    expect(screen.getByRole("toolbar", { name: "Selected rows" })).toBeInTheDocument();
    expect(focusLanding()).toBe("Priority CORE-11");
  } finally {
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

test("after the row of a remembered checkbox goes while the bar stays, a later going of the bar nobody caused owes nothing", async () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(untickList(2, PLACED_KEYS));
  let answered: () => void = () => undefined;
  try {
    answered = await untickWhileHeld(view);
    const kept = without(PLACED_KEYS, ...UNTICK_PRESS);
    view.rerender(untickList(1, kept));
    view.rerender(untickList(1, kept));
    expect(screen.getByRole("toolbar", { name: "Selected rows" })).toBeInTheDocument();
    expect(focusLanding()).toBe("the body");
    const moves = watchMoves();
    try {
      view.rerender(untickList(0, kept));
      expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
      expect(focusLanding()).toBe("the body");
      expect(moves.focused.map((move) => move.target.getAttribute("aria-label"))).toEqual([]);
    } finally {
      moves.restore();
    }
  } finally {
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

test("after a click that unticks the row marked last while the press's writes are out, a press on a blank part of the page forgets its checkbox at once, so the rows and the bar going before that press's read land nothing", async () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const view = render(untickList(2, PLACED_KEYS));
  let answered: () => void = () => undefined;
  try {
    answered = await untickWhileHeld(view);
    const moves = watchMoves();
    try {
      act(() => {
        document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
        rowBox("CORE-13").blur();
        document.body.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
        document.body.click();
      });
      expect(focusLanding()).toBe("the body");
      view.rerender(untickList(0, without(PLACED_KEYS, ...UNTICK_PRESS)));
      expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
      expect(focusLanding()).toBe("the body");
      await act(afterTask);
      expect(focusLanding()).toBe("the body");
      expect(moves.focused.map((move) => move.target.getAttribute("aria-label"))).toEqual([]);
    } finally {
      moves.restore();
    }
  } finally {
    answered();
    disarm();
    view.unmount();
    laidOut();
  }
});

test("a landing the table owes on a row it is drawing ends unmade, taken back, where the page moves the focus to a dialog's control before the row is drawn", () => {
  const laidOut = layRowsOut("[data-row]", 9);
  const table: { pending: string | null } = { pending: null };
  const drawRow = (id: string) => {
    table.pending = id;
    return () => {
      if (table.pending === id) table.pending = null;
    };
  };
  const placed = (count: number, undrawn: readonly string[]) => (
    <PlacedList
      count={count}
      drawRow={drawRow}
      last="CORE-14"
      listed={PLACED_KEYS}
      undrawn={undrawn}
    />
  );
  const view = render(placed(1, ["CORE-14"]));
  const dialog = render(
    <div aria-label="Move to epic" role="dialog">
      <button aria-label="Confirm" type="button" />
    </div>
  );
  try {
    pressInBar("Dismiss");
    view.rerender(placed(0, ["CORE-14"]));
    expect(table.pending).toBe("CORE-14");
    expect(screen.getByRole("list", { name: "Rows" })).toHaveFocus();
    act(() => screen.getByRole("button", { name: "Confirm" }).focus());
    view.rerender(placed(0, ["CORE-14"]));
    view.rerender(placed(0, []));
    const { pending } = table;
    if (pending !== null) act(() => rowBox(pending).focus({ preventScroll: true }));
    expect(focusLanding()).toBe("Confirm");
  } finally {
    disarm();
    dialog.unmount();
    view.unmount();
    laidOut();
  }
});
