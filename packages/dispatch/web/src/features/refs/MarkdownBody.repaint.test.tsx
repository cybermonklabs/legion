import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { GitHubSnippetRead } from "@legion/contracts";
import { OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, waitFor } from "@testing-library/react";
import { type Window as HappyDOMWindow, PropertySymbol } from "happy-dom";
import { type ReactNode, useCallback, useLayoutEffect, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import { inboxOpenPrefix } from "../../lib/inbox-open-end";
import { InboxOpenGenerationContext, InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { TextAskBlockCard } from "../doc/AskBlockCard";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import * as readersPlace from "../doc/readers-place";
import type { AskBlockHost } from "../doc/typed-block-drawing";
import { answeredAsk, thread } from "../inbox/ask-card-fixture";
import * as codeHighlighting from "./code-highlighting";
import { resetCodeHighlighting } from "./code-highlighting";
import { drawnSources } from "./drawn-sources";
import { invalidateGitHubSnippets } from "./github-snippets";
import { MarkdownBody } from "./MarkdownBody";
import { TextAskCard } from "./markdown-cards";
import { warmMarkdownRenderer } from "./markdown-engine";
import { resetMermaidDiagrams } from "./mermaid-diagrams";
import {
  AddOnWorker,
  described,
  type PageTasks,
  pageTasks,
  paintedHolders,
  recordMutations,
  timedInboxOpens,
  watchPaint,
} from "./painted-holders-fixture";
import { installFakeParseWorker, restoreParseWorker } from "./parse-worker-fixture";
import { opensForAttach } from "./reconcile-markdown";
import { type TaskCommentScope, WHOLE_TEXT } from "./task-comments";
import { ATTACH_BATCH } from "./useRenderedMarkdown";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function canonical(node: Node): string {
  node = drawnSources.get(node) ?? node;
  if (node.nodeType === Node.TEXT_NODE) return JSON.stringify(node.nodeValue);
  if (!(node instanceof Element)) return "";
  // Plain Markdown gets generated block IDs. Element Timing is instrumentation, not authored DOM.
  const attributes = Array.from(node.attributes)
    .filter(({ name }) => name !== BLOCK_ID_ATTRIBUTE && name !== "elementtiming")
    .map(({ name, value }) => `${name}=${JSON.stringify(value)}`)
    .sort();
  const children = Array.from(node.childNodes, canonical).join("");
  return `<${node.nodeName} ${attributes.join(" ")}>${children}</${node.nodeName}>`;
}

function snapshot(root: Element): string {
  const boxes = Array.from(
    root.querySelectorAll("input"),
    (box) => `${box.checked}/${box.disabled}`
  );
  return `${Array.from(root.childNodes, canonical).join("\n")}\n#checked ${boxes.join(",")}`;
}

function elementsBySignature(body: Element): Map<string, Set<Element>> {
  const groups = new Map<string, Set<Element>>();
  function visit(node: Node, parent: string, inheritedLanguage: string): void {
    // Compare authored DOM, not worker-dependent clones or generated token spans.
    const element = drawnSources.get(node) ?? node;
    if (!(element instanceof Element)) return;
    const language = element.getAttribute("data-language") ?? inheritedLanguage;
    const key = `${parent}|${element.tagName}|${language}|${element.textContent}`;
    const copies = groups.get(key);
    if (copies === undefined) groups.set(key, new Set([element]));
    else copies.add(element);
    for (const child of element.children) visit(child, element.tagName, language);
  }
  for (const child of body.children) visit(child, body.tagName, "");
  return groups;
}

/** For each signature, keep as many original nodes as still have matching copies.
 * A node reused for a different signature does not count. */
function lostNodes(initial: Map<string, Set<Element>>, body: Element): string[] {
  const final = elementsBySignature(body);
  const lost: string[] = [];
  for (const [key, originals] of initial) {
    const copies = final.get(key);
    if (copies === undefined) continue;
    const required = Math.min(originals.size, copies.size);
    let kept = 0;
    for (const copy of copies) {
      if (originals.has(copy)) kept += 1;
    }
    if (kept < required) lost.push(`${required - kept} of ${key.slice(0, 120)}`);
  }
  return lost;
}

interface PaintProps {
  markdown: string;
  onRendered: () => void;
  preservePaintedNodes?: boolean;
  taskComments: TaskCommentScope;
}

type PaintBody = (props: PaintProps) => ReactNode;

function mountPaint(
  markdown: string,
  Body: PaintBody,
  paint?: Pick<PaintProps, "preservePaintedNodes">
) {
  let completed = 0;
  const onRendered = (): void => {
    completed += 1;
  };
  const props = { onRendered, taskComments: WHOLE_TEXT, ...paint };
  const view = renderWithQueries(<Body markdown={markdown} {...props} />);
  const body = view.container.querySelector(".dispatch-markdown");
  if (!(body instanceof HTMLElement)) {
    view.unmount();
    throw new Error("MarkdownBody did not mount a paint target.");
  }
  return {
    body,
    rerender(next: string): number {
      const before = completed;
      view.rerender(<Body markdown={next} {...props} />);
      return before;
    },
    waitForPaint(after: number) {
      return waitFor(
        () => {
          expect(completed).toBeGreaterThan(after);
          // An earlier sliced paint can finish while the last requested frame is still owed.
          expect(body).not.toHaveAttribute("data-markdown-pending");
        },
        { container: body }
      );
    },
    unmount: view.unmount,
  };
}

async function freshPaint(markdown: string, Body: PaintBody): Promise<string> {
  const view = mountPaint(markdown, Body);
  try {
    await view.waitForPaint(0);
    return snapshot(view.body);
  } finally {
    view.unmount();
  }
}

// Large lists cross the 500-node sliced-paint threshold but stay under the parse worker's
// 2,000-character threshold.
const list = (n: number, change?: number) =>
  Array.from({ length: n }, (_, i) => `- ${i.toString(36)}${i === change ? "!" : ""}`).join("\n");

for (const preservePaintedNodes of [false, true]) {
  for (const initiallyFolded of [true, false]) {
    test(`a ${preservePaintedNodes ? "preserving" : "replacing"} Markdown paint ${initiallyFolded ? "inside a fold" : "folded between batches"} reads no hidden boxes and pays layout again when visible`, async () => {
      let foldedDuringPaint = false;
      let visibleLayouts = 0;
      let hiddenReads = 0;
      const originalBox = Element.prototype.getBoundingClientRect;
      const originalRects = Element.prototype.getClientRects;
      const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
        this: Element
      ) {
        const fold = this.closest(`[${OUTLINE_HIDDEN_ATTR}]`);
        if (fold !== null && fold !== this) hiddenReads++;
        const box = originalBox.call(this);
        if (this.classList.contains("dispatch-markdown") && fold === null) {
          visibleLayouts++;
          const items = this.querySelectorAll("li").length;
          if (!initiallyFolded && !foldedDuringPaint && items > 0 && items < 300) {
            // A real fold can close over an already-running keeper between two paint batches.
            this.parentElement?.setAttribute(OUTLINE_HIDDEN_ATTR, "");
            foldedDuringPaint = true;
          }
        }
        return box;
      });
      const rects = spyOn(Element.prototype, "getClientRects").mockImplementation(function (
        this: Element
      ) {
        const fold = this.closest(`[${OUTLINE_HIDDEN_ATTR}]`);
        if (fold !== null && fold !== this) hiddenReads++;
        return originalRects.call(this);
      });
      const Body: PaintBody = (props) => (
        <section {...(initiallyFolded ? { [OUTLINE_HIDDEN_ATTR]: "" } : {})}>
          <MarkdownBody {...props} />
        </section>
      );
      const view = mountPaint(list(300), Body, { preservePaintedNodes });
      try {
        await view.waitForPaint(0);
        expect(view.body.querySelectorAll("li")).toHaveLength(300);
        expect(hiddenReads).toBe(0);
        if (initiallyFolded) expect(visibleLayouts).toBe(0);
        else expect(foldedDuringPaint).toBe(true);
        view.body.parentElement?.removeAttribute(OUTLINE_HIDDEN_ATTR);
        const beforeLayouts = visibleLayouts;
        // A different large block needs fresh page batches on both paint paths.
        const beforePaints = view.rerender("1. x\n".repeat(300));
        await view.waitForPaint(beforePaints);
        expect(view.body.querySelectorAll("ol > li")).toHaveLength(300);
        expect(visibleLayouts).toBeGreaterThan(beforeLayouts);
        expect(hiddenReads).toBe(0);
      } finally {
        view.unmount();
        rects.mockRestore();
        boxes.mockRestore();
      }
    });
  }
}

