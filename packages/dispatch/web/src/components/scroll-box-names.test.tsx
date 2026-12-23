import { beforeAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { type ReactNode, useRef } from "react";
import { MemoryRouter } from "react-router-dom";

import { codeHighlightsSettled } from "../__tests__/code-highlights";
import { displayTree } from "../__tests__/display-trees";
import { installResizeObserver } from "../__tests__/scroll-box";
import type { DisplayTree } from "../api/types";
import { RowText, useOutOfTabOrder } from "../features/issue-page/RowText";
import { overflowing, wordsScrollSheet } from "../features/issue-page/words-scroll-fixtures";
import { MarkdownBody } from "../features/refs/MarkdownBody";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { ReferenceNamesProvider } from "../features/refs/reference-names";
import { WHOLE_TEXT } from "../features/refs/task-comments";
import { PARKED_SCROLLER, type RowFocus, useNamedScrollers } from "./scroll-box-names";
import { SCROLLER_LABELS } from "./scroller-labels";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function wrap(ui: ReactNode): ReactNode {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReferenceNamesProvider>{ui}</ReferenceNamesProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
}
interface ScrollerReading {
  readonly kept: boolean;
  readonly label: string | null;
  readonly role: string | null;
  readonly tabIndex: string | null;
}

function readScroller(element: Element | null): ScrollerReading {
  if (element === null) throw new Error("expected scroller element to exist");
  return {
    kept: element.hasAttribute("data-kept-scroller"),
    label: element.getAttribute("aria-label"),
    role: element.getAttribute("role"),
    tabIndex: element.getAttribute("tabindex"),
  };
}

function NamedBox({ enabled = true }: { readonly enabled?: boolean }): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  useNamedScrollers(box, { enabled });
  return (
    <div ref={box}>
      <pre data-code="" style={{ overflowX: "auto" }}>
        long line of code
      </pre>
      <table data-table="" style={{ overflowX: "auto" }}>
        <tbody>
          <tr>
            <td>cell</td>
          </tr>
        </tbody>
      </table>
      <div className="dispatch-mermaid-preview" data-diagram="" style={{ overflowX: "auto" }} />
      <div data-other="" style={{ overflowX: "auto" }}>
        other overflowing content
      </div>
    </div>
  );
}

test("useNamedScrollers names overflowing scrollers without writing tabindex or data-kept-scroller, and restores on fit or resize", async () => {
  const sizes = installResizeObserver();
  let restore = overflowing("[data-code], [data-table], [data-diagram], [data-other]");
  try {
    const view = render(<NamedBox />);
    try {
      await act(async () => {});
      expect(readScroller(view.container.querySelector("[data-code]"))).toEqual({
        kept: false,
        label: SCROLLER_LABELS.code,
        role: "region",
        tabIndex: null,
      });
      expect(readScroller(view.container.querySelector("[data-table]"))).toEqual({
        kept: false,
        label: SCROLLER_LABELS.table,
        role: null,
        tabIndex: null,
      });
      expect(readScroller(view.container.querySelector("[data-diagram]"))).toEqual({
        kept: false,
        label: SCROLLER_LABELS.diagram,
        role: "region",
        tabIndex: null,
      });
      expect(readScroller(view.container.querySelector("[data-other]"))).toEqual({
        kept: false,
        label: SCROLLER_LABELS.content,
        role: "region",
        tabIndex: null,
      });

      restore();
      restore = () => {};
      const box = view.container.firstElementChild;
      if (box === null) throw new Error("box missing");
      sizes.resize(box);
      for (const selector of ["[data-code]", "[data-table]", "[data-diagram]", "[data-other]"]) {
        expect(readScroller(view.container.querySelector(selector)), selector).toEqual({
          kept: false,
          label: null,
          role: null,
          tabIndex: null,
        });
      }
    } finally {
      view.unmount();
    }
    expect(sizes.live()).toBe(0);
  } finally {
    restore();
    sizes.restore();
  }
});

