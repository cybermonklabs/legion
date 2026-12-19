import { beforeAll, beforeEach, expect, test } from "bun:test";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { displayTree } from "../../__tests__/display-trees";
import { block, none, openAsk, renderDisplay, serveAsks } from "../../__tests__/document-view";
import { drawnDocument } from "../../__tests__/drawn-document";
import { details } from "../../__tests__/issue-picks";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  createQueryClient,
  documentSurfaceHandlers,
} from "../../__tests__/proof-document";
import type { Ask } from "../../api/types";
import older from "../refs/__fixtures__/display-trees.json";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { resetMermaidDiagrams } from "../refs/mermaid-diagrams";
import { installFakeMermaidWorker } from "../refs/mermaid-worker-fixture";
import corpus from "./__fixtures__/text-reads.json";
import type { DocumentViewProps } from "./DocumentView";
import { readDocumentCounts } from "./document-counters";
import * as editorStyles from "./editor-styles";
import { placeThread } from "./thread-place";

// The display drawing of text reads the server answered (`__fixtures__/text-reads.json`): threads,
// marks and typed blocks where the captured trees put them.

beforeAll(async () => {
  await Promise.all([warmMarkdownRenderer(), editorStyles.loadEditorStyles()]);
});
answerTextReadsWithTheSeededText();
beforeEach(() => answerRequests(...documentSurfaceHandlers()));

type CapturedRead = (typeof corpus)[keyof typeof corpus];

function capturedProps(row: CapturedRead, i = 0, markdown = ""): Partial<DocumentViewProps> {
  const anchor = row.anchors[i];
  if (anchor === undefined) throw new Error("No anchor was captured");
  const placement = placeThread(row.markdown_tree, anchor.block_id, anchor.block_path);
  if (placement.kind !== "placed") throw new Error(`Could not place ${anchor.mark_id}`);
  return {
    text: { markdown, tree: row.markdown_tree },
    thread: { children: <p>Thread quote</p>, markId: anchor.mark_id },
    threadAnchor: { blockId: anchor.block_id },
    threadPlacement: placement,
  };
}

function markOf(doc: ParentNode, id: string) {
  return doc.querySelector<HTMLElement>(`span[data-id="${id}"]`);
}

test.each([0, 1])("D1: comment %p is active and all other marks survive", async (i) => {
  const row = corpus.a;
  renderDisplay(capturedProps(row, i));
  const doc = await drawnDocument();
  const wrap = doc.querySelector("[data-dispatch-thread-anchor]");
  expect(wrap?.firstElementChild).toBe(block(doc, row.anchors[i].block_id));
  expect(wrap?.lastElementChild).toHaveTextContent("Thread quote");
  expect(markOf(doc, `mark-${i + 1}`)).toHaveClass("mark-comment", "dispatch-mark-active");
  expect(markOf(doc, `mark-${2 - i}`)).toHaveClass("mark-comment");
  expect(doc.querySelectorAll(".dispatch-mark-active")).toHaveLength(1);
  expect(markOf(doc, "mark-3")).toHaveClass("mark-insert");
  expect(markOf(doc, "mark-4")).toHaveAttribute("data-dispatch", "ask");
  expect(readDocumentCounts()).toEqual(none);
});

test("D2: only the second occurrence lies in the active span", async () => {
  renderDisplay(capturedProps(corpus.b));
  const doc = await drawnDocument();
  const paragraph = block(doc, corpus.b.anchors[0].block_id);
  expect(paragraph.firstChild?.nodeValue).toBe("A red knot meets a ");
  expect(markOf(paragraph, "mark-1")).toHaveTextContent(/^red knot$/);
  expect(markOf(paragraph, "mark-1")).toHaveClass("dispatch-mark-active");
  expect(paragraph.querySelectorAll("span[data-id]")).toHaveLength(1);
  expect(readDocumentCounts()).toEqual(none);
});

test("D3: the cell's path puts both the thread and the mark in the second table", async () => {
  renderDisplay(capturedProps(corpus.c));
  const doc = await drawnDocument();
  const tables = doc.querySelectorAll("table");
  const wrap = doc.querySelector("[data-dispatch-thread-anchor]");
  expect(tables).toHaveLength(2);
  expect(wrap?.querySelector("table")).toBe(tables[1]);
  expect(wrap?.lastElementChild).toHaveTextContent("Thread quote");
  expect(tables[0].querySelector("[data-id]")).toBeNull();
  expect(tables[1].querySelector(".dispatch-mark-active")).toHaveTextContent("red knot");
  expect(readDocumentCounts()).toEqual(none);
});

test.each([
  [0, "ul"],
  [1, "blockquote"],
] as const)("D4: nested comment %p takes its %s host", async (i, selector) => {
  renderDisplay(capturedProps(corpus.d, i));
  const doc = await drawnDocument();
  const wrapper = doc.querySelector("[data-dispatch-thread-anchor]");
  expect(wrapper?.querySelector(selector)).toBe(doc.querySelector(selector));
  expect(wrapper?.lastElementChild).toHaveTextContent("Thread quote");
  expect(wrapper?.querySelector(".dispatch-mark-active")).toHaveAttribute(
    "data-id",
    corpus.d.anchors[i].mark_id
  );
  expect(readDocumentCounts()).toEqual(none);
});