type RepaintCase = [name: string, steps: [initial: string, ...repaints: string[], final: string]];

const cases: RepaintCase[] = [
  [
    "link target changes, same words",
    ["[docs](https://a.example/x)", "[docs](https://b.example/y)"],
  ],
  ["task ticked", ["- [ ] task", "- [x] task"]],
  ["task unticked", ["- [x] task", "- [ ] task"]],
  ["task ticked in a nested list that grows", ["- [ ] p\n  - c", "- [x] p\n  - c\n  - d"]],
  ["bold to italic, same words", ["**word**", "*word*"]],
  ["heading level", ["# Title", "## Title"]],
  ["code language", ["```js\nx = 1\n```", "```py\nx = 1\n```"]],
  ["bullet to ordered", ["- a\n- b", "1. a\n2. b"]],
  ["tight to loose", ["- a\n- b", "- a\n\n- b"]],
  ["middle deleted", ["A\n\nB\n\nC", "A\n\nC"]],
  ["reversed", ["A\n\nB\n\nC", "C\n\nB\n\nA"]],
  ["duplicates move", ["A\n\nA\n\nB", "A\n\nB\n\nA"]],
  ["table cell", ["|a|b|\n|-|-|\n|1|2|", "|a|b|\n|-|-|\n|1|3|"]],
  ["to empty", ["Hello", ""]],
  ["from empty", ["", "Hello"]],
  ["quote removed", ["> a", "a"]],
  ["soft break to paragraph", ["a\nb", "a\n\nb"]],
  ["picture address", ["![alt](https://x.example/y.png)", "![alt](https://x.example/z.png)"]],
  ["link to plain words", ["[docs](https://a.example/)", "docs"]],
  ["paragraph to code", ["x = 1", "```\nx = 1\n```"]],
  ["list item becomes task", ["- a", "- [ ] a"]],
  ["three steps", ["One", "One\n\nTwo", "Two\n\nOne\n\n- [x] Three"]],
  ["large list, one item changes", [list(300), list(300, 5)]],
  ["large list grows", [list(300), list(301)]],
  ["large list shrinks", [list(301), list(150)]],
  ["large list changed then superseded", [list(300), list(300, 5), list(300, 7)]],
  ["large list to short text", [list(300), "Short."]],
  ["short text to large list", ["Short.", list(300)]],
  [
    "earlier list removed, later list grows",
    ["- a\n- b\n\nText\n\n- c\n- d", "Text\n\n- c\n- d\n- e"],
  ],
  [
    "earlier quote removed, later quote grows",
    ["> q1\n\nmid\n\n> q2\n>\n> q3", "mid\n\n> q2\n>\n> q3\n>\n> q4"],
  ],
  ["table grows a row", ["|a|b|\n|-|-|\n|1|2|", "|a|b|\n|-|-|\n|1|2|\n|3|4|"]],
  ["nested list grows inside", ["- p\n  - c1\n  - c2\n- q", "- p\n  - c1\n  - c2\n  - c3\n- q"]],
  ["paragraph inserted above a heading and list", ["# H\n\n- a\n- b", "Lead.\n\n# H\n\n- a\n- b"]],
  ["two lists swap", ["- a\n- b\n\nmid\n\n- c\n- d", "- c\n- d\n\nmid\n\n- a\n- b"]],
  [
    "streamed paragraphs, one at a time",
    ["One.", "One.\n\nTwo.", "One.\n\nTwo.\n\nThree **bold**."],
  ],
  [
    "streamed list grows inside a large body",
    [list(300), `${list(300)}\n- tail`, `${list(300)}\n- tail\n- more`],
  ],
  [
    "large list with an earlier list removed",
    [`- x\n- y\n\nmid\n\n${list(300)}`, `mid\n\n${list(301)}`],
  ],
  ["growing paragraph under a large list", [`${list(300)}\n\nTail`, `${list(300)}\n\nTail grows`]],
];

for (const [name, steps] of cases) {
  for (const pace of ["rapid", "paced"]) {
    test(`repaint equals a fresh paint and keeps unchanged nodes (${pace}): ${name}`, async () => {
      const want = await freshPaint(steps[steps.length - 1], MarkdownBody);
      const view = mountPaint(steps[0], MarkdownBody, { preservePaintedNodes: true });
      try {
        await view.waitForPaint(0);
        const initial = elementsBySignature(view.body);
        let before = 0;
        for (const step of steps.slice(1)) {
          before = view.rerender(step);
          if (pace === "paced") await view.waitForPaint(before);
        }
        if (pace === "rapid") await view.waitForPaint(before);
        expect(snapshot(view.body)).toBe(want);
        expect(lostNodes(initial, view.body)).toEqual([]);
      } finally {
        view.unmount();
      }
    });
  }
}

/** A synthetic post-paint pass: drop directive lines and link WRAPME in painted text. */
function MutatingBody({ markdown, onRendered, taskComments, ...paint }: PaintProps): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  const mutate = useCallback(() => {
    const element = box.current;
    if (element === null) return;
    for (const p of element.querySelectorAll("p")) {
      if (p.textContent?.startsWith("::")) p.remove();
    }
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    const texts: Text[] = [];
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      texts.push(node as Text);
    }
    for (const text of texts) {
      if (text.parentElement?.closest("a") != null) continue;
      const at = text.data.indexOf("WRAPME");
      if (at < 0) continue;
      const rest = text.splitText(at);
      rest.splitText("WRAPME".length);
      const anchor = document.createElement("a");
      anchor.setAttribute("data-row-reference", "WRAPME");
      anchor.setAttribute("href", "/issues/WRAPME");
      rest.replaceWith(anchor);
      anchor.append(rest);
    }
  }, []);
  // Like RowText, the fixture runs its pass from its own layout effect as well as after a paint.
  useLayoutEffect(mutate, [mutate]);
  return (
    <div ref={box}>
      <MarkdownBody
        taskComments={taskComments}
        markdown={markdown}
        onRendered={() => {
          mutate();
          onRendered();
        }}
        {...paint}
      />
    </div>
  );
}

const mutatingCases: [name: string, steps: [initial: string, final: string]][] = [
  [
    "text after a linked key grows",
    ["See WRAPME now.\n\n::drop\n\nTail", "See WRAPME now.\n\n::drop\n\nTail grew"],
  ],
  ["linked key's paragraph changes", ["See WRAPME now.", "See WRAPME later."]],
  ["a paragraph comes before the linked key", ["See WRAPME now.", "First.\n\nSee WRAPME now."]],
  ["the dropped line moves", ["::drop\n\nA WRAPME", "A WRAPME\n\n::drop\n\nB"]],
];

for (const [name, [initial, final]] of mutatingCases) {
  test(`a body a surface writes into repaints as a fresh paint does: ${name}`, async () => {
    const want = await freshPaint(final, MutatingBody);
    const view = mountPaint(initial, MutatingBody, { preservePaintedNodes: true });
    try {
      await view.waitForPaint(0);
      await view.waitForPaint(view.rerender(final));
      expect(snapshot(view.body)).toBe(want);
    } finally {
      view.unmount();
    }
  });
}

/** A result of the Inbox, selected in `generation` where `selected` says, with the app's decision
 *  card for an ask a body holds. */
function SelectedResult({
  children,
  generation = "1",
  selected = true,
}: {
  children: ReactNode;
  generation?: string;
  selected?: boolean;
}): ReactNode {
  return (
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <TextAskCard.Provider value={TextAskBlockCard}>
        <InboxOpenGenerationContext value={generation}>
          <section data-inbox-thread="thread-1">
            <InboxOpenPaintScope threadId={selected ? "thread-1" : undefined}>
              {children}
            </InboxOpenPaintScope>
          </section>
        </InboxOpenGenerationContext>
      </TextAskCard.Provider>
    </MemoryRouter>
  );
}

const ASK_BLOCK = ':::ask{urgency="high"}\nWhich one?\n\n- A: first\n- B: second\n:::\n';

