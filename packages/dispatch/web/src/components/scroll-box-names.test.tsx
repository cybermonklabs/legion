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
import { drawCodeHighlights } from "../features/refs/code-highlighting";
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
import {
  observeScrollers,
  PARKED_SCROLLER,
  type RowFocus,
  useNamedScrollers,
} from "./scroll-box-names";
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
      // A body's scrollers are named in the microtask after the commit that draws it.
      await act(async () => {});
      expect(readScroller(view.container.querySelector("[data-code]"))).toEqual({
        kept: false,
        label: SCROLLER_LABELS.code,
        role: "region",
        tabIndex: null,
      });
      // A <table> keeps its native table role and takes only the name.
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

      // Content comes to fit when resized: every name and role goes back.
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

/** A scroller with a name and role of its own, drawn by React as a part of the selected result:
 *  its element is keyed by the part's identifier, so a selection under a new generation builds it
 *  again, and `text` changes in place, as a live edit's does. */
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
  // The page's clock is held, so every wait runs its timers one step at a time.
  const flush = () =>
    act(async () => {
      jest.advanceTimersByTime(1);
    });
  const log = () => main.querySelector("[data-log]");
  const box = () => log()?.parentElement ?? null;
  /** Lets the log fit and reads its name and role given back, then runs it past its box again
   *  and reads it named. */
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
        false,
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

/** A box of words its owner drew outside React, as the Markdown painter does, watched by the
 *  shared rule: a shell code block the highlighter colours, drawn with `own` as its name, if any. */
function paintedBox(own: string | undefined): HTMLElement {
  const box = document.createElement("div");
  const pre = document.createElement("pre");
  pre.setAttribute("data-code", "");
  pre.setAttribute("data-language", "sh");
  pre.style.overflowX = "auto";
  if (own !== undefined) {
    pre.setAttribute("aria-label", own);
    pre.setAttribute("role", "figure");
  }
  const code = document.createElement("code");
  code.setAttribute("data-language", "sh");
  code.append("echo a long line of code");
  pre.append(code);
  box.append(pre);
  document.body.append(box);
  return box;
}

// The highlighter colours a named code block in a deep copy of it (`drawCodeHighlights`), which
// carries the watcher's name and takes the block's place. The copy gives back what the block had
// of its own, as the block itself does: whether it lands while it still runs past its box, and
// the watcher names it before giving it back, or once it fits, and the watcher gives it back at
// its first sight of it.
test.each([
  {
    lands: "overflowing",
    name: "a name and role of its own",
    own: "Install steps",
    given: "figure",
  },
  { lands: "overflowing", name: "none of its own", own: undefined, given: null },
  { lands: "fitting", name: "a name and role of its own", own: "Install steps", given: "figure" },
  { lands: "fitting", name: "none of its own", own: undefined, given: null },
])(
  "the highlighter's copy of a named code block with $name, landing $lands, gives back what the block had once it fits",
  async ({ given, lands, own }) => {
    const sizes = installResizeObserver();
    let restore = overflowing("[data-code]");
    const box = paintedBox(own);
    const stop = observeScrollers(box, { mode: "name-only" });
    let cancel = () => {};
    try {
      await act(async () => {});
      const block = box.querySelector("[data-code]");
      if (!(block instanceof HTMLElement)) throw new Error("block missing");
      expect(readScroller(block)).toEqual(NAMED_CODE);

      if (lands === "fitting") {
        restore();
        restore = () => {};
      }
      cancel = drawCodeHighlights(box);
      await codeHighlightsSettled(box);
      const colored = box.querySelector("[data-code]");
      if (!(colored instanceof HTMLElement)) throw new Error("copy missing");
      expect(colored === block, "the highlighter put a copy in the block's place").toBe(false);

      if (lands === "overflowing") {
        await waitFor(() => expect(readScroller(colored)).toEqual(NAMED_CODE));
        restore();
        restore = () => {};
        sizes.resize(box);
      }
      await waitFor(() =>
        expect(readScroller(colored)).toEqual({
          kept: false,
          label: own ?? null,
          role: given,
          tabIndex: null,
        })
      );
    } finally {
      cancel();
      stop();
      box.remove();
      restore();
      sizes.restore();
    }
  }
);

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
    // Unfocused outline row: useOutOfTabOrder takes both out of tab order and leaves both unnamed;
    // MarkdownBody must not override that with a name or role.
    expect(readScroller(pre)).toEqual({ kept: false, label: null, role: null, tabIndex: "-1" });
    expect(readScroller(table)).toEqual({ kept: false, label: null, role: null, tabIndex: "-1" });

    // Focused outline row: useOutOfTabOrder keeps and names both with data-kept-scroller.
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

    // Losing focus restores unnamed + tabindex="-1".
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

/** A box that `useOutOfTabOrder` manages around a `MarkdownBody` that names its own scrollers
 *  (`namesScrollers` at its default), so two watchers hold the same subtree: the arrangement of
 *  a row's words wherever a block body is drawn inside a box the row manages, as `NodeOptions` and
 *  `AnswerChoices` (`NodeRow.tsx`) draw their options. */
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
    // The body's own watcher runs in a microtask after it paints, and the highlighter colours the
    // `code` inside the block's own `pre` when it answers: wait for both, so a body that took a
    // scroller from the box would show here.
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
    // The outer watcher must never write attributes into ProseMirror-managed DOM.
    expect(readScroller(view.container.querySelector("[data-pm-table]"))).toEqual({
      kept: false,
      label: null,
      role: null,
      tabIndex: null,
    });
    // The MarkdownBody portaled into the ask footer names its own overflowing code block.
    const footerPre = view.container.querySelector("[data-dispatch-ask-footer] pre");
    // The body's scrollers are named in the microtask after the commit or the mutation that
    // draws them.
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

/** Whether `element` carries the mark of a scroller held out of the tab order for its row's keys
 *  (`PARKED_SCROLLER`). */
function isParked(element: Element | null): boolean {
  if (element === null) throw new Error("expected scroller element to exist");
  return element.hasAttribute(PARKED_SCROLLER);
}

// A scroller a row holds out of the tab order while the row's keys can give it back (the row
// passes its focus to its text, and the scroller becomes a kept stop once the row holds it) is
// marked, so a reader of the page can tell it from a scroller nothing brings back. The mark goes
// where the scroller is kept, and where its watcher ends.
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

    // The row takes the focus: both are kept, and no longer parked.
    view.rerender(draw(true));
    expect(readScroller(pre).kept).toBe(true);
    expect(readScroller(table).kept).toBe(true);
    expect(parked(), "a kept scroller stays parked").toEqual([false, false]);

    view.rerender(draw(false));
    expect(parked(), "a scroller the row gave back is not parked again").toEqual([true, true]);

    // The text is drawn with tab stops: the watcher that held its scrollers out ends.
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

// A text drawn with no row focus wired to it has no keys that bring a scroller back: its scrollers
// are out of the tab order and carry no mark, whether it is a `RowText` or the hook alone.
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
    // The words change, which the watcher reads as a pass; the box no longer scrolls.
    view.rerender(<ParkedPre scrolls={false} text="short" />);
    await waitFor(() => expect(isParked(pre)).toBe(false));
  } finally {
    view.unmount();
    restore();
  }
});
