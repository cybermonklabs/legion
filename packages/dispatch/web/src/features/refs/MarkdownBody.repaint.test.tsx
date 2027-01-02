import { beforeAll, expect, spyOn, test } from "bun:test";
import type { IssueReferenceSummary } from "@legion/contracts";
import { OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";
import { useQueryClient } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the hover-intent site below needs a pointer event user-event cannot send (a pointerType and a relatedTarget).
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useCallback, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { MemoryRouter } from "react-router-dom";
import { pictureDocument } from "../../__tests__/document-rows";
import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import * as readersPlace from "../../lib/readers-place";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import type { AskBlockHost } from "../doc/typed-block-drawing";
import { drawnSources } from "./drawn-sources";
import { HELD_IMAGE_SOURCE } from "./held-markdown";
import { MarkdownBody } from "./MarkdownBody";
import { TextAskCard } from "./markdown-cards";
import { warmMarkdownRenderer } from "./markdown-engine";
import { installFakeParseWorker, restoreParseWorker } from "./parse-worker-fixture";
import { closeRefPreview, RefPreviewHost } from "./RefPreview";
import { documentSummaryQuery } from "./reference-queries";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { type TaskCommentScope, WHOLE_TEXT } from "./task-comments";
import {
  MarkdownPortals,
  type PaintMarkdown,
  type PaintMarkdownInSlices,
  useRenderedMarkdown,
} from "./useRenderedMarkdown";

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

const CORE_ONE: IssueReferenceSummary = {
  documents: ["shot-png", "a-png", "b-png", "c-png", "north-png", "south-png"].map(pictureDocument),
  key: "CORE-1",
  project: "CORE",
  status: "in_progress",
  title: "Core one",
};

function focusedSpot(container: HTMLElement) {
  const focused = document.activeElement;
  if (!(focused instanceof HTMLElement) || !container.contains(focused)) {
    return { inBody: false, tag: focused?.tagName ?? null };
  }
  return {
    bare: focused.getAttribute("data-dispatch-bare"),
    href: focused.getAttribute("href"),
    inBody: true,
    picture: focused.getAttribute("data-dispatch-picture"),
    reference: focused.getAttribute("data-dispatch-ref"),
    tag: focused.tagName,
    text: focused.textContent,
  };
}

const resolvingCases = [
  {
    drawn: 'a[href="https://example.com/a"]',
    expected: { href: "https://example.com/a", inBody: true, text: "a page elsewhere" },
    markdown: "Read [a page elsewhere](https://example.com/a) and CORE-1.",
    name: "a link",
    target: 'a[href="https://example.com/a"]',
  },
  {
    drawn: 'a[data-dispatch-ref="dispatch://CORE-1"]',
    expected: { bare: null, inBody: true, reference: "dispatch://CORE-1", tag: "A" },
    markdown: "See CORE-1 and [the issue](dispatch://CORE-1).",
    name: "a reference link its author wrote, when the same reference in its words becomes a link",
    target: 'a[data-dispatch-ref="dispatch://CORE-1"]',
  },
  {
    drawn: "a[data-dispatch-picture] img",
    expected: { inBody: true, picture: "dispatch://CORE/artifact/shot-png@v1", tag: "A" },
    markdown: "![shot.png](dispatch://CORE/artifact/shot-png@v1) beside CORE-1.",
    name: "a picture",
    target: "a[data-dispatch-picture]",
  },
] as const;

function PictureRead({ children }: { readonly children: ReactNode }): ReactNode {
  const client = useQueryClient();
  useState(() =>
    client.setQueryData(documentSummaryQuery("CORE", "shot-png").queryKey, {
      id: "artifact-shot-png",
      kind: "image",
      latest_version: 1,
      name: "shot.png",
      project: "CORE",
      slug: "shot-png",
    })
  );
  return children;
}

for (const [variant, preservePaintedNodes] of [
  ["block", false],
  ["inline", false],
  ["block", true],
] as const) {
  for (const { drawn, expected, markdown, name, target } of resolvingCases) {
    test(`a ${variant} body ${preservePaintedNodes ? "that keeps its nodes" : "that paints anew"} keeps focus on ${name} when a reference it names resolves`, async () => {
      const held = Promise.withResolvers<IssueReferenceSummary>();
      const summary = spyOn(api, "getIssueSummary").mockImplementation(() => held.promise);
      const view = renderWithQueries(
        <MarkdownBody
          markdown={markdown}
          preservePaintedNodes={preservePaintedNodes}
          taskComments={WHOLE_TEXT}
          variant={variant}
        />,
        { wrapper: PictureRead }
      );
      try {
        await waitFor(() => {
          expect(summary).toHaveBeenCalled();
          expect(view.container.querySelectorAll(target)).toHaveLength(1);
          expect(view.container.querySelector(drawn)).not.toBeNull();
        });
        expect(view.container.querySelector("[data-dispatch-bare]")).toBeNull();
        const before = view.container.querySelector<HTMLElement>(target);
        before?.focus();
        expect(document.activeElement).toBe(before);
        await act(async () => {
          held.resolve(CORE_ONE);
          await held.promise;
        });
        await waitFor(() =>
          expect(
            view.container.querySelector('[data-dispatch-bare="key"][data-dispatch-ref]')
          ).not.toBeNull()
        );
        expect(focusedSpot(view.container)).toMatchObject(expected);
      } finally {
        view.unmount();
        summary.mockRestore();
      }
    });
  }
}

test("a body that paints anew keeps focus on the words of a reference link when an edit swaps two links to that reference", async () => {
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue(CORE_ONE);
  const view = mountPaint("[one](dispatch://CORE-1) and [two](dispatch://CORE-1).", MarkdownBody);
  const links = () =>
    Array.from(view.body.querySelectorAll<HTMLElement>('a[data-dispatch-ref="dispatch://CORE-1"]'));
  const words = () => links().map((link) => link.textContent?.trim());
  try {
    await view.waitForPaint(0);
    await waitFor(() => expect(words()).toEqual(["one", "two"]));
    const two = links()[1];
    two?.focus();
    expect(document.activeElement).toBe(two);
    await view.waitForPaint(
      view.rerender("[two](dispatch://CORE-1) and [one](dispatch://CORE-1).")
    );
    await waitFor(() => expect(words()).toEqual(["two", "one"]));
    expect(document.activeElement).not.toBe(two);
    expect(document.activeElement).toBe(links()[0]);
  } finally {
    view.unmount();
    summary.mockRestore();
  }
});

test("a body that paints anew leaves the focus off when an edit deletes the focused one of two links to a reference", async () => {
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue(CORE_ONE);
  const view = mountPaint("[one](dispatch://CORE-1) and [two](dispatch://CORE-1).", MarkdownBody);
  const links = () =>
    Array.from(view.body.querySelectorAll<HTMLElement>('a[data-dispatch-ref="dispatch://CORE-1"]'));
  try {
    await view.waitForPaint(0);
    await waitFor(() => expect(links()).toHaveLength(2));
    links()[0]?.focus();
    await view.waitForPaint(view.rerender("Only [two](dispatch://CORE-1)."));
    await waitFor(() => expect(links().map((link) => link.textContent?.trim())).toEqual(["two"]));
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
    summary.mockRestore();
  }
});

test("a body that paints anew leaves the focus off when an edit deletes the focused one of two links with the same address and words", async () => {
  const view = mountPaint(
    "[same](https://example.com/a) and [same](https://example.com/a).",
    MarkdownBody
  );
  const links = () =>
    Array.from(view.body.querySelectorAll<HTMLElement>('a[href="https://example.com/a"]'));
  try {
    await view.waitForPaint(0);
    await waitFor(() => expect(links()).toHaveLength(2));
    links()[0]?.focus();
    expect(document.activeElement).toBe(links()[0]);
    await view.waitForPaint(view.rerender("Only [same](https://example.com/a)."));
    await waitFor(() => expect(links()).toHaveLength(1));
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
  }
});

test("a link's preview that the reader closed with Escape stays closed when the link's new copy takes the focus back, and one the reader opened again opens again", async () => {
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue(CORE_ONE);
  const issue = spyOn(api, "getIssue").mockImplementation(() => new Promise(() => {}));
  const text = (tail: string) => `Read [the issue](dispatch://CORE-1).${tail}`;
  const view = renderWithQueries(
    <>
      <MarkdownBody markdown={text("")} taskComments={WHOLE_TEXT} />
      <RefPreviewHost />
    </>,
    { wrapper: MemoryRouter }
  );
  const link = () =>
    view.container.querySelector<HTMLElement>('a[data-dispatch-ref="dispatch://CORE-1"]');
  const redraw = async (tail: string, was: HTMLElement | null) => {
    view.rerender(
      <>
        <MarkdownBody markdown={text(tail)} taskComments={WHOLE_TEXT} />
        <RefPreviewHost />
      </>
    );
    await waitFor(() => {
      expect(view.container.textContent).toContain(tail.trim());
      expect(link()).not.toBe(was);
      expect(document.activeElement).toBe(link());
    });
  };
  try {
    await waitFor(() => expect(link()).not.toBeNull());
    act(() => {
      link()?.focus();
    });
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-1");
    await redraw(" Then more.", link());
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-1");
    await userEvent.setup().keyboard("{Escape}");
    expect(screen.queryByRole("tooltip")).toBeNull();
    await redraw(" Then more again.", link());
    expect(screen.queryByRole("tooltip")).toBeNull();
    await redraw(" And once more.", link());
    expect(screen.queryByRole("tooltip")).toBeNull();
    act(() => {
      link()?.blur();
    });
    act(() => {
      link()?.focus();
    });
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-1");
    await redraw(" And the last.", link());
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-1");
  } finally {
    view.unmount();
    closeRefPreview();
    issue.mockRestore();
    summary.mockRestore();
  }
});

for (const closing of ["the pointer left it", "the reader closed it with Escape"] as const) {
  test(`a link's preview that the reader closed with Escape stays closed when the link's new copy takes the focus back after the pointer opened another link's preview and ${closing}`, async () => {
    const titles: Record<string, string> = { "CORE-1": "Core one", "CORE-2": "Core two" };
    const summary = spyOn(api, "getIssueSummary").mockImplementation(async (key: string) => ({
      ...CORE_ONE,
      key,
      title: titles[key] ?? key,
    }));
    const issue = spyOn(api, "getIssue").mockImplementation(() => new Promise(() => {}));
    const text = (tail: string) =>
      `Read [the issue](dispatch://CORE-1) and [the other](dispatch://CORE-2).${tail}`;
    const view = renderWithQueries(
      <>
        <MarkdownBody markdown={text("")} taskComments={WHOLE_TEXT} />
        <RefPreviewHost />
      </>,
      { wrapper: MemoryRouter }
    );
    const link = (key: string) =>
      view.container.querySelector<HTMLElement>(`a[data-dispatch-ref="dispatch://${key}"]`);
    try {
      await waitFor(() => expect(link("CORE-2")).not.toBeNull());
      act(() => {
        link("CORE-1")?.focus();
      });
      expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-1");
      await userEvent.setup().keyboard("{Escape}");
      expect(screen.queryByRole("tooltip")).toBeNull();
      const other = link("CORE-2");
      if (other === null) throw new Error("The other link was not drawn.");
      // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
      fireEvent.pointerOver(other, { pointerType: "mouse" });
      await waitFor(() => expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-2"));
      if (closing === "the pointer left it") {
        // The hover bridge reads relatedTarget; user-event's pointer API cannot set it.
        fireEvent.pointerOut(other, { pointerType: "mouse", relatedTarget: document.body });
      } else {
        await userEvent.setup().keyboard("{Escape}");
      }
      await waitFor(() => expect(screen.queryByRole("tooltip")).toBeNull());
      const was = link("CORE-1");
      expect(document.activeElement).toBe(was);
      view.rerender(
        <>
          <MarkdownBody markdown={text(" Then more.")} taskComments={WHOLE_TEXT} />
          <RefPreviewHost />
        </>
      );
      await waitFor(() => {
        expect(view.container.textContent).toContain("Then more.");
        expect(link("CORE-1")).not.toBe(was);
        expect(document.activeElement).toBe(link("CORE-1"));
      });
      expect(screen.queryByRole("tooltip")).toBeNull();
    } finally {
      view.unmount();
      closeRefPreview();
      issue.mockRestore();
      summary.mockRestore();
    }
  });
}

test("a body that paints anew keeps focus on a picture's caption when an edit swaps two pictures of one artifact", async () => {
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue(CORE_ONE);
  const shot = (caption: string) => `![${caption}](dispatch://CORE-1/artifact/shot-png@v1)`;
  const view = mountPaint(`${shot("a.png")} and ${shot("b.png")}.`, MarkdownBody);
  const pictures = () =>
    Array.from(view.body.querySelectorAll<HTMLElement>("a[data-dispatch-picture]"));
  const captions = () => pictures().map((link) => link.getAttribute("data-picture-caption"));
  try {
    await view.waitForPaint(0);
    await waitFor(() => {
      expect(captions()).toEqual(["a.png", "b.png"]);
      expect(view.body.querySelectorAll("a[data-dispatch-picture] img")).toHaveLength(2);
    });
    pictures()[1]?.focus();
    await view.waitForPaint(view.rerender(`${shot("b.png")} and ${shot("a.png")}.`));
    await waitFor(() => expect(captions()).toEqual(["b.png", "a.png"]));
    expect(document.activeElement).toBe(pictures()[0]);
  } finally {
    view.unmount();
    summary.mockRestore();
  }
});

function HeldMarkdownBody(props: PaintProps): ReactNode {
  return (
    <ReferenceReadsHeld.Provider value={true}>
      <MarkdownBody {...props} />
    </ReferenceReadsHeld.Provider>
  );
}

function InlineMarkdownBody(props: PaintProps): ReactNode {
  return <MarkdownBody {...props} variant="inline" />;
}

for (const held of [false, true]) {
  for (const destination of ["dispatch://CORE-1", "https://example.com/a"]) {
    test(`a body that paints anew ${held ? "while its reads are held " : ""}keeps focus on a linked picture when an edit swaps two pictures linked to ${destination}`, async () => {
      const summary = spyOn(api, "getIssueSummary").mockResolvedValue(CORE_ONE);
      const shot = (caption: string) =>
        `[![${caption}](dispatch://CORE-1/artifact/shot-png@v1)](${destination})`;
      const view = mountPaint(
        `${shot("a.png")} and ${shot("b.png")}.`,
        held ? HeldMarkdownBody : MarkdownBody
      );
      const links = () =>
        Array.from(view.body.querySelectorAll<HTMLElement>("a")).filter(
          (link) => link.querySelector("[data-dispatch-picture]") !== null
        );
      const captionOf = (link: Element | null | undefined) =>
        link?.querySelector("[data-dispatch-picture]")?.getAttribute("data-picture-caption");
      try {
        await view.waitForPaint(0);
        await waitFor(() => expect(links().map(captionOf)).toEqual(["a.png", "b.png"]));
        links()[1]?.focus();
        expect(document.activeElement).toBe(links()[1]);
        await view.waitForPaint(view.rerender(`${shot("b.png")} and ${shot("a.png")}.`));
        await waitFor(() => expect(links().map(captionOf)).toEqual(["b.png", "a.png"]));
        expect(document.activeElement).toBe(links()[0]);
      } finally {
        view.unmount();
        summary.mockRestore();
      }
    });
  }
}

const WEB_PICTURE_SWAPS = [
  { differs: "source", held: false },
  { differs: "source", held: true },
  { differs: "caption", held: false },
] as const;

for (const { differs, held } of WEB_PICTURE_SWAPS) {
  for (const destination of ["dispatch://CORE-1", "https://example.com/a"]) {
    test(`a body that paints anew ${held ? "while its reads are held " : ""}keeps focus on a linked web picture when an edit swaps two pictures that differ only in ${differs}, linked to ${destination}`, async () => {
      const summary = spyOn(api, "getIssueSummary").mockResolvedValue(CORE_ONE);
      const shot = (name: string) =>
        differs === "source"
          ? `[![chart](https://images.example/${name})](${destination})`
          : `[![${name}](https://images.example/chart.png)](${destination})`;
      const view = mountPaint(
        `${shot("a.png")} and ${shot("b.png")}.`,
        held ? HeldMarkdownBody : MarkdownBody
      );
      const links = () =>
        Array.from(view.body.querySelectorAll<HTMLElement>("a")).filter(
          (link) => link.querySelector("img") !== null
        );
      const nameOf = (link: Element | null | undefined) => {
        const picture = link?.querySelector("img");
        const named =
          differs === "caption"
            ? picture?.getAttribute("alt")
            : picture?.getAttribute(held ? HELD_IMAGE_SOURCE : "src");
        return named?.replace("https://images.example/", "");
      };
      try {
        await view.waitForPaint(0);
        await waitFor(() => expect(links().map(nameOf)).toEqual(["a.png", "b.png"]));
        const was = links()[1];
        was?.focus();
        expect(document.activeElement).toBe(was);
        await view.waitForPaint(view.rerender(`${shot("b.png")} and ${shot("a.png")}.`));
        await waitFor(() => expect(links().map(nameOf)).toEqual(["b.png", "a.png"]));
        expect(was?.isConnected).toBe(false);
        expect(document.activeElement).toBe(links()[0]);
      } finally {
        view.unmount();
        summary.mockRestore();
      }
    });
  }
}

const PICTURE_KINDS = {
  Dispatch: {
    address: (name: string) => `dispatch://CORE-1/artifact/${name}@v1`,
    caption: (picture: Element | null | undefined) => picture?.getAttribute("data-picture-caption"),
    find: "[data-dispatch-picture]",
    source: (picture: Element | null | undefined) =>
      picture
        ?.getAttribute("data-dispatch-picture")
        ?.match(/^dispatch:\/\/CORE-1\/artifact\/(.+)@v1$/)?.[1],
    title: "data-picture-title",
  },
  web: {
    address: (name: string) => `https://images.example/${name}`,
    caption: (picture: Element | null | undefined) => picture?.getAttribute("alt"),
    find: "img",
    source: (picture: Element | null | undefined) =>
      (picture?.getAttribute(HELD_IMAGE_SOURCE) ?? picture?.getAttribute("src"))?.replace(
        "https://images.example/",
        ""
      ),
    title: "title",
  },
} as const;

const PICTURE_BODIES = [
  ["a body that paints anew", MarkdownBody],
  ["a body that paints anew while its reads are held", HeldMarkdownBody],
  ["a one-line body that paints anew", InlineMarkdownBody],
] as const;

for (const [body, Body] of PICTURE_BODIES) {
  for (const [kind, shape] of Object.entries(PICTURE_KINDS)) {
    for (const changes of ["caption", "source"] as const) {
      for (const destination of ["dispatch://CORE-1", "https://example.com/a"]) {
        test(`${body} keeps focus on the only link around a ${kind} picture when an edit changes only the picture's ${changes}, linked to ${destination}`, async () => {
          const summary = spyOn(api, "getIssueSummary").mockResolvedValue(CORE_ONE);
          const before = { caption: "chart", source: kind === "web" ? "a.png" : "a-png" };
          const after =
            changes === "caption"
              ? { ...before, caption: "quarterly chart" }
              : { ...before, source: kind === "web" ? "b.png" : "b-png" };
          const text = ({ caption, source }: typeof before) =>
            `Read [![${caption}](${shape.address(source)})](${destination}) now.`;
          const view = mountPaint(text(before), Body);
          const links = () =>
            Array.from(view.body.querySelectorAll<HTMLElement>("a")).filter(
              (link) => link.querySelector(shape.find) !== null
            );
          const shown = () => {
            const picture = links()[0]?.querySelector(shape.find);
            return { caption: shape.caption(picture), source: shape.source(picture) };
          };
          try {
            await view.waitForPaint(0);
            await waitFor(() => expect(shown()).toEqual(before));
            const was = links()[0];
            was?.focus();
            expect(document.activeElement).toBe(was);
            await view.waitForPaint(view.rerender(text(after)));
            await waitFor(() => expect(shown()).toEqual(after));
            expect(was?.isConnected).toBe(false);
            expect(links()).toHaveLength(1);
            expect(document.activeElement).toBe(links()[0]);
          } finally {
            view.unmount();
            summary.mockRestore();
          }
        });
      }
    }
  }
}

for (const [body, Body] of PICTURE_BODIES) {
  for (const [kind, shape] of Object.entries(PICTURE_KINDS)) {
    for (const destination of ["dispatch://CORE-1", "https://example.com/a"]) {
      test(`${body} keeps focus on the only link around a ${kind} picture when an edit changes only the words after it, linked to ${destination}`, async () => {
        const summary = spyOn(api, "getIssueSummary").mockResolvedValue(CORE_ONE);
        const picture = { caption: "chart", source: kind === "web" ? "a.png" : "a-png" };
        const text = (tail: string) =>
          `Read [![${picture.caption}](${shape.address(picture.source)})](${destination}) ${tail}.`;
        const view = mountPaint(text("now"), Body);
        const links = () =>
          Array.from(view.body.querySelectorAll<HTMLElement>("a")).filter(
            (link) => link.querySelector(shape.find) !== null
          );
        const shown = () => {
          const drawn = links()[0]?.querySelector(shape.find);
          return { caption: shape.caption(drawn), source: shape.source(drawn) };
        };
        try {
          await view.waitForPaint(0);
          await waitFor(() => expect(shown()).toEqual(picture));
          const was = links()[0];
          was?.focus();
          expect(document.activeElement).toBe(was);
          await view.waitForPaint(view.rerender(text("later")));
          await waitFor(() => expect(view.body.textContent).toContain("later."));
          expect(shown()).toEqual(picture);
          expect(was?.isConnected).toBe(false);
          expect(links()).toHaveLength(1);
          expect(document.activeElement).toBe(links()[0]);
        } finally {
          view.unmount();
          summary.mockRestore();
        }
      });
    }
  }
}

for (const [body, Body] of PICTURE_BODIES) {
  for (const [kind, shape] of Object.entries(PICTURE_KINDS)) {
    for (const destination of ["dispatch://CORE-1", "https://example.com/a"]) {
      const mountLinks = (titles: readonly string[]) => {
        const summary = spyOn(api, "getIssueSummary").mockResolvedValue(CORE_ONE);
        const source = kind === "web" ? "a.png" : "a-png";
        const text = (named: readonly string[]) =>
          `Read ${named
            .map((title) => `[![chart](${shape.address(source)} "${title}")](${destination})`)
            .join(" and ")} now.`;
        const view = mountPaint(text(titles), Body);
        const links = () =>
          Array.from(view.body.querySelectorAll<HTMLElement>("a")).filter(
            (link) => link.querySelector(shape.find) !== null
          );
        const shown = () =>
          links().map((link) => link.querySelector(shape.find)?.getAttribute(shape.title));
        const edit = (named: readonly string[]) => view.rerender(text(named));
        const done = () => {
          view.unmount();
          summary.mockRestore();
        };
        return { done, edit, links, shown, view };
      };

      test(`${body} keeps focus on a link around a ${kind} picture when an edit swaps it with one whose picture differs only in its title, linked to ${destination}`, async () => {
        const { done, edit, links, shown, view } = mountLinks(["North", "South"]);
        try {
          await view.waitForPaint(0);
          await waitFor(() => expect(shown()).toEqual(["North", "South"]));
          const was = links()[0];
          was?.focus();
          expect(document.activeElement).toBe(was);
          await view.waitForPaint(edit(["South", "North"]));
          await waitFor(() => expect(shown()).toEqual(["South", "North"]));
          expect(was?.isConnected).toBe(false);
          expect(document.activeElement).toBe(links()[1]);
        } finally {
          done();
        }
      });

      test(`${body} keeps focus on the only link around a ${kind} picture when an edit changes only the picture's title, linked to ${destination}`, async () => {
        const { done, edit, links, shown, view } = mountLinks(["North"]);
        try {
          await view.waitForPaint(0);
          await waitFor(() => expect(shown()).toEqual(["North"]));
          const was = links()[0];
          was?.focus();
          expect(document.activeElement).toBe(was);
          await view.waitForPaint(edit(["East"]));
          await waitFor(() => expect(shown()).toEqual(["East"]));
          expect(was?.isConnected).toBe(false);
          expect(document.activeElement).toBe(links()[0]);
        } finally {
          done();
        }
      });
    }
  }
}

for (const changes of ["caption", "source"] as const) {
  for (const destination of ["dispatch://CORE-1", "https://example.com/a"]) {
    test(`a body that paints anew keeps focus on the only link around a Dispatch picture that did not load when an edit changes only the picture's ${changes}, linked to ${destination}`, async () => {
      const summary = spyOn(api, "getIssueSummary").mockResolvedValue(CORE_ONE);
      const before = { caption: "chart", source: "a-png" };
      const after =
        changes === "caption"
          ? { ...before, caption: "quarterly chart" }
          : { ...before, source: "b-png" };
      const text = ({ caption, source }: typeof before) =>
        `Read [![${caption}](${PICTURE_KINDS.Dispatch.address(source)})](${destination}) now.`;
      const view = mountPaint(text(before), MarkdownBody);
      const links = () =>
        Array.from(view.body.querySelectorAll<HTMLElement>("a")).filter(
          (link) => link.querySelector("[data-dispatch-picture]") !== null
        );
      const shown = () => {
        const picture = links()[0]?.querySelector("[data-dispatch-picture]");
        return {
          caption: PICTURE_KINDS.Dispatch.caption(picture),
          source: PICTURE_KINDS.Dispatch.source(picture),
        };
      };
      try {
        await view.waitForPaint(0);
        await waitFor(() => expect(shown()).toEqual(before));
        const image = await waitFor(() => {
          const drawn = links()[0]?.querySelector("[data-dispatch-picture] img");
          if (!drawn) throw new Error("The picture was not drawn.");
          return drawn;
        });
        // A picture failing to load is an `error` event, which user-event has no form for.
        fireEvent.error(image);
        await waitFor(() => {
          expect(links()[0]?.querySelector("img")).toBeNull();
          expect(links()[0]?.textContent).not.toBe("");
        });
        const was = links()[0];
        was?.focus();
        expect(document.activeElement).toBe(was);
        await view.waitForPaint(view.rerender(text(after)));
        await waitFor(() => expect(shown()).toEqual(after));
        expect(was?.isConnected).toBe(false);
        expect(links()).toHaveLength(1);
        expect(document.activeElement).toBe(links()[0]);
      } finally {
        view.unmount();
        summary.mockRestore();
      }
    });
  }
}

for (const held of [false, true]) {
  const body = `a body that paints anew${held ? " while its reads are held" : ""}`;
  const destination = "https://example.com/a";
  const shot = (name: string) =>
    `[![chart](dispatch://CORE-1/artifact/${name}@v1)](${destination})`;
  const pictureLinks = (root: HTMLElement) =>
    Array.from(root.querySelectorAll<HTMLElement>(`a[href="${destination}"]`)).map((link) =>
      link.querySelector("[data-dispatch-picture]")?.getAttribute("data-dispatch-picture")
    );

  test(`${body} keeps focus on the only picture link to an address when an edit moves it behind a plain link with the same words and changes its picture`, async () => {
    const summary = spyOn(api, "getIssueSummary").mockResolvedValue(CORE_ONE);
    const view = mountPaint(
      `${shot("a-png")} and [chart](${destination}).`,
      held ? HeldMarkdownBody : MarkdownBody
    );
    const links = () =>
      Array.from(view.body.querySelectorAll<HTMLElement>(`a[href="${destination}"]`));
    try {
      await view.waitForPaint(0);
      await waitFor(() =>
        expect(pictureLinks(view.body)).toEqual(["dispatch://CORE-1/artifact/a-png@v1", undefined])
      );
      const was = links()[0];
      was?.focus();
      expect(document.activeElement).toBe(was);
      await view.waitForPaint(view.rerender(`[chart](${destination}) and ${shot("b-png")}.`));
      await waitFor(() =>
        expect(pictureLinks(view.body)).toEqual([undefined, "dispatch://CORE-1/artifact/b-png@v1"])
      );
      expect(was?.isConnected).toBe(false);
      expect(document.activeElement).toBe(links()[1]);
    } finally {
      view.unmount();
      summary.mockRestore();
    }
  });

  test(`${body} leaves the focus off when an edit deletes the focused one of two picture links to an address`, async () => {
    const summary = spyOn(api, "getIssueSummary").mockResolvedValue(CORE_ONE);
    const view = mountPaint(
      `${shot("a-png")} and ${shot("c-png")}.`,
      held ? HeldMarkdownBody : MarkdownBody
    );
    const links = () =>
      Array.from(view.body.querySelectorAll<HTMLElement>(`a[href="${destination}"]`));
    try {
      await view.waitForPaint(0);
      await waitFor(() =>
        expect(pictureLinks(view.body)).toEqual([
          "dispatch://CORE-1/artifact/a-png@v1",
          "dispatch://CORE-1/artifact/c-png@v1",
        ])
      );
      const was = links()[0];
      was?.focus();
      expect(document.activeElement).toBe(was);
      await view.waitForPaint(view.rerender(`${shot("c-png")}.`));
      await waitFor(() =>
        expect(pictureLinks(view.body)).toEqual(["dispatch://CORE-1/artifact/c-png@v1"])
      );
      expect(was?.isConnected).toBe(false);
      expect(document.activeElement).toBe(document.body);
    } finally {
      view.unmount();
      summary.mockRestore();
    }
  });
}

const TITLED_LINKS = [
  ["a body that paints anew", "a picture link", MarkdownBody],
  ["a body that paints anew while its reads are held", "a picture link", HeldMarkdownBody],
  ["a body that paints anew", "a link", MarkdownBody],
] as const;

for (const [body, kind, Body] of TITLED_LINKS) {
  const destination = "https://example.com/a";
  const words = kind === "a link" ? "chart" : "![chart](dispatch://CORE-1/artifact/a-png@v1)";
  const link = (title: string) => `[${words}](${destination} "${title}")`;
  const mountTitled = (markdown: string) => {
    const summary = spyOn(api, "getIssueSummary").mockResolvedValue(CORE_ONE);
    const view = mountPaint(markdown, Body);
    const links = () =>
      Array.from(view.body.querySelectorAll<HTMLElement>(`a[href="${destination}"]`));
    const titles = () => links().map((each) => each.getAttribute("title"));
    const done = () => {
      view.unmount();
      summary.mockRestore();
    };
    return { done, links, titles, view };
  };

  test(`${body} keeps focus on ${kind} when an edit swaps it with one that differs only in its title`, async () => {
    const { done, links, titles, view } = mountTitled(
      `${link("first title")} and ${link("second title")}.`
    );
    try {
      await view.waitForPaint(0);
      await waitFor(() => expect(titles()).toEqual(["first title", "second title"]));
      const was = links()[0];
      was?.focus();
      expect(document.activeElement).toBe(was);
      await view.waitForPaint(view.rerender(`${link("second title")} and ${link("first title")}.`));
      await waitFor(() => expect(titles()).toEqual(["second title", "first title"]));
      expect(was?.isConnected).toBe(false);
      expect(document.activeElement).toBe(links()[1]);
    } finally {
      done();
    }
  });

  test(`${body} keeps focus on the only such ${kind.slice(2)} when an edit changes only its title`, async () => {
    const { done, links, titles, view } = mountTitled(`Read ${link("first title")} now.`);
    try {
      await view.waitForPaint(0);
      await waitFor(() => expect(titles()).toEqual(["first title"]));
      const was = links()[0];
      was?.focus();
      expect(document.activeElement).toBe(was);
      await view.waitForPaint(view.rerender(`Read ${link("second title")} now.`));
      await waitFor(() => expect(titles()).toEqual(["second title"]));
      expect(was?.isConnected).toBe(false);
      expect(document.activeElement).toBe(links()[0]);
    } finally {
      done();
    }
  });

  test(`${body} leaves the focus off when an edit changes only the title of the focused one of two ${kind.slice(2)}s that differ only in their title`, async () => {
    const { done, links, titles, view } = mountTitled(
      `${link("first title")} and ${link("second title")}.`
    );
    try {
      await view.waitForPaint(0);
      await waitFor(() => expect(titles()).toEqual(["first title", "second title"]));
      const was = links()[0];
      was?.focus();
      expect(document.activeElement).toBe(was);
      await view.waitForPaint(view.rerender(`${link("third title")} and ${link("second title")}.`));
      await waitFor(() => expect(titles()).toEqual(["third title", "second title"]));
      expect(was?.isConnected).toBe(false);
      expect(document.activeElement).toBe(document.body);
    } finally {
      done();
    }
  });
}

for (const [body, Body] of PICTURE_BODIES) {
  for (const [kind, shape] of Object.entries(PICTURE_KINDS)) {
    test(`${body} keeps focus on the first of two links to an address around different ${kind} pictures when an edit changes only its title`, async () => {
      const summary = spyOn(api, "getIssueSummary").mockResolvedValue(CORE_ONE);
      const destination = "https://example.com/a";
      const file = (name: string) => (kind === "web" ? `${name}.png` : `${name}-png`);
      const link = (name: string, title: string) =>
        `[![${name}](${shape.address(file(name))})](${destination} "${title}")`;
      const text = (title: string) =>
        `Read ${link("north", title)} and ${link("south", "South")} now.`;
      const view = mountPaint(text("North"), Body);
      const links = () =>
        Array.from(view.body.querySelectorAll<HTMLElement>(`a[href="${destination}"]`));
      const shown = () =>
        links().map((each) => [
          each.getAttribute("title"),
          shape.source(each.querySelector(shape.find)),
        ]);
      try {
        await view.waitForPaint(0);
        await waitFor(() =>
          expect(shown()).toEqual([
            ["North", file("north")],
            ["South", file("south")],
          ])
        );
        const was = links()[0];
        was?.focus();
        expect(document.activeElement).toBe(was);
        await view.waitForPaint(view.rerender(text("East")));
        await waitFor(() =>
          expect(shown()).toEqual([
            ["East", file("north")],
            ["South", file("south")],
          ])
        );
        expect(was?.isConnected).toBe(false);
        expect(document.activeElement).toBe(links()[0]);
      } finally {
        view.unmount();
        summary.mockRestore();
      }
    });
  }
}

const TITLED_REFERENCES = [
  ["a reference link", "reference links", "chart"],
  [
    "a reference link around a Dispatch picture",
    "reference links around a Dispatch picture",
    "![chart](dispatch://CORE-1/artifact/a-png@v1)",
  ],
] as const;

for (const [body, Body] of PICTURE_BODIES) {
  for (const [kind, kinds, words] of TITLED_REFERENCES) {
    const link = (title: string) => `[${words}](dispatch://CORE-1 "${title}")`;
    const mountTitled = (markdown: string) => {
      const summary = spyOn(api, "getIssueSummary").mockResolvedValue(CORE_ONE);
      const view = mountPaint(markdown, Body);
      const links = () =>
        Array.from(
          view.body.querySelectorAll<HTMLElement>('a[data-dispatch-ref="dispatch://CORE-1"]')
        );
      const titles = () => links().map((each) => each.getAttribute("title"));
      const done = () => {
        view.unmount();
        summary.mockRestore();
      };
      return { done, links, titles, view };
    };

    test(`${body} keeps focus on ${kind} when an edit swaps it with one that differs only in its title`, async () => {
      const { done, links, titles, view } = mountTitled(
        `Read ${link("North")} and ${link("South")} now.`
      );
      try {
        await view.waitForPaint(0);
        await waitFor(() => expect(titles()).toEqual(["North", "South"]));
        const was = links()[0];
        was?.focus();
        expect(document.activeElement).toBe(was);
        await view.waitForPaint(view.rerender(`Read ${link("South")} and ${link("North")} now.`));
        await waitFor(() => expect(titles()).toEqual(["South", "North"]));
        expect(was?.isConnected).toBe(false);
        expect(document.activeElement).toBe(links()[1]);
      } finally {
        done();
      }
    });

    if (Body !== MarkdownBody) continue;

    test(`${body} keeps focus on the only such ${kind.slice(2)} when an edit changes only its title`, async () => {
      const { done, links, titles, view } = mountTitled(`Read ${link("North")} now.`);
      try {
        await view.waitForPaint(0);
        await waitFor(() => expect(titles()).toEqual(["North"]));
        const was = links()[0];
        was?.focus();
        expect(document.activeElement).toBe(was);
        await view.waitForPaint(view.rerender(`Read ${link("East")} now.`));
        await waitFor(() => expect(titles()).toEqual(["East"]));
        expect(was?.isConnected).toBe(false);
        expect(document.activeElement).toBe(links()[0]);
      } finally {
        done();
      }
    });

    test(`${body} leaves the focus off when an edit changes only the title of the focused one of two ${kinds} that differ only in their title`, async () => {
      const { done, links, titles, view } = mountTitled(
        `Read ${link("North")} and ${link("South")} now.`
      );
      try {
        await view.waitForPaint(0);
        await waitFor(() => expect(titles()).toEqual(["North", "South"]));
        const was = links()[0];
        was?.focus();
        expect(document.activeElement).toBe(was);
        await view.waitForPaint(view.rerender(`Read ${link("East")} and ${link("South")} now.`));
        await waitFor(() => expect(titles()).toEqual(["East", "South"]));
        expect(was?.isConnected).toBe(false);
        expect(document.activeElement).toBe(document.body);
      } finally {
        done();
      }
    });
  }
}

for (const [body, Body] of PICTURE_BODIES) {
  const picture = (title: string) => `![chart](dispatch://CORE-1/artifact/a-png@v1 "${title}")`;
  const mountPictures = (markdown: string) => {
    const summary = spyOn(api, "getIssueSummary").mockResolvedValue(CORE_ONE);
    const view = mountPaint(markdown, Body);
    const pictures = () =>
      Array.from(view.body.querySelectorAll<HTMLElement>("a[data-dispatch-picture]"));
    const titles = () => pictures().map((each) => each.getAttribute("data-picture-title"));
    const done = () => {
      view.unmount();
      summary.mockRestore();
    };
    return { done, pictures, titles, view };
  };

  test(`${body} keeps focus on a Dispatch picture when an edit swaps it with one that differs only in its title`, async () => {
    const { done, pictures, titles, view } = mountPictures(
      `Read ${picture("North")} and ${picture("South")} now.`
    );
    try {
      await view.waitForPaint(0);
      await waitFor(() => expect(titles()).toEqual(["North", "South"]));
      const was = pictures()[0];
      was?.focus();
      expect(document.activeElement).toBe(was);
      await view.waitForPaint(
        view.rerender(`Read ${picture("South")} and ${picture("North")} now.`)
      );
      await waitFor(() => expect(titles()).toEqual(["South", "North"]));
      expect(was?.isConnected).toBe(false);
      expect(document.activeElement).toBe(pictures()[1]);
    } finally {
      done();
    }
  });

  if (Body !== MarkdownBody) continue;

  test(`${body} keeps focus on the only such Dispatch picture when an edit changes only its title`, async () => {
    const { done, pictures, titles, view } = mountPictures(`Read ${picture("North")} now.`);
    try {
      await view.waitForPaint(0);
      await waitFor(() => expect(titles()).toEqual(["North"]));
      const was = pictures()[0];
      was?.focus();
      expect(document.activeElement).toBe(was);
      await view.waitForPaint(view.rerender(`Read ${picture("East")} now.`));
      await waitFor(() => expect(titles()).toEqual(["East"]));
      expect(was?.isConnected).toBe(false);
      expect(document.activeElement).toBe(pictures()[0]);
    } finally {
      done();
    }
  });

  test(`${body} leaves the focus off when an edit changes only the title of the focused one of two Dispatch pictures that differ only in their title`, async () => {
    const { done, pictures, titles, view } = mountPictures(
      `Read ${picture("North")} and ${picture("South")} now.`
    );
    try {
      await view.waitForPaint(0);
      await waitFor(() => expect(titles()).toEqual(["North", "South"]));
      const was = pictures()[0];
      was?.focus();
      expect(document.activeElement).toBe(was);
      await view.waitForPaint(
        view.rerender(`Read ${picture("East")} and ${picture("South")} now.`)
      );
      await waitFor(() => expect(titles()).toEqual(["East", "South"]));
      expect(was?.isConnected).toBe(false);
      expect(document.activeElement).toBe(document.body);
    } finally {
      done();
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

interface GatedPaints {
  readonly failing: boolean[];
  readonly opened: number[];
  readonly reached: string[];
  readonly paintInSlices: PaintMarkdownInSlices;
}

function gatedPaints(): GatedPaints {
  const failing: boolean[] = [];
  const opened: number[] = [];
  const reached: string[] = [];
  let paints = 0;
  return {
    failing,
    opened,
    *paintInSlices(element, parsed, { serializer }) {
      const at = paints;
      paints += 1;
      const built = serializer.serializeFragment(parsed.content);
      reached[at] = "built";
      while ((opened[at] ?? 0) < 1) yield "page";
      const held = document.createDocumentFragment();
      held.append(...element.childNodes);
      reached[at] = "detached";
      let landed = false;
      try {
        while ((opened[at] ?? 0) < 2) {
          if (failing[at] === true) throw new Error("the paint failed partway");
          yield "page";
        }
        const lead = built.firstChild;
        if (lead !== null) element.append(lead);
        reached[at] = "partly";
        while ((opened[at] ?? 0) < 3) yield "page";
        element.append(built);
        landed = true;
      } finally {
        if (!landed) element.replaceChildren(held);
      }
    },
    reached,
  };
}

const paintWhole: PaintMarkdown = (element, parsed, { serializer }) => {
  element.replaceChildren(serializer.serializeFragment(parsed.content));
};

interface GatedOptions {
  readonly decorate?: (element: HTMLElement) => void;
  readonly keepsPlace?: boolean;
  readonly onPaintFailed?: () => void;
}

function GatedBody({
  markdown,
  paints,
  options = {},
}: {
  markdown: string;
  paints: GatedPaints;
  options?: GatedOptions;
}): ReactNode {
  const root = useRef<HTMLDivElement>(null);
  const { isPending, isSource, portals } = useRenderedMarkdown(
    root,
    markdown,
    undefined,
    paintWhole,
    {
      decorate: options.decorate,
      keepsPlace: options.keepsPlace,
      onPaintFailed: options.onPaintFailed,
      paintInSlices: paints.paintInSlices,
      taskComments: WHOLE_TEXT,
    }
  );
  return (
    <>
      <button type="button">Elsewhere</button>
      <div data-gated-root ref={root} />
      <span data-paint={isPending ? "pending" : "settled"} hidden />
      <span data-shows={isSource ? "source" : "drawing"} hidden />
      <MarkdownPortals {...portals} />
    </>
  );
}

const FIRST = "https://example.com/a";
const SECOND = "https://example.com/b";
const OPEN = 3;

function mountGated(
  paints: GatedPaints,
  text = (tail: string) => `${list(300)}\n\n[first](${FIRST}) and [second](${SECOND}).${tail}`,
  options: GatedOptions = {}
) {
  paints.opened[0] = OPEN;
  const view = renderWithQueries(
    <GatedBody markdown={text("")} options={options} paints={paints} />
  );
  return {
    container: view.container,
    link: (href: string) => view.container.querySelector<HTMLElement>(`a[href="${href}"]`),
    paint: () => view.container.querySelector("[data-paint]")?.getAttribute("data-paint"),
    root: () => {
      const found = view.container.querySelector<HTMLElement>("[data-gated-root]");
      if (found === null) throw new Error("The gated body has no root.");
      return found;
    },
    shows: () => view.container.querySelector("[data-shows]")?.getAttribute("data-shows"),
    painted: (words: string) =>
      waitFor(() => expect(view.container.textContent).toContain(words), { timeout: 10_000 }),
    reach: (paint: number, stage: string) =>
      waitFor(() => expect(paints.reached[paint]).toBe(stage), { timeout: 10_000 }),
    rerender: (tail: string) =>
      view.rerender(<GatedBody markdown={text(tail)} options={options} paints={paints} />),
    unmount: view.unmount,
  };
}

test("a paint across tasks gives the focus back to the link the reader moved to while it built", async () => {
  const paints = gatedPaints();
  const body = mountGated(paints);
  try {
    await body.painted("second");
    body.link(FIRST)?.focus();
    body.rerender(" More.");
    await body.reach(1, "built");
    body.link(SECOND)?.focus();
    paints.opened[1] = 1;
    await body.reach(1, "detached");
    expect(document.activeElement).toBe(document.body);
    paints.opened[1] = OPEN;
    await body.painted("More.");
    expect(focusedSpot(body.container)).toMatchObject({
      href: SECOND,
      inBody: true,
      text: "second",
    });
  } finally {
    body.unmount();
  }
});

test("a paint across tasks that a newer paint replaces gives the focus back to the link", async () => {
  const paints = gatedPaints();
  const body = mountGated(paints);
  try {
    await body.painted("second");
    body.link(FIRST)?.focus();
    paints.opened[1] = 1;
    body.rerender(" More.");
    await body.reach(1, "detached");
    expect(document.activeElement).toBe(document.body);
    paints.opened[2] = OPEN;
    body.rerender(" Most.");
    await body.painted("Most.");
    expect(focusedSpot(body.container)).toMatchObject({
      href: FIRST,
      inBody: true,
      text: "first",
    });
  } finally {
    body.unmount();
  }
});

test("a paint across tasks that a newer paint replaces passes on the focus of a link only it had drawn", async () => {
  const paints = gatedPaints();
  const body = mountGated(paints, (tail) =>
    tail === "" ? `Intro.\n\n${list(300)}` : `See [second](${SECOND}).\n\n${list(300)}${tail}`
  );
  try {
    await body.painted("Intro.");
    paints.opened[1] = 2;
    body.rerender("\n\nMore.");
    await body.reach(1, "partly");
    const drawn = body.link(SECOND);
    drawn?.focus();
    expect(document.activeElement).toBe(drawn);
    paints.opened[2] = OPEN;
    body.rerender("\n\nMost.");
    await body.painted("Most.");
    expect(focusedSpot(body.container)).toMatchObject({
      href: SECOND,
      inBody: true,
      text: "second",
    });
  } finally {
    body.unmount();
  }
});

test("a paint across tasks leaves the focus off a link the reader clicked away from after it was taken down", async () => {
  const paints = gatedPaints();
  const body = mountGated(paints);
  try {
    await body.painted("second");
    body.link(FIRST)?.focus();
    paints.opened[1] = 1;
    body.rerender(" More.");
    await body.reach(1, "detached");
    expect(document.activeElement).toBe(document.body);
    document.body.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    paints.opened[1] = OPEN;
    await body.painted("More.");
    expect(document.activeElement).toBe(document.body);
  } finally {
    body.unmount();
  }
});

test("a paint across tasks leaves the focus off a link after the reader's focus went outside its body and back to the page while it built", async () => {
  const paints = gatedPaints();
  const body = mountGated(paints);
  try {
    await body.painted("second");
    body.link(FIRST)?.focus();
    paints.opened[1] = 1;
    body.rerender(" More.");
    await body.reach(1, "detached");
    expect(document.activeElement).toBe(document.body);
    const elsewhere = within(body.container).getByRole("button", { name: "Elsewhere" });
    elsewhere.focus();
    elsewhere.blur();
    expect(document.activeElement).toBe(document.body);
    paints.opened[1] = OPEN;
    await body.painted("More.");
    expect(document.activeElement).toBe(document.body);
  } finally {
    body.unmount();
  }
});

type Watcher = readonly [unknown, unknown];

function pageWatchers(calls: readonly (readonly unknown[])[]): Watcher[] {
  return calls
    .filter(
      ([type, , options]) => (type === "pointerdown" || type === "focusin") && options === true
    )
    .map(([type, listener]) => [type, listener] as const);
}

function capturedWatchers(calls: readonly (readonly unknown[])[]): Watcher[] {
  return calls
    .filter(
      ([, , options]) =>
        options === true || (options as { capture?: unknown } | undefined)?.capture === true
    )
    .map(([type, listener]) => [type, listener] as const);
}

function unremoved(added: readonly Watcher[], removed: readonly Watcher[]): Watcher[] {
  return added.filter(
    ([type, listener]) =>
      !removed.some(([gone, removedListener]) => gone === type && removedListener === listener)
  );
}

function catchTaskErrors(): { readonly thrown: string[]; readonly restore: () => void } {
  const later = window.setTimeout;
  const thrown: string[] = [];
  window.setTimeout = ((run: () => void, wait?: number) =>
    later(() => {
      try {
        run();
      } catch (error) {
        thrown.push(error instanceof Error ? error.message : String(error));
      }
    }, wait)) as typeof window.setTimeout;
  return {
    thrown,
    restore: () => {
      window.setTimeout = later;
    },
  };
}

test("a paint across tasks that throws partway takes its watchers off the page", async () => {
  const paints = gatedPaints();
  const body = mountGated(paints);
  const tasks = catchTaskErrors();
  const added = spyOn(document, "addEventListener");
  const removed = spyOn(document, "removeEventListener");
  try {
    await body.painted("second");
    added.mockClear();
    removed.mockClear();
    body.link(FIRST)?.focus();
    paints.opened[1] = 1;
    body.rerender(" More.");
    await body.reach(1, "detached");
    paints.failing[1] = true;
    await waitFor(() => expect(tasks.thrown).toContain("the paint failed partway"), {
      timeout: 10_000,
    });
    const watching = pageWatchers(added.mock.calls);
    expect(watching.length).toBeGreaterThan(0);
    expect(unremoved(watching, pageWatchers(removed.mock.calls))).toEqual([]);
  } finally {
    body.unmount();
    removed.mockRestore();
    added.mockRestore();
    tasks.restore();
  }
});

test("a paint across tasks that throws partway is no longer pending, lets go of the reader's place and says it failed", async () => {
  const paints = gatedPaints();
  let failures = 0;
  const body = mountGated(paints, undefined, {
    keepsPlace: true,
    onPaintFailed: () => {
      failures += 1;
    },
  });
  const tasks = catchTaskErrors();
  const keep = readersPlace.keepTheReadersPlace;
  const places: { released: boolean }[] = [];
  const keeper = spyOn(readersPlace, "keepTheReadersPlace").mockImplementation((drawn) => {
    const place = { released: false };
    places.push(place);
    const release = keep(drawn);
    return () => {
      place.released = true;
      release();
    };
  });
  const added = spyOn(window, "addEventListener");
  const removed = spyOn(window, "removeEventListener");
  try {
    await body.painted("second");
    await waitFor(() => expect(body.paint()).toBe("settled"), { timeout: 10_000 });
    places.length = 0;
    added.mockClear();
    removed.mockClear();
    paints.opened[1] = 1;
    body.rerender(" More.");
    await body.reach(1, "detached");
    const watching = capturedWatchers(added.mock.calls);
    expect({
      paint: body.paint(),
      places: places.map(({ released }) => released),
      scrolls: watching.some(([type]) => type === "scroll"),
    }).toEqual({ paint: "pending", places: [false], scrolls: true });
    paints.failing[1] = true;
    await waitFor(() => expect(tasks.thrown).toContain("the paint failed partway"), {
      timeout: 10_000,
    });
    await waitFor(
      () =>
        expect({
          failures,
          paint: body.paint(),
          places: places.map(({ released }) => released),
          watching: unremoved(watching, capturedWatchers(removed.mock.calls)),
        }).toEqual({ failures: 1, paint: "settled", places: [true], watching: [] }),
      { timeout: 2_000 }
    );
  } finally {
    body.unmount();
    removed.mockRestore();
    added.mockRestore();
    keeper.mockRestore();
    tasks.restore();
  }
});

function failTheNextLayoutRead(element: HTMLElement): { mockRestore(): void } {
  return spyOn(element, "getBoundingClientRect").mockImplementationOnce(() => {
    throw new Error("the layout read failed");
  });
}

test("a paint across tasks whose layout read throws after it took the old words down puts them back at once, settles and says it failed once", async () => {
  const paints = gatedPaints();
  let failures = 0;
  const body = mountGated(paints, undefined, {
    onPaintFailed: () => {
      failures += 1;
    },
  });
  const tasks = catchTaskErrors();
  let layout: { mockRestore(): void } | undefined;
  try {
    await body.painted("second");
    await waitFor(() => expect(body.paint()).toBe("settled"), { timeout: 10_000 });
    const before = body.root().textContent;
    paints.opened[1] = 1;
    body.rerender(" More.");
    await body.reach(1, "detached");
    expect(body.root().textContent).toBe("");
    layout = failTheNextLayoutRead(body.root());
    await waitFor(() => expect(tasks.thrown).toContain("the layout read failed"), {
      timeout: 10_000,
    });
    expect(body.root().textContent).toBe(before);
    await waitFor(
      () =>
        expect({ failures, paint: body.paint(), thrown: tasks.thrown }).toEqual({
          failures: 1,
          paint: "settled",
          thrown: ["the layout read failed"],
        }),
      { timeout: 2_000 }
    );
  } finally {
    body.unmount();
    layout?.mockRestore();
    tasks.restore();
  }
});

for (const failure of ["its layout read", "a step of the drawing"] as const) {
  test(`a paint across tasks that fails at ${failure} after it took the old words down gives the focus back to the link`, async () => {
    const paints = gatedPaints();
    const body = mountGated(paints);
    const tasks = catchTaskErrors();
    let layout: { mockRestore(): void } | undefined;
    try {
      await body.painted("second");
      const first = body.link(FIRST);
      first?.focus();
      expect(document.activeElement).toBe(first);
      paints.opened[1] = 1;
      body.rerender(" More.");
      await body.reach(1, "detached");
      expect(document.activeElement).toBe(document.body);
      if (failure === "its layout read") layout = failTheNextLayoutRead(body.root());
      else paints.failing[1] = true;
      await waitFor(() => expect(tasks.thrown).toHaveLength(1), { timeout: 10_000 });
      expect(body.link(FIRST)).toBe(first);
      expect(document.activeElement).toBe(first);
    } finally {
      body.unmount();
      layout?.mockRestore();
      tasks.restore();
    }
  });
}

const sourced = (tail: string) =>
  `${list(500)}\n\n[first](${FIRST}) and [second](${SECOND}).${tail}`;

async function failOverTheSource(onPaintFailed?: () => void) {
  const paints = gatedPaints();
  const worker = installFakeParseWorker();
  const body = mountGated(paints, sourced, { onPaintFailed });
  paints.opened[0] = 1;
  const tasks = catchTaskErrors();
  let layout: { mockRestore(): void } | undefined;
  const end = () => {
    body.unmount();
    layout?.mockRestore();
    tasks.restore();
    restoreParseWorker();
  };
  try {
    await waitFor(() =>
      expect({ root: body.root().textContent, shows: body.shows() }).toEqual({
        root: sourced(""),
        shows: "source",
      })
    );
    await act(() => worker.answer(0));
    await body.reach(0, "detached");
    await waitFor(() => expect(body.shows()).toBe("drawing"));
    expect(body.root().textContent).toBe("");
    layout = failTheNextLayoutRead(body.root());
    await waitFor(() => expect(tasks.thrown).toContain("the layout read failed"), {
      timeout: 10_000,
    });
  } catch (error) {
    end();
    throw error;
  }
  return { body, end, tasks, worker };
}

test("a paint across tasks over the text it showed as its source shows that source again, marked as source, when its layout read throws", async () => {
  let failures = 0;
  const { body, end, tasks } = await failOverTheSource(() => {
    failures += 1;
  });
  try {
    expect(body.root().textContent).toBe(sourced(""));
    await waitFor(
      () =>
        expect({
          failures,
          paint: body.paint(),
          shows: body.shows(),
          thrown: tasks.thrown,
        }).toEqual({
          failures: 1,
          paint: "settled",
          shows: "source",
          thrown: ["the layout read failed"],
        }),
      { timeout: 2_000 }
    );
  } finally {
    end();
  }
});

test("a paint across tasks that failed over the text it showed as its source lets a newer text whose parse is still out show as its source", async () => {
  const { body, end, worker } = await failOverTheSource();
  try {
    expect(body.root().textContent).toBe(sourced(""));
    body.rerender(" More.");
    await worker.waitForRequests(2);
    await waitFor(
      () =>
        expect({ root: body.root().textContent, shows: body.shows() }).toEqual({
          root: sourced(" More."),
          shows: "source",
        }),
      { timeout: 2_000 }
    );
  } finally {
    end();
  }
});

test("a paint across tasks over the text it showed as its source that fails after its new text landed keeps that text marked as drawn", async () => {
  const worker = installFakeParseWorker();
  const paints = gatedPaints();
  let armed = false;
  let failures = 0;
  const body = mountGated(paints, sourced, {
    decorate: () => {
      if (!armed) return;
      armed = false;
      throw new Error("the decoration failed");
    },
    onPaintFailed: () => {
      failures += 1;
    },
  });
  paints.opened[0] = 2;
  const tasks = catchTaskErrors();
  try {
    await waitFor(() => expect(body.shows()).toBe("source"));
    await act(() => worker.answer(0));
    await body.reach(0, "partly");
    armed = true;
    paints.opened[0] = OPEN;
    await waitFor(() => expect(tasks.thrown).toEqual(["the decoration failed"]), {
      timeout: 10_000,
    });
    expect(body.link(SECOND)).not.toBeNull();
    await waitFor(
      () =>
        expect({ failures, paint: body.paint(), shows: body.shows() }).toEqual({
          failures: 1,
          paint: "settled",
          shows: "drawing",
        }),
      { timeout: 2_000 }
    );
  } finally {
    body.unmount();
    tasks.restore();
    restoreParseWorker();
  }
});

test("a paint across tasks leaves the focus off a link the reader left while it built", async () => {
  const paints = gatedPaints();
  const body = mountGated(paints);
  try {
    await body.painted("second");
    const first = body.link(FIRST);
    first?.focus();
    body.rerender(" More.");
    await body.reach(1, "built");
    first?.blur();
    expect(document.activeElement).toBe(document.body);
    paints.opened[1] = OPEN;
    await body.painted("More.");
    expect(document.activeElement).toBe(document.body);
  } finally {
    body.unmount();
  }
});

test("a paint across tasks leaves the focus on a control outside its body", async () => {
  const paints = gatedPaints();
  const body = mountGated(paints);
  try {
    await body.painted("second");
    body.link(FIRST)?.focus();
    body.rerender(" More.");
    await body.reach(1, "built");
    const elsewhere = within(body.container).getByRole("button", { name: "Elsewhere" });
    elsewhere.focus();
    paints.opened[1] = OPEN;
    await body.painted("More.");
    expect(document.activeElement).toBe(elsewhere);
  } finally {
    body.unmount();
  }
});

function LinkCard({ host }: { host: AskBlockHost }): ReactNode {
  return createPortal(<a href="/asks/one">Open the ask</a>, host.header);
}

test("a body that paints anew gives the focus back to a link its ask card draws after the paint", async () => {
  const held = Promise.withResolvers<IssueReferenceSummary>();
  const summary = spyOn(api, "getIssueSummary").mockImplementation(() => held.promise);
  const view = renderWithQueries(
    <TextAskCard.Provider value={LinkCard}>
      <MarkdownBody
        markdown={
          ':::ask{urgency="high"}\nWhich one?\n\n- A: first\n- B: second\n:::\n\nSee CORE-1.'
        }
        taskComments={WHOLE_TEXT}
      />
    </TextAskCard.Provider>
  );
  try {
    await waitFor(() => {
      expect(summary).toHaveBeenCalled();
      expect(view.container.querySelector('a[href="/asks/one"]')).not.toBeNull();
    });
    const before = view.container.querySelector<HTMLElement>('a[href="/asks/one"]');
    before?.focus();
    expect(document.activeElement).toBe(before);
    await act(async () => {
      held.resolve(CORE_ONE);
      await held.promise;
    });
    await waitFor(() =>
      expect(
        view.container.querySelector('[data-dispatch-bare="key"][data-dispatch-ref]')
      ).not.toBeNull()
    );
    expect(focusedSpot(view.container)).toMatchObject({
      href: "/asks/one",
      inBody: true,
      text: "Open the ask",
    });
    expect(document.activeElement).not.toBe(before);
  } finally {
    view.unmount();
    summary.mockRestore();
  }
});

for (const preservePaintedNodes of [false, true]) {
  test(`a ${preservePaintedNodes ? "preserving" : "replacing"} paint of a framed picture whose address failed draws the new address its text gives the same place`, async () => {
    const Body: PaintBody = (props) => <MarkdownBody {...props} pictures="framed" />;
    const view = mountPaint("![Chart](https://pictures.test/a.png)\n\nWords.", Body, {
      preservePaintedNodes,
    });
    try {
      await view.waitForPaint(0);
      const first = await within(view.body).findByRole("img", { name: "Chart" });
      expect(first).toHaveAttribute("src", "https://pictures.test/a.png");
      fireEvent.error(first);
      await waitFor(() => expect(view.body.querySelector("img")).toBeNull());
      const before = view.rerender("![Chart](https://pictures.test/b.png)\n\nWords.");
      await view.waitForPaint(before);
      await waitFor(() =>
        expect(view.body.querySelector("img")).toHaveAttribute("src", "https://pictures.test/b.png")
      );
    } finally {
      view.unmount();
    }
  });
}