test("an Inbox body keeps the decision card's portal hosts and recorded options through a repaint", async () => {
  const draw = (source: string) => (
    <SelectedResult>
      <MarkdownBody markdown={source} preservePaintedNodes taskComments={WHOLE_TEXT} />
    </SelectedResult>
  );
  const view = renderWithQueries(draw(ASK_BLOCK));
  try {
    await waitFor(() =>
      expect(view.container.querySelector("[data-dispatch-ask-footer]")?.textContent).toContain(
        "first"
      )
    );
    const header = view.container.querySelector("[data-dispatch-ask-header]");
    const footer = view.container.querySelector("[data-dispatch-ask-footer]");
    expect(header?.textContent).toContain("Decision");
    expect(footer?.textContent).toContain("second");
    expect(
      view.container.querySelector(`p[elementtiming^="${inboxOpenPrefix("1", "thread-1")}"]`)
        ?.textContent
    ).toBe("Which one?");
    view.rerender(draw(`${ASK_BLOCK}\nAfter the card.`));
    await waitFor(() => expect(view.container.textContent).toContain("After the card."));
    expect(view.container.querySelector("[data-dispatch-ask-header]") === header).toBe(true);
    expect(view.container.querySelector("[data-dispatch-ask-footer]") === footer).toBe(true);
    expect(footer?.textContent).toContain("first");
    expect(footer?.textContent).toContain("second");
  } finally {
    view.unmount();
  }
});

const pageWorker = globalThis.Worker;
afterEach(() => {
  globalThis.Worker = pageWorker;
  resetCodeHighlighting();
  resetMermaidDiagrams();
  invalidateGitHubSnippets();
});

/** Draws the code and diagrams of the rows below with the fake add-on worker. */
function withAddOnWorker(): void {
  globalThis.Worker = AddOnWorker as unknown as typeof Worker;
  resetCodeHighlighting();
  resetMermaidDiagrams();
}

const LINK = "https://github.com/acme/widgets/blob/main/notes.txt#L1-L2";

/** The route's answer for the lines `LINK` names. */
function notes(): GitHubSnippetRead {
  return {
    metadata: { deadline: Date.now() + 86_400_000, repositoryId: "3130" },
    snippet: {
      commit: "c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00",
      lines: ["one", "two"],
      path: "notes.txt",
    },
  };
}

/** The words of a table row wider than the column an Inbox body is drawn in. */
const WIDE_ROW = "A row of words much wider than the column the body is drawn in";

/** A wide table, which an Inbox body scrolls sideways where it wraps a code block's lines. */
const WIDE_TABLE = `| Wide |\n|------|\n| ${WIDE_ROW} |`;

/** A code block's line, which an Inbox body wraps rather than scrolls. */
const CODE_LINE = "const wide = 'a line wider than its block';";

test("after an open in its scope ends at its paint, a same-text preserving paint keeps its code, diagram, snippet and wide table nodes with their attributes, the table's sideways scroll and a selection, tags none of them again and marks no second open", async () => {
  withAddOnWorker();
  const route = spyOn(api, "getGitHubSnippet").mockResolvedValue(notes());
  const markdown = [
    `\`\`\`js\n${CODE_LINE}\n\`\`\``,
    "```mermaid\nsequenceDiagram\n  Alice->>Bob: Hi\n```",
    `[notes.txt](${LINK})`,
    WIDE_TABLE,
    "Words to select.",
  ].join("\n\n");
  const main = document.createElement("main");
  main.id = "main-content";
  document.body.append(main);
  const opens = timedInboxOpens(main);
  const tree = displayTree(markdown);
  // A live refresh hands the stored text's tree again: equal, not the same object.
  const draw = () => (
    <SelectedResult>
      <MarkdownBody
        markdown={markdown}
        preservePaintedNodes
        taskComments={WHOLE_TEXT}
        tree={structuredClone(tree)}
      />
    </SelectedResult>
  );
  let unmount: (() => void) | undefined;
  const restoreScroll = clampTableScroll();
  // Every element of the main content is laid out in view, so the open ends at their paint.
  const layout = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return main.contains(this) ? new DOMRect(0, 0, 200, 20) : new DOMRect(0, 0, 0, 0);
  });
  try {
    opens.open(inboxOpenPrefix("1", "thread-1"));
    const view = renderWithQueries(draw(), { container: main });
    unmount = view.unmount;
    const body = main.querySelector(".dispatch-markdown") as HTMLElement;
    const drawn = await waitFor(() => {
      const code = body.querySelector<HTMLElement>("pre[data-language='js']");
      const diagram = body.querySelector<HTMLElement>("figure.dispatch-mermaid");
      const snippet = body.querySelector<HTMLElement>("figure[data-github-snippet]");
      const table = body.querySelector<HTMLElement>("table");
      if (
        code?.querySelector(".proof-code-token") == null ||
        diagram === null ||
        snippet === null ||
        table === null
      ) {
        throw new Error("The add-ons have not drawn yet.");
      }
      return [code, diagram, snippet, table];
    });
    expect(body).not.toHaveAttribute("data-markdown-pending");
    expect(opens.marks(), "a mark before the body painted").toEqual([]);
    act(() => opens.paint(performance.now()));
    await waitFor(() => expect(opens.marks()).toHaveLength(1));
    expect(opens.marks()[0]).toMatchObject({ render_source: "element" });
    expect(opens.marks()[0]).not.toHaveProperty("missed_paint");
    const attributes = drawn.map((element) =>
      Array.from(element.attributes, ({ name, value }) => `${name}=${value}`)
    );
    drawn[3].scrollLeft = 30;
    const words = [...body.querySelectorAll("p")].find(
      (paragraph) => paragraph.textContent === "Words to select."
    )?.firstChild as Text;
    const selection = document.getSelection() as Selection;
    selection.setBaseAndExtent(words, 2, words, 8);
    const retagged = recordMutations(body, {
      attributeFilter: ["elementtiming"],
      attributes: true,
      subtree: true,
    });
    view.rerender(draw());
    await act(async () => {});
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    expect(drawn.map((element) => body.contains(element))).toEqual([true, true, true, true]);
    expect(
      drawn.map((element) =>
        Array.from(element.attributes, ({ name, value }) => `${name}=${value}`)
      )
    ).toEqual(attributes);
    expect(drawn[0].textContent).toBe(CODE_LINE);
    expect(drawn[3].scrollLeft).toBe(30);
    expect([selection.anchorNode === words, selection.anchorOffset, selection.focusOffset]).toEqual(
      [true, 2, 8]
    );
    expect(retagged.take().map((record) => described(record.target))).toEqual([]);
    expect(opens.marks(), "the open's marks after the repaint").toHaveLength(1);
    retagged.stop();
  } finally {
    unmount?.();
    opens.restore();
    main.remove();
    route.mockRestore();
    layout.mockRestore();
    restoreScroll();
  }
});

/** Pictures are drawn from same-origin bytes routes, so the page has an origin. */
function onDispatchPage(): () => void {
  const page = window as unknown as HappyDOMWindow;
  const originalURL = location.href;
  page.happyDOM.setURL("https://dispatch.test/");
  return () => page.happyDOM.setURL(originalURL);
}

const REF = "dispatch://CORE-1/ask/ask-1";

/** A body of each kind of portal and drawing a reselection carries over, and more nodes than one
 *  task attaches. */
const RESELECTED = [
  `\`\`\`js\n${CODE_LINE}\n\`\`\``,
  WIDE_TABLE,
  `See ${REF} here.`,
  "![shot.png](dispatch://CORE-1/artifact/shot-png@v1)",
  ASK_BLOCK,
  "- x\n".repeat(300),
].join("\n\n");

/** The reference links of `root`: every link but a picture's placeholder. */
function referenceLinks(root: Element): HTMLAnchorElement[] {
  return [...root.querySelectorAll("a")].filter(
    (link) => !link.hasAttribute("data-dispatch-picture")
  );
}

