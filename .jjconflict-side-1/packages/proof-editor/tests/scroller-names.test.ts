import { afterEach, expect, mock, test } from "bun:test";
import { undoDepth } from "@milkdown/kit/prose/history";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { createProofEditor } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import type { MermaidDrawer, MermaidDrawing } from "../src/mermaid-svg";
import { withDomWindow } from "./dom-window";
import { withMarksEditor } from "./marks-editor";

afterEach(() => {
  mock.restore();
});

const LABELS = {
  code: "Code, scrolls sideways",
  diagram: "Diagram, scrolls sideways",
  table: "Table, scrolls sideways",
} as const;

const TABLE_MD = "| col1 | col2 |\n| --- | --- |\n| val1 | val2 |\n";
const MERMAID_MD = "```mermaid\ngraph LR\n  A --> B\n```\n";
const CODE_MD = "```text\nvery long line of code\n```\n";

/** Stubs `scrollWidth` on elements matching `selector` inside the current happy-dom window. */
function setOverflowing(selector: string | null): () => void {
  const proto = window.Element.prototype as unknown as Element;
  const own = Object.getOwnPropertyDescriptor(proto, "scrollWidth");
  Object.defineProperty(proto, "scrollWidth", {
    configurable: true,
    get(this: Element) {
      return selector !== null && this.matches(selector) ? 100 : (own?.get?.call(this) ?? 0);
    },
  });
  return () => {
    if (own === undefined) Reflect.deleteProperty(proto, "scrollWidth");
    else Object.defineProperty(proto, "scrollWidth", own);
  };
}

/** Installs a controllable `ResizeObserver` on the current happy-dom window. */
function installWindowResizeObserver() {
  const observers = new Map<ResizeObserverCallback, Set<Element>>();
  class FakeResizeObserver {
    readonly #targets = new Set<Element>();
    constructor(callback: ResizeObserverCallback) {
      observers.set(callback, this.#targets);
    }
    observe(target: Element): void {
      this.#targets.add(target);
    }
    unobserve(target: Element): void {
      this.#targets.delete(target);
    }
    disconnect(): void {
      this.#targets.clear();
    }
  }
  const win = window as unknown as { ResizeObserver?: typeof ResizeObserver };
  const previous = win.ResizeObserver;
  win.ResizeObserver = FakeResizeObserver as unknown as typeof ResizeObserver;
  return {
    resize(target: Element): void {
      for (const [callback, targets] of observers) {
        if (targets.has(target)) callback([], {} as ResizeObserver);
      }
    },
    restore(): void {
      if (previous === undefined) delete win.ResizeObserver;
      else win.ResizeObserver = previous;
    },
  };
}

function addTableScrollRule(): () => void {
  const style = document.createElement("style");
  style.textContent = "table { overflow-x: auto; }";
  document.head.append(style);
  return () => style.remove();
}

function diagram(doc: Document): MermaidDrawing {
  const svg = doc.createElementNS("http://www.w3.org/2000/svg", "svg");
  const rect = doc.createElementNS("http://www.w3.org/2000/svg", "rect");
  svg.append(rect);
  return { svg };
}

function flushMicrotasks(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  queueMicrotask(() => queueMicrotask(resolve));
  return promise;
}

test("an overflowing table gets aria-label via Decoration.node without changing role, tabindex, or undo depth, and drops it when it fits", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(parseMarkdown(TABLE_MD), ydoc.getXmlFragment("prosemirror"));
  await withDomWindow(async (win) => {
    const removeCss = addTableScrollRule();
    let restoreOverflow = setOverflowing("table");
    const root = win.document.body.appendChild(win.document.createElement("div"));
    const handle = await createProofEditor(root as unknown as HTMLElement, {
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      scrollerLabels: LABELS,
      user: { color: "#0369a1", name: "alice" },
      ydoc,
    });
    const { view } = handle;
    try {
      const depthBefore = undoDepth(view.state);
      await flushMicrotasks();
      const table = view.dom.querySelector("table");
      if (table === null) throw new Error("editor drew no table");
      expect(table.getAttribute("aria-label")).toBe(LABELS.table);
      expect(table.getAttribute("role")).toBeNull();
      expect(table.getAttribute("tabindex")).toBeNull();
      expect(undoDepth(view.state), "the name took an undo step").toBe(depthBefore);
      const beforeText = view.state.doc.textContent;

      // Once the table fits again, a document update drops the decoration cleanly.
      restoreOverflow();
      restoreOverflow = setOverflowing(null);
      view.dispatch(view.state.tr.insertText("x", 4));
      const depthAfterEdit = undoDepth(view.state);
      await flushMicrotasks();
      expect(view.state.doc.textContent).not.toBe(beforeText);
      expect(table.getAttribute("aria-label")).toBeNull();
      expect(undoDepth(view.state), "dropping the name took an undo step").toBe(depthAfterEdit);
    } finally {
      await handle.destroy();
      restoreOverflow();
      removeCss();
    }
  });
});

