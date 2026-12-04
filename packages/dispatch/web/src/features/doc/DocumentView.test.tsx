import { beforeAll, beforeEach, expect, jest, mock, spyOn, test } from "bun:test";
import type { DocumentJSON, DocumentMarkJSON } from "@legion/proof-editor/display";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { useState } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { details } from "../../__tests__/issue-picks";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  artifact,
  createQueryClient,
  documentSurfaceHandlers,
  renderProofDocument,
} from "../../__tests__/proof-document";
import { api } from "../../api/client";
import type { ArtifactBlock, Ask, AskRead } from "../../api/types";
import { MarginProvider, useMargin } from "../margin/margin-context";
import { TextAskCard } from "../refs/markdown-cards";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { resetMermaidDiagrams } from "../refs/mermaid-diagrams";
import { answerMermaidRequest, type MermaidRequest } from "../refs/mermaid-render.worker";
import { installFakeParseWorker, restoreParseWorker } from "../refs/parse-worker-fixture";
import { RefPreviewHost } from "../refs/RefPreview";
import { ATTACH_BATCH } from "../refs/useRenderedMarkdown";
import { appKeymap } from "../shell/keymap";
import { TextAskBlockCard } from "./AskBlockCard";
import { CHANGED_BLOCK_CLASS, REMOVED_BLOCK_CLASS } from "./change-marks";
import { CHANGED_TEXT_SENTENCE } from "./changed-text";
import { DOCUMENT_DRAWN_ATTRIBUTE, DocumentView, type DocumentViewProps } from "./DocumentView";
import { readDocumentCounts } from "./document-counters";
import { loadEditorStyles } from "./editor-styles";
import { DocumentRuntime } from "./runtime";

beforeAll(async () => {
  await Promise.all([warmMarkdownRenderer(), loadEditorStyles()]);
});
answerTextReadsWithTheSeededText();
beforeEach(() => answerRequests(...documentSurfaceHandlers()));

const none = { sockets: 0, ydocs: 0, editors: 0 };
const markedText = (text: string, ...marks: DocumentMarkJSON[]): DocumentJSON => ({
  type: "text",
  text,
  marks,
});
const paragraph = (id: string | undefined, ...content: DocumentJSON[]): DocumentJSON => ({
  attrs: id === undefined ? undefined : { blockId: id },
  content,
  type: "paragraph",
});
const tree = (...content: DocumentJSON[]): DocumentJSON => ({ type: "doc", content });
const comment = (id: string, resolved = false): DocumentMarkJSON => ({
  type: "proofComment",
  attrs: { id, resolved },
});
const suggestion = (
  id: string,
  kind: string,
  content?: string,
  createdAt?: string
): DocumentMarkJSON => ({
  attrs: { id, kind, status: "pending", content, createdAt },
  type: "proofSuggestion",
});
const askMarkdown = (id: string, question = "Should we ship?") =>
  `:::ask{#${id} urgency="high"}\n${question}\n\n- Ship: Release it\n- Hold\n:::\n`;

const openAsk: Ask = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "alice", kind: "user" },
  block_artifact: { id: artifact.id, primary: true, slug: "spec" },
  block_id: "q1",
  created_at: "2026-09-01T00:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [{ description: "Release it", label: "Ship" }, { label: "Hold" }],
  question: "Should we ship?",
  state: "open",
  urgency: "high",
};

function serveAsks(...asks: Ask[]): void {
  answerRequests(
    http.get("/api/v1/asks/:id", ({ params }) =>
      Response.json({
        ask: asks.find(({ id }) => id === params.id),
        answers: [],
        edits: [],
        claimant: null,
        followers: [],
        replies: [],
        route: null,
        route_holder: null,
        route_status: null,
        route_status_reason: null,
      } as AskRead)
    )
  );
}

function Route() {
  return <output aria-label="Current location">{useLocation().pathname}</output>;
}

