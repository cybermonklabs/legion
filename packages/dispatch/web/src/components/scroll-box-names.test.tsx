import { beforeAll, expect, test } from "bun:test";
import type { DisplayTree } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { type ReactNode, useRef } from "react";
import { MemoryRouter } from "react-router-dom";
import { codeHighlightsSettled } from "../__tests__/code-highlights";
import { displayTree } from "../__tests__/display-trees";
import { installResizeObserver, layOutScrollBox } from "../__tests__/scroll-box";
import { RowText, useOutOfTabOrder } from "../features/issue-page/RowText";
import { overflowing, wordsScrollSheet } from "../features/issue-page/words-scroll-fixtures";
import { MarkdownBody } from "../features/refs/MarkdownBody";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { ReferenceNamesProvider } from "../features/refs/reference-names";
import { WHOLE_TEXT } from "../features/refs/task-comments";
import { type RowFocus, updateRowTableOverflow, useNamedScrollers } from "./scroll-box-names";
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

test("the Markdown frame's scroll box is named once and its inner table never becomes a Tab stop", async () => {
  function FramedTable(): ReactNode {
    const box = useRef<HTMLDivElement>(null);
    useOutOfTabOrder(box, true, { rowFocus: "held" });
    return (
      <div ref={box}>
        <div data-markdown-table-scroll="">
          <table style={{ overflowX: "auto" }}>
            <tbody>
              <tr>
                <td>wide cell</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>
    );
  }
  const sheet = document.createElement("style");
  sheet.textContent = "[data-markdown-table-scroll] { overflow-x: auto }";
  document.head.append(sheet);
  const restore = overflowing("[data-markdown-table-scroll], [data-markdown-table-scroll] table");
  const view = render(<FramedTable />);
  try {
    const scroller = view.container.querySelector<HTMLElement>("[data-markdown-table-scroll]");
    if (scroller === null) throw new Error("the row draws no table scroll box");
    expect(readScroller(scroller)).toEqual({
      kept: false,
      label: null,
      role: null,
      tabIndex: "-1",
    });
    expect(updateRowTableOverflow(scroller, true)).toBe(true);
    expect(readScroller(scroller)).toEqual({
      kept: true,
      label: "Table, scrolls sideways",
      role: "region",
      tabIndex: "0",
    });
    expect(view.container.querySelector("table")?.hasAttribute("data-kept-scroller")).toBe(false);
    expect(view.container.querySelector("table")?.hasAttribute("aria-label")).toBe(false);
    expect(view.container.querySelector("table")?.hasAttribute("tabindex")).toBe(false);
    expect(updateRowTableOverflow(scroller, false)).toBe(true);
    expect(readScroller(scroller)).toEqual({
      kept: false,
      label: null,
      role: null,
      tabIndex: "-1",
    });
  } finally {
    view.unmount();
    restore();
    sheet.remove();
  }
});

test("the name-only observer leaves a Markdown frame's scroll box to the frame", async () => {
  function FramedTable(): ReactNode {
    const box = useRef<HTMLDivElement>(null);
    useNamedScrollers(box);
    return (
      <div ref={box}>
        <div data-markdown-table-scroll="" style={{ overflowX: "auto" }}>
          <table>
            <tbody>
              <tr>
                <td>wide cell</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>
    );
  }
  const restore = overflowing("[data-markdown-table-scroll]");
  const view = render(<FramedTable />);
  try {
    await act(async () => {});
    expect(readScroller(view.container.querySelector("[data-markdown-table-scroll]"))).toEqual({
      kept: false,
      label: null,
      role: null,
      tabIndex: null,
    });
  } finally {
    view.unmount();
    restore();
  }
});