test("a result selected again builds its body again off the page and swaps it in from the top a batch a task, keeping each old block's drawing until its batch, a wide table's sideways offset, a live reference and a picture", async () => {
  withAddOnWorker();
  const leave = onDispatchPage();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const read = spyOn(api, "getAsk").mockResolvedValue(thread(answeredAsk()));
  const decoded = new Set<HTMLImageElement>();
  const decode = spyOn(HTMLImageElement.prototype, "decode").mockImplementation(function (
    this: HTMLImageElement
  ) {
    decoded.add(this);
    return Promise.resolve();
  });
  const tree = displayTree(RESELECTED);
  const draw = (generation: string, selected: boolean) => (
    <QueryClientProvider client={client}>
      <SelectedResult generation={generation} selected={selected}>
        <MarkdownBody markdown={RESELECTED} taskComments={WHOLE_TEXT} tree={tree} />
      </SelectedResult>
    </QueryClientProvider>
  );
  const view = renderWithQueries(draw("1", true));
  let tasks: PageTasks | undefined;
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    await waitFor(() => {
      expect(body).not.toHaveAttribute("data-markdown-pending");
      expect(body.querySelector(".proof-code-token")).not.toBeNull();
      expect(referenceLinks(body)[0]?.textContent).toContain("by");
      expect(body.querySelector("[data-dispatch-picture] img")).not.toBeNull();
      expect(body.querySelector("[data-dispatch-ask-footer]")?.textContent).toContain("first");
    });
    const before = [...body.children];
    const items = new Set(body.querySelectorAll("li"));
    const table = body.querySelector("table") as HTMLElement;
    table.scrollLeft = 40;
    const picture = body.querySelector("[data-dispatch-picture] img") as HTMLImageElement;
    Object.defineProperty(picture, "complete", { configurable: true, value: true });
    Object.defineProperty(picture, "naturalWidth", { configurable: true, value: 640 });

    // Another result is selected: nothing of this one is drawn again.
    const changes = recordMutations(body, {
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
    view.rerender(draw("2", false));
    expect(changes.take().map((record) => record.type)).toEqual([]);
    changes.stop();

    const faults: string[] = [];
    let ran = 0;
    let pendingSeen = false;
    const check = (): void => {
      ran += 1;
      pendingSeen ||= body.hasAttribute("data-markdown-pending");
      const blocks = [...body.children];
      if (blocks.length < before.length) faults.push(`task ${ran}: ${blocks.length} blocks`);
      for (const block of blocks) {
        const kind = before.includes(block) ? "old" : "new";
        for (const anchor of block.querySelectorAll("[data-dispatch-picture]")) {
          const image = anchor.querySelector("img");
          if (image === null) faults.push(`task ${ran}: ${kind} picture undrawn`);
          else if (kind === "new" && !decoded.has(image)) {
            faults.push(`task ${ran}: new picture not decoded`);
          }
        }
        for (const link of referenceLinks(block)) {
          if (!(link.textContent ?? "").includes("by")) {
            faults.push(`task ${ran}: ${kind} reference shows "${link.textContent}"`);
          }
        }
        if (
          block.querySelector("pre") !== null &&
          block.querySelector(".proof-code-token") === null
        ) {
          faults.push(`task ${ran}: ${kind} code uncoloured`);
        }
        const header = block.querySelector("[data-dispatch-ask-header]");
        if (header !== null && !(header.textContent ?? "").includes("Decision")) {
          faults.push(`task ${ran}: ${kind} ask card undrawn`);
        }
      }
    };
    const reselect = pageTasks(check);
    tasks = reselect;
    view.rerender(draw("3", true));
    check();
    for (let turn = 0; turn < 200 && body.hasAttribute("data-markdown-pending"); turn += 1) {
      if (!reselect.step()) await act(async () => {});
    }
    // Testing Library reads a spied timer as a fake clock, which a wait below would try to move.
    reselect.restore();
    tasks = undefined;
    expect(body).not.toHaveAttribute("data-markdown-pending");
    expect(faults).toEqual([]);
    expect(pendingSeen).toBe(true);
    expect(ran).toBeGreaterThan(2);
    // The list is filled in the shell that stood there, as the body itself is: its items are new.
    expect(before.filter((block) => block.isConnected).map((block) => block.nodeName)).toEqual([
      "UL",
    ]);
    expect(
      [...body.querySelectorAll("li")].filter((item) => items.has(item)).map(described)
    ).toEqual([]);
    const prefix = inboxOpenPrefix("3", "thread-1");
    // The decision card draws its own header and footer, which are its own to time.
    expect(
      paintedHolders(body)
        .filter(
          (holder) =>
            holder.closest("[data-dispatch-ask-header], [data-dispatch-ask-footer]") === null
        )
        .filter((holder) => !holder.getAttribute("elementtiming")?.startsWith(prefix))
        .map(described)
    ).toEqual([]);
    const swapped = body.querySelector("table") as HTMLElement;
    expect([swapped === table, swapped.scrollLeft]).toEqual([false, 40]);
    expect(body.querySelector("pre")?.textContent).toBe(CODE_LINE);
    const image = body.querySelector("[data-dispatch-picture] img") as HTMLImageElement;
    expect([image === picture, image.getAttribute("src")]).toEqual([
      false,
      picture.getAttribute("src"),
    ]);
    const [link] = referenceLinks(body);
    expect(link).toHaveAttribute("href", "/issues/CORE-1/asks/ask-1");
    // The new link's portal is live: a new answer for its target redraws its name.
    read.mockResolvedValue(thread(answeredAsk({ author: { id: "carol", kind: "user" } })));
    await act(() => client.invalidateQueries());
    await waitFor(() => expect(referenceLinks(body)[0]?.textContent).toContain("carol"));
    expect(referenceLinks(body)[0] === link).toBe(true);
  } finally {
    tasks?.restore();
    view.unmount();
    decode.mockRestore();
    read.mockRestore();
    leave();
  }
});

test("a reselection whose new picture's decode never settles swaps its body in once the decode's bound has passed", async () => {
  const leave = onDispatchPage();
  const decode = spyOn(HTMLImageElement.prototype, "decode").mockImplementation(
    () => new Promise<void>(() => {})
  );
  const markdown = "![shot.png](dispatch://CORE-1/artifact/shot-png@v1)\n\nWords after it.";
  const tree = displayTree(markdown);
  const draw = (generation: string, selected: boolean) => (
    <SelectedResult generation={generation} selected={selected}>
      <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />
    </SelectedResult>
  );
  const view = renderWithQueries(draw("1", true));
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    const picture = await waitFor(() => {
      expect(body).not.toHaveAttribute("data-markdown-pending");
      const image = body.querySelector("[data-dispatch-picture] img");
      if (image === null) throw new Error("The picture is not drawn yet.");
      return image;
    });
    Object.defineProperty(picture, "complete", { configurable: true, value: true });
    Object.defineProperty(picture, "naturalWidth", { configurable: true, value: 640 });
    view.rerender(draw("2", false));
    view.rerender(draw("3", true));
    await waitFor(() => expect(decode).toHaveBeenCalled());
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    const image = body.querySelector("[data-dispatch-picture] img");
    expect(image === null || image === picture).toBe(false);
    expect(image?.getAttribute("elementtiming")).toStartWith(inboxOpenPrefix("3", "thread-1"));
  } finally {
    view.unmount();
    decode.mockRestore();
    leave();
  }
});

/** Each block container of `body` with nothing in it: a shell put on the page before its first
 *  block, which a reader would see as a frame of nothing. */
function emptyShells(body: Element): string[] {
  return [...body.querySelectorAll("blockquote, ul, ol, li, table, thead, tbody, tr")]
    .filter((shell) => shell.firstChild === null)
    .map((shell) => shell.localName);
}

/** A quote of more than a batch's nodes whose first paragraph holds more than a batch alone. */
const QUOTED = `Intro words.\n\n> ${"*a* ".repeat(300).trim()}\n>\n> A second paragraph.`;

for (const preservePaintedNodes of [false, true]) {
  test(`a ${preservePaintedNodes ? "preserving" : "replacing"} paint in slices puts a container whose first block holds more than a batch in with that block, so no task ends on an empty shell`, () => {
    const faults: string[] = [];
    let ended = 0;
    let body: Element | null = null;
    const check = (): void => {
      ended += 1;
      if (body === null) return;
      for (const shell of emptyShells(body)) faults.push(`task ${ended}: an empty ${shell}`);
    };
    const tasks = pageTasks(check);
    const view = renderWithQueries(
      <MarkdownBody
        markdown={QUOTED}
        preservePaintedNodes={preservePaintedNodes}
        taskComments={WHOLE_TEXT}
        tree={displayTree(QUOTED)}
      />
    );
    try {
      body = view.container.querySelector(".dispatch-markdown");
      check();
      expect(
        body?.getAttribute("data-markdown-pending"),
        "cannot decide: the paint took one task"
      ).toBe("true");
      tasks.until(() => body?.hasAttribute("data-markdown-pending") === false);
      expect(faults).toEqual([]);
      expect(body?.querySelector("blockquote p")?.textContent).toStartWith("a a a");
    } finally {
      tasks.restore();
      view.unmount();
    }
  });
}