function renderDisplay(
  props: Partial<DocumentViewProps> = {},
  client = createQueryClient(),
  fake = fakeDocumentRuntime()
) {
  const margin: { current?: { blockFilterId?: string; documentBridge?: unknown } } = {};
  function ObserveMargin() {
    margin.current = useMargin();
    return null;
  }
  function make(next: Partial<DocumentViewProps> = {}) {
    return (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <DocumentRuntime.Provider value={fake.runtime}>
            <MarginProvider>
              <TextAskCard.Provider value={TextAskBlockCard}>
                <ObserveMargin />
                <Route />
                <DocumentView
                  artifactId={artifact.id}
                  blockAsks={[]}
                  issueKey="CORE-1"
                  mode="display"
                  readOnly={false}
                  rowResolution={false}
                  surface="document-version-body"
                  text={{
                    markdown: "Display words",
                    tree: tree(paragraph("intro", markedText("Display words"))),
                  }}
                  {...props}
                  {...next}
                />
                <RefPreviewHost />
              </TextAskCard.Provider>
            </MarginProvider>
          </DocumentRuntime.Provider>
        </QueryClientProvider>
      </MemoryRouter>
    );
  }
  const view = render(make());
  return {
    ...view,
    margin,
    rerender: (next: Partial<DocumentViewProps>) => view.rerender(make(next)),
  };
}

async function drawn(): Promise<HTMLElement> {
  return waitFor(() => {
    const article = screen.getByRole("article", { name: "Document" });
    expect(article).toHaveAttribute(DOCUMENT_DRAWN_ATTRIBUTE, "true");
    return article;
  });
}

function block(article: HTMLElement, id: string): HTMLElement {
  const element = article.querySelector<HTMLElement>(`[data-block-id="${id}"]`);
  if (element === null) throw new Error(`No block ${id}`);
  return element;
}

test("V1: a served document draws on constructors that throw if called", async () => {
  const fake = fakeDocumentRuntime();
  const unexpected = () => {
    throw new Error("a display document opened the live runtime");
  };
  const transport = mock(unexpected);
  const create = mock(unexpected);
  fake.runtime.loadTransport = transport;
  fake.runtime.createEditor = create;
  renderDisplay({}, createQueryClient(), fake);
  expect(await drawn()).toHaveTextContent("Display words");
  expect(transport).not.toHaveBeenCalled();
  expect(create).not.toHaveBeenCalled();
  expect(readDocumentCounts()).toEqual(none);
});

test("live control: the same runtime counts a socket, a Y.Doc and an editor", async () => {
  const { sync } = renderProofDocument({ fake: fakeDocumentRuntime() });
  await sync();
  await screen.findByRole("textbox", { name: "Document editor" });
  expect(readDocumentCounts()).toEqual({ sockets: 1, ydocs: 1, editors: 1 });
});

test.each([
  ["short", ""],
  ["long", `${"Earlier text. ".repeat(170)}\n\n`],
])("V22: %s past Markdown keeps the recorded answer", async (_length, prefix) => {
  const parseWorker = installFakeParseWorker();
  try {
    const served: Ask = {
      ...openAsk,
      answer: {
        at: "2026-11-16T09:00:00Z",
        selected: ["Ship"],
        text: "Ship on Friday.",
        user: "bob",
      },
      state: "answered",
    };
    const markdown =
      `${prefix}:::ask{#q1 urgency="high" state="answered" answered_by="bob" ` +
      'answered_at="2026-11-15T09:00:00Z" selected="[&#x22;Hold&#x22;]" answer="Hold for the review."}\n' +
      "Should we ship?\n\n- Ship: Release it\n- Hold\n:::\n";
    renderDisplay({
      blockAsks: [served],
      keepServerAttributes: true,
      readOnly: true,
      servedAsk: () => ({ ask: served }),
      text: { markdown },
    });
    const card = within(await drawn());
    expect(await card.findByText("Hold for the review.")).toBeVisible();
    const selected = await card.findByText("Hold", { selector: '[data-selected="true"] *' });
    expect(selected).toBeVisible();
    expect(card.queryByText("Ship on Friday.")).not.toBeInTheDocument();
    expect(parseWorker.requests).toHaveLength(0);
    expect(readDocumentCounts()).toEqual(none);
  } finally {
    restoreParseWorker();
  }
});

