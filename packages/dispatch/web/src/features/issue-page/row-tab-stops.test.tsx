import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { Fragment, type ReactNode, useEffect, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { installResizeObserver } from "../../__tests__/scroll-box";
import type { RowFocus } from "../../components/scroll-box-names";
import { SCROLLER_LABELS } from "../../components/scroller-labels";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { CutWords } from "./CutWords";
import { measureNearWords } from "./clamp-fixtures";
import type { NodeFact } from "./issue-tree";
import { NodeFacts } from "./NodeFacts";
import { NoTooltips } from "./NoTooltips";
import { CONTROL_LABELS } from "./page-words";
import { Publisher, publishedNames } from "./projection-fixture";
import { RowText, useOutOfTabOrder } from "./RowText";
import { overflowing, wordsScrollSheet } from "./words-scroll-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function outOfTabOrder(control: Element | null): boolean {
  return control?.getAttribute("tabindex") === "-1";
}

function draw(children: ReactNode) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const page = (inside: ReactNode) => (
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <NoTooltips>{inside}</NoTooltips>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(page(children));
  return { ...view, redraw: (inside: ReactNode) => view.rerender(page(inside)) };
}

function LateLink(): ReactNode {
  const [shown, setShown] = useState(false);
  useEffect(() => {
    const timer = setTimeout(() => setShown(true), 0);
    return () => clearTimeout(timer);
  }, []);
  return shown ? (
    <a data-late="" href="/issues/CORE-3">
      CORE-3
    </a>
  ) : null;
}

test("CutWords keeps its words' controls out of the tab order, and in it with tabStops, a late link included", async () => {
  for (const tabStops of [false, true]) {
    const view = draw(
      <CutWords className="" tabStops={tabStops} whole={false}>
        <p>
          <a data-early="" href="/issues/CORE-2">
            CORE-2
          </a>{" "}
          <LateLink />
        </p>
      </CutWords>
    );
    try {
      const late = await waitFor(() => {
        const found = view.container.querySelector("[data-late]");
        expect(found).not.toBeNull();
        return found;
      });
      await waitFor(() => {
        expect(outOfTabOrder(view.container.querySelector("[data-early]"))).toBe(!tabStops);
        expect(outOfTabOrder(late)).toBe(!tabStops);
      });
    } finally {
      view.unmount();
    }
  }
});

function layOutCut(below: string): () => void {
  const own = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollHeight");
  Object.defineProperty(HTMLElement.prototype, "scrollHeight", {
    configurable: true,
    get: () => 600,
  });
  const box = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return this.matches(below) ? new DOMRect(0, 400, 60, 24) : new DOMRect(0, 0, 600, 600);
  });
  return () => {
    if (own === undefined) Reflect.deleteProperty(HTMLElement.prototype, "scrollHeight");
    else Object.defineProperty(HTMLElement.prototype, "scrollHeight", own);
    box.mockRestore();
  };
}

test("a cut statement with a hidden link gives that link no tab stop while cut, and a tab stop once whole", async () => {
  const restore = layOutCut("[data-hidden]");
  const near = installIntersectionObserver();
  const words = Array.from({ length: 100 }, (_unused, at) => `word${at + 1}`).join(" ");
  const view = draw(
    <CutWords className="" tabStops whole={false}>
      <p>
        <a data-shown="" href="/issues/CORE-2">
          CORE-2
        </a>{" "}
        {words}{" "}
        <a data-hidden="" href="/issues/CORE-3">
          CORE-3
        </a>
      </p>
    </CutWords>
  );
  try {
    await measureNearWords(near);
    const more = await waitFor(() => {
      const found = view.container.querySelector<HTMLButtonElement>("[data-node-more]");
      expect(found, "the statement is not cut").not.toBeNull();
      return found;
    });
    const hidden = view.container.querySelector("[data-hidden]");
    const shown = view.container.querySelector("[data-shown]");
    expect(outOfTabOrder(hidden), "the link the cut hides keeps a tab stop").toBe(true);
    expect(shown?.hasAttribute("tabindex"), "the link above the cut lost its tab stop").toBe(false);
    act(() => {
      more?.click();
    });
    await waitFor(() => {
      expect(view.container.querySelector("[data-node-more]")?.textContent).toBe(
        CONTROL_LABELS.read_less
      );
    });
    expect(
      hidden?.hasAttribute("tabindex"),
      "the link the cut hid has no tab stop once the words are whole"
    ).toBe(false);
    expect(shown?.hasAttribute("tabindex")).toBe(false);
  } finally {
    view.unmount();
    near.restore();
    restore();
  }
});

