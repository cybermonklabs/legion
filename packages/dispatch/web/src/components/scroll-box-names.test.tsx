import { beforeAll, expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { type ReactNode, useRef } from "react";
import { MemoryRouter } from "react-router-dom";

import { codeHighlightsSettled } from "../__tests__/code-highlights";
import { displayTree } from "../__tests__/display-trees";
import { mockFirstScreen } from "../__tests__/first-screen-timing";
import { installResizeObserver } from "../__tests__/scroll-box";
import type { DisplayTree } from "../api/types";
import { RowText, useOutOfTabOrder } from "../features/issue-page/RowText";
import { overflowing, wordsScrollSheet } from "../features/issue-page/words-scroll-fixtures";
import { MarkdownBody } from "../features/refs/MarkdownBody";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { ReferenceNamesProvider } from "../features/refs/reference-names";
import { WHOLE_TEXT } from "../features/refs/task-comments";
import {
  beginNamedPress,
  drawInboxOpenResult,
  holdFirstScreenWithoutContent,
  identifyBrowserUser,
  observeBrowserTimings,
  startBrowserVisit,
} from "../lib/browser-timings";
import { inboxOpenPrefix } from "../lib/inbox-open-end";
import {
  InboxOpenGenerationContext,
  InboxOpenPaintScope,
  useInboxOpenElementTiming,
} from "../lib/inbox-open-paint";
import { type RowFocus, useNamedScrollers } from "./scroll-box-names";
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

function LabelledLog({ text }: { readonly text: string }): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  useNamedScrollers(box);
  const identifier = useInboxOpenElementTiming();
  return (
    <div ref={box}>
      <pre
        aria-label="Build log"
        data-log=""
        key={identifier}
        role="log"
        style={{ overflowX: "auto" }}
        {...{ elementtiming: identifier }}
      >
        {text}
      </pre>
    </div>
  );
}

const OWN_LOG: ScrollerReading = { kept: false, label: "Build log", role: "log", tabIndex: null };
const NAMED_CODE: ScrollerReading = {
  kept: false,
  label: SCROLLER_LABELS.code,
  role: "region",
  tabIndex: null,
};

test("a scroller with a name and role of its own gets them back once it fits, through an open, a reselection's paint and a live edit", async () => {
  const sizes = installResizeObserver();
  const main = document.createElement("main");
  main.id = "main-content";
  const screen = mockFirstScreen(main);
  const release = holdFirstScreenWithoutContent("inbox");
  const stops: (() => void)[] = [];
  let restore = overflowing("[data-log]");
  const ui = (generation: string, text: string) => (
    <InboxOpenGenerationContext value={generation}>
      <section id="inbox-pane">
        <div data-inbox-thread="thread-1">
          <InboxOpenPaintScope threadId="thread-1">
            <LabelledLog text={text} />
          </InboxOpenPaintScope>
        </div>
      </section>
    </InboxOpenGenerationContext>
  );
  const flush = () =>
    act(async () => {
      jest.advanceTimersByTime(1);
    });
  const log = () => main.querySelector("[data-log]");
  const box = () => log()?.parentElement ?? null;
  const fitThenOverflow = async (when: string) => {
    restore();
    sizes.resize(box() ?? undefined);
    await flush();
    expect(readScroller(log()), `${when}, fitting`).toEqual(OWN_LOG);
    restore = overflowing("[data-log]");
    sizes.resize(box() ?? undefined);
    await flush();
    expect(readScroller(log()), `${when}, overflowing`).toEqual(NAMED_CODE);
  };
  screen.observe("/", observeBrowserTimings);
  startBrowserVisit("/", "/", "inbox", undefined);
  const view = render(ui("1", "first line"), { container: main });
  try {
    await flush();
    expect(readScroller(log())).toEqual(NAMED_CODE);
    await fitThenOverflow("first drawn");

    screen.now.mockReturnValue(100);
    const timed = beginNamedPress("dispatch.inbox.open", {
      isTrusted: true,
      target: main,
      timeStamp: 100,
      type: "click",
    });
    if (timed?.name !== "dispatch.inbox.open") throw new Error("The open was not timed");
    act(() => {
      const stop = drawInboxOpenResult(
        timed,
        '#inbox-pane [data-inbox-thread="thread-1"]',
        () => true,
        () => false,
        inboxOpenPrefix("1", "thread-1")
      );
      if (stop !== undefined) stops.push(stop);
    });
    await flush();
    expect(readScroller(log()), "through an open").toEqual(NAMED_CODE);
    await fitThenOverflow("through an open");

    const before = log();
    view.rerender(ui("2", "first line"));
    await flush();
    expect(log() === before, "a reselection builds the log again").toBe(false);
    expect(readScroller(log()), "after a reselection's paint").toEqual(NAMED_CODE);
    await fitThenOverflow("after a reselection's paint");

    view.rerender(ui("2", "first line\nsecond line"));
    await flush();
    expect(readScroller(log()), "after a live edit").toEqual(NAMED_CODE);
    await fitThenOverflow("after a live edit");
  } finally {
    for (const stop of stops) stop();
    view.unmount();
    restore();
    release();
    identifyBrowserUser(undefined);
    screen.restore();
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