test("V2: the tree wins, otherwise main-thread Markdown keeps only typed block ids", async () => {
  const parseWorker = installFakeParseWorker();
  try {
    const props = { thread: { blockId: "intro", markId: "gone", children: <p>Thread words</p> } };
    const view = renderDisplay({
      ...props,
      text: { markdown: "Not served", tree: tree(paragraph("intro", markedText("From the tree"))) },
    });
    expect(await drawn()).toHaveTextContent("From the tree");
    expect(screen.queryByText("Not served")).toBeNull();
    expect(screen.getByText("Thread words")).toBeInTheDocument();
    view.rerender({
      text: { markdown: `Main thread ${"words ".repeat(500)}\n\n${askMarkdown("kept")}` },
    });
    const article = await drawn();
    expect(article.querySelector("p")).toHaveTextContent("Main thread words");
    expect(article.querySelector("p")).not.toHaveAttribute("data-block-id");
    expect(block(article, "kept")).toHaveAttribute("data-dispatch-ask-block", "kept");
    expect(screen.queryByText("Thread words")).toBeNull();
    expect(parseWorker.requests).toHaveLength(0);
    expect(readDocumentCounts()).toEqual(none);
  } finally {
    restoreParseWorker();
  }
});

test("V3: a served id stays with its block; a missing served id is not filled in", async () => {
  renderDisplay({
    text: {
      markdown: "First\n\nSecond",
      tree: tree(
        paragraph("given", markedText("First")),
        paragraph(undefined, markedText("Second"))
      ),
    },
  });
  const article = await drawn();
  expect(within(article).getByText("First")).toHaveAttribute("data-block-id", "given");
  expect(within(article).getByText("Second")).not.toHaveAttribute("data-block-id");
  expect(readDocumentCounts()).toEqual(none);
});

test("V4: a decision sends an answer through the API and informs the document's host", async () => {
  serveAsks(openAsk);
  const requests: unknown[] = [];
  answerRequests(
    http.post("/api/v1/asks/:id/answer", async ({ params, request }) => {
      requests.push({ id: params.id, body: await request.json() });
      return Response.json({
        ...openAsk,
        state: "answered",
        answer: { at: "2026-09-01T01:00:00Z", selected: ["Ship"], text: "My note", user: "alice" },
      });
    })
  );
  const onAskAnswered = mock((_id: string) => {});
  const client = createQueryClient();
  const cacheKey = ["artifact", artifact.id, "display-text"];
  client.setQueryData(cacheKey, { markdown: askMarkdown("q1") });
  const view = renderDisplay(
    { blockAsks: [openAsk], onAskAnswered, text: { markdown: askMarkdown("q1") } },
    client
  );
  const scope = within(block(await drawn(), "q1"));
  const user = userEvent.setup();
  await user.click(await scope.findByRole("radio", { name: "Ship Release it" }));
  const note = await scope.findByRole<HTMLTextAreaElement>("textbox");
  await user.type(note, "My note");
  note.setSelectionRange(1, 4);
  const markdown = `New introduction\n\n${askMarkdown("q1")}`;
  view.rerender({ text: { markdown, tree: displayTree(markdown) } });
  const repainted = within(block(await drawn(), "q1"));
  expect(repainted.getByRole("textbox")).toBe(note);
  expect(note).toHaveValue("My note");
  expect(note).toHaveFocus();
  expect([note.selectionStart, note.selectionEnd]).toEqual([1, 4]);
  expect(repainted.getByRole("radio", { name: "Ship Release it" })).toBeChecked();
  await user.click(repainted.getByRole("button", { name: "Answer" }));
  await waitFor(() => expect(onAskAnswered).toHaveBeenCalledWith("ask-1"));
  expect(requests).toEqual([
    { id: "ask-1", body: expect.objectContaining({ selected: ["Ship"], text: "My note" }) },
  ]);
  expect(client.getQueryState(cacheKey)?.isInvalidated).toBe(true);
  expect(readDocumentCounts()).toEqual(none);
});