test("a reselection's swap puts a table whose first cell holds more than a batch in with that cell, never as an empty shell beside the old one", async () => {
  const markdown = `Intro words.\n\n| ${"*a* ".repeat(300).trim()} |\n|---|\n| x |`;
  const tree = displayTree(markdown);
  const draw = (generation: string, selected: boolean) => (
    <SelectedResult generation={generation} selected={selected}>
      <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />
    </SelectedResult>
  );
  const view = renderWithQueries(draw("1", true));
  let tasks: PageTasks | undefined;
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    const table = body.querySelector("table");
    view.rerender(draw("2", false));
    const faults: string[] = [];
    let ended = 0;
    const check = (): void => {
      ended += 1;
      for (const shell of emptyShells(body)) faults.push(`task ${ended}: an empty ${shell}`);
    };
    tasks = pageTasks(check);
    view.rerender(draw("3", true));
    check();
    tasks.until(() => !body.hasAttribute("data-markdown-pending"));
    tasks.restore();
    tasks = undefined;
    expect(faults).toEqual([]);
    const tables = [...body.querySelectorAll("table")];
    expect([tables.length, tables[0] === table]).toEqual([1, false]);
  } finally {
    tasks?.restore();
    view.unmount();
  }
});

test("a reselection puts a decision card's footer of more than a batch's nodes in whole, so the card shows each option once at every task end", async () => {
  const options = Array.from({ length: 120 }, (_, at) => `- O${at}: Option ${at}`).join("\n");
  const markdown = `:::ask{urgency="high"}\nWhich one?\n\n${options}\n:::\n`;
  const tree = displayTree(markdown);
  const draw = (generation: string, selected: boolean) => (
    <SelectedResult generation={generation} selected={selected}>
      <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />
    </SelectedResult>
  );
  /** How many options each footer of the body shows. */
  const shown = (body: Element): string =>
    [...body.querySelectorAll("[data-dispatch-ask-footer]")]
      .map((footer) => footer.textContent?.match(/Option \d+/g)?.length ?? 0)
      .join(" + ");
  const view = renderWithQueries(draw("1", true));
  let tasks: PageTasks | undefined;
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    await waitFor(() => {
      expect(body).not.toHaveAttribute("data-markdown-pending");
      expect(shown(body)).toBe("120");
    });
    const footer = body.querySelector("[data-dispatch-ask-footer]") as HTMLElement;
    expect(
      nodesOf(footer).size > ATTACH_BATCH && opensForAttach(footer),
      "cannot decide: the card's footer is no container of more than a batch's nodes"
    ).toBe(true);
    view.rerender(draw("2", false));
    const faults: string[] = [];
    let ended = 0;
    const check = (): void => {
      ended += 1;
      if (shown(body) !== "120") faults.push(`task ${ended}: ${shown(body)} options`);
    };
    tasks = pageTasks(check);
    view.rerender(draw("3", true));
    check();
    tasks.until(() => !body.hasAttribute("data-markdown-pending"));
    tasks.restore();
    tasks = undefined;
    expect(faults).toEqual([]);
    expect(body.querySelector("[data-dispatch-ask-footer]") === footer).toBe(false);
  } finally {
    tasks?.restore();
    view.unmount();
  }
});

for (const stop of ["a newer paint", "an unmount"] as const) {
  test(`a replacing paint in slices puts a decision card's footer of more than a batch's nodes in whole, so ${stop} in the middle of its attach unmounts the card without a throw`, () => {
    const options = Array.from({ length: 120 }, (_, at) => `- O${at}: Option ${at}`).join("\n");
    // A batch of paragraphs ahead of the decision, so its card mounts off the page before the
    // attach reaches its footer, and paragraphs after it, so a stop there is in the middle.
    const markdown = `${"x\n\n".repeat(300)}:::ask{urgency="high"}\nWhich one?\n\n${options}\n:::\n\n${"y\n\n".repeat(50)}`;
    const faults: string[] = [];
    let ended = 0;
    let body: Element | null = null;
    const check = (): void => {
      ended += 1;
      for (const footer of body?.querySelectorAll("[data-dispatch-ask-footer]") ?? []) {
        const shown = footer.textContent?.match(/Option \d+/g)?.length ?? 0;
        if (shown !== 120) faults.push(`task ${ended}: ${shown} options`);
      }
    };
    const tasks = pageTasks(check);
    const view = renderWithQueries(
      <SelectedResult selected={false}>
        <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={displayTree(markdown)} />
      </SelectedResult>
    );
    try {
      body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
      check();
      tasks.until(() => body?.querySelector("[data-dispatch-ask-footer]") !== null);
      expect(
        body.getAttribute("data-markdown-pending"),
        "cannot decide: the footer went in with the paint's last batch"
      ).toBe("true");
      const footer = body.querySelector("[data-dispatch-ask-footer]") as HTMLElement;
      const whole = nodesOf(footer).size > ATTACH_BATCH && opensForAttach(footer);
      let thrown: unknown;
      try {
        if (stop === "an unmount") {
          view.unmount();
        } else {
          view.rerender(
            <SelectedResult selected={false}>
              <MarkdownBody markdown="Newer words." taskComments={WHOLE_TEXT} />
            </SelectedResult>
          );
        }
      } catch (error) {
        thrown = error;
      }
      expect({ faults, thrown }).toEqual({ faults: [], thrown: undefined });
      expect(
        whole,
        "cannot decide: the card's footer is no container of more than a batch's nodes"
      ).toBe(true);
      if (stop === "a newer paint") expect(body.textContent).toBe("Newer words.");
    } finally {
      tasks.restore();
      view.unmount();
    }
  });
}

test("a reselection that a render of its own staging stops paints that render's words, from the step it was stopped in", async () => {
  let armed = false;
  let rewrite: ((words: string) => void) | undefined;
  // A card that, mounted into a block the reselection builds, has the body's host draw new words:
  // a render the staging's `flushSync` runs inside the reselection's own step.
  function RewritingCard({ host }: { host: AskBlockHost }): ReactNode {
    useLayoutEffect(() => {
      if (!armed) return;
      armed = false;
      rewrite?.("Second words.");
    }, []);
    return <TextAskBlockCard host={host} />;
  }
  function Host({ generation }: { generation: string }): ReactNode {
    const [words, setWords] = useState("First words.");
    rewrite = setWords;
    return (
      <SelectedResult generation={generation}>
        <TextAskCard.Provider value={RewritingCard}>
          <MarkdownBody markdown={`${ASK_BLOCK}\n${words}`} taskComments={WHOLE_TEXT} />
        </TextAskCard.Provider>
      </SelectedResult>
    );
  }
  const view = renderWithQueries(<Host generation="1" />);
  let tasks: PageTasks | undefined;
  let clock: { mockRestore: () => void } | undefined;
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    await waitFor(() => {
      expect(body).not.toHaveAttribute("data-markdown-pending");
      expect(body.textContent).toContain("First words.");
    });
    tasks = pageTasks(() => {});
    // Each read of the clock passes a slice's budget, so the reselection builds its body a piece a
    // task and stages its portals from one of those tasks, not from the commit that started it.
    const realNow = performance.now.bind(performance);
    let skew = 0;
    clock = spyOn(performance, "now").mockImplementation(() => {
      skew += 60;
      return realNow() + skew;
    });
    armed = true;
    view.rerender(<Host generation="2" />);
    tasks.until(() => !armed && !body.hasAttribute("data-markdown-pending"));
    clock.mockRestore();
    clock = undefined;
    tasks.restore();
    tasks = undefined;
    expect(body.textContent).toContain("Second words.");
    expect(body.querySelector("[data-dispatch-ask-footer]")?.textContent).toContain("first");
    const prefix = inboxOpenPrefix("2", "thread-1");
    expect(
      paintedHolders(body)
        .filter(
          (holder) =>
            holder.closest("[data-dispatch-ask-header], [data-dispatch-ask-footer]") === null
        )
        .filter((holder) => !holder.getAttribute("elementtiming")?.startsWith(prefix))
        .map(described)
    ).toEqual([]);
  } finally {
    clock?.mockRestore();
    tasks?.restore();
    view.unmount();
  }
});