test("useNamedScrollers gives a selfOnly box the name it is handed, in place of the shared rule's", async () => {
  const restore = overflowing("[data-box]");
  function SelfBox(): ReactNode {
    const box = useRef<HTMLPreElement>(null);
    useNamedScrollers(box, { name: "Session data", selfOnly: true });
    return (
      <pre data-box="" ref={box} style={{ overflowY: "auto" }}>
        data taller than its box
      </pre>
    );
  }
  const view = render(<SelfBox />);
  try {
    await act(async () => {});
    expect(readScroller(view.container.querySelector("[data-box]"))).toEqual({
      kept: false,
      label: "Session data",
      role: "region",
      tabIndex: null,
    });
  } finally {
    view.unmount();
    restore();
  }
});

test("useOutOfTabOrder with out=false names overflowing scrollers without moving any control's tabIndex", async () => {
  const restore = overflowing("[data-code], [data-table]");
  function OpenBox(): ReactNode {
    const box = useRef<HTMLDivElement>(null);
    useOutOfTabOrder(box, false);
    return (
      <div ref={box}>
        <a data-link="" href="/issues/CORE-1">
          CORE-1
        </a>
        <pre data-code="" style={{ overflowX: "auto" }}>
          wide code
        </pre>
        <table data-table="" style={{ overflowX: "auto" }}>
          <tbody>
            <tr>
              <td>cell</td>
            </tr>
          </tbody>
        </table>
      </div>
    );
  }
  const view = render(<OpenBox />);
  try {
    await act(async () => {});
    expect(view.container.querySelector("[data-link]")?.hasAttribute("tabindex")).toBe(false);
    expect(readScroller(view.container.querySelector("[data-code]"))).toEqual({
      kept: false,
      label: SCROLLER_LABELS.code,
      role: "region",
      tabIndex: null,
    });
    expect(readScroller(view.container.querySelector("[data-table]"))).toEqual({
      kept: false,
      label: SCROLLER_LABELS.table,
      role: null,
      tabIndex: null,
    });
  } finally {
    view.unmount();
    restore();
  }
});

test("RowText keeps a focused row's scrollers as named Tab stops and takes an unfocused row's out of the tab order", async () => {
  const sheet = wordsScrollSheet();
  document.head.append(sheet);
  const restore = overflowing("[data-node-words] pre, [data-node-words] table");
  const markdown = "```sh\nlong command\n```\n\n| a | b |\n| - | - |\n| 1 | 2 |\n";
  const tree = displayTree(markdown);
  const view = render(
    wrap(
      <div data-node-words="">
        <RowText focused={false} markdown={markdown} tabStops={false} tree={tree} />
      </div>
    )
  );
  try {
    await waitFor(() => {
      expect(view.container.querySelector("[data-node-words] pre")).not.toBeNull();
    });
    await codeHighlightsSettled(view.container);
    const pre = view.container.querySelector("[data-node-words] pre");
    const table = view.container.querySelector("[data-node-words] table");
    expect(readScroller(pre)).toEqual({ kept: false, label: null, role: null, tabIndex: "-1" });
    expect(readScroller(table)).toEqual({ kept: false, label: null, role: null, tabIndex: "-1" });

    view.rerender(
      wrap(
        <div data-node-words="">
          <RowText focused markdown={markdown} tabStops={false} tree={tree} />
        </div>
      )
    );
    expect(readScroller(pre)).toEqual({
      kept: true,
      label: SCROLLER_LABELS.code,
      role: "region",
      tabIndex: "0",
    });
    expect(readScroller(table)).toEqual({
      kept: true,
      label: SCROLLER_LABELS.table,
      role: null,
      tabIndex: "0",
    });

    view.rerender(
      wrap(
        <div data-node-words="">
          <RowText focused={false} markdown={markdown} tabStops={false} tree={tree} />
        </div>
      )
    );
    expect(readScroller(pre)).toEqual({ kept: false, label: null, role: null, tabIndex: "-1" });
    expect(readScroller(table)).toEqual({ kept: false, label: null, role: null, tabIndex: "-1" });
  } finally {
    view.unmount();
    restore();
    sheet.remove();
  }
});