test("V5: two open decisions each host their own card", async () => {
  const second: Ask = { ...openAsk, block_id: "q2", id: "ask-2", question: "Also deploy?" };
  serveAsks(openAsk, second);
  const markdown = `${askMarkdown("q1")}\n${askMarkdown("q2", second.question)}`;
  renderDisplay({ blockAsks: [openAsk, second], text: { markdown, tree: displayTree(markdown) } });
  const article = await drawn();
  expect(block(article, "q1").querySelector('[data-ask-card="ask-1"]')).toBeInTheDocument();
  expect(block(article, "q2").querySelector('[data-ask-card="ask-2"]')).toBeInTheDocument();
  expect(readDocumentCounts()).toEqual(none);
});

test("V6: a thread stays after the block, keeps its draft and only highlights its own mark", async () => {
  const thread = {
    blockId: "quoted",
    markId: "second",
    children: <textarea aria-label="Reply" defaultValue="My draft" />,
  };
  const document = (end: string) => ({
    markdown: `same same ${end}`,
    tree: tree(
      paragraph(
        "quoted",
        markedText("same", comment("first")),
        markedText(" "),
        markedText("same", comment("second")),
        markedText(` ${end}`)
      )
    ),
  });
  const view = renderDisplay({ text: document("before"), thread });
  const article = await drawn();
  const reply = within(article).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
  const slot = reply.closest("[data-dispatch-thread-slot]");
  expect(slot?.previousElementSibling).toBe(block(article, "quoted"));
  expect(slot?.parentElement).toHaveAttribute("data-dispatch-thread-anchor", "quoted");
  expect(article.querySelectorAll(".dispatch-mark-active")).toHaveLength(1);
  expect(article.querySelector(".dispatch-mark-active")).toHaveAttribute("data-id", "second");
  reply.focus();
  reply.setSelectionRange(2, 5);
  view.rerender({ text: document("after") });
  expect(await drawn()).toHaveTextContent("same same after");
  expect(within(article).getByRole("textbox", { name: "Reply" })).toBe(reply);
  expect(reply).toHaveFocus();
  expect([reply.selectionStart, reply.selectionEnd]).toEqual([2, 5]);
  expect(readDocumentCounts()).toEqual(none);
});

test("V7: a reference opens its hover card and follows the dashboard route", async () => {
  const client = createQueryClient();
  const summary = {
    key: "CORE-2",
    project: "CORE",
    title: "Reference target title",
    status: "in_progress",
    documents: [],
  };
  client.setQueryData(["issue-summary", "CORE-2"], summary);
  answerRequests(
    http.get("/api/v1/issues/CORE-2/summary", () => Response.json(summary)),
    http.get("/api/v1/issues/CORE-2", () =>
      Response.json({
        ...details,
        key: summary.key,
        number: 2,
        title: summary.title,
        status: summary.status,
      })
    )
  );
  const markdown = "See [the target](dispatch://CORE-2).";
  renderDisplay({ text: { markdown, tree: displayTree(markdown) } }, client);
  const link = within(await drawn()).getByRole("link", { name: /the target/ });
  const user = userEvent.setup();
  await user.hover(link);
  expect(
    await within(await screen.findByRole("tooltip")).findByText(summary.title)
  ).toBeInTheDocument();
  await user.click(link);
  expect(screen.getByLabelText("Current location")).toHaveTextContent(/^\/issues\/CORE-2$/);
  expect(readDocumentCounts()).toEqual(none);
});

test("V8: a picture opens the lightbox", async () => {
  const markdown = "![Diagram](dispatch://CORE-1/artifact/shot-png@v1)";
  renderDisplay({ text: { markdown, tree: displayTree(markdown) } });
  const picture = await within(await drawn()).findByRole("img", { name: "Diagram" });
  await userEvent.setup().click(picture);
  expect(screen.getByTestId("picture-lightbox")).toHaveAttribute("open");
  expect(screen.getByTestId("picture-lightbox").querySelector("img")).toHaveAttribute(
    "src",
    "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1"
  );
  expect(readDocumentCounts()).toEqual(none);
});