test("D5: both decisions, including the nested one, keep their served IDs", async () => {
  renderDisplay({ text: { markdown: "", tree: corpus.e.markdown_tree } });
  const doc = await drawnDocument();
  expect(block(doc, "a1")).toHaveAttribute("data-dispatch-ask-block", "a1");
  expect(block(doc, "a2")).toHaveAttribute("data-dispatch-ask-block", "a2");
  expect(block(doc, "a2").closest("li")).not.toBeNull();
  expect(readDocumentCounts()).toEqual(none);
});

test.each([0, 1])("D6: paragraph %p keeps its thread beside the unreadable ask", async (i) => {
  renderDisplay(capturedProps(corpus.f, i));
  const doc = await drawnDocument();
  expect(doc.querySelector("[data-dispatch-thread-anchor]")?.firstElementChild).toBe(
    block(doc, corpus.f.anchors[i].block_id)
  );
  expect(doc.querySelectorAll("[data-block-id]")).toHaveLength(2);
  // The server marks the words of the comment inside the ask too, in nodes with no block ID.
  const inside = markOf(doc, "mark-3");
  expect(inside).toHaveTextContent(/^Which release\?$/);
  expect(inside?.closest("[data-block-id]")).toBeNull();
  expect(readDocumentCounts()).toEqual(none);
});

test("D7: an accepted suggestion's thread still draws, with no highlight", async () => {
  renderDisplay(capturedProps(corpus.g, 2));
  const doc = await drawnDocument();
  expect(doc.querySelector("[data-dispatch-thread-anchor]")?.firstElementChild).toBe(
    block(doc, corpus.g.anchors[2].block_id)
  );
  expect(doc.querySelector("[data-dispatch-thread-slot]")).toHaveTextContent("Thread quote");
  expect(markOf(doc, "mark-1")).toBeInTheDocument();
  expect(markOf(doc, "mark-1")).not.toHaveClass("mark-comment");
  expect(markOf(doc, "mark-2")).toHaveClass("mark-comment");
  expect(markOf(doc, "mark-3")).toBeNull();
  expect(doc.querySelector(".dispatch-mark-active")).toBeNull();
  expect(readDocumentCounts()).toEqual(none);
});

test("D8: the older tree draws a typed anchor without inventing IDs or marks", async () => {
  const plain = older.find(({ name }) => name === "one-paragraph");
  const typed = older.find(({ name }) => name === "an-answered-decision");
  if (plain === undefined || typed === undefined) throw new Error("Missing old server captures");
  const view = renderDisplay({
    text: { markdown: plain.markdown, tree: plain.latest },
    thread: { children: <p>Thread quote</p>, markId: "gone" },
    threadAnchor: { blockId: "lost" },
    threadPlacement: { kind: "placed", id: "lost" },
  });
  const doc = await drawnDocument();
  expect(doc.querySelector("[data-block-id], [data-id], [data-dispatch-thread-slot]")).toBeNull();
  view.rerender({
    text: { markdown: typed.markdown, tree: typed.latest },
    thread: { children: <p>Thread quote</p>, markId: "gone" },
    threadAnchor: { blockId: "inside-q2" },
    threadPlacement: { kind: "placed", id: "q2" },
  });
  await drawnDocument();
  expect(doc.querySelector('[data-dispatch-thread-anchor="inside-q2"]')?.firstElementChild).toBe(
    block(doc, "q2")
  );
  expect(doc.querySelector("[data-dispatch-thread-slot]")).toHaveTextContent("Thread quote");
  expect(doc.querySelector("[data-id]")).toBeNull();
  expect(readDocumentCounts()).toEqual(none);
});

test.each([
  ["D10", corpus.i, "Read [the design notes](dispatch://CORE-1) before Monday.", "design"],
  ["D12", corpus.k, "Tracked as CORE-1 since Monday.", "RE"],
] as const)(
  "%s: one navigable link keeps the mark on its words",
  async (_id, row, markdown, quote) => {
    const client = createQueryClient();
    const summary = {
      documents: [],
      key: "CORE-1",
      project: "CORE",
      status: "in_progress",
      title: "Reference target",
    };
    client.setQueryData(["issue-summary", "CORE-1"], summary);
    // The link reads its issue as V7's does.
    answerRequests(
      http.get("/api/v1/issues/CORE-1/summary", () => Response.json(summary)),
      http.get("/api/v1/issues/CORE-1", () =>
        Response.json({
          ...details,
          key: summary.key,
          number: 1,
          title: summary.title,
          status: summary.status,
        })
      )
    );
    renderDisplay(capturedProps(row, 0, markdown), { client });
    const doc = await drawnDocument();
    const links = doc.querySelectorAll<HTMLAnchorElement>("a[data-dispatch-ref]");
    expect(links).toHaveLength(1);
    expect(links[0]).toHaveAttribute("href", "/issues/CORE-1");
    const mark = markOf(doc, "mark-1");
    expect(mark).toHaveTextContent(new RegExp(`^${quote}$`));
    expect(mark).toHaveClass("dispatch-mark-active");
    expect(mark?.closest("a")).toBe(links[0]);
    await userEvent.setup().click(links[0]);
    expect(screen.getByLabelText("Current location")).toHaveTextContent(/^\/issues\/CORE-1$/);
    expect(readDocumentCounts()).toEqual(none);
  }
);