function ManagedBody({
  markdown,
  rowFocus,
  tree,
}: {
  readonly markdown: string;
  readonly rowFocus: RowFocus;
  readonly tree: DisplayTree | undefined;
}): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  useOutOfTabOrder(box, true, { rowFocus });
  return (
    <div data-node-words="" ref={box}>
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={markdown}
        surface="node-row-words"
        tree={tree}
      />
    </div>
  );
}

test("a MarkdownBody that names its own scrollers yields them to the useOutOfTabOrder around it, whether its row holds the focus or not", async () => {
  const sheet = wordsScrollSheet();
  document.head.append(sheet);
  const restore = overflowing("[data-node-words] pre, [data-node-words] table");
  const markdown = "```sh\nlong command\n```\n\n| a | b |\n| - | - |\n| 1 | 2 |\n";
  const tree = displayTree(markdown);
  const draw = (rowFocus: RowFocus): ReactNode =>
    wrap(<ManagedBody markdown={markdown} rowFocus={rowFocus} tree={tree} />);
  const view = render(draw("elsewhere"));
  try {
    await waitFor(() => {
      expect(view.container.querySelector("[data-node-words] pre")).not.toBeNull();
    });
    await codeHighlightsSettled(view.container);
    const pre = view.container.querySelector("[data-node-words] pre");
    const table = view.container.querySelector("[data-node-words] table");
    expect(readScroller(pre)).toEqual({ kept: false, label: null, role: null, tabIndex: "-1" });
    expect(readScroller(table)).toEqual({ kept: false, label: null, role: null, tabIndex: "-1" });

    view.rerender(draw("held"));
    await act(async () => {});
    expect(readScroller(pre)).toEqual({
      kept: true,
      label: SCROLLER_LABELS.code,
      role: "region",
      tabIndex: "0",
    });
    expect(readScroller(table)).toEqual({
      kept: true,
      label: SCROLLER_LABELS.table,
      role: null,
      tabIndex: "0",
    });

    view.rerender(draw("elsewhere"));
    await act(async () => {});
    expect(readScroller(pre)).toEqual({ kept: false, label: null, role: null, tabIndex: "-1" });
    expect(readScroller(table)).toEqual({ kept: false, label: null, role: null, tabIndex: "-1" });
  } finally {
    view.unmount();
    restore();
    sheet.remove();
  }
});

test("an outer watcher never touches ProseMirror DOM, while a MarkdownBody in an ask footer names its own scrollers", async () => {
  const restore = overflowing("table, pre");
  const markdown = "```text\nvery long answer command\n```\n";
  const tree = displayTree(markdown);
  function EditorShell(): ReactNode {
    const outer = useRef<HTMLDivElement>(null);
    useNamedScrollers(outer);
    return (
      <div ref={outer}>
        <div className="ProseMirror">
          <table data-pm-table="" style={{ overflowX: "auto" }}>
            <tbody>
              <tr>
                <td>editor table</td>
              </tr>
            </tbody>
          </table>
          <div contentEditable={false} data-dispatch-ask-footer="">
            <div data-node-words="">
              <MarkdownBody
                taskComments={WHOLE_TEXT}
                markdown={markdown}
                surface="answered-ask"
                tree={tree}
              />
            </div>
          </div>
        </div>
      </div>
    );
  }
  const sheet = wordsScrollSheet();
  document.head.append(sheet);
  const view = render(wrap(<EditorShell />));
  try {
    await waitFor(() => {
      expect(view.container.querySelector("[data-dispatch-ask-footer] pre")).not.toBeNull();
    });
    expect(readScroller(view.container.querySelector("[data-pm-table]"))).toEqual({
      kept: false,
      label: null,
      role: null,
      tabIndex: null,
    });
    const footerPre = view.container.querySelector("[data-dispatch-ask-footer] pre");
    await act(async () => {});
    expect(readScroller(footerPre)).toEqual({
      kept: false,
      label: SCROLLER_LABELS.code,
      role: "region",
      tabIndex: null,
    });
  } finally {
    view.unmount();
    restore();
    sheet.remove();
  }
});

function isParked(element: Element | null): boolean {
  if (element === null) throw new Error("expected scroller element to exist");
  return element.hasAttribute(PARKED_SCROLLER);
}