const COMMAND: NodeFact = { draw: "command", name: "run", value: "bun run e2e" };
const LATER: NodeFact = { draw: "command", name: "run", value: "bun run test:web" };

test("NodeFacts keeps its copy controls out of the tab order, and in it with tabStops, a late one included", async () => {
  for (const tabStops of [false, true]) {
    const view = draw(<NodeFacts facts={[COMMAND]} tabStops={tabStops} />);
    try {
      view.redraw(<NodeFacts facts={[COMMAND, LATER]} tabStops={tabStops} />);
      await waitFor(() => {
        const controls = [...view.container.querySelectorAll("button")];
        expect(controls).toHaveLength(2);
        expect(controls.map(outOfTabOrder)).toEqual([!tabStops, !tabStops]);
      });
      const late = document.createElement("a");
      late.href = "/issues/CORE-3";
      act(() => {
        view.container.querySelector("dl")?.append(late);
      });
      await waitFor(() => {
        expect(outOfTabOrder(late)).toBe(!tabStops);
        expect(late.hasAttribute("tabindex")).toBe(!tabStops);
      });
    } finally {
      view.unmount();
    }
  }
});

test("RowText keeps its links out of the tab order, and in it with tabStops, a late link included", async () => {
  const text = "Read [the notes](https://example.com/notes) before CORE-2.";
  const names = publishedNames(new Map([["dispatch://CORE-2", "Draw the children"]]));
  for (const tabStops of [false, true]) {
    const view = draw(
      <ReferenceNamesProvider>
        <Publisher published={names} />
        <RowText markdown={text} tabStops={tabStops} tree={displayTree(text)} />
      </ReferenceNamesProvider>
    );
    try {
      await waitFor(() => {
        const drawn = view.container.querySelector('a[href="https://example.com/notes"]');
        const late = view.container.querySelector('a[data-row-reference="dispatch://CORE-2"]');
        expect(drawn).not.toBeNull();
        expect(late).not.toBeNull();
        expect(outOfTabOrder(drawn)).toBe(!tabStops);
        expect(outOfTabOrder(late)).toBe(!tabStops);
      });
    } finally {
      view.unmount();
    }
  }
});

function Scrollers(): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  useOutOfTabOrder(box, true);
  return (
    <div ref={box}>
      <pre data-wide="" style={{ overflowX: "auto" }}>
        bun run e2e --project=chromium
      </pre>
      <div data-tall="" style={{ overflowY: "scroll" }}>
        Twelve lines of output
      </div>
      <div data-visible="" style={{ overflow: "visible" }}>
        Plain words
      </div>
    </div>
  );
}

test("useOutOfTabOrder takes an element that scrolls out of the tab order, a late one included, and leaves one that does not", async () => {
  const view = draw(<Scrollers />);
  try {
    const wrapper = document.createElement("div");
    wrapper.style.overflowX = "auto";
    act(() => {
      view.container.querySelector("[data-visible]")?.after(wrapper);
    });
    await waitFor(() => {
      expect(
        [
          view.container.querySelector("[data-wide]"),
          view.container.querySelector("[data-tall]"),
          wrapper,
        ].map(outOfTabOrder)
      ).toEqual([true, true, true]);
    });
    expect(view.container.querySelector("[data-visible]")?.hasAttribute("tabindex")).toBe(false);
  } finally {
    view.unmount();
  }
});

const PLAIN_STEPS = Array.from({ length: 25 }, (_unused, at) => `CORE-${at + 1}`);