test("a reselection whose rebuild throws leaves no pending mark, no keeper of the reader's place and no staged paint", async () => {
  /** The hosts of each decision card mounted now, on the page or in a paint still off it. */
  const cards = new Set<AskBlockHost>();
  let stagedSeen = false;
  function CountedCard({ host }: { host: AskBlockHost }): ReactNode {
    useLayoutEffect(() => {
      cards.add(host);
      stagedSeen ||= !host.header.isConnected;
      return () => {
        cards.delete(host);
      };
    }, [host]);
    return null;
  }
  const draw = (generation: string) => (
    <SelectedResult generation={generation}>
      <TextAskCard.Provider value={CountedCard}>
        <MarkdownBody markdown={ASK_BLOCK} taskComments={WHOLE_TEXT} />
      </TextAskCard.Provider>
    </SelectedResult>
  );
  const view = renderWithQueries(draw("1"));
  const highlighter = spyOn(codeHighlighting, "drawCodeHighlights");
  const keep = readersPlace.keepTheReadersPlace;
  let keepers = 0;
  const keeper = spyOn(readersPlace, "keepTheReadersPlace").mockImplementation((drawn) => {
    keepers += 1;
    const release = keep(drawn);
    return () => {
      keepers -= 1;
      release();
    };
  });
  let tasks: PageTasks | undefined;
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    await waitFor(() => {
      expect(body).not.toHaveAttribute("data-markdown-pending");
      expect(cards.size).toBe(1);
    });
    await act(async () => {});
    expect(keepers, "cannot decide: the first paint still keeps the reader's place").toBe(0);
    highlighter.mockImplementation(() => {
      throw new Error("The highlighter failed.");
    });
    tasks = pageTasks(() => {});
    view.rerender(draw("2"));
    expect(() => tasks?.until(() => false)).toThrow("The highlighter failed.");
    tasks.restore();
    tasks = undefined;
    await act(async () => {});
    expect(stagedSeen, "cannot decide: the rebuild staged no card").toBe(true);
    expect({
      pending: body.getAttribute("data-markdown-pending"),
      keepers,
      staged: [...cards].filter(({ header }) => !header.isConnected).length,
    }).toEqual({ pending: null, keepers: 0, staged: 0 });
  } finally {
    tasks?.restore();
    keeper.mockRestore();
    highlighter.mockRestore();
    view.unmount();
  }
});

/** How many nodes `node` holds, itself included. */
function size(node: Node): number {
  let count = 1;
  for (let child = node.firstChild; child !== null; child = child.nextSibling) count += size(child);
  return count;
}

test("a reselection's swap puts no more than a batch of new nodes on the page in a task, except one text holder whole in a task of its own", async () => {
  const markdown = `${"- x\n".repeat(900)}\n\n${"*a* ".repeat(300).trim()}`;
  const tree = displayTree(markdown);
  const draw = (generation: string, selected: boolean) => (
    <SelectedResult generation={generation} selected={selected}>
      <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />
    </SelectedResult>
  );
  const view = renderWithQueries(draw("1", true));
  let tasks: PageTasks | undefined;
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    view.rerender(draw("2", false));
    const added = recordMutations(body, { childList: true, subtree: true });
    const watch = watchPaint(body);
    /** For each task of the swap, each subtree it put on the page, by its size. */
    const batches: number[][] = [];
    const check = (): void => {
      watch.taskEnded();
      const nodes = added
        .take()
        .flatMap((record) => [...record.addedNodes])
        .filter((node) => body.contains(node));
      // A shell put in and filled in the same task counts once, with what it holds.
      const sizes = nodes
        .filter((node) => !nodes.some((other) => other !== node && other.contains(node)))
        .map(size);
      if (sizes.length > 0) batches.push(sizes);
    };
    tasks = pageTasks(check);
    view.rerender(draw("3", true));
    check();
    tasks.until(() => !body.hasAttribute("data-markdown-pending"));
    tasks.restore();
    tasks = undefined;
    added.stop();
    watch.stop();
    // The paragraph of more than a batch's nodes showed all its words from its first task.
    expect(watch.partial()).toEqual([]);
    const prefix = inboxOpenPrefix("3", "thread-1");
    expect(
      paintedHolders(body)
        .filter((holder) => !holder.getAttribute("elementtiming")?.startsWith(prefix))
        .map(described)
    ).toEqual([]);
    expect(batches.length).toBeGreaterThan(2);
    // One block a batch has room for may overrun it; a larger holder goes in alone.
    expect(
      batches.filter((sizes) => {
        const total = sizes.reduce((sum, count) => sum + count, 0);
        return total > 2 * ATTACH_BATCH && sizes.length > 1;
      })
    ).toEqual([]);
    expect(batches.some((sizes) => sizes.length === 1 && sizes[0] > ATTACH_BATCH)).toBe(true);
  } finally {
    tasks?.restore();
    view.unmount();
  }
});

test("a reselection's swap of an ordered list of more than a batch's nodes, interrupted or not, shows one list at every task end, each item at its own number", async () => {
  const markdown = Array.from({ length: 300 }, (_, at) => `${at + 1}. Item ${at + 1}`).join("\n");
  const tree = displayTree(markdown);
  const draw = (generation: string, selected: boolean) => (
    <SelectedResult generation={generation} selected={selected}>
      <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />
    </SelectedResult>
  );
  const view = renderWithQueries(draw("1", true));
  let tasks: PageTasks | undefined;
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    const before = new Set(body.querySelectorAll("li"));
    view.rerender(draw("2", false));
    const faults: string[] = [];
    let ended = 0;
    let mixed = 0;
    const check = (): void => {
      ended += 1;
      const lists = body.querySelectorAll("ol");
      if (lists.length !== 1) faults.push(`task ${ended}: ${lists.length} lists`);
      // A browser numbers each item by its place in its list, from the list's start.
      for (const list of lists) {
        const start = Number(list.getAttribute("start") ?? "1");
        const misnumbered = [...list.children].findIndex(
          (item, at) => item.textContent !== `Item ${start + at}`
        );
        if (misnumbered !== -1) {
          faults.push(
            `task ${ended}: "${list.children[misnumbered].textContent}" numbered ${start + misnumbered}`
          );
        }
      }
      const items = [...body.querySelectorAll("li")];
      if (items.some((item) => before.has(item)) && items.some((item) => !before.has(item))) {
        mixed += 1;
      }
    };
    tasks = pageTasks(check);
    view.rerender(draw("3", true));
    check();
    tasks.until(() => mixed > 0);
    // A newer selection undoes the swap, which gives the list back whole, and swaps again.
    view.rerender(draw("4", true));
    check();
    expect(
      [...body.querySelectorAll("li")].filter((item) => !before.has(item)).map(described)
    ).toEqual([]);
    tasks.until(() => !body.hasAttribute("data-markdown-pending"));
    tasks.restore();
    tasks = undefined;
    expect(faults).toEqual([]);
    const items = [...body.querySelectorAll("li")];
    expect([items.length, items.filter((item) => before.has(item)).length]).toEqual([300, 0]);
    const prefix = inboxOpenPrefix("4", "thread-1");
    expect(
      paintedHolders(body)
        .filter((holder) => !holder.getAttribute("elementtiming")?.startsWith(prefix))
        .map(described)
    ).toEqual([]);
  } finally {
    tasks?.restore();
    view.unmount();
  }
});

/** Every node of `root`'s subtree, `root` included. */
function nodesOf(root: Node, into = new Set<Node>()): Set<Node> {
  into.add(root);
  for (let child = root.firstChild; child !== null; child = child.nextSibling) nodesOf(child, into);
  return into;
}

/** The words a list item shows of its own, without those of a list nested in it. */
function itemWords(item: Element): string {
  return [...item.childNodes]
    .filter(
      (child) =>
        !(child instanceof Element && (child.localName === "ul" || child.localName === "ol"))
    )
    .map((child) => child.textContent ?? "")
    .join("")
    .trim();
}

/** Whether a reselection's swap opens `holder` and fills it in place (`swapInBlocks`): a
 *  container of more than a batch's nodes whose children are all blocks, so it holds no words of
 *  its own for the open to demand an entry of, and keeps the tag it was painted with. */
function swapOpens(holder: Element): boolean {
  return nodesOf(holder).size > ATTACH_BATCH && opensForAttach(holder);
}

/** A list item holding a nested list of more than a batch's nodes, and how many items the body
 *  shows in all. */