test("D11: only the newest replacement on an equal range draws a widget", async () => {
  renderDisplay({ text: { markdown: "", tree: corpus.j.markdown_tree } });
  const doc = await drawnDocument();
  const single = markOf(doc, "mark-1");
  const superseded = markOf(doc, "mark-2");
  const newest = markOf(doc, "mark-3");
  expect(single).toHaveClass("mark-replace", "mark-delete");
  expect(single?.nextElementSibling).toHaveClass("mark-replace-insert", "mark-insert");
  expect(single?.nextElementSibling).toHaveTextContent("pepper");
  expect(superseded).toHaveTextContent("shared");
  expect(superseded).not.toHaveClass("mark-replace", "mark-delete");
  expect(newest).toHaveClass("mark-replace", "mark-delete");
  expect(doc.querySelector('[data-mark-id="mark-3"]')).toHaveTextContent("second choice");
  expect(doc.querySelector('[data-mark-id="mark-2"]')).toBeNull();
  expect(readDocumentCounts()).toEqual(none);
});

test("D13: the rejected suggestion is unmarked but its thread still takes the callout", async () => {
  renderDisplay(capturedProps(corpus.l));
  const doc = await drawnDocument();
  const wrap = doc.querySelector("[data-dispatch-thread-anchor]");
  expect(wrap?.querySelector('[data-block-id="c1"]')).toHaveTextContent("Keep these words");
  expect(wrap?.lastElementChild).toHaveTextContent("Thread quote");
  expect(markOf(doc, "mark-1")).toBeNull();
  expect(markOf(doc, "mark-2")).toHaveClass("mark-comment");
  expect(doc.querySelector(".dispatch-mark-active")).toBeNull();
  expect(readDocumentCounts()).toEqual(none);
});

test("D14: the Mermaid worker reads the source without the replacement widget", async () => {
  const worker = installFakeMermaidWorker();
  const view = renderDisplay({
    text: { markdown: "```mermaid\nA-->B\n```", tree: corpus.m.markdown_tree },
  });
  try {
    const doc = await drawnDocument();
    await waitFor(() => expect(worker.requests).toHaveLength(1));
    expect(worker.requests[0]).toMatchObject({ source: "A-->B" });
    const pre = doc.querySelector("details pre");
    if (pre === null) throw new Error("Missing Mermaid source disclosure");
    const old = markOf(pre, "mark-1");
    expect(old).toHaveTextContent("B");
    expect(old).toHaveClass("mark-replace", "mark-delete");
    expect(old?.nextElementSibling).toHaveClass("mark-replace-insert", "mark-insert");
    expect(old?.nextElementSibling).toHaveAttribute("data-dispatch-decoration");
    expect(old?.nextElementSibling).toHaveTextContent("C");
    expect(readDocumentCounts()).toEqual(none);
  } finally {
    view.unmount();
    resetMermaidDiagrams();
    worker.restore();
  }
});

test("D15: the source list carries the mark and the decision card's option does not", async () => {
  const options = [{ description: "Start the rollout", label: "Ship" }, { label: "Hold" }];
  const ask: Ask = { ...openAsk, block_id: "a1", options, question: "Which release?" };
  // The card's read carries each option's own tree, as the server sends it to the browser.
  serveAsks({
    ...ask,
    options: [{ ...options[0], description_tree: displayTree("Start the rollout") }, options[1]],
  });
  const client = createQueryClient();
  renderDisplay({ ...capturedProps(corpus.n), blockAsks: [ask] }, { client });
  const doc = await drawnDocument();
  const section = block(doc, "a1");
  const marked = markOf(section, "mark-1");
  expect(marked?.closest("li")).toHaveTextContent("Start the rollout");
  expect(marked).toHaveClass("dispatch-mark-active");
  const card = section.querySelector("[data-ask-card]");
  expect(card).toHaveTextContent("Start the rollout");
  expect(card?.querySelector("[data-id]")).toBeNull();
  const wrap = doc.querySelector("[data-dispatch-thread-anchor]");
  expect(wrap?.firstElementChild).toBe(section);
  expect(wrap?.lastElementChild).toHaveTextContent("Thread quote");
  // The card's read goes with the document's once its links are drawn (`ReadTogether`), so it
  // lands after the draw; the row waits for it.
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(readDocumentCounts()).toEqual(none);
});

test("the served front matter and non-ASCII text leave the mark on its own words", async () => {
  renderDisplay(capturedProps(corpus.h));
  const doc = await drawnDocument();
  expect(doc).toHaveTextContent("مرحبا 🐦");
  expect(markOf(doc, "mark-1")).toHaveTextContent(/^near the shore$/);
  expect(markOf(doc, "mark-1")).toHaveClass("dispatch-mark-active");
  expect(readDocumentCounts()).toEqual(none);
});
