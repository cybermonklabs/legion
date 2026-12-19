import { beforeAll, beforeEach, expect, jest, mock, spyOn, test } from "bun:test";
import { act, screen } from "@testing-library/react";
import {
  block,
  comment,
  markedText,
  none,
  paragraph,
  renderDisplay,
  tree,
} from "../../__tests__/document-view";
import { drawnDocument } from "../../__tests__/drawn-document";
import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  documentSurfaceHandlers,
} from "../../__tests__/proof-document";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ATTACH_BATCH } from "../refs/useRenderedMarkdown";
import { CHANGED_BLOCK_CLASS, REMOVED_BLOCK_CLASS } from "./change-marks";
import { DOCUMENT_DRAWN_ATTRIBUTE } from "./DocumentView";
import { readDocumentCounts } from "./document-counters";
import * as editorStyles from "./editor-styles";

// How a drawn document paints across tasks, and where a new version leaves a reader.

beforeAll(async () => {
  await Promise.all([warmMarkdownRenderer(), editorStyles.loadEditorStyles()]);
});
answerTextReadsWithTheSeededText();
beforeEach(() => answerRequests(...documentSurfaceHandlers()));

test("V12: sliced paints finish after the last batch and a stopped repaint cannot attach more", async () => {
  const blocks = Array.from({ length: ATTACH_BATCH + 10 }, (_, index) =>
    paragraph(`p-${index}`, markedText(`Block ${index} is ready today`, comment(`mark-${index}`)))
  );
  const text = { markdown: "Long served document", tree: tree(...blocks) };
  const before = blocks.map((node, index) =>
    index === 166 || index === 167
      ? paragraph(`p-${index}`, markedText(`Block ${index} is ready tomorrow`))
      : node
  );
  const changeBaseline = {
    markdown: "Long baseline",
    tree: tree(...before, paragraph("removed", markedText("A removed final block"))),
  };
  const onDrawn = mock(() => {});
  jest.useFakeTimers();
  // The page-batch yield, not the machine's elapsed build time, ends the first task.
  const budget = spyOn(performance, "now").mockReturnValue(0);
  const view = renderDisplay({ text, changeBaseline, onDrawn });
  try {
    await act(settle);
    const article = screen.getByRole("article", { name: "Document" });
    expect(article).not.toHaveAttribute(DOCUMENT_DRAWN_ATTRIBUTE);
    const firstBatch = article.querySelectorAll("[data-block-id]").length;
    expect(firstBatch).toBeGreaterThan(0);
    expect(firstBatch).toBeLessThan(blocks.length);
    expect(onDrawn).not.toHaveBeenCalled();
    await tick(20, 1);
    expect(article).toHaveAttribute(DOCUMENT_DRAWN_ATTRIBUTE, "true");
    expect(article.querySelectorAll("[data-block-id]")).toHaveLength(blocks.length);
    for (const i of [0, 166, 167, blocks.length - 1]) {
      expect(block(article, `p-${i}`).querySelector(".mark-comment")).toHaveAttribute(
        "data-id",
        `mark-${i}`
      );
    }
    expect(block(article, "p-166")).toHaveClass(CHANGED_BLOCK_CLASS);
    expect(block(article, "p-167")).toHaveClass(CHANGED_BLOCK_CLASS);
    expect(article.querySelector(`.${REMOVED_BLOCK_CLASS}`)).toHaveTextContent(
      "A removed final block"
    );
    view.rerender({ text: { ...text, markdown: "A refreshed long document" } });
    expect(article).not.toHaveAttribute(DOCUMENT_DRAWN_ATTRIBUTE);
    view.unmount();
    await tick(20, 1);
    expect(view.container).toBeEmptyDOMElement();
    expect(onDrawn).toHaveBeenCalledTimes(1);
    expect(readDocumentCounts()).toEqual(none);
  } finally {
    view.unmount();
    budget.mockRestore();
    realClock();
  }
});