const NESTED_LISTS = [
  {
    kind: "a bulleted item holding a bulleted list",
    items: 301,
    markdown: `- Parent item\n${"  - x\n".repeat(300)}`,
  },
  {
    kind: "a loose bulleted item holding a bulleted list",
    items: 302,
    markdown: `- First item\n\n- Parent item\n\n${"  - x\n".repeat(300)}`,
  },
  {
    kind: "an ordered list's item holding a bulleted list",
    items: 303,
    markdown: `1. Item 1\n2. Item 2\n${"   - x\n".repeat(300)}3. Item 3\n`,
  },
  {
    kind: "a bulleted item holding an ordered list",
    items: 301,
    markdown: `- Parent item\n${Array.from({ length: 300 }, (_, at) => `  ${at + 1}. Item ${at + 1}\n`).join("")}`,
  },
] as const;

for (const { items: count, kind, markdown } of NESTED_LISTS) {
  test(`a reselection's swap of ${kind}, of more than a batch's nodes, interrupted or not, fills the item in place: one list of each at every task end, each item once at its own number, and no task attaching more than a batch`, async () => {
    const tree = displayTree(markdown);
    const draw = (generation: string, selected: boolean) => (
      <SelectedResult generation={generation} selected={selected}>
        <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />
      </SelectedResult>
    );
    /** The item that holds the nested list, at the top level of `body`. */
    const holderOf = (body: Element) =>
      [...body.querySelectorAll(":scope > :is(ul, ol) > li")].find(
        (item) => item.querySelector(":scope > :is(ul, ol)") !== null
      );
    const view = renderWithQueries(draw("1", true));
    let tasks: PageTasks | undefined;
    try {
      const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
      await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
      const parent = holderOf(body) as HTMLElement;
      const tag = parent.getAttribute("elementtiming");
      expect(tag).toStartWith(inboxOpenPrefix("1", "thread-1"));
      expect(swapOpens(parent), "cannot decide: the swap would not open the item").toBe(true);
      const old = nodesOf(body);
      view.rerender(draw("2", false));
      const added = recordMutations(body, { childList: true, subtree: true });
      const watch = watchPaint(body);
      /** How many nodes each task of the swap put on the page. */
      const batches: number[] = [];
      const faults: string[] = [];
      let ended = 0;
      let mixed = 0;
      const check = (): void => {
        ended += 1;
        watch.taskEnded();
        const nodes = added
          .take()
          .flatMap((record) => [...record.addedNodes])
          .filter((node) => body.contains(node));
        // A shell put in and filled in the same task counts once, with what it holds.
        const attached = nodes
          .filter((node) => !nodes.some((other) => other !== node && other.contains(node)))
          .reduce((sum, node) => sum + nodesOf(node).size, 0);
        if (attached > 0) batches.push(attached);
        const lists = body.querySelectorAll("ul, ol").length;
        if (lists !== 2) faults.push(`task ${ended}: ${lists} lists`);
        const items = [...body.querySelectorAll("li")];
        if (items.length !== count) faults.push(`task ${ended}: ${items.length} items`);
        // A browser numbers each item by its place in its list, from the list's start.
        for (const list of body.querySelectorAll("ol")) {
          const start = Number(list.getAttribute("start") ?? "1");
          const misnumbered = [...list.children].findIndex(
            (item, at) => itemWords(item) !== `Item ${start + at}`
          );
          if (misnumbered !== -1) {
            faults.push(
              `task ${ended}: "${itemWords(list.children[misnumbered])}" numbered ${start + misnumbered}`
            );
          }
        }
        if (holderOf(body) !== parent) faults.push(`task ${ended}: the item was replaced`);
        const others = items.filter((item) => item !== parent);
        if (others.some((item) => old.has(item)) && others.some((item) => !old.has(item))) {
          mixed += 1;
        }
      };
      tasks = pageTasks(check);
      view.rerender(draw("3", true));
      check();
      tasks.until(() => mixed > 0);
      // A newer selection undoes the swap, which gives the old list back whole, and swaps again.
      view.rerender(draw("4", true));
      check();
      expect(
        [...body.querySelectorAll("li")].filter((item) => !old.has(item)).map(described)
      ).toEqual([]);
      tasks.until(() => !body.hasAttribute("data-markdown-pending"));
      tasks.restore();
      tasks = undefined;
      added.stop();
      watch.stop();
      expect(faults).toEqual([]);
      expect(batches.filter((attached) => attached > ATTACH_BATCH)).toEqual([]);
      expect(batches.length).toBeGreaterThan(1);
      expect(watch.retagged()).toEqual([]);
      const items = [...body.querySelectorAll("li")];
      expect([
        parent.isConnected,
        parent.getAttribute("elementtiming") === tag,
        items.length,
        items.filter((item) => old.has(item)).length,
      ]).toEqual([true, true, count, 1]);
      const prefix = inboxOpenPrefix("4", "thread-1");
      expect(
        paintedHolders(body)
          .filter((holder) => !swapOpens(holder))
          .filter((holder) => !holder.getAttribute("elementtiming")?.startsWith(prefix))
          .map(described)
      ).toEqual([]);
    } finally {
      tasks?.restore();
      view.unmount();
    }
  });
}

test("an open of a result selected again, whose loose list item of more than a batch's nodes is filled in place, ends at the paint of its new holders with no missing observation", async () => {
  const main = document.createElement("main");
  main.id = "main-content";
  document.body.append(main);
  const opens = timedInboxOpens(main);
  const layout = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    return main.contains(this) ? new DOMRect(0, 0, 200, 20) : new DOMRect(0, 0, 0, 0);
  });
  const markdown = `- First item\n\n- Parent item\n\n${"  - x\n".repeat(300)}`;
  const tree = displayTree(markdown);
  const draw = (generation: string) => (
    <SelectedResult generation={generation}>
      <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />
    </SelectedResult>
  );
  let unmount: (() => void) | undefined;
  try {
    opens.open(inboxOpenPrefix("1", "thread-1"));
    const view = renderWithQueries(draw("1"), { container: main });
    unmount = view.unmount;
    const body = main.querySelector(".dispatch-markdown") as HTMLElement;
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    act(() => opens.paint(performance.now()));
    await waitFor(() => expect(opens.marks()).toHaveLength(1));
    const parent = [...body.querySelectorAll("li")].find((item) => swapOpens(item));
    expect(parent !== undefined, "cannot decide: the swap would not open the item").toBe(true);
    opens.open(inboxOpenPrefix("2", "thread-1"));
    view.rerender(draw("2"));
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    expect(parent?.isConnected).toBe(true);
    expect(opens.marks(), "a mark before the new holders are painted").toHaveLength(1);
    act(() => opens.paint(performance.now()));
    await waitFor(() => expect(opens.marks()).toHaveLength(2));
    const [, second] = opens.marks();
    expect(second).toMatchObject({ render_source: "element" });
    expect(second).not.toHaveProperty("missed_paint");
  } finally {
    unmount?.();
    opens.restore();
    layout.mockRestore();
    main.remove();
  }
});

/** How far a table scrolls sideways: as far as its widest cell's words run past a column 100 px
 *  wide, at 8 px a character. */
function tableReach(table: HTMLTableElement): number {
  return Math.max(
    0,
    ...Array.from(
      table.querySelectorAll("td, th"),
      (cell) => (cell.textContent?.length ?? 0) * 8 - 100
    )
  );
}

/**
 * Gives every table a sideways scroll a browser holds within what the table's rows allow
 * (`tableReach`): each frame's layout clamps the offset, here each read, and a clamped offset
 * stays clamped when wider rows come back. A table off the page has no box to scroll, so it
 * loses its offset as it leaves the page, as Chromium's tables do when they are removed and put
 * back, even within one task; happy-dom's `disconnectedFromDocument` hook says when one leaves.
 * happy-dom keeps whatever it is given. Answers the restore.
 */
function clampTableScroll(): () => void {
  const offsets = new WeakMap<Element, number>();
  const reach = (table: HTMLTableElement): number => (table.isConnected ? tableReach(table) : 0);
  Object.defineProperty(HTMLTableElement.prototype, "scrollLeft", {
    configurable: true,
    get(this: HTMLTableElement): number {
      const offset = Math.min(offsets.get(this) ?? 0, reach(this));
      offsets.set(this, offset);
      return offset;
    },
    set(this: HTMLTableElement, offset: number) {
      offsets.set(this, Math.min(offset, reach(this)));
    },
  });
  const leaving = PropertySymbol.disconnectedFromDocument;
  const tables = HTMLTableElement.prototype as unknown as Record<
    symbol,
    (this: HTMLTableElement) => void
  >;
  const leave = tables[leaving];
  Object.defineProperty(HTMLTableElement.prototype, leaving, {
    configurable: true,
    value(this: HTMLTableElement) {
      offsets.set(this, 0);
      leave.call(this);
    },
  });
  return () => {
    Reflect.deleteProperty(HTMLTableElement.prototype, "scrollLeft");
    Reflect.deleteProperty(HTMLTableElement.prototype, leaving);
  };
}