function PlainWords({ rowFocus }: { rowFocus: RowFocus }): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  useOutOfTabOrder(box, true, { rowFocus });
  return (
    <div data-plain-words="" ref={box}>
      {PLAIN_STEPS.map((key) => (
        <Fragment key={key}>
          <p>
            <span>Step</span> <a href={`/issues/${key}`}>{key}</a> <strong>held</strong>{" "}
            <em>loose</em>
          </p>
          <ul>
            <li>one</li>
            <li>two</li>
          </ul>
        </Fragment>
      ))}
    </div>
  );
}

test("a row of 200 elements that scroll nothing reads no element's style", async () => {
  const styles = spyOn(window, "getComputedStyle");
  const view = draw(<PlainWords rowFocus="elsewhere" />);
  try {
    const box = view.container.querySelector<HTMLElement>("[data-plain-words]");
    if (box === null) throw new Error("the box draws no words");
    expect(box.querySelectorAll("*")).toHaveLength(200);
    view.redraw(<PlainWords rowFocus="held" />);
    const late = document.createElement("a");
    late.href = "/issues/CORE-99";
    act(() => {
      box.append(late);
    });
    await waitFor(() => {
      expect(outOfTabOrder(late)).toBe(true);
    });
    expect(
      [...box.querySelectorAll("a")].filter((link) => !outOfTabOrder(link)).length,
      "a link kept its tab stop"
    ).toBe(0);
    expect(
      styles.mock.calls.filter(([element]) => box.contains(element)).length,
      "the pass read the style of an element that scrolls nothing"
    ).toBe(0);
  } finally {
    view.unmount();
    styles.mockRestore();
  }
});

const WIDE_BLOCKS = [
  "Run it so:",
  "",
  "```sh",
  `bun run e2e ${Array.from({ length: 40 }, (_unused, at) => `--flag${at + 1}`).join(" ")}`,
  "```",
  "",
  `| ${Array.from({ length: 16 }, (_unused, at) => `column${at + 1}`).join(" | ")} |`,
  `| ${Array.from({ length: 16 }, () => "---").join(" | ")} |`,
  `| ${Array.from({ length: 16 }, (_unused, at) => `value${at + 1}`).join(" | ")} |`,
].join("\n");

async function drawWideBlocks(tabStops: boolean) {
  const sheet = wordsScrollSheet();
  document.head.append(sheet);
  const view = draw(
    <ReferenceNamesProvider>
      <div data-node-words="">
        <RowText markdown={WIDE_BLOCKS} tabStops={tabStops} tree={displayTree(WIDE_BLOCKS)} />
      </div>
    </ReferenceNamesProvider>
  );
  const close = () => {
    view.unmount();
    sheet.remove();
  };
  try {
    const blocks = () => {
      const pre = view.container.querySelector<HTMLElement>("[data-node-words] pre");
      const table = view.container.querySelector<HTMLElement>("[data-node-words] table");
      if (pre === null || table === null) throw new Error("the words draw no code block or table");
      return [pre, table];
    };
    await waitFor(() => {
      expect(blocks().map((block) => getComputedStyle(block).overflowX)).toEqual(["auto", "auto"]);
    });
    return { blocks, close };
  } catch (error) {
    close();
    throw error;
  }
}

test("RowText out of the tab order takes its wide code block and table out of it", async () => {
  const { blocks, close } = await drawWideBlocks(false);
  try {
    await waitFor(() => {
      expect(blocks().map(outOfTabOrder)).toEqual([true, true]);
    });
  } finally {
    close();
  }
});

test("RowText with tabStops leaves its wide code block and table in the tab order, for the keyboard's scroll", async () => {
  const { blocks, close } = await drawWideBlocks(true);
  try {
    await waitFor(() => {
      expect(blocks().map((block) => block.hasAttribute("tabindex"))).toEqual([false, false]);
    });
  } finally {
    close();
  }
});

