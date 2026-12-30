import { beforeAll, expect, spyOn, test } from "bun:test";
import { OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";
import { act, waitFor, within } from "@testing-library/react";
import { type ReactNode, useCallback, useLayoutEffect, useRef } from "react";
import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import type { IssueReferenceSummary } from "../../api/types";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { drawnSources } from "./drawn-sources";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { type TaskCommentScope, WHOLE_TEXT } from "./task-comments";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function canonical(node: Node): string {
  node = drawnSources.get(node) ?? node;
  if (node.nodeType === Node.TEXT_NODE) return JSON.stringify(node.nodeValue);
  if (!(node instanceof Element)) return "";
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

for (const [variant, preservePaintedNodes] of [
  ["block", false],
  ["inline", false],
  ["block", true],
] as const) {
  test(`a ${variant} body ${preservePaintedNodes ? "that keeps its nodes" : "that paints anew"} keeps a focused link focused when a reference it names resolves`, async () => {
    const held = Promise.withResolvers<IssueReferenceSummary>();
    const summary = spyOn(api, "getIssueSummary").mockImplementation(() => held.promise);
    const view = renderWithQueries(
      <MarkdownBody
        markdown="Read [a page elsewhere](https://example.com/a) and CORE-1."
        preservePaintedNodes={preservePaintedNodes}
        taskComments={WHOLE_TEXT}
        variant={variant}
      />
    );
    try {
      const link = await within(view.container).findByRole("link", { name: "a page elsewhere" });
      await waitFor(() => expect(summary).toHaveBeenCalled());
      expect(view.container.querySelector("a[data-dispatch-ref]")).toBeNull();
      link.focus();
      expect(document.activeElement).toBe(link);
      await act(async () => {
        held.resolve({
          documents: [],
          key: "CORE-1",
          project: "CORE",
          status: "in_progress",
          title: "Core one",
        });
        await held.promise;
      });
      await waitFor(() =>
        expect(
          view.container.querySelector('a[data-dispatch-ref="dispatch://CORE-1"]')
        ).not.toBeNull()
      );
      const focused = document.activeElement;
      expect({
        connected: focused?.isConnected,
        href: focused?.getAttribute("href"),
        inBody: view.container.contains(focused),
        text: focused?.textContent,
      }).toEqual({
        connected: true,
        href: "https://example.com/a",
        inBody: true,
        text: "a page elsewhere",
      });
    } finally {
      view.unmount();
      summary.mockRestore();
    }
  });
}

test("a large body that paints anew across tasks keeps a focused link focused when its text grows", async () => {
  const text = (tail: string) =>
    `${list(300)}\n\nRead [a page elsewhere](https://example.com/a).${tail}`;
  const view = mountPaint(text(""), MarkdownBody);
  try {
    await view.waitForPaint(0);
    const link = view.body.querySelector<HTMLElement>('a[href="https://example.com/a"]');
    if (link === null) throw new Error("The link was not drawn.");
    link.focus();
    expect(document.activeElement).toBe(link);
    await view.waitForPaint(view.rerender(text(" More.")));
    expect(view.body.textContent).toContain("More.");
    const focused = document.activeElement;
    expect({
      connected: focused?.isConnected,
      href: focused?.getAttribute("href"),
      inBody: view.body.contains(focused),
      replaced: focused !== link,
    }).toEqual({
      connected: true,
      href: "https://example.com/a",
      inBody: true,
      replaced: true,
    });
  } finally {
    view.unmount();
  }
});

export const bdlcPlantedTestError: number = "not a number";
