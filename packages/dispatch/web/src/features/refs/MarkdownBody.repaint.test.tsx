import { afterEach, beforeAll, describe, expect, spyOn, test } from "bun:test";
import { CardHeader } from "@legion/design/components/CardHeader";
import { OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";
import { act, waitFor, within } from "@testing-library/react";
import { type ReactNode, StrictMode, useCallback, useLayoutEffect, useRef, useState } from "react";

import { renderWithQueries } from "../../__tests__/query-provider";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { drawnSources } from "./drawn-sources";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { markdownWorkerThreshold } from "./markdown-worker-threshold";
import { flushTasks, installFakeParseWorker, restoreParseWorker } from "./parse-worker-fixture";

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
  const props = { onRendered, ...paint };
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
function MutatingBody({ markdown, onRendered, ...paint }: PaintProps): ReactNode {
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

/** The consumer keeps its renderer in React while CardHeader owns the actual title element. */
function AttachedMarkdownTitle({
  markdown,
  generation,
  mode = "rich",
}: {
  markdown: string;
  generation: number;
  mode?: "rich" | "plain" | "link";
}): ReactNode {
  const [root, setRoot] = useState<HTMLDivElement | null>(null);
  return (
    <>
      {mode === "rich" ? (
        <MarkdownBody
          attachRoot={root}
          elementTiming="attached-title"
          markdown={markdown}
          variant="inline"
        />
      ) : null}
      <CardHeader
        issue={
          mode === "rich"
            ? {
                kind: "item",
                title: { words: "Rich title", rootRef: setRoot },
                headingLevel: 3,
                dataAttributes: { "data-title-owner": "foundation" },
              }
            : {
                kind: "item",
                title: mode === "plain" ? "Plain title" : "Linked title",
                href: mode === "link" ? "/issues/CORE-9" : undefined,
                headingLevel: 3,
              }
        }
        key={generation}
      />
    </>
  );
}

function expectRetiredMarkdownTitle(root: HTMLElement): void {
  expect(root.isConnected).toBe(false);
  expect(root).toBeEmptyDOMElement();
  expect(root).not.toHaveClass("dispatch-markdown");
  expect(root).not.toHaveAttribute("data-markdown-pending");
  expect(root).not.toHaveAttribute("data-markdown-fallback");
  expect(root).not.toHaveAttribute("elementtiming");
  expect(root).toHaveAttribute("data-title-owner", "foundation");
  expect(root).toHaveAttribute("role", "heading");
  expect(root).toHaveAttribute("aria-level", "3");
}

describe("attached card title lifetime", () => {
  afterEach(restoreParseWorker);

  test("StrictMode title updates and root replacement discard a pending paint, and remount paints only the current title", async () => {
    const worker = installFakeParseWorker();
    const before = `**Retired title** ${"old ".repeat(markdownWorkerThreshold)}`;
    const current = `**Current title** ${"new ".repeat(markdownWorkerThreshold)}`;
    const draw = (markdown: string, generation: number) => (
      <StrictMode>
        <AttachedMarkdownTitle generation={generation} markdown={markdown} />
      </StrictMode>
    );
    const view = renderWithQueries(draw(before, 0));
    try {
      const original = within(view.container).getByRole("heading", { level: 3 });
      await worker.waitForRequests(1);
      expect(original).toHaveAttribute("data-markdown-pending", "true");
      expect(original.textContent).toBe(before);

      view.rerender(draw(current, 0));
      expect(within(view.container).getByRole("heading", { level: 3 })).toBe(original);
      expect(original.textContent).toBe(current);
      view.rerender(draw(current, 1));
      const replacement = within(view.container).getByRole("heading", { level: 3 });
      expect(replacement).not.toBe(original);
      expectRetiredMarkdownTitle(original);

      await act(() => worker.answer(0));
      await worker.waitForRequests(2);
      expect(replacement).not.toHaveTextContent("Retired title");
      expectRetiredMarkdownTitle(original);
      await act(() => worker.answer(1));
      await waitFor(() => {
        expect(
          within(replacement).getByText("Current title", { selector: "strong" })
        ).toBeDefined();
        expect(replacement).not.toHaveAttribute("data-markdown-pending");
      });
      expect(replacement).not.toHaveAttribute("data-markdown-fallback");
      expectRetiredMarkdownTitle(original);

      view.rerender(<StrictMode />);
      expectRetiredMarkdownTitle(replacement);
      view.rerender(draw(current, 2));
      const remounted = within(view.container).getByRole("heading", { level: 3 });
      await waitFor(() =>
        expect(within(remounted).getByText("Current title", { selector: "strong" })).toBeDefined()
      );
      expect(remounted).not.toBe(replacement);
      expect(remounted).not.toHaveAttribute("data-markdown-pending");
      expectRetiredMarkdownTitle(original);
      expectRetiredMarkdownTitle(replacement);
      view.rerender(<StrictMode />);
      expectRetiredMarkdownTitle(remounted);
    } finally {
      view.unmount();
    }
  });

  test("rich to plain to linked titles retire the old paint and its attachment attributes under StrictMode", async () => {
    const markdown = "A **rich title** with [the old link](https://example.test/old).";
    const draw = (mode: "rich" | "plain" | "link") => (
      <StrictMode>
        <AttachedMarkdownTitle generation={0} markdown={markdown} mode={mode} />
      </StrictMode>
    );
    const view = renderWithQueries(draw("rich"));
    try {
      const rich = within(view.container).getByRole("heading", { level: 3 });
      await waitFor(() => expect(rich.querySelector("strong")).toHaveTextContent("rich title"));
      expect(within(rich).getByRole("link", { name: "the old link" })).toHaveAttribute(
        "href",
        "https://example.test/old"
      );
      expect(rich).toHaveAttribute("elementtiming", "attached-title");

      view.rerender(draw("plain"));
      expect(
        within(view.container).getByRole("heading", { name: "Plain title", level: 3 })
      ).toBeDefined();
      expectRetiredMarkdownTitle(rich);
      view.rerender(draw("link"));
      const linked = within(view.container).getByRole("heading", {
        name: "Linked title",
        level: 3,
      });
      expect(within(linked).getByRole("link", { name: "Linked title" })).toHaveAttribute(
        "href",
        "/issues/CORE-9"
      );
      await flushTasks();
      expect(within(view.container).queryByRole("link", { name: "the old link" })).toBeNull();
      expectRetiredMarkdownTitle(rich);
    } finally {
      view.unmount();
    }
  });
});