test("V9: a Mermaid source starts open and the reader's close survives a fresh tree", async () => {
  const realWorker = globalThis.Worker;
  class DiagramWorker extends EventTarget {
    constructor() {
      super();
      queueMicrotask(() =>
        this.dispatchEvent(new MessageEvent("message", { data: { ready: true } }))
      );
    }
    postMessage(request: MermaidRequest) {
      queueMicrotask(() =>
        this.dispatchEvent(new MessageEvent("message", { data: answerMermaidRequest(request) }))
      );
    }
    terminate() {}
  }
  globalThis.Worker = DiagramWorker as unknown as typeof Worker;
  const markdown = "```mermaid\nsequenceDiagram\nAlice->>Bob: Hi\n```\n";
  const view = renderDisplay({ text: { markdown, tree: displayTree(markdown) } });
  try {
    const article = await drawn();
    await waitFor(() => expect(article.querySelector("details")).toHaveAttribute("open"));
    expect(
      article.querySelector(".dispatch-mermaid-preview")?.shadowRoot?.querySelector("svg")
    ).not.toBeNull();
    await userEvent.setup().click(within(article).getByText("Mermaid source"));
    const previous = article.querySelector("details");
    expect(previous).not.toHaveAttribute("open");
    view.rerender({ text: { markdown, tree: displayTree(markdown) } });
    expect(article.querySelector("details")).not.toBe(previous);
    expect(article.querySelector("details")).not.toHaveAttribute("open");
    expect(readDocumentCounts()).toEqual(none);
  } finally {
    view.unmount();
    resetMermaidDiagrams();
    globalThis.Worker = realWorker;
  }
});

test("V10: a typed callout draws its badge, title and content", async () => {
  const markdown = ':::callout{#callout kind="warning" title="Read this"}\nMind the step.\n:::';
  renderDisplay({ text: { markdown, tree: displayTree(markdown) } });
  const callout = block(await drawn(), "callout");
  expect(callout.querySelector("[data-proof-block-badge]")).toHaveTextContent("warning");
  expect(callout.querySelector("[data-proof-block-title]")).toHaveTextContent("Read this");
  expect(callout).toHaveTextContent("Mind the step.");
  expect(readDocumentCounts()).toEqual(none);
});

function blockEntry(
  id: string,
  from: number,
  to: number,
  comments: number,
  type = "paragraph"
): ArtifactBlock {
  return { id, from, to, token: `sha256:${id}`, references: { asks: 0, comments }, type };
}

test("V11: the rail follows the block's top, filters the margin and centres and pulses on press", async () => {
  const resize = globalThis.ResizeObserver;
  let notify: (() => void) | undefined;
  class ObserveSize extends resize {
    constructor(callback: ResizeObserverCallback) {
      super(callback);
      notify = () => callback([], this);
    }
  }
  globalThis.ResizeObserver = ObserveSize;
  const geometry = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(
    function (this: HTMLElement) {
      const top =
        this.dataset.blockId === "second"
          ? screen.queryByText("Earlier reply") === null
            ? 60
            : 110
          : 10;
      return new DOMRect(0, top, 100, 30);
    }
  );
  const scroll = spyOn(HTMLElement.prototype, "scrollIntoView");
  function Replies() {
    const [expanded, setExpanded] = useState(false);
    return (
      <>
        <button type="button" onClick={() => setExpanded(true)}>
          Show earlier
        </button>
        {expanded ? <p>Earlier reply</p> : null}
      </>
    );
  }
  const view = renderDisplay({
    blockReferences: true,
    text: {
      markdown: "First\n\nSecond",
      tree: tree(
        paragraph("first", markedText("First")),
        paragraph("second", markedText("Second"))
      ),
      blocks: [blockEntry("second", 7, 14, 2)],
    },
    thread: { blockId: "first", markId: "gone", children: <Replies /> },
  });
  try {
    const article = await drawn();
    const rail = within(article).getByRole<HTMLButtonElement>("button", {
      name: "2 references on block",
    });
    expect(rail.style.top).toBe("50px");
    await userEvent.setup().click(within(article).getByRole("button", { name: "Show earlier" }));
    act(() => notify?.());
    expect(rail.style.top).toBe("100px");
    jest.useFakeTimers();
    act(() => rail.click());
    expect(view.margin.current?.blockFilterId).toBe("second");
    const target = block(article, "second");
    expect(scroll.mock.contexts).toContain(target);
    expect(scroll).toHaveBeenCalledWith({ behavior: "auto", block: "center" });
    expect(target).toHaveClass("dispatch-mark-pulse");
    await tick(1200);
    expect(target).not.toHaveClass("dispatch-mark-pulse");
    expect(readDocumentCounts()).toEqual(none);
  } finally {
    view.unmount();
    realClock();
    geometry.mockRestore();
    scroll.mockRestore();
    globalThis.ResizeObserver = resize;
  }
});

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