test("table overflow re-measures on ResizeObserver without a document edit", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(parseMarkdown(TABLE_MD), ydoc.getXmlFragment("prosemirror"));
  await withDomWindow(async (win) => {
    const removeCss = addTableScrollRule();
    const resize = installWindowResizeObserver();
    let restoreOverflow = setOverflowing(null);
    const root = win.document.body.appendChild(win.document.createElement("div"));
    const handle = await createProofEditor(root as unknown as HTMLElement, {
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      scrollerLabels: LABELS,
      user: { color: "#0369a1", name: "alice" },
      ydoc,
    });
    try {
      await flushMicrotasks();
      const table = handle.view.dom.querySelector("table");
      if (table === null) throw new Error("editor drew no table");
      expect(table.getAttribute("aria-label")).toBeNull();

      // Viewport narrows: table starts overflowing and ResizeObserver triggers naming.
      restoreOverflow();
      restoreOverflow = setOverflowing("table");
      resize.resize(table);
      expect(table.getAttribute("aria-label")).toBe(LABELS.table);

      // Viewport widens: table fits again and ResizeObserver drops the name.
      restoreOverflow();
      restoreOverflow = setOverflowing(null);
      resize.resize(table);
      expect(table.getAttribute("aria-label")).toBeNull();
    } finally {
      await handle.destroy();
      restoreOverflow();
      resize.restore();
      removeCss();
    }
  });
});

test("without scrollerLabels an overflowing table stays unnamed", async () => {
  await withMarksEditor(TABLE_MD, async ({ view }) => {
    const removeCss = addTableScrollRule();
    const restoreOverflow = setOverflowing("table");
    try {
      await flushMicrotasks();
      const table = view.dom.querySelector("table");
      expect(table?.getAttribute("aria-label")).toBeNull();
    } finally {
      restoreOverflow();
      removeCss();
    }
  });
});

test("an overflowing Mermaid preview takes role region and diagram label while visible and overflowing, and drops both when hidden or fitting", async () => {
  let answer: ((drawing: MermaidDrawing) => void) | undefined;
  const drawMermaid: MermaidDrawer = (_source, draw) => {
    answer = draw;
    return () => {};
  };
  const { parseMarkdown } = await createHeadlessProof();
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(parseMarkdown(MERMAID_MD), ydoc.getXmlFragment("prosemirror"));
  await withDomWindow(async (win) => {
    // A drawing's preview is measured by the observer's first callback after it observes the
    // drawing's svg, which a browser makes and this window's own observer never does.
    const resize = installWindowResizeObserver();
    let restoreOverflow = setOverflowing(".proof-mermaid-preview");
    const root = win.document.body.appendChild(win.document.createElement("div"));
    const handle = await createProofEditor(root as unknown as HTMLElement, {
      drawMermaid,
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      scrollerLabels: LABELS,
      user: { color: "#0369a1", name: "alice" },
      ydoc,
    });
    const { view } = handle;
    /** The drawing's svg, as the observer's first callback after it observes it reports it. */
    const drawn = (preview: HTMLElement): void => {
      const svg = preview.shadowRoot?.querySelector("svg");
      if (svg == null) throw new Error("the preview drew no svg");
      resize.resize(svg);
    };
    try {
      const preview = view.dom.querySelector<HTMLElement>(".proof-mermaid-preview");
      if (preview === null) throw new Error("mermaid preview missing");
      // Hidden before drawing arrives: no role or label.
      expect(preview.hidden).toBe(true);
      expect(preview.getAttribute("aria-label")).toBeNull();
      expect(preview.getAttribute("role")).toBeNull();

      // Drawing arrives while overflowing: gets region + diagram label, no tabindex.
      answer?.(diagram(view.dom.ownerDocument));
      expect(preview.hidden).toBe(false);
      drawn(preview);
      expect(preview.getAttribute("aria-label")).toBe(LABELS.diagram);
      expect(preview.getAttribute("role")).toBe("region");
      expect(preview.getAttribute("tabindex")).toBeNull();

      // Refusal hides preview: clears label and role.
      answer?.({ error: "syntax error" });
      expect(preview.hidden).toBe(true);
      expect(preview.getAttribute("aria-label")).toBeNull();
      expect(preview.getAttribute("role")).toBeNull();

      // Drawing arrives while fitting: stays unnamed.
      restoreOverflow();
      restoreOverflow = setOverflowing(null);
      answer?.(diagram(view.dom.ownerDocument));
      expect(preview.hidden).toBe(false);
      drawn(preview);
      expect(preview.getAttribute("aria-label")).toBeNull();
      expect(preview.getAttribute("role")).toBeNull();
    } finally {
      await handle.destroy();
      restoreOverflow();
      resize.restore();
    }
  });
});

test("an editor code block pre stays unnamed while fitting and takes region + code label if it overflows", async () => {
  await withMarksEditor(
    CODE_MD,
    async ({ view }) => {
      const pre = view.dom.querySelector<HTMLElement>("pre.proof-code-block-pre");
      if (pre === null) throw new Error("code block pre missing");
      expect(pre.getAttribute("aria-label")).toBeNull();
      expect(pre.getAttribute("role")).toBeNull();

      const restoreOverflow = setOverflowing("pre.proof-code-block-pre");
      try {
        view.dispatch(view.state.tr.insertText(" more", view.state.doc.content.size - 1));
        // The view measures the block once ProseMirror has written the longer line into it.
        await flushMicrotasks();
        expect(pre.getAttribute("aria-label")).toBe(LABELS.code);
        expect(pre.getAttribute("role")).toBe("region");
        expect(pre.getAttribute("tabindex")).toBeNull();
      } finally {
        restoreOverflow();
      }
    },
    { scrollerLabels: LABELS }
  );
});