// A new version is drawn whole: every block of the old paint leaves the page, so the browser's
// own scroll anchoring has no node left to hold the reader by. The block the reader was on is
// found again by its block id, and the column moves by what the version put above it.
test("a version drawn above the reader leaves them on the block they were on", async () => {
  // The box the document scrolls in, as the Inbox's reading column is, with every top-level
  // block 100 px tall, one under the other: happy-dom lays nothing out.
  const column = document.createElement("div");
  column.style.overflowY = "auto";
  let scrolled = 0;
  Object.defineProperty(column, "scrollTop", {
    configurable: true,
    get: () => scrolled,
    set: (next: number) => {
      scrolled = next;
    },
  });
  Object.defineProperty(column, "clientHeight", { configurable: true, value: 200 });
  Object.defineProperty(column, "scrollHeight", { configurable: true, value: 10_000 });
  document.body.append(column);
  const geometry = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(
    function (this: HTMLElement) {
      if (this === column) return new DOMRect(0, 0, 400, 200);
      const run = this.parentElement;
      if (run?.parentElement?.matches('article[aria-label="Document"]') === true) {
        return new DOMRect(0, [...run.children].indexOf(this) * 100 - scrolled, 400, 100);
      }
      if (run?.matches('article[aria-label="Document"]') === true) {
        return new DOMRect(0, -scrolled, 400, this.children.length * 100);
      }
      return new DOMRect(0, 0, 0, 0);
    }
  );
  const first = tree(
    paragraph("a", markedText("First words")),
    paragraph("b", markedText("Second words")),
    paragraph("c", markedText("Third words"))
  );
  const view = renderDisplay(
    { text: { markdown: "First words", tree: first } },
    { container: column }
  );
  try {
    const article = await drawnDocument();
    // The reader is 30 px into the third block.
    scrolled = 230;
    const before = block(article, "c");
    view.rerender({
      text: {
        markdown: "Inserted words",
        tree: tree(
          paragraph("a", markedText("First words")),
          paragraph("inserted", markedText("Inserted words")),
          paragraph("b", markedText("Second words")),
          paragraph("c", markedText("Third words"))
        ),
      },
    });
    await screen.findByText("Inserted words");
    await act(async () => {});
    expect(block(article, "c")).not.toBe(before);
    expect(scrolled).toBe(330);
    expect(block(article, "c").getBoundingClientRect().top).toBe(-30);
  } finally {
    view.unmount();
    geometry.mockRestore();
    column.remove();
  }
});

// A document past `ATTACH_BATCH` nodes is drawn again across tasks. Between those tasks the box
// that scrolls it is laid out, and a box whose content stands shorter than the reader's place
// clamps their offset, so the document must never stand emptier than it was while the new
// version lands; the block the reader was on is then found again by its id.
test("a version drawn across tasks above a reader deep in the document leaves them on their block", async () => {
  const column = document.createElement("div");
  column.style.overflowY = "auto";
  let drawnRun: Element | null = null;
  // Every top-level block is 100 px tall, one under the other: happy-dom lays nothing out.
  const contentHeight = () => (drawnRun?.children.length ?? 0) * 100;
  let scrolled = 0;
  // The box clamps its offset to what its content lets it scroll, as a browser does once it
  // lays shorter content out.
  const offset = () => {
    scrolled = Math.min(scrolled, Math.max(0, contentHeight() - 200));
    return scrolled;
  };
  Object.defineProperty(column, "scrollTop", {
    configurable: true,
    get: offset,
    set: (next: number) => {
      scrolled = next;
      offset();
    },
  });
  Object.defineProperty(column, "clientHeight", { configurable: true, value: 200 });
  Object.defineProperty(column, "scrollHeight", {
    configurable: true,
    get: () => Math.max(contentHeight(), 200),
  });
  document.body.append(column);
  const geometry = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(
    function (this: HTMLElement) {
      if (this === column) return new DOMRect(0, 0, 400, 200);
      const run = this.parentElement;
      if (run !== null && run === drawnRun) {
        return new DOMRect(0, [...run.children].indexOf(this) * 100 - offset(), 400, 100);
      }
      if (this === drawnRun) return new DOMRect(0, -offset(), 400, contentHeight());
      return new DOMRect(0, 0, 0, 0);
    }
  );
  const blocks = Array.from({ length: ATTACH_BATCH + 10 }, (_, index) =>
    paragraph(`p-${index}`, markedText(`Block ${index} is ready today`))
  );
  jest.useFakeTimers();
  // The page-batch yield, not the machine's elapsed build time, ends each task.
  const budget = spyOn(performance, "now").mockReturnValue(0);
  const view = renderDisplay(
    { text: { markdown: "Long served document", tree: tree(...blocks) } },
    { container: column }
  );
  try {
    await act(settle);
    await tick(20, 1);
    const article = screen.getByRole("article", { name: "Document" });
    expect(article).toHaveAttribute(DOCUMENT_DRAWN_ATTRIBUTE, "true");
    drawnRun = article.firstElementChild;
    // The reader is 30 px into block 400.
    scrolled = 40_030;
    const before = block(article, "p-400");
    view.rerender({
      text: {
        markdown: "Long served document, with an inserted block",
        tree: tree(
          ...blocks.slice(0, 3),
          paragraph("inserted", markedText("An inserted block")),
          ...blocks.slice(3)
        ),
      },
    });
    expect(article).not.toHaveAttribute(DOCUMENT_DRAWN_ATTRIBUTE);
    await tick(20, 1);
    expect(article).toHaveAttribute(DOCUMENT_DRAWN_ATTRIBUTE, "true");
    expect(article.querySelectorAll("[data-block-id]")).toHaveLength(blocks.length + 1);
    expect(block(article, "p-400")).not.toBe(before);
    expect(scrolled).toBe(40_130);
    expect(block(article, "p-400").getBoundingClientRect().top).toBe(-30);
  } finally {
    view.unmount();
    budget.mockRestore();
    realClock();
    geometry.mockRestore();
    column.remove();
  }
});