test("V13: a unique quote is centred and pulsed; a missing or ambiguous quote is reported", async () => {
  const scroll = spyOn(HTMLElement.prototype, "scrollIntoView");
  const highlight = { id: "deep-link", by: "human:alice", quote: "range" };
  jest.useFakeTimers();
  const view = renderDisplay({ highlight, text: { markdown: "The range is here." } });
  try {
    await act(settle);
    const article = screen.getByRole("article", { name: "Document" });
    const mark = article.querySelector('[data-id="deep-link"]');
    expect(mark).toHaveTextContent("range");
    expect(mark).toHaveClass("dispatch-mark-pulse");
    expect(scroll.mock.contexts).toContain(mark);
    expect(scroll).toHaveBeenCalledWith({ behavior: "auto", block: "center" });
    await tick(1200);
    expect(mark).not.toHaveClass("dispatch-mark-pulse");
    scroll.mockClear();
    for (const markdown of ["range then range", "no matching words"]) {
      view.rerender({ text: { markdown } });
      expect(screen.getByText(CHANGED_TEXT_SENTENCE)).toHaveAttribute("role", "status");
      expect(
        screen.getByRole("article", { name: "Document" }).querySelector(".dispatch-mark-pulse")
      ).toBeNull();
    }
    expect(scroll).not.toHaveBeenCalled();
    expect(readDocumentCounts()).toEqual(none);
  } finally {
    view.unmount();
    realClock();
    scroll.mockRestore();
  }
});

test("V14: comparison draws a changed block and a removed-block widget", async () => {
  const before = "Stable\n\nShip it soon.\n\nEntirely separate obsolete paragraph.";
  const markdown = "Stable\n\nShip it today.";
  renderDisplay({
    text: { markdown, tree: displayTree(markdown) },
    changeBaseline: { markdown: before, tree: displayTree(before) },
  });
  const article = await drawn();
  expect(article.querySelector(`.${CHANGED_BLOCK_CLASS}`)).toHaveTextContent("today");
  expect(article.querySelector(`.${REMOVED_BLOCK_CLASS}`)).toHaveTextContent(
    "Entirely separate obsolete paragraph."
  );
  expect(readDocumentCounts()).toEqual(none);
});

test("V15: list descendants count once, and a table already includes its cells", async () => {
  const markdown = "- a list item\n\n| Head |\n| --- |\n| Cell |\n\nNo refs";
  const served = displayTree(markdown) as DocumentJSON;
  const content =
    served.content?.map((node, i) => ({
      ...node,
      attrs: { ...node.attrs, blockId: ["list", "table", "other"][i] },
    })) ?? [];
  renderDisplay({
    blockReferences: true,
    text: {
      markdown,
      tree: tree(...content),
      blocks: [
        blockEntry("list", 0, 18, 0, "bullet_list"),
        blockEntry("list-item", 2, 17, 1),
        blockEntry("table", 18, 52, 1, "table"),
        blockEntry("cell", 40, 50, 1),
        blockEntry("other", 52, 61, 0),
      ],
    },
  });
  const rail = within(await drawn()).getByRole("complementary", { name: "Block references" });
  const buttons = within(rail).getAllByRole("button");
  expect(buttons.map((button) => button.getAttribute("data-block-references"))).toEqual([
    "list",
    "table",
  ]);
  expect(buttons.map((button) => button.getAttribute("aria-label"))).toEqual([
    "1 references on block",
    "1 references on block",
  ]);
  expect(readDocumentCounts()).toEqual(none);
});