function KeptScrollers({ rowFocus }: { rowFocus: RowFocus }): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  useOutOfTabOrder(box, true, { rowFocus });
  return (
    <div ref={box}>
      <pre data-code="" style={{ overflowX: "auto" }}>
        bun run e2e --project=chromium
      </pre>
      <div data-table="" style={{ overflowX: "auto" }}>
        <table>
          <tbody>
            <tr>
              <td>value1</td>
            </tr>
          </tbody>
        </table>
      </div>
      <div className="dispatch-mermaid-preview" data-diagram="" style={{ overflowX: "auto" }} />
      <div data-other="" style={{ overflowX: "auto" }}>
        A line of output wider than its box
      </div>
    </div>
  );
}

interface ScrollerState {
  readonly label: string | null;
  readonly role: string | null;
  readonly tabIndex: string | null;
}

const KEPT_SCROLLERS = ["[data-code]", "[data-table]", "[data-diagram]", "[data-other]"];

function keptState(container: HTMLElement, selectors: readonly string[]): ScrollerState[] {
  return selectors.map((selector) => {
    const scroller = container.querySelector(selector);
    return {
      label: scroller?.getAttribute("aria-label") ?? null,
      role: scroller?.getAttribute("role") ?? null,
      tabIndex: scroller?.getAttribute("tabindex") ?? null,
    };
  });
}

function overflowKept(): () => void {
  return overflowing(KEPT_SCROLLERS.join(", "));
}

test("useOutOfTabOrder with a held row focus keeps a code block and a table's wrapper in the tab order, each named by what it scrolls", () => {
  const restore = overflowKept();
  const view = draw(<KeptScrollers rowFocus="held" />);
  try {
    expect(keptState(view.container, ["[data-code]", "[data-table]"])).toEqual([
      { label: SCROLLER_LABELS.code, role: "region", tabIndex: "0" },
      { label: SCROLLER_LABELS.table, role: "region", tabIndex: "0" },
    ]);
  } finally {
    view.unmount();
    restore();
  }
});

test("useOutOfTabOrder with a held row focus keeps a drawn diagram's preview in the tab order, named as a diagram", () => {
  const restore = overflowKept();
  const view = draw(<KeptScrollers rowFocus="held" />);
  try {
    expect(keptState(view.container, ["[data-diagram]"])).toEqual([
      { label: SCROLLER_LABELS.diagram, role: "region", tabIndex: "0" },
    ]);
  } finally {
    view.unmount();
    restore();
  }
});

test("useOutOfTabOrder with a held row focus keeps a scroller of any other kind in the tab order, named as content", () => {
  const restore = overflowKept();
  const view = draw(<KeptScrollers rowFocus="held" />);
  try {
    expect(keptState(view.container, ["[data-other]"])).toEqual([
      { label: SCROLLER_LABELS.content, role: "region", tabIndex: "0" },
    ]);
  } finally {
    view.unmount();
    restore();
  }
});

test("useOutOfTabOrder with a held row focus keeps only a scroller whose content runs past its box", async () => {
  let restore = overflowing("[data-code], [data-table]");
  const view = draw(<KeptScrollers rowFocus="held" />);
  try {
    expect(keptState(view.container, ["[data-code]", "[data-table]", "[data-diagram]"])).toEqual([
      { label: SCROLLER_LABELS.code, role: "region", tabIndex: "0" },
      { label: SCROLLER_LABELS.table, role: "region", tabIndex: "0" },
      { label: null, role: null, tabIndex: "-1" },
    ]);
    restore();
    restore = overflowing("[data-code]");
    act(() => {
      view.container.querySelector("[data-code]")?.append(" --verbose");
    });
    await waitFor(() => {
      expect(keptState(view.container, ["[data-code]", "[data-table]"])).toEqual([
        { label: SCROLLER_LABELS.code, role: "region", tabIndex: "0" },
        { label: null, role: null, tabIndex: "-1" },
      ]);
    });
    expect(view.container.querySelectorAll("[data-kept-scroller]")).toHaveLength(1);
  } finally {
    view.unmount();
    restore();
  }
});

