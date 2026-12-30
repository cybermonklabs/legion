import { expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { NoTooltips } from "../issue-page/NoTooltips";
import type { DrawnHead } from "./head-parts";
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

test("the arrows stay with a box that scrolls sideways, and move items from one that does not", () => {
  const host = inBody(`
    <section data-inbox-pane-scroller="" data-wide="" style="overflow-x: auto">
      <pre data-at="wide code" data-wide="" style="overflow-x: auto" tabindex="0"><a data-at="link in wide code" href="#a">a</a></pre>
      <div aria-label="Diagram" data-at="wide diagram" data-wide="" role="region" style="overflow-x: scroll"></div>
      <pre data-at="short code" style="overflow-x: auto" tabindex="0"></pre>
      <pre data-at="tall code" data-tall="" style="overflow-x: auto; overflow-y: auto" tabindex="0"></pre>
      <pre data-at="wrapped code" data-wide="" tabindex="0"></pre>
      <pre data-at="cut code" data-wide="" style="overflow-x: hidden" tabindex="0"></pre>
      <button data-at="button"></button>
    </section>
  `);
  try {
    for (const box of host.querySelectorAll("[data-wide], pre")) {
      const wide = box.hasAttribute("data-wide");
      Object.defineProperties(box, {
        clientHeight: { value: 40 },
        clientWidth: { value: 300 },
        scrollHeight: { value: box.hasAttribute("data-tall") ? 400 : 40 },
        scrollWidth: { value: wide ? 900 : 300 },
      });
    }
    const at = (name: string) => host.querySelector(`[data-at="${name}"]`);
    for (const name of ["wide code", "link in wide code", "wide diagram"]) {
      expect(arrowsStayWith(at(name)), name).toBe(true);
    }
    for (const name of ["short code", "tall code", "wrapped code", "cut code", "button"]) {
      expect(arrowsStayWith(at(name)), name).toBe(false);
    }
    expect(arrowsStayWith(host.querySelector("section")), "the pane itself").toBe(false);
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
  compactKind: true,
  controlsRef: () => undefined,
  head: {
    actions: {
      more: {
        label: "CORE-1 approval",
        namesQuestion: false,
        openPage: undefined,
        reference: undefined,
        sessionAuthor: undefined,
      },
      snooze: { kind: "held" },
    },
    flow: "wrap",
    issue: { issue: { elementTiming: undefined, issueKey: "CORE-1", title: "Core work" } },
    kind: { compactInTightHead: undefined, kind: "approval" },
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

test("the head's first line holds the issue, the list button and the kind with the list shown, Previous and Next before the list button with the list hidden, and its controls render once", async () => {
  const toggleList = mock(() => undefined);
  const view = render(<PaneHead withNav={nav({ toggleList })} />);
  try {
    const line = view.container.querySelector<HTMLElement>("[data-pane-head-line]");
    if (line === null) throw new Error("no first line");
    const first = within(line);
    expect(first.getByRole("link", { name: "CORE-1 Core work" })).toBeTruthy();
    expect(first.queryByRole("button", { name: "Previous item" })).toBeNull();
    expect(first.queryByRole("button", { name: "Next item" })).toBeNull();
    await userEvent.click(first.getByRole("button", { name: "Hide the list" }));
    expect(toggleList).toHaveBeenCalledTimes(1);
    expect(view.getAllByRole("button", { name: "Snooze" })).toHaveLength(1);
    view.rerender(<PaneHead withNav={nav({ listHidden: true, toggleList })} />);
    expect(first.getByRole("button", { name: "Previous item" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    expect(first.getByRole("button", { name: "Next item" })).toBeTruthy();
    expect(first.getByRole("button", { name: "Show the list" })).toBeTruthy();
    expect(first.queryByRole("button", { name: "Hide the list" })).toBeNull();
    const order = [...line.querySelectorAll("a, button, [data-ask-kind]")].map(
      (part) => part.getAttribute("aria-label") ?? part.getAttribute("data-ask-kind")
    );
    expect(order.slice(-4), "the kind last on line one").toEqual([
      "Previous item",
      "Next item",
      "Show the list",
      "approval",
    ]);
  } finally {
    view.unmount();
  }
});

test("without the Inbox's item steps the first line holds the issue and the kind alone", () => {
  const view = render(<PaneHead withNav={null} />);
  try {
    const line = view.container.querySelector<HTMLElement>("[data-pane-head-line]");
    if (line === null) throw new Error("no first line");
    const first = within(line);
    expect(first.getByRole("link", { name: "CORE-1 Core work" })).toBeTruthy();
    expect(first.getByText("Approval request")).toHaveClass("sr-only");
    expect(first.queryByRole("button", { name: "Next item" })).toBeNull();
    expect(first.queryByRole("button", { name: /the list$/ })).toBeNull();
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