test("V16: the selected mark is active and other served marks keep their states", async () => {
  const earlier = "2026-10-01T00:00:00.12Z";
  const later = "2026-10-01T00:00:00.123456Z";
  const runs = [
    markedText("One", comment("chosen")),
    markedText("Two", comment("other")),
    markedText("Resolved", comment("resolved", true)),
    markedText("Insert", suggestion("insert", "insert")),
    markedText("Delete", suggestion("delete", "delete")),
    markedText(
      "Replace",
      suggestion("late", "replace", "Tie loser", later),
      suggestion("later-id", "replace", "Winner", later),
      suggestion("z-earlier", "replace", "Earlier", earlier)
    ),
    markedText("Ask", { type: "dispatchAsk", attrs: { id: "ask" } }),
  ];
  renderDisplay({
    text: { markdown: "Served marks", tree: tree(paragraph("p", ...runs)) },
    thread: { blockId: "p", markId: "chosen", children: "Thread" },
  });
  const article = await drawn();
  expect(
    [...article.querySelectorAll(".dispatch-mark-active")].map((span) =>
      span.getAttribute("data-id")
    )
  ).toEqual(["chosen"]);
  expect(article.querySelector('[data-id="other"]')).toHaveClass("mark-comment");
  expect(article.querySelector('[data-id="resolved"]')).not.toHaveClass("mark-comment");
  expect(article.querySelector('[data-id="insert"]')).toHaveClass("mark-insert");
  expect(article.querySelector('[data-id="delete"]')).toHaveClass("mark-delete");
  expect(article.querySelector('[data-id="late"]')).not.toHaveClass("mark-replace");
  expect(article.querySelector('[data-id="z-earlier"]')).not.toHaveClass("mark-replace");
  expect(article.querySelector('[data-id="late"]')).not.toHaveAttribute("data-kind");
  expect(article.querySelector('[data-id="z-earlier"]')).not.toHaveAttribute("data-kind");
  expect(article.querySelector('[data-id="later-id"]')).toHaveClass("mark-delete", "mark-replace");
  expect(
    article.querySelector('[data-mark-id="later-id"][data-dispatch-decoration]')
  ).toHaveTextContent("Winner");
  expect(article.querySelectorAll(".mark-replace-insert")).toHaveLength(1);
  expect(article.querySelector('[data-id="ask"]')).toHaveAttribute("data-dispatch", "ask");
  expect(readDocumentCounts()).toEqual(none);
});

test("V17: nested ordinary nodes gain no ids; a nested typed ask keeps its served id", async () => {
  const content = (displayTree(askMarkdown("nested")) as DocumentJSON).content ?? [];
  const served = tree(
    {
      type: "bullet_list",
      attrs: { blockId: "list" },
      content: [
        {
          type: "list_item",
          content: [paragraph(undefined, markedText("List words")), ...content],
        },
      ],
    },
    {
      type: "blockquote",
      attrs: { blockId: "quote" },
      content: [paragraph(undefined, markedText("Quote words"))],
    }
  );
  renderDisplay({ text: { markdown: "Nested decision", tree: served } });
  const article = await drawn();
  expect(within(article).getByText("List words")).not.toHaveAttribute("data-block-id");
  expect(within(article).getByText("Quote words")).not.toHaveAttribute("data-block-id");
  expect(block(article, "nested").closest<HTMLElement>("ul")).toBe(block(article, "list"));
  expect(block(article, "nested")).toHaveAttribute("data-dispatch-ask-block", "nested");
  expect(readDocumentCounts()).toEqual(none);
});

test("V18: display registers no margin document and draws no toolbar or decisions navigator", async () => {
  const view = renderDisplay({ blockAsks: [openAsk] });
  const article = await drawn();
  expect(view.margin.current?.documentBridge).toBeUndefined();
  expect(within(article).queryByRole("toolbar")).toBeNull();
  expect(screen.queryByRole("navigation", { name: "Open decisions" })).toBeNull();
  expect(readDocumentCounts()).toEqual(none);
});