/** A table of more than a batch's nodes whose widest rows come first: it reaches furthest
 *  sideways once its first rows are in, and less with each row it gives up from the top. */
const WIDE_FIRST = [
  "| Number | Words |",
  "|---|---|",
  ...Array.from({ length: 150 }, (_, row) => `| ${row} | ${"x".repeat(Math.max(1, 60 - row))} |`),
].join("\n");

test("a reselection's swap keeps the sideways offset of a table of more than a batch's nodes at every task end", async () => {
  const restoreScroll = clampTableScroll();
  const tree = displayTree(WIDE_FIRST);
  const draw = (generation: string, selected: boolean) => (
    <SelectedResult generation={generation} selected={selected}>
      <MarkdownBody markdown={WIDE_FIRST} taskComments={WHOLE_TEXT} tree={tree} />
    </SelectedResult>
  );
  const view = renderWithQueries(draw("1", true));
  let tasks: PageTasks | undefined;
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    const table = body.querySelector("table") as HTMLTableElement;
    const all = table.querySelectorAll("tr").length;
    table.scrollLeft = 40;
    expect(table.scrollLeft).toBe(40);
    view.rerender(draw("2", false));
    /** Each task end at which the new table showed its rows at another offset than the reader's. */
    const moved: string[] = [];
    let partial = 0;
    let ended = 0;
    tasks = pageTasks(() => {
      ended += 1;
      const swapped = [...body.querySelectorAll("table")].find((found) => found !== table);
      if (swapped?.querySelector("td") == null) return;
      const rows = swapped.querySelectorAll("tr").length;
      if (rows < all) partial += 1;
      if (swapped.scrollLeft !== 40)
        moved.push(`task ${ended}: ${swapped.scrollLeft} px, ${rows} rows`);
    });
    view.rerender(draw("3", true));
    tasks.until(() => !body.hasAttribute("data-markdown-pending"));
    tasks.restore();
    tasks = undefined;
    expect(partial).toBeGreaterThan(0);
    expect(moved).toEqual([]);
    const swapped = body.querySelector("table") as HTMLTableElement;
    expect(swapped === table).toBe(false);
    expect(body.querySelector("td")?.getAttribute("elementtiming")).toStartWith(
      inboxOpenPrefix("3", "thread-1")
    );
    expect(swapped.scrollLeft).toBe(40);
  } finally {
    tasks?.restore();
    view.unmount();
    restoreScroll();
  }
});

test("a reselection interrupted in the middle of its swap puts the old table's rows back at its sideways offset", async () => {
  const restoreScroll = clampTableScroll();
  const tree = displayTree(WIDE_FIRST);
  const draw = (generation: string, selected: boolean) => (
    <SelectedResult generation={generation} selected={selected}>
      <MarkdownBody markdown={WIDE_FIRST} taskComments={WHOLE_TEXT} tree={tree} />
    </SelectedResult>
  );
  const view = renderWithQueries(draw("1", true));
  let tasks: PageTasks | undefined;
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    const table = body.querySelector("table") as HTMLTableElement;
    const all = table.querySelectorAll("tr").length;
    table.scrollLeft = 40;
    view.rerender(draw("2", false));
    // Each task end lays out every table on the page, which clamps its offset.
    tasks = pageTasks(() => {
      for (const found of body.querySelectorAll("table")) void found.scrollLeft;
    });
    view.rerender(draw("3", true));
    tasks.until(() => body.querySelectorAll("table").length === 2);
    // The old table has given up its widest rows, so it can no longer stand at the offset.
    expect(tableReach(table)).toBeLessThan(40);
    view.rerender(draw("4", true));
    expect([body.querySelectorAll("table").length, body.querySelector("table") === table]).toEqual([
      1,
      true,
    ]);
    expect(table.querySelectorAll("tr").length).toBe(all);
    expect(table.scrollLeft).toBe(40);
    tasks.until(() => !body.hasAttribute("data-markdown-pending"));
    tasks.restore();
    tasks = undefined;
    const swapped = body.querySelector("table") as HTMLTableElement;
    expect([swapped === table, swapped.scrollLeft]).toEqual([false, 40]);
  } finally {
    tasks?.restore();
    view.unmount();
    restoreScroll();
  }
});

test("a reselection interrupted after a small wide table went out whole puts it back at its sideways offset", async () => {
  const restoreScroll = clampTableScroll();
  const markdown = `| Wide |\n|---|\n| ${"x".repeat(40)} |\n\n${"- x\n".repeat(300)}`;
  const tree = displayTree(markdown);
  const draw = (generation: string, selected: boolean) => (
    <SelectedResult generation={generation} selected={selected}>
      <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />
    </SelectedResult>
  );
  const view = renderWithQueries(draw("1", true));
  let tasks: PageTasks | undefined;
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    const table = body.querySelector("table") as HTMLTableElement;
    table.scrollLeft = 40;
    expect(table.scrollLeft).toBe(40);
    view.rerender(draw("2", false));
    // Each task end lays the old table out, wherever it is.
    tasks = pageTasks(() => {
      void table.scrollLeft;
    });
    view.rerender(draw("3", true));
    tasks.until(() => !table.isConnected);
    // The table went out whole in a task of a swap that still has the list to put in.
    expect(body).toHaveAttribute("data-markdown-pending");
    expect(table.scrollLeft).toBe(0);
    view.rerender(draw("4", true));
    expect([table.isConnected, body.querySelector("table") === table]).toEqual([true, true]);
    expect(table.scrollLeft).toBe(40);
    tasks.until(() => !body.hasAttribute("data-markdown-pending"));
    tasks.restore();
    tasks = undefined;
    const swapped = body.querySelector("table") as HTMLTableElement;
    expect([swapped === table, swapped.scrollLeft]).toEqual([false, 40]);
  } finally {
    tasks?.restore();
    view.unmount();
    restoreScroll();
  }
});

// A paint the parse worker answers runs in a task of its own, where portals mount at once; a
// streaming turn of the agent live view repaints that way.
test("a preserving repaint from the parse worker loads no copy of a picture it keeps into a node it leaves off the page", async () => {
  const leave = onDispatchPage();
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [
      {
        id: "artifact-shot",
        kind: "image",
        latest_version: 1,
        name: "shot.png",
        primary: false,
        slug: "shot-png",
      },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  });
  const worker = installFakeParseWorker();
  const first = `![shot.png](dispatch://CORE-1/artifact/shot-png@v1)\n\n${"Words a turn streams. ".repeat(100)}`;
  const draw = (markdown: string) => (
    <MarkdownBody markdown={markdown} preservePaintedNodes taskComments={WHOLE_TEXT} />
  );
  const view = renderWithQueries(draw(first));
  /** Each image given a source from the repaint on: each one the browser loads. */
  const loaded: HTMLImageElement[] = [];
  const setAttribute = Element.prototype.setAttribute;
  const sources = spyOn(Element.prototype, "setAttribute").mockImplementation(function (
    this: Element,
    name: string,
    value: string
  ) {
    if (this instanceof HTMLImageElement && name === "src") loaded.push(this);
    setAttribute.call(this, name, value);
  });
  try {
    const body = view.container.querySelector(".dispatch-markdown") as HTMLElement;
    await act(() => worker.answer(0));
    const shown = await waitFor(() => {
      const image = body.querySelector("[data-dispatch-picture] img");
      expect(image).not.toBeNull();
      return image;
    });
    loaded.length = 0;
    view.rerender(draw(`${first}\n\nSecond words.`));
    await act(() => worker.answer(1));
    await waitFor(() => {
      expect(body.textContent).toContain("Second words.");
      expect(body).not.toHaveAttribute("data-markdown-pending");
    });
    await act(async () => {});
    expect(body.querySelector("[data-dispatch-picture] img")).toBe(shown);
    expect(loaded.filter((image) => !image.isConnected).map((image) => image.outerHTML)).toEqual(
      []
    );
  } finally {
    sources.mockRestore();
    summary.mockRestore();
    view.unmount();
    restoreParseWorker();
    leave();
  }
});
