import { expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { NoTooltips } from "../issue-page/NoTooltips";
import type { DrawnHead } from "./head-parts";
import { keepHeadHeight } from "./pane-head";
import {
  arrowsStayWith,
  keepThePlaceAcross,
  PaneItemHead,
  type PaneItemNav,
  PaneItemNavContext,
} from "./pane-item-nav";
import { ItemStepButtons } from "./phone-controls";

function inBody(html: string): HTMLElement {
  const host = document.createElement("div");
  host.innerHTML = html;
  document.body.append(host);
  return host;
}

test("the arrows stay with a field, a menu, a table or a popup trigger, and move items elsewhere", () => {
  const host = inBody(`
    <input data-at="input" />
    <textarea data-at="textarea"></textarea>
    <select data-at="select"><option>one</option></select>
    <div contenteditable="true" data-at="editable"></div>
    <div role="menu"><button data-at="menu item"></button></div>
    <div role="tablist"><button data-at="tab"></button></div>
    <table><tbody><tr><td><a data-at="cell" href="#a">a</a></td></tr></tbody></table>
    <button aria-haspopup="menu" data-at="trigger"></button>
    <div contenteditable="false"><button data-at="not editable"></button></div>
    <button data-at="button"></button>
    <p data-at="text">words</p>
  `);
  try {
    const at = (name: string) => host.querySelector(`[data-at="${name}"]`);
    for (const name of [
      "input",
      "textarea",
      "select",
      "editable",
      "menu item",
      "tab",
      "cell",
      "trigger",
    ]) {
      expect(arrowsStayWith(at(name)), name).toBe(true);
    }
    for (const name of ["not editable", "button", "text"]) {
      expect(arrowsStayWith(at(name)), name).toBe(false);
    }
    expect(arrowsStayWith(document.body)).toBe(false);
    expect(arrowsStayWith(null)).toBe(false);
  } finally {
    host.remove();
  }
});

test("a step at either end stays focusable, says why it does nothing, and moves nothing", async () => {
  const next = mock(() => undefined);
  const view = render(<ItemStepButtons next={next} previous={undefined} />);
  try {
    const previous = view.getByRole("button", { name: "Previous item" });
    expect(previous).toHaveAttribute("aria-disabled", "true");
    expect(previous).not.toBeDisabled();
    expect(previous).toHaveAccessibleDescription("No item before this one");
    expect(previous).toHaveAttribute("title", "No item before this one");
    const forward = view.getByRole("button", { name: "Next item" });
    expect(forward).not.toHaveAttribute("aria-disabled");
    expect(forward).toHaveAttribute("title", "Next item");
    await userEvent.click(previous);
    expect(next).not.toHaveBeenCalled();
    await userEvent.click(forward);
    expect(next).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test("without tooltips a step carries no title and keeps its reason for screen readers", () => {
  const view = render(
    <NoTooltips>
      <ItemStepButtons next={undefined} previous={() => undefined} />
    </NoTooltips>
  );
  try {
    const next = view.getByRole("button", { name: "Next item" });
    expect(next).not.toHaveAttribute("title");
    expect(next).toHaveAccessibleDescription("No item after this one");
    expect(view.getByRole("button", { name: "Previous item" })).not.toHaveAttribute("title");
  } finally {
    view.unmount();
  }
});

function nav(change: Partial<PaneItemNav> = {}): PaneItemNav {
  return {
    listHidden: false,
    next: () => undefined,
    previous: undefined,
    toggleList: () => undefined,
    ...change,
  };
}

const DRAWN: DrawnHead = {
  head: {
    actions: {
      more: {
        name: { kind: "label", label: "CORE-1 approval", namesQuestion: false },
        openPage: undefined,
        reference: undefined,
        sessionAuthor: undefined,
      },
      snooze: { kind: "held" },
    },
    flow: "wrap",
    issue: { issue: { elementTiming: undefined, issueKey: "CORE-1", title: "Core work" } },
    kind: { compact: true, compactInTightHead: false, kind: "approval" },
    urgency: {},
  },
  onRefusalHost: () => undefined,
  refusalHost: null,
};

function PaneHead({ withNav }: { withNav: PaneItemNav | null }): ReactNode {
  const frame = useRef<HTMLDivElement>(null);
  const [queryClient] = useState(() => new QueryClient());
  return (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <PaneItemNavContext value={withNav}>
          <PaneItemHead copy="CORE-1" drawn={DRAWN} frame={frame} />
        </PaneItemNavContext>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("the pane's head holds the issue, the kind, Previous, Next, the list button and its controls, each once", async () => {
  const toggleList = mock(() => undefined);
  const view = render(<PaneHead withNav={nav({ toggleList })} />);
  try {
    const drawn = view.container.querySelector<HTMLElement>("[data-pane-head]");
    if (drawn === null) throw new Error("no head");
    const head = within(drawn);
    expect(head.getByRole("link", { name: "CORE-1 Core work" })).toBeTruthy();
    expect(head.getByText("Approval request")).not.toHaveClass("sr-only");
    expect(head.getByRole("button", { name: "Previous item" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    expect(head.getByRole("button", { name: "Next item" })).toBeTruthy();
    await userEvent.click(head.getByRole("button", { name: "Hide the list" }));
    expect(toggleList).toHaveBeenCalledTimes(1);
    expect(view.getAllByRole("button", { name: "Snooze" })).toHaveLength(1);
    expect(head.getByRole("button", { name: "Snooze" })).toBeTruthy();
    view.rerender(<PaneHead withNav={nav({ listHidden: true, toggleList })} />);
    expect(head.getByRole("button", { name: "Show the list" })).toBeTruthy();
    expect(head.queryByRole("button", { name: "Hide the list" })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("without the Inbox's item steps the head draws no steps and no list button", () => {
  const view = render(<PaneHead withNav={null} />);
  try {
    const drawn = view.container.querySelector<HTMLElement>("[data-pane-head]");
    if (drawn === null) throw new Error("no head");
    const head = within(drawn);
    expect(head.getByRole("link", { name: "CORE-1 Core work" })).toBeTruthy();
    expect(head.getByText("Approval request")).toHaveClass("sr-only");
    expect(head.queryByRole("button", { name: "Next item" })).toBeNull();
    expect(head.queryByRole("button", { name: /the list$/ })).toBeNull();
  } finally {
    view.unmount();
  }
});

interface Layout {
  shift: number;
  wide: boolean;
}

function laidOutScroller(layout: Layout, scrollTop: number) {
  const host = inBody(`
    <section data-scroller>
      <p data-block="one"></p>
      <p data-block="two"></p>
      <p data-block="three"></p>
    </section>
  `);
  const scroller = host.querySelector<HTMLElement>("[data-scroller]");
  if (scroller === null) throw new Error("no scroller");
  let top = scrollTop;
  Object.defineProperty(scroller, "scrollTop", {
    configurable: true,
    get: () => top,
    set: (value: number) => {
      top = value;
    },
  });
  const offsets = {
    narrow: { one: 100, three: 400, two: 200 },
    wide: { one: 100, three: 300, two: 180 },
  };
  const block = (name: "one" | "two" | "three") => {
    const element = host.querySelector<HTMLElement>(`[data-block="${name}"]`);
    if (element === null) throw new Error(name);
    element.getBoundingClientRect = () =>
      new DOMRect(0, offsets[layout.wide ? "wide" : "narrow"][name] + layout.shift - top, 600, 40);
    return element;
  };
  return {
    blocks: { one: block("one"), three: block("three"), two: block("two") },
    host,
    scroller,
  };
}

test("a change keeps the first block under the pane's top where it stood in the window", () => {
  const layout: Layout = { shift: 0, wide: false };
  const { blocks, host, scroller } = laidOutScroller(layout, 150);
  try {
    expect(blocks.two.getBoundingClientRect().top).toBe(50);
    keepThePlaceAcross(scroller, () => {
      layout.shift = 44;
    });
    expect(scroller.scrollTop).toBe(194);
    expect(blocks.two.getBoundingClientRect().top).toBe(50);
  } finally {
    host.remove();
  }
});

test("a line that stays under the head is not the reader's line, nor is one it covers", () => {
  const layout: Layout = { shift: 0, wide: false };
  const { blocks, host, scroller } = laidOutScroller(layout, 60);
  const stuck = scroller.ownerDocument.createElement("p");
  stuck.setAttribute("data-pane-stuck-line", "");
  stuck.getBoundingClientRect = () => new DOMRect(0, 0, 600, 60);
  scroller.prepend(stuck);
  try {
    expect(blocks.one.getBoundingClientRect().top, "covered by the line").toBe(40);
    expect(blocks.two.getBoundingClientRect().top).toBe(140);
    keepThePlaceAcross(scroller, () => {
      layout.wide = true;
      layout.shift = 44;
    });
    expect(blocks.two.getBoundingClientRect().top).toBe(140);
  } finally {
    host.remove();
  }
});

for (const { height, loose } of [
  { height: 180, loose: false },
  { height: 120, loose: true },
]) {
  test(`in a column ${height} px high a 44 px head under a 43 px strip ${loose ? "scrolls with the item" : "stays in view"}`, () => {
    const host = inBody(
      '<section data-inbox-pane-scroller style="padding-top: 43px"><div data-head></div></section>'
    );
    const scroller = host.querySelector<HTMLElement>("[data-inbox-pane-scroller]");
    const head = host.querySelector<HTMLElement>("[data-head]");
    if (scroller === null || head === null) throw new Error("no column");
    Object.defineProperty(scroller, "clientHeight", { value: height });
    head.getBoundingClientRect = () => new DOMRect(0, 0, 320, 44);
    const stop = keepHeadHeight(head);
    try {
      expect(head.hasAttribute("data-pane-head-loose")).toBe(loose);
      expect(scroller.style.getPropertyValue("--pane-head")).toBe(loose ? "0px" : "44px");
    } finally {
      stop();
      host.remove();
    }
  });
}

test("hiding and showing the list brings the reader back to the same line, even where the text reflows", () => {
  const layout: Layout = { shift: 0, wide: false };
  const { blocks, host, scroller } = laidOutScroller(layout, 210);
  try {
    expect(blocks.three.getBoundingClientRect().top).toBe(190);
    keepThePlaceAcross(scroller, () => {
      layout.wide = true;
    });
    expect(blocks.three.getBoundingClientRect().top).toBe(190);
    expect(blocks.two.getBoundingClientRect().top, "a block above now stands whole").toBe(70);
    keepThePlaceAcross(scroller, () => {
      layout.wide = false;
    });
    expect(scroller.scrollTop).toBe(210);
    expect(blocks.three.getBoundingClientRect().top).toBe(190);
  } finally {
    host.remove();
  }
});

test("after the reader scrolls, the next change keeps the block now under the pane's top", () => {
  const layout: Layout = { shift: 0, wide: false };
  const { blocks, host, scroller } = laidOutScroller(layout, 210);
  try {
    keepThePlaceAcross(scroller, () => {
      layout.wide = true;
    });
    scroller.scrollTop = 120;
    expect(blocks.two.getBoundingClientRect().top).toBe(60);
    keepThePlaceAcross(scroller, () => {
      layout.wide = false;
    });
    expect(blocks.two.getBoundingClientRect().top).toBe(60);
  } finally {
    host.remove();
  }
});

function heldFrames() {
  const waiting: FrameRequestCallback[] = [];
  const asked = spyOn(globalThis, "requestAnimationFrame").mockImplementation((callback) => {
    waiting.push(callback);
    return waiting.length;
  });
  const cancelled = spyOn(globalThis, "cancelAnimationFrame").mockImplementation(() => {});
  return {
    next: () => waiting.shift()?.(performance.now()),
    restore: () => {
      asked.mockRestore();
      cancelled.mockRestore();
    },
  };
}

test("a layout that settles frames after the change still keeps the reader's line, until the reader moves", () => {
  const layout: Layout = { shift: 0, wide: false };
  const { blocks, host, scroller } = laidOutScroller(layout, 210);
  const frames = heldFrames();
  try {
    keepThePlaceAcross(scroller, () => {
      layout.wide = true;
    });
    expect(blocks.three.getBoundingClientRect().top).toBe(190);
    layout.shift = 20;
    expect(blocks.three.getBoundingClientRect().top, "the late layout moves the line").toBe(210);
    frames.next();
    expect(blocks.three.getBoundingClientRect().top).toBe(190);

    window.dispatchEvent(new Event("wheel"));
    layout.shift = 60;
    frames.next();
    expect(blocks.three.getBoundingClientRect().top, "the reader's own move is left alone").toBe(
      230
    );
  } finally {
    frames.restore();
    host.remove();
  }
});

test("at the item's top a change moves nothing", () => {
  const layout: Layout = { shift: 0, wide: false };
  const { host, scroller } = laidOutScroller(layout, 0);
  try {
    const change = mock(() => {
      layout.shift = 44;
    });
    keepThePlaceAcross(scroller, change);
    expect(change).toHaveBeenCalledTimes(1);
    expect(scroller.scrollTop).toBe(0);
  } finally {
    host.remove();
  }
});