test("V19: displaying a search term does not write the live document's search highlight", async () => {
  const original = Object.getOwnPropertyDescriptor(window, "CSS");
  const originalHighlight = Object.getOwnPropertyDescriptor(window, "Highlight");
  const highlights = new Map();
  Object.defineProperties(window, {
    CSS: { configurable: true, value: { highlights } },
    Highlight: { configurable: true, value: class TestHighlight {} },
  });
  try {
    renderDisplay({ text: { markdown: "The astrolabe reads altitude." } });
    expect(await drawn()).toHaveTextContent("astrolabe");
    expect(highlights.has("dispatch-search")).toBe(false);
    expect(readDocumentCounts()).toEqual(none);
    const live = renderProofDocument({
      highlightTerm: "astrolabe",
      fake: fakeDocumentRuntime({ text: "The astrolabe reads altitude." }),
    });
    try {
      await live.sync();
      await waitFor(() => expect(highlights.has("dispatch-search")).toBe(true));
    } finally {
      live.view.unmount();
    }
  } finally {
    if (original === undefined) Reflect.deleteProperty(window, "CSS");
    else Object.defineProperty(window, "CSS", original);
    if (originalHighlight === undefined) Reflect.deleteProperty(window, "Highlight");
    else Object.defineProperty(window, "Highlight", originalHighlight);
  }
});

test("V20: display does not activate the document scope or add a key binding", async () => {
  const release = appKeymap.register("document", [
    { effect: "moves nothing", id: "scope-probe", keys: "q", label: "Scope probe", run() {} },
  ]);
  try {
    const before = appKeymap.describe();
    renderDisplay();
    await drawn();
    expect(appKeymap.describe()).toEqual(before);
    expect(appKeymap.actions().some(({ id }) => id === "scope-probe")).toBe(false);
    expect(readDocumentCounts()).toEqual(none);
  } finally {
    release();
  }
});

test("V21: an open issue offers the answer form, a closed issue shows the record without it", async () => {
  serveAsks(openAsk);
  const markdown = askMarkdown("q1");
  const admission = spyOn(api, "getArtifactText");
  const view = renderDisplay({
    blockAsks: [openAsk],
    text: { markdown, tree: displayTree(markdown) },
  });
  try {
    const card = within(block(await drawn(), "q1"));
    expect(card.getByRole("radio", { name: "Ship Release it" })).toBeInTheDocument();
    view.rerender({ readOnly: true, rowResolution: true });
    expect(card.queryByRole("button", { name: "Answer" })).toBeNull();
    expect(card.queryByRole("radio")).toBeNull();
    expect(card.getByText("Ship")).toBeInTheDocument();
    expect(admission).not.toHaveBeenCalled();
    expect(readDocumentCounts()).toEqual(none);
  } finally {
    admission.mockRestore();
  }
});

test.each([false, true])(
  "V23: read-only checkbox state survives both whole and sliced paints (sliced %p)",
  async (sliced) => {
    const markdown = `${sliced ? "A preceding paragraph\n\n".repeat(ATTACH_BATCH) : ""}- [x] done\n- [ ] todo`;
    renderDisplay({ text: { markdown, tree: displayTree(markdown) } });
    const article = await drawn();
    const boxes = within(article).getAllByRole<HTMLInputElement>("checkbox");
    expect(boxes).toHaveLength(2);
    expect(boxes[0]).toBeChecked();
    expect(boxes[1]).not.toBeChecked();
    for (const [index, words] of ["done", "todo"].entries()) {
      expect(boxes[index]).toBeDisabled();
      expect(boxes[index].closest("li")?.textContent).toBe(words);
      expect(boxes[index].closest("li")?.firstElementChild).toBe(boxes[index]);
    }
    expect(readDocumentCounts()).toEqual(none);
  }
);

test("a refused tree shows no Markdown fallback, and a later readable tree can still draw", async () => {
  const onRefused = mock((_reason: string) => {});
  const view = renderDisplay({
    onRefused,
    text: { markdown: "No fallback", tree: tree({ type: "unknownBlock" }) },
  });
  await waitFor(() =>
    expect(onRefused).toHaveBeenCalledWith('this editor has no node type "unknownBlock"')
  );
  expect(screen.queryByText("No fallback")).toBeNull();
  expect(screen.queryByRole("article", { name: "Document" })).toBeNull();
  view.rerender({
    text: { markdown: "New text", tree: tree(paragraph("fresh", markedText("New text"))) },
  });
  expect(await drawn()).toHaveTextContent("New text");
  expect(readDocumentCounts()).toEqual(none);
});