test("a post table names one scroll stop only after its observed layout overflows", async () => {
  const sizes = installResizeObserver();
  const markdown = "| Check | Words |\n| - | - |\n| cache | A long note |";
  const view = render(
    wrap(
      <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={displayTree(markdown)} />
    )
  );
  try {
    const table = await waitFor(() => {
      const one = view.container.querySelector("table");
      if (one === null) throw new Error("the post has no table");
      return one;
    });
    const scroller = table.closest<HTMLElement>("[data-markdown-table-scroll]");
    if (scroller === null) throw new Error("the post has no table scroll box");
    const fitting = { kept: false, label: null, role: null, tabIndex: null };
    expect(readScroller(scroller)).toEqual(fitting);
    expect(sizes.observed()).toContain(scroller);
    expect(sizes.observed()).toContain(table);

    const root = scroller.closest<HTMLElement>(".dispatch-markdown");
    if (root === null) throw new Error("the post has no Markdown root");
    const named = { kept: false, label: "Table, scrolls sideways", role: "region", tabIndex: "0" };

    const box = { client: 150, scroll: 210 };
    layOutScrollBox(scroller, box);
    sizes.resize(table);
    expect(readScroller(scroller)).toEqual(named);
    expect(table.hasAttribute("tabindex")).toBe(false);
    sizes.resize(root);
    expect(readScroller(scroller), "a root resize while the table overflows").toEqual(named);

    box.scroll = box.client;
    sizes.resize(scroller);
    expect(readScroller(scroller)).toEqual(fitting);
    sizes.resize(root);
    expect(readScroller(scroller), "a root resize after the table fits").toEqual(fitting);
    view.unmount();
    expect(sizes.live()).toBe(0);
  } finally {
    view.unmount();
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
  const sizes = installResizeObserver();
  const restore = overflowing(
    "[data-node-words] pre, [data-node-words] [data-markdown-table-scroll]"
  );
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
    const scrollBox = view.container.querySelector(
      "[data-node-words] [data-markdown-table-scroll]"
    );
    if (scrollBox === null) throw new Error("the row draws no table scroll box");
    sizes.resize(scrollBox);
    expect(readScroller(pre)).toEqual({ kept: false, label: null, role: null, tabIndex: "-1" });
    expect(readScroller(scrollBox)).toEqual({
      kept: false,
      label: null,
      role: null,
      tabIndex: "-1",
    });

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
    expect(readScroller(scrollBox)).toEqual({
      kept: true,
      label: SCROLLER_LABELS.table,
      role: "region",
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
    expect(readScroller(scrollBox)).toEqual({
      kept: false,
      label: null,
      role: null,
      tabIndex: "-1",
    });
  } finally {
    view.unmount();
    sizes.restore();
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
  const sizes = installResizeObserver();
  const restore = overflowing(
    "[data-node-words] pre, [data-node-words] [data-markdown-table-scroll]"
  );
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
    const scrollBox = view.container.querySelector(
      "[data-node-words] [data-markdown-table-scroll]"
    );
    if (scrollBox === null) throw new Error("the row draws no table scroll box");
    sizes.resize(scrollBox);
    expect(readScroller(pre)).toEqual({ kept: false, label: null, role: null, tabIndex: "-1" });
    expect(readScroller(scrollBox)).toEqual({
      kept: false,
      label: null,
      role: null,
      tabIndex: "-1",
    });

    view.rerender(draw("held"));
    await act(async () => {});
    expect(readScroller(pre)).toEqual({
      kept: true,
      label: SCROLLER_LABELS.code,
      role: "region",
      tabIndex: "0",
    });
    expect(readScroller(scrollBox)).toEqual({
      kept: true,
      label: SCROLLER_LABELS.table,
      role: "region",
      tabIndex: "0",
    });

    view.rerender(draw("elsewhere"));
    await act(async () => {});
    expect(readScroller(pre)).toEqual({ kept: false, label: null, role: null, tabIndex: "-1" });
    expect(readScroller(scrollBox)).toEqual({
      kept: false,
      label: null,
      role: null,
      tabIndex: "-1",
    });
  } finally {
    view.unmount();
    sizes.restore();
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