test("a scroller held out for a row that does not hold the focus is marked parked, until the row holds the focus or the watcher ends", async () => {
  const sheet = wordsScrollSheet();
  document.head.append(sheet);
  const restore = overflowing("[data-node-words] pre, [data-node-words] table");
  const markdown = "```sh\nlong command\n```\n\n| a | b |\n| - | - |\n| 1 | 2 |\n";
  const tree = displayTree(markdown);
  const draw = (focused: boolean, tabStops = false): ReactNode =>
    wrap(
      <div data-node-words="">
        <RowText focused={focused} markdown={markdown} tabStops={tabStops} tree={tree} />
      </div>
    );
  const view = render(draw(false));
  try {
    await waitFor(() => {
      expect(view.container.querySelector("[data-node-words] pre")).not.toBeNull();
    });
    await codeHighlightsSettled(view.container);
    const pre = view.container.querySelector("[data-node-words] pre");
    const table = view.container.querySelector("[data-node-words] table");
    const parked = () => [isParked(pre), isParked(table)];
    expect(parked(), "a row that holds no focus does not park its scrollers").toEqual([true, true]);
    expect(readScroller(pre).tabIndex).toBe("-1");

    view.rerender(draw(true));
    expect(readScroller(pre).kept).toBe(true);
    expect(readScroller(table).kept).toBe(true);
    expect(parked(), "a kept scroller stays parked").toEqual([false, false]);

    view.rerender(draw(false));
    expect(parked(), "a scroller the row gave back is not parked again").toEqual([true, true]);

    view.rerender(draw(false, true));
    await act(async () => {});
    expect(parked(), "the watcher that ended left its mark").toEqual([false, false]);

    view.rerender(draw(false));
    expect(parked()).toEqual([true, true]);
    view.unmount();
    expect(parked(), "the unmounted watcher left its mark").toEqual([false, false]);
  } finally {
    view.unmount();
    restore();
    sheet.remove();
  }
});

test("a text drawn with no row focus wired to it takes its scrollers out of the tab order and parks none", async () => {
  const sheet = wordsScrollSheet();
  document.head.append(sheet);
  const restore = overflowing("[data-node-words] pre, [data-bare] pre");
  const markdown = "```sh\nlong command\n```\n";
  const tree = displayTree(markdown);
  function BareBox(): ReactNode {
    const box = useRef<HTMLDivElement>(null);
    useOutOfTabOrder(box, true);
    return (
      <div data-bare="" ref={box}>
        <pre style={{ overflowX: "auto" }}>wide code</pre>
      </div>
    );
  }
  const view = render(
    wrap(
      <>
        <div data-node-words="">
          <RowText markdown={markdown} tabStops={false} tree={tree} />
        </div>
        <BareBox />
      </>
    )
  );
  try {
    await waitFor(() => {
      expect(view.container.querySelector("[data-node-words] pre")).not.toBeNull();
    });
    await codeHighlightsSettled(view.container);
    for (const selector of ["[data-node-words] pre", "[data-bare] pre"]) {
      const pre = view.container.querySelector(selector);
      expect(readScroller(pre), selector).toEqual({
        kept: false,
        label: null,
        role: null,
        tabIndex: "-1",
      });
      expect(isParked(pre), `${selector} is parked`).toBe(false);
    }
  } finally {
    view.unmount();
    restore();
    sheet.remove();
  }
});

test("a parked scroller loses the mark where it stops scrolling", async () => {
  function ParkedPre({ scrolls, text }: { scrolls: boolean; text: string }): ReactNode {
    const box = useRef<HTMLDivElement>(null);
    useOutOfTabOrder(box, true, { rowFocus: "elsewhere" });
    return (
      <div ref={box}>
        <pre data-code="" style={{ overflowX: scrolls ? "auto" : "visible" }}>
          {text}
        </pre>
      </div>
    );
  }
  const restore = overflowing("[data-code]");
  const view = render(<ParkedPre scrolls text="wide code" />);
  try {
    const pre = view.container.querySelector("[data-code]");
    expect(isParked(pre)).toBe(true);
    view.rerender(<ParkedPre scrolls={false} text="short" />);
    await waitFor(() => expect(isParked(pre)).toBe(false));
  } finally {
    view.unmount();
    restore();
  }
});