test("useOutOfTabOrder with a held row focus judges a scroller again on every change of its width", () => {
  const sizes = installResizeObserver();
  let restore = () => {};
  try {
    const view = draw(<KeptScrollers rowFocus="held" />);
    try {
      const box = view.container.firstElementChild;
      const code = view.container.querySelector("[data-code]");
      if (box === null || code === null) throw new Error("the box draws no code block");
      expect(keptState(view.container, ["[data-code]"])).toEqual([
        { label: null, role: null, tabIndex: "-1" },
      ]);
      restore = overflowing("[data-code]");
      sizes.resize(box);
      expect(
        keptState(view.container, ["[data-code]"]),
        "a code block that came to overflow as the box narrowed has no tab stop"
      ).toEqual([{ label: SCROLLER_LABELS.code, role: "region", tabIndex: "0" }]);
      restore();
      restore = () => {};
      sizes.resize(code);
      expect(
        keptState(view.container, ["[data-code]"]),
        "a code block that came to fit as its width changed keeps its tab stop"
      ).toEqual([{ label: null, role: null, tabIndex: "-1" }]);
    } finally {
      view.unmount();
    }
    expect(sizes.live(), "the size observer outlived the box").toBe(0);
  } finally {
    restore();
    sizes.restore();
  }
});

test("useOutOfTabOrder with a held row focus watches each scroller once, and lets go of one that leaves the box", async () => {
  const sizes = installResizeObserver();
  const unobserve = spyOn(ResizeObserver.prototype, "unobserve");
  try {
    const view = draw(<KeptScrollers rowFocus="held" />);
    try {
      const box = view.container.firstElementChild;
      const other = view.container.querySelector("[data-other]");
      if (box === null || other === null) throw new Error("the box draws no other scroller");
      const markOf = (target: Element) =>
        target === box ? "box" : (KEPT_SCROLLERS.find((mark) => target.matches(mark)) ?? "?");
      sizes.resize(box);
      expect(sizes.observed().map(markOf), "a second pass watched a scroller again").toEqual([
        "box",
        ...KEPT_SCROLLERS,
      ]);
      act(() => {
        other.remove();
      });
      await waitFor(() => {
        expect(
          unobserve.mock.calls.map(([target]) => markOf(target)),
          "the scroller that left the box is still watched"
        ).toEqual(["[data-other]"]);
      });
      sizes.resize(box);
      expect(
        unobserve.mock.calls.map(([target]) => markOf(target)),
        "a scroller was let go twice, or one in the box was"
      ).toEqual(["[data-other]"]);
    } finally {
      view.unmount();
    }
  } finally {
    unobserve.mockRestore();
    sizes.restore();
  }
});

test("useOutOfTabOrder takes every kept scroller out of the tab order, unnamed, once the row focus leaves held", () => {
  const restore = overflowKept();
  const view = draw(<KeptScrollers rowFocus="held" />);
  try {
    expect(keptState(view.container, KEPT_SCROLLERS).map((state) => state.tabIndex)).toEqual([
      "0",
      "0",
      "0",
      "0",
    ]);
    view.redraw(<KeptScrollers rowFocus="elsewhere" />);
    expect(keptState(view.container, KEPT_SCROLLERS)).toEqual(
      KEPT_SCROLLERS.map(() => ({ label: null, role: null, tabIndex: "-1" }))
    );
  } finally {
    view.unmount();
    restore();
  }
});

test("useOutOfTabOrder marks each kept scroller with data-kept-scroller, and no scroller once the row focus leaves held", () => {
  const restore = overflowKept();
  const view = draw(<KeptScrollers rowFocus="held" />);
  try {
    expect(
      KEPT_SCROLLERS.map((selector) =>
        view.container.querySelector(selector)?.getAttribute("data-kept-scroller")
      )
    ).toEqual(["", "", "", ""]);
    expect(view.container.querySelectorAll("[data-kept-scroller]")).toHaveLength(4);
    view.redraw(<KeptScrollers rowFocus="elsewhere" />);
    expect(view.container.querySelectorAll("[data-kept-scroller]")).toHaveLength(0);
  } finally {
    view.unmount();
    restore();
  }
});
